package testlab

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

type Evidence struct {
	Stage         string `json:"stage,omitempty"`
	RequestID     string `json:"request_id,omitempty"`
	TraceID       string `json:"trace_id,omitempty"`
	HTTPStatus    int    `json:"http_status,omitempty"`
	BusinessCode  string `json:"business_code,omitempty"`
	ReasonCode    string `json:"reason_code,omitempty"`
	ClientVersion string `json:"client_version,omitempty"`
	Language      string `json:"language,omitempty"`
	Platform      string `json:"platform,omitempty"`
	TargetSeq     int    `json:"target_seq,omitempty"`
	EvidenceRef   string `json:"evidence_ref,omitempty"`
	Identity      string `json:"identity,omitempty"`
}

type Step struct {
	Seq       int       `json:"seq"`
	UID       string    `json:"uid,omitempty"`
	Kind      string    `json:"kind"`
	Outcome   string    `json:"outcome"`
	StartedAt time.Time `json:"started_at"`
	ElapsedMS *int64    `json:"elapsed_ms,omitempty"`
	Evidence  Evidence  `json:"evidence"`
}

type StepInput struct {
	RunID       string
	OpID        string
	UID         string
	Kind        string
	Fingerprint string
	Evidence    Evidence
}

type Report struct {
	Run      Run    `json:"run"`
	Steps    []Step `json:"steps"`
	NextSeq  int    `json:"next_seq,omitempty"`
	Markdown string `json:"markdown"`
	Pending  *int   `json:"-"`
}

// The internal intent digest stays in the operation ledger and is excluded from reports.
type storedEvidence struct {
	Evidence
	Fingerprint string `json:"_intent,omitempty"`
}

var (
	intentPattern    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	safeEvidenceID   = regexp.MustCompile(`^(?:tb-[a-f0-9]{16}|[a-fA-F0-9]{16,64}|[a-fA-F0-9]{8}(?:-[a-fA-F0-9]{4}){3}-[a-fA-F0-9]{12}|[0-9]{1,5})$`)
	safeCode         = regexp.MustCompile(`^[a-zA-Z_-]{1,32}$`)
	safeVersion      = regexp.MustCompile(`^[0-9]{1,5}(\.[0-9]{1,5}){3}$`)
	safeBusinessCode = regexp.MustCompile(`^-?[0-9]{1,10}$`)
)

func sanitizeEvidence(e Evidence) Evidence {
	if !safeEvidenceID.MatchString(e.RequestID) {
		e.RequestID = ""
	}
	if !safeEvidenceID.MatchString(e.TraceID) {
		e.TraceID = ""
	}
	if e.HTTPStatus < 100 || e.HTTPStatus > 599 {
		e.HTTPStatus = 0
	}
	if !safeBusinessCode.MatchString(e.BusinessCode) {
		e.BusinessCode = ""
	}
	for _, field := range []*string{&e.Stage, &e.ReasonCode, &e.Language, &e.Platform} {
		if !safeCode.MatchString(*field) {
			*field = ""
		}
	}
	if !safeVersion.MatchString(e.ClientVersion) {
		e.ClientVersion = ""
	}
	return e
}

const stepColumns = "seq, CAST(uid AS CHAR), kind, outcome, started_at, elapsed_ms, evidence"

func scanStep(row scanner) (Step, storedEvidence, error) {
	var step Step
	var uid sql.NullString
	var evidence storedEvidence
	var data []byte
	err := row.Scan(&step.Seq, &uid, &step.Kind, &step.Outcome, &step.StartedAt, &step.ElapsedMS, &data)
	if errors.Is(err, sql.ErrNoRows) {
		return Step{}, storedEvidence{}, ErrNotFound
	}
	if err != nil || json.Unmarshal(data, &evidence) != nil {
		return Step{}, storedEvidence{}, ErrUnavailable
	}
	step.UID = uid.String
	step.Evidence = evidence.Evidence
	return step, evidence, nil
}

type rowQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func lookupStep(ctx context.Context, q rowQuerier, runID, opID, kind, fingerprint string) (Step, bool, error) {
	step, evidence, err := scanStep(q.QueryRowContext(ctx, "SELECT "+stepColumns+" FROM ps_devtools_lab_step WHERE run_id=? AND op_id=?", runID, opID))
	if errors.Is(err, ErrNotFound) {
		return Step{}, false, nil
	}
	if err != nil {
		return Step{}, false, err
	}
	if step.Kind != kind || evidence.Fingerprint != fingerprint {
		return Step{}, false, ErrConflict
	}
	return step, true, nil
}

func (s *Store) LookupStep(ctx context.Context, runID, opID, kind, fingerprint string) (Step, bool, error) {
	if !uuidPattern.MatchString(runID) || !uuidPattern.MatchString(opID) || !intentPattern.MatchString(fingerprint) {
		return Step{}, false, ErrInvalid
	}
	return lookupStep(ctx, s.db, runID, opID, kind, fingerprint)
}

func lockRun(ctx context.Context, tx *sql.Tx, id string) (Run, error) {
	return scanRun(tx.QueryRowContext(ctx, "SELECT "+runColumns+" FROM ps_devtools_lab_run WHERE run_id=? FOR UPDATE", id))
}

func checkLease(ctx context.Context, tx *sql.Tx, runID, uid string) error {
	var lease sql.NullString
	err := tx.QueryRowContext(ctx, "SELECT lease_run FROM ps_devtools_lab_bot WHERE uid=CAST(? AS UNSIGNED) FOR UPDATE", uid).Scan(&lease)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrUIDMismatch
	}
	if err != nil {
		return ErrUnavailable
	}
	if !lease.Valid || lease.String != runID {
		return ErrUIDMismatch
	}
	return nil
}

func (s *Store) AuthorizeActor(ctx context.Context, runID, uid string, allowBlocked bool) error {
	if _, err := parseRunUID(uid); err != nil || !uuidPattern.MatchString(runID) {
		return ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ErrUnavailable
	}
	defer tx.Rollback()
	run, err := lockRun(ctx, tx, runID)
	if err != nil {
		return err
	}
	if err := s.prepareRun(ctx, tx, &run); err != nil {
		return err
	}
	if run.Status != "running" && !(allowBlocked && run.Status == "blocked") {
		return ErrBlocked
	}
	return checkLease(ctx, tx, runID, uid)
}

