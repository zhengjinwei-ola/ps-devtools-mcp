package testlab

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"sync/atomic"
	"time"
)

var ErrUnavailable = errors.New("store_unavailable")

type Store struct {
	policy           atomic.Pointer[Policy]
	db               *sql.DB
	gate             sync.Mutex
	appGate          sync.Mutex
	legacyAppTimes   []time.Time
	appCooldownUntil time.Time
	legacy           map[uint64]struct{}
	legacyGeneration map[uint64]uint64
	botSampler       BotSampler
}

// NewStore uses the console's pool, which remains owned by the console.
func NewStore(db *sql.DB) *Store { return &Store{db: db} }

// Recover freezes active runs before any request can use stale in-memory sessions.
func (s *Store) Recover(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ErrUnavailable
	}
	defer tx.Rollback()
	for _, query := range []string{
		"SELECT uid FROM ps_devtools_lab_bot LIMIT 0",
		"SELECT seq FROM ps_devtools_lab_step LIMIT 0",
	} {
		rows, err := tx.QueryContext(ctx, query)
		if err != nil {
			return ErrUnavailable
		}
		if err := rows.Close(); err != nil {
			return ErrUnavailable
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE ps_devtools_lab_run
		SET status = 'blocked', touched_at = UTC_TIMESTAMP(6)
		WHERE status IN ('running', 'stopping')`); err != nil {
		return ErrUnavailable
	}
	if _, err := tx.ExecContext(ctx, `UPDATE ps_devtools_lab_step AS step
		JOIN ps_devtools_lab_run AS run ON run.run_id = step.run_id
		SET step.outcome = 'unknown', step.evidence = JSON_SET(step.evidence, '$.reason_code', 'restart')
		WHERE step.outcome = 'pending' AND run.status = 'blocked'`); err != nil {
		return ErrUnavailable
	}
	if err := tx.Commit(); err != nil {
		return ErrUnavailable
	}
	s.appGate.Lock()
	s.appCooldownUntil = time.Now().Add(time.Minute)
	s.appGate.Unlock()
	return nil
}
