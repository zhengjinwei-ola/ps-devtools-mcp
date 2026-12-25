package testlab

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

var (
	ErrInvalid       = errors.New("invalid_arguments")
	ErrBotBusy       = errors.New("bot_busy")
	ErrNotFound      = errors.New("not_found")
	ErrConflict      = errors.New("operation_conflict")
	ErrBlocked       = errors.New("run_blocked")
	ErrBudget        = errors.New("budget_exhausted")
	ErrRateLimited   = errors.New("rate_limited")
	ErrStaleSequence = errors.New("stale_sequence")
)

var uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type BusyError struct {
	UID string
}

func (e *BusyError) Error() string { return ErrBotBusy.Error() }
func (e *BusyError) Unwrap() error { return ErrBotBusy }

type Actor struct {
	UID   string `json:"uid"`
	Alias string `json:"alias,omitempty"`
}

type Run struct {
	RunID     string    `json:"run_id"`
	Title     string    `json:"title"`
	Actors    []Actor   `json:"actors"`
	Status    string    `json:"status"`
	Budget    int       `json:"budget"`
	Used      int       `json:"used"`
	CreatedAt time.Time `json:"created_at"`
	TouchedAt time.Time `json:"touched_at"`
	LastSeq   int       `json:"last_seq"`
}

type RunPage struct {
	Items      []Run  `json:"items"`
	NextCursor string `json:"next_cursor,omitempty"`
}

type CreateRunInput struct {
	CreateKey string
	Title     string
	UIDs      []string
	Budget    int
}

const runColumns = "run_id,title,actors,status,budget,created_at,touched_at"

type scanner interface {
	Scan(...any) error
}

func scanRun(row scanner) (Run, error) {
	var run Run
	var actors []byte
	err := row.Scan(&run.RunID, &run.Title, &actors, &run.Status, &run.Budget, &run.CreatedAt, &run.TouchedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Run{}, ErrNotFound
	}
	if err != nil || json.Unmarshal(actors, &run.Actors) != nil {
		return Run{}, ErrUnavailable
	}
	return run, nil
}

func newRunID() (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", ErrUnavailable
	}
	id[6] = (id[6] & 0x0f) | 0x40
	id[8] = (id[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:]), nil
}

func parseRunUID(value string) (uint64, error) {
	uid, err := strconv.ParseUint(value, 10, 64)
	if err != nil || uid == 0 || strconv.FormatUint(uid, 10) != value {
		return 0, ErrInvalid
	}
	return uid, nil
}

func runUIDs(values []string) ([]uint64, error) {
	if len(values) == 0 || len(values) > 16 {
		return nil, ErrInvalid
	}
	uids := make([]uint64, len(values))
	for i, value := range values {
		uid, err := parseRunUID(value)
		if err != nil {
			return nil, err
		}
		uids[i] = uid
	}
	slices.Sort(uids)
	if len(slices.Compact(slices.Clone(uids))) != len(uids) {
		return nil, ErrInvalid
	}
	return uids, nil
}

func commit(tx *sql.Tx) error {
	if tx.Commit() != nil {
		return ErrUnavailable
	}
	return nil
}