func (s *Store) BeginStep(ctx context.Context, input StepInput) (Step, bool, error) {
	if !s.Accepting() {
		return Step{}, false, ErrUnavailable
	}
	if !uuidPattern.MatchString(input.RunID) || !uuidPattern.MatchString(input.OpID) ||
		!intentPattern.MatchString(input.Fingerprint) || input.Kind != "app" && input.Kind != "login" {
		return Step{}, false, ErrInvalid
	}
	if _, err := parseRunUID(input.UID); err != nil {
		return Step{}, false, err
	}
	if input.Kind == "app" {
		s.appGate.Lock()
		defer s.appGate.Unlock()
	}
	if !s.Accepting() {
		return Step{}, false, ErrUnavailable
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return Step{}, false, ErrUnavailable
	}
	defer tx.Rollback()
	run, err := lockRun(ctx, tx, input.RunID)
	if err != nil {
		return Step{}, false, err
	}
	if step, found, err := lookupStep(ctx, tx, input.RunID, input.OpID, input.Kind, input.Fingerprint); found || err != nil {
		return step, found, err
	}
	if err := s.prepareRun(ctx, tx, &run); err != nil {
		return Step{}, false, err
	}
	if run.Status != "running" && !(input.Kind == "login" && run.Status == "blocked") {
		return Step{}, false, ErrBlocked
	}
	if err := checkLease(ctx, tx, input.RunID, input.UID); err != nil {
		return Step{}, false, err
	}
	pending, unresolved, err := workCounts(ctx, tx, input.RunID)
	if err != nil {
		return Step{}, false, err
	}
	if pending > 0 || unresolved > 0 && input.Kind == "app" {
		return Step{}, false, ErrBlocked
	}
	if err := readRunStats(ctx, tx, &run); err != nil {
		return Step{}, false, err
	}
	if input.Kind == "app" && run.Used >= run.Budget {
		return Step{}, false, ErrBudget
	}
	if input.Kind == "app" {
		if err := s.checkAppQuota(ctx, tx); err != nil {
			return Step{}, false, err
		}
	}
	e := sanitizeEvidence(input.Evidence)
	e.TargetSeq, e.EvidenceRef, e.Identity = 0, "", ""
	step, err := appendStep(ctx, tx, run, input.OpID, input.UID, input.Kind, "pending", storedEvidence{Evidence: e, Fingerprint: input.Fingerprint})
	if err != nil {
		return Step{}, false, err
	}
	if err := commit(tx); err != nil {
		// A committed pending row must stay reserved. This invocation never sends on an uncertain commit.
		verify, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		if existing, found, lookupErr := s.LookupStep(verify, input.RunID, input.OpID, input.Kind, input.Fingerprint); lookupErr == nil && found {
			return existing, true, nil
		}
		return Step{}, false, err
	}
	return step, false, nil
}

func appendStep(ctx context.Context, tx *sql.Tx, run Run, opID, uid, kind, outcome string, evidence storedEvidence) (Step, error) {
	data, err := json.Marshal(evidence)
	if err != nil {
		return Step{}, ErrUnavailable
	}
	seq := run.LastSeq + 1
	_, err = tx.ExecContext(ctx, `INSERT INTO ps_devtools_lab_step
		(run_id,seq,op_id,uid,kind,outcome,started_at,evidence)
		VALUES(?,?,?,CAST(NULLIF(?,'') AS UNSIGNED),?,?,UTC_TIMESTAMP(6),?)`, run.RunID, seq, opID, uid, kind, outcome, data)
	if err != nil {
		return Step{}, ErrUnavailable
	}
	if _, err := tx.ExecContext(ctx, "UPDATE ps_devtools_lab_run SET touched_at=UTC_TIMESTAMP(6) WHERE run_id=?", run.RunID); err != nil {
		return Step{}, ErrUnavailable
	}
	step, _, err := scanStep(tx.QueryRowContext(ctx, "SELECT "+stepColumns+" FROM ps_devtools_lab_step WHERE run_id=? AND seq=?", run.RunID, seq))
	return step, err
}

func workCounts(ctx context.Context, tx *sql.Tx, runID string) (pending, unresolved int, err error) {
	err = tx.QueryRowContext(ctx, `SELECT COUNT(CASE WHEN item.outcome='pending' THEN 1 END),
		COUNT(CASE WHEN item.outcome='unknown' AND NOT EXISTS (
			SELECT 1 FROM ps_devtools_lab_step AS resolution
			WHERE resolution.run_id=item.run_id AND resolution.kind='resolve'
			AND JSON_EXTRACT(resolution.evidence,'$.target_seq')=item.seq
		) THEN 1 END)
		FROM ps_devtools_lab_step AS item WHERE item.run_id=? AND item.outcome IN ('pending','unknown')`, runID).Scan(&pending, &unresolved)
	if err != nil {
		err = ErrUnavailable
	}
	return
}

