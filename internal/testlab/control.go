package testlab

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"time"
)

type UpdateRunInput struct {
	RunID        string
	OpID         string
	Action       string
	Result       string
	EvidenceRef  string
	Identity     string
	ExpectedSeq  int
	TargetSeq    int
	VerifiedUIDs []string
}

var referencePattern = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_.-]{0,31}:[a-fA-F0-9-]{1,64}$`)
var identityPattern = regexp.MustCompile(`^[a-f0-9]{16,64}$`)

func (s *Store) UpdateRun(ctx context.Context, input UpdateRunInput) (Run, error) {
	if !uuidPattern.MatchString(input.RunID) || !uuidPattern.MatchString(input.OpID) || input.ExpectedSeq < 0 ||
		(input.EvidenceRef != "" && !referencePattern.MatchString(input.EvidenceRef)) {
		return Run{}, ErrInvalid
	}
	intent, err := json.Marshal(struct {
		Action    string
		Result    string
		Reference string
		Expected  int
		Target    int
	}{input.Action, input.Result, input.EvidenceRef, input.ExpectedSeq, input.TargetSeq})
	if err != nil {
		return Run{}, ErrInvalid
	}
	sum := sha256.Sum256(intent)
	digest := hex.EncodeToString(sum[:])

	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return Run{}, ErrUnavailable
	}
	defer tx.Rollback()
	run, err := lockRun(ctx, tx, input.RunID)
	if err != nil {
		return Run{}, err
	}
	if err := readRunStats(ctx, tx, &run); err != nil {
		return Run{}, err
	}
	if _, found, err := lookupStep(ctx, tx, input.RunID, input.OpID, input.Action, digest); found || err != nil {
		return run, err
	}
	if err := s.prepareRun(ctx, tx, &run); err != nil {
		return Run{}, err
	}
	if input.ExpectedSeq != run.LastSeq {
		return Run{}, ErrStaleSequence
	}
	if terminal(run.Status) {
		return Run{}, ErrBlocked
	}
	pending, unresolved, err := workCounts(ctx, tx, run.RunID)
	if err != nil {
		return Run{}, err
	}
	kind, outcome, err := applyControl(ctx, tx, &run, input, pending, unresolved)
	if err != nil {
		return Run{}, err
	}
	e := Evidence{TargetSeq: input.TargetSeq, EvidenceRef: input.EvidenceRef}
	if identityPattern.MatchString(input.Identity) {
		e.Identity = input.Identity
	}
	if _, err := appendStep(ctx, tx, run, input.OpID, "", kind, outcome, storedEvidence{Evidence: e, Fingerprint: digest}); err != nil {
		return Run{}, err
	}
	if err := persistStatus(ctx, tx, run); err != nil {
		return Run{}, err
	}
	updated, err := lockRun(ctx, tx, run.RunID)
	if err != nil {
		return Run{}, err
	}
	updated.LastSeq, updated.Used = run.LastSeq+1, run.Used
	return updated, commit(tx)
}

func applyControl(ctx context.Context, tx *sql.Tx, run *Run, input UpdateRunInput, pending, unresolved int) (string, string, error) {
	if input.Action != "resolve" && (input.TargetSeq != 0 || input.EvidenceRef != "") {
		return "", "", ErrInvalid
	}
	switch input.Action {
	case "assert":
		if input.Result != "passed" && input.Result != "failed" && input.Result != "skipped" {
			return "", "", ErrInvalid
		}
		if run.Status != "running" || pending != 0 || unresolved != 0 {
			return "", "", ErrBlocked
		}
		return "assert", input.Result, nil
	case "resolve":
		if input.TargetSeq < 1 || input.EvidenceRef == "" || input.Result != "applied" && input.Result != "not_applied" {
			return "", "", ErrInvalid
		}
		if run.Status != "blocked" || pending != 0 {
			return "", "", ErrBlocked
		}
		var target int
		err := tx.QueryRowContext(ctx, `SELECT item.seq FROM ps_devtools_lab_step AS item
			WHERE item.run_id=? AND item.seq=? AND item.outcome='unknown' AND NOT EXISTS (
				SELECT 1 FROM ps_devtools_lab_step AS resolution WHERE resolution.run_id=item.run_id
				AND resolution.kind='resolve' AND JSON_EXTRACT(resolution.evidence,'$.target_seq')=item.seq
			)`, run.RunID, input.TargetSeq).Scan(&target)
		if errors.Is(err, sql.ErrNoRows) {
			return "", "", ErrConflict
		}
		if err != nil {
			return "", "", ErrUnavailable
		}
		return "resolve", input.Result, nil
	case "resume":
		if input.Result != "" {
			return "", "", ErrInvalid
		}
		if run.Status != "blocked" || pending != 0 || unresolved != 0 {
			return "", "", ErrBlocked
		}
		for _, actor := range run.Actors {
			if !slices.Contains(input.VerifiedUIDs, actor.UID) {
				return "", "", ErrSession
			}
			if err := checkLease(ctx, tx, run.RunID, actor.UID); err != nil {
				return "", "", err
			}
		}
		run.Status = "running"
		return "resume", "running", nil
	case "stop":
		if input.Result != "" {
			return "", "", ErrInvalid
		}
		switch {
		case pending != 0:
			run.Status = "stopping"
		case unresolved != 0:
			run.Status = "blocked"
		default:
			run.Status = "stopped"
		}
		return "stop", run.Status, nil
	case "finish":
		if input.Result != "passed" && input.Result != "failed" {
			return "", "", ErrInvalid
		}
		if run.Status != "running" || pending != 0 || unresolved != 0 {
			return "", "", ErrBlocked
		}
		if input.Result == "passed" {
			var passed, failed int
			err := tx.QueryRowContext(ctx, `SELECT COUNT(CASE WHEN outcome='passed' THEN 1 END),
				COUNT(CASE WHEN outcome='failed' THEN 1 END)
				FROM ps_devtools_lab_step WHERE kind='assert' AND run_id=?`, run.RunID).Scan(&passed, &failed)
			if err != nil {
				return "", "", ErrUnavailable
			}
			if passed == 0 || failed != 0 {
				return "", "", ErrBlocked
			}
		}
		run.Status = input.Result
		return "finish", input.Result, nil
	}
	return "", "", ErrInvalid
}

func terminal(status string) bool {
	return status == "passed" || status == "failed" || status == "stopped" || status == "expired"
}

func persistStatus(ctx context.Context, tx *sql.Tx, run Run) error {
	if _, err := tx.ExecContext(ctx, "UPDATE ps_devtools_lab_run SET status=?,touched_at=UTC_TIMESTAMP(6) WHERE run_id=?", run.Status, run.RunID); err != nil {
		return ErrUnavailable
	}
	if terminal(run.Status) {
		if _, err := tx.ExecContext(ctx, "UPDATE ps_devtools_lab_bot SET lease_run=NULL WHERE lease_run=?", run.RunID); err != nil {
			return ErrUnavailable
		}
	}
	return nil
}

// refreshRun uses the database clock and freezes stale in-flight work before considering idle expiry.
func (s *Store) refreshRun(ctx context.Context, tx *sql.Tx, run *Run) error {
	if run.Status != "running" && run.Status != "stopping" && run.Status != "blocked" {
		return nil
	}
	result, err := tx.ExecContext(ctx, `UPDATE ps_devtools_lab_step SET outcome='unknown',
		evidence=JSON_SET(evidence,'$.reason_code','completion_timeout')
		WHERE run_id=? AND outcome='pending' AND started_at <= UTC_TIMESTAMP(6) - INTERVAL 60 SECOND`, run.RunID)
	if err != nil {
		return ErrUnavailable
	}
	stale, err := result.RowsAffected()
	if err != nil {
		return ErrUnavailable
	}
	if stale != 0 {
		run.Status = "blocked"
		return persistStatus(ctx, tx, *run)
	}
	if run.Status != "running" {
		return nil
	}
	var expired bool
	err = tx.QueryRowContext(ctx, `SELECT touched_at <= UTC_TIMESTAMP(6) - INTERVAL ? SECOND FROM ps_devtools_lab_run WHERE run_id=?`, int64(s.currentPolicy().IdleTimeout/time.Second), run.RunID).Scan(&expired)
	if err != nil {
		return ErrUnavailable
	}
	if !expired {
		return nil
	}
	pending, unresolved, err := workCounts(ctx, tx, run.RunID)
	if err != nil {
		return err
	}
	if pending != 0 {
		return nil
	}
	run.Status = "expired"
	if unresolved != 0 {
		run.Status = "blocked"
	}
	return persistStatus(ctx, tx, *run)
}

// prepareRun commits an ingress transition that bars the caller from proceeding.
func (s *Store) prepareRun(ctx context.Context, tx *sql.Tx, run *Run) error {
	previous := run.Status
	if err := s.refreshRun(ctx, tx, run); err != nil {
		return err
	}
	if previous != run.Status {
		if err := commit(tx); err != nil {
			return err
		}
		return ErrBlocked
	}
	return nil
}

func (s *Store) Reap(ctx context.Context) error {
	policy := s.currentPolicy()
	rows, err := s.db.QueryContext(ctx, `SELECT run.run_id FROM ps_devtools_lab_run AS run
		WHERE (run.status IN ('running','stopping','blocked') AND EXISTS (
			SELECT 1 FROM ps_devtools_lab_step AS step WHERE step.run_id=run.run_id
			AND step.outcome='pending' AND step.started_at <= UTC_TIMESTAMP(6) - INTERVAL 60 SECOND
		)) OR (run.status='running' AND run.touched_at <= UTC_TIMESTAMP(6) - INTERVAL ? SECOND)
		OR (run.status IN ('passed','failed','stopped','expired') AND run.touched_at <= UTC_TIMESTAMP(6) - INTERVAL ? SECOND)
		ORDER BY run.touched_at,run.run_id LIMIT 50`, int64(policy.IdleTimeout/time.Second), int64(policy.Retention/time.Second))
	if err != nil {
		return ErrUnavailable
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) != nil {
			return ErrUnavailable
		}
		ids = append(ids, id)
	}
	if rows.Err() != nil || rows.Close() != nil {
		return ErrUnavailable
	}
	for _, id := range ids {
		if err := s.reapRun(ctx, id); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) reapRun(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ErrUnavailable
	}
	defer tx.Rollback()
	run, err := lockRun(ctx, tx, id)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if terminal(run.Status) {
		var eligible bool
		if tx.QueryRowContext(ctx, `SELECT touched_at <= UTC_TIMESTAMP(6) - INTERVAL ? SECOND FROM ps_devtools_lab_run WHERE run_id=?`, int64(s.currentPolicy().Retention/time.Second), id).Scan(&eligible) != nil {
			return ErrUnavailable
		}
		if !eligible {
			return nil
		}
		pending, unresolved, err := workCounts(ctx, tx, id)
		if err != nil {
			return err
		}
		if pending == 0 && unresolved == 0 {
			if _, err := tx.ExecContext(ctx, "DELETE FROM ps_devtools_lab_step WHERE run_id=?", id); err != nil {
				return ErrUnavailable
			}
			if _, err := tx.ExecContext(ctx, "DELETE FROM ps_devtools_lab_run WHERE run_id=?", id); err != nil {
				return ErrUnavailable
			}
		}
		return commit(tx)
	}
	if err := s.refreshRun(ctx, tx, &run); err != nil {
		return err
	}
	return commit(tx)
}

// RunJanitor is scoped to the lifetime of the HTTP server and never sends requests.
func (s *Store) RunJanitor(ctx context.Context, onError func(error)) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			sweep, cancel := context.WithTimeout(ctx, 15*time.Second)
			err := s.Reap(sweep)
			cancel()
			if err != nil && ctx.Err() == nil && onError != nil {
				onError(err)
			}
		}
	}
}