func readRunStats(ctx context.Context, tx *sql.Tx, run *Run) error {
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq),0), COUNT(CASE WHEN kind='app' THEN 1 END)
		FROM ps_devtools_lab_step WHERE run_id=?`, run.RunID).Scan(&run.LastSeq, &run.Used)
	if err != nil {
		return ErrUnavailable
	}
	return nil
}

func (s *Store) CreateRun(ctx context.Context, input CreateRunInput) (Run, error) {
	if !s.Accepting() {
		return Run{}, ErrUnavailable
	}
	uids, err := runUIDs(input.UIDs)
	if err != nil || !uuidPattern.MatchString(input.CreateKey) {
		return Run{}, ErrInvalid
	}
	input.Title = strings.TrimSpace(input.Title)
	if !safeText(input.Title, 80) || input.Title == "" {
		return Run{}, ErrInvalid
	}
	s.gate.Lock()
	defer s.gate.Unlock()
	policy := s.currentPolicy()
	if !policy.Enabled {
		return Run{}, ErrUnavailable
	}
	if input.Budget < 0 || input.Budget > 64 {
		return Run{}, ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return Run{}, ErrUnavailable
	}
	defer tx.Rollback()
	existing, err := scanRun(tx.QueryRowContext(ctx, "SELECT "+runColumns+" FROM ps_devtools_lab_run WHERE create_key=? FOR UPDATE", input.CreateKey))
	switch {
	case err == nil:
		if existing.Title != input.Title || input.Budget != 0 && existing.Budget != input.Budget || len(existing.Actors) != len(uids) {
			return Run{}, ErrConflict
		}
		for i, actor := range existing.Actors {
			if actor.UID != strconv.FormatUint(uids[i], 10) {
				return Run{}, ErrConflict
			}
		}
		if err := readRunStats(ctx, tx, &existing); err != nil {
			return Run{}, err
		}
		return existing, nil
	case !errors.Is(err, ErrNotFound):
		return Run{}, err
	}
	if input.Budget == 0 {
		input.Budget = policy.DefaultBudget
	}
	if input.Budget > policy.MaxBudget {
		return Run{}, ErrInvalid
	}
	var active int
	if tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM ps_devtools_lab_run WHERE status IN ('running','stopping','blocked')").Scan(&active) != nil {
		return Run{}, ErrUnavailable
	}
	if active >= policy.Concurrency {
		return Run{}, ErrRateLimited
	}
	id, err := newRunID()
	if err != nil {
		return Run{}, err
	}
	actors := make([]Actor, 0, len(uids))
	for _, uid := range uids {
		value := strconv.FormatUint(uid, 10)
		if _, busy := s.legacy[uid]; busy {
			return Run{}, &BusyError{UID: value}
		}
		var alias, lease sql.NullString
		err := tx.QueryRowContext(ctx, "SELECT alias,lease_run FROM ps_devtools_lab_bot WHERE uid=CAST(? AS UNSIGNED) FOR UPDATE", value).Scan(&alias, &lease)
		if errors.Is(err, sql.ErrNoRows) {
			return Run{}, ErrNotFound
		}
		if err != nil {
			return Run{}, ErrUnavailable
		}
		if lease.Valid {
			return Run{}, &BusyError{UID: value}
		}
		actors = append(actors, Actor{UID: value, Alias: alias.String})
		if _, err := tx.ExecContext(ctx, "UPDATE ps_devtools_lab_bot SET lease_run=? WHERE uid=CAST(? AS UNSIGNED)", id, value); err != nil {
			return Run{}, ErrUnavailable
		}
	}
	data, err := json.Marshal(actors)
	if err != nil {
		return Run{}, ErrUnavailable
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO ps_devtools_lab_run
		(run_id,create_key,title,actors,status,budget,created_at,touched_at)
		VALUES(?,?,?,?,'running',?,UTC_TIMESTAMP(6),UTC_TIMESTAMP(6))`, id, input.CreateKey, input.Title, data, input.Budget)
	if err != nil {
		return Run{}, ErrUnavailable
	}
	run, err := scanRun(tx.QueryRowContext(ctx, "SELECT "+runColumns+" FROM ps_devtools_lab_run WHERE run_id=?", id))
	if err != nil {
		return Run{}, err
	}
	// Invalidate even on an ambiguous commit: old sessions must not outlive a possibly acquired lease.
	err = commit(tx)
	s.invalidateLegacy(uids)
	return run, err
}

func (s *Store) ListRuns(ctx context.Context, status, cursor string) (RunPage, error) {
	switch status {
	case "", "running", "stopping", "blocked", "passed", "failed", "stopped", "expired":
	default:
		return RunPage{}, ErrInvalid
	}
	if cursor != "" && !uuidPattern.MatchString(cursor) {
		return RunPage{}, ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return RunPage{}, ErrUnavailable
	}
	defer tx.Rollback()
	query := "SELECT " + runColumns + " FROM ps_devtools_lab_run WHERE 1=1"
	var args []any
	if status != "" {
		query += " AND status=?"
		args = append(args, status)
	}
	if cursor != "" {
		var created time.Time
		err := tx.QueryRowContext(ctx, "SELECT created_at FROM ps_devtools_lab_run WHERE run_id=?", cursor).Scan(&created)
		if errors.Is(err, sql.ErrNoRows) {
			return RunPage{}, ErrInvalid
		}
		if err != nil {
			return RunPage{}, ErrUnavailable
		}
		query += " AND (created_at < ? OR (created_at = ? AND run_id < ?))"
		args = append(args, created, created, cursor)
	}
	rows, err := tx.QueryContext(ctx, query+" ORDER BY created_at DESC,run_id DESC LIMIT 21", args...)
	if err != nil {
		return RunPage{}, ErrUnavailable
	}
	defer rows.Close()
	page := RunPage{Items: make([]Run, 0, 20)}
	for rows.Next() {
		run, err := scanRun(rows)
		if err != nil {
			return RunPage{}, err
		}
		if len(page.Items) == 20 {
			page.NextCursor = page.Items[19].RunID
			break
		}
		page.Items = append(page.Items, run)
	}
	if rows.Err() != nil || rows.Close() != nil {
		return RunPage{}, ErrUnavailable
	}
	for i := range page.Items {
		if err := readRunStats(ctx, tx, &page.Items[i]); err != nil {
			return RunPage{}, err
		}
	}
	return page, nil
}