func (s *Store) CompleteStep(ctx context.Context, runID string, seq int, outcome string, e Evidence, elapsed time.Duration) error {
	if !uuidPattern.MatchString(runID) || seq < 1 || (outcome != "passed" && outcome != "failed" && outcome != "unknown") {
		return ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ErrUnavailable
	}
	defer tx.Rollback()
	run, err := lockRun(ctx, tx, runID)
	if err != nil {
		return err
	}
	step, old, err := scanStep(tx.QueryRowContext(ctx, "SELECT "+stepColumns+" FROM ps_devtools_lab_step WHERE run_id=? AND seq=? FOR UPDATE", runID, seq))
	if err != nil {
		return err
	}
	if step.Outcome != "pending" {
		return ErrBlocked
	}
	e = sanitizeEvidence(e)
	e.ClientVersion, e.Language, e.Platform = old.ClientVersion, old.Language, old.Platform
	e.TargetSeq, e.EvidenceRef, e.Identity = 0, "", ""
	data, err := json.Marshal(storedEvidence{Evidence: e, Fingerprint: old.Fingerprint})
	if err != nil {
		return ErrUnavailable
	}
	millis := min(max(elapsed.Milliseconds(), 0), int64(1<<32-1))
	if _, err := tx.ExecContext(ctx, "UPDATE ps_devtools_lab_step SET outcome=?,elapsed_ms=?,evidence=? WHERE run_id=? AND seq=?", outcome, millis, data, runID, seq); err != nil {
		return ErrUnavailable
	}
	switch {
	case outcome == "unknown":
		run.Status = "blocked"
	case run.Status == "stopping":
		pending, unresolved, err := workCounts(ctx, tx, runID)
		if err != nil {
			return err
		}
		switch {
		case unresolved > 0:
			run.Status = "blocked"
		case pending == 0:
			run.Status = "stopped"
		}
	}
	if err := persistStatus(ctx, tx, run); err != nil {
		return err
	}
	return commit(tx)
}

func (s *Store) Report(ctx context.Context, runID string, afterSeq int) (Report, error) {
	if !uuidPattern.MatchString(runID) || afterSeq < 0 {
		return Report{}, ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return Report{}, ErrUnavailable
	}
	defer tx.Rollback()
	run, err := scanRun(tx.QueryRowContext(ctx, "SELECT "+runColumns+" FROM ps_devtools_lab_run WHERE run_id=?", runID))
	if err != nil {
		return Report{}, err
	}
	if err := readRunStats(ctx, tx, &run); err != nil {
		return Report{}, err
	}
	var pending int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM ps_devtools_lab_step WHERE run_id=? AND outcome='pending'", runID).Scan(&pending); err != nil {
		return Report{}, ErrUnavailable
	}
	rows, err := tx.QueryContext(ctx, "SELECT "+stepColumns+" FROM ps_devtools_lab_step WHERE run_id=? AND seq>? ORDER BY seq LIMIT 101", runID, afterSeq)
	if err != nil {
		return Report{}, ErrUnavailable
	}
	defer rows.Close()
	report := Report{Run: run, Steps: make([]Step, 0, 100), Pending: &pending}
	for rows.Next() {
		if len(report.Steps) == 100 {
			report.NextSeq = report.Steps[99].Seq
			break
		}
		step, _, err := scanStep(rows)
		if err != nil {
			return Report{}, err
		}
		report.Steps = append(report.Steps, step)
	}
	if rows.Err() != nil || rows.Close() != nil {
		return Report{}, ErrUnavailable
	}
	report.Markdown = report.MarkdownText()
	return report, nil
}

func (r Report) MarkdownText() string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\nRun %s · %s · %d/%d requests\n", r.Run.Title, r.Run.RunID, r.Run.Status, r.Run.Used, r.Run.Budget)
	for _, actor := range r.Run.Actors {
		fmt.Fprintf(&b, "\n- Actor %s %s", actor.UID, actor.Alias)
	}
	b.WriteString("\n")
	for _, step := range r.Steps {
		data, _ := json.Marshal(step.Evidence)
		fmt.Fprintf(&b, "\n- #%d %s %s %s %s `%s`", step.Seq, step.Kind, step.Outcome, step.UID, step.StartedAt.Format(time.RFC3339Nano), data)
	}
	return b.String()
}
