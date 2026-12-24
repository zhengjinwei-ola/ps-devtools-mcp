package testlab

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"time"

	"github.com/go-sql-driver/mysql"
)

var ErrUnavailable = errors.New("store_unavailable")

type Store struct {
	db               *sql.DB
	gate             sync.Mutex
	appGate          sync.Mutex
	legacyAppTimes   []time.Time
	appCooldownUntil time.Time
	legacy           map[uint64]struct{}
	legacyGeneration map[uint64]uint64
	botSampler       BotSampler
}

func Open(dsn string) (*Store, error) {
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil || cfg.User == "" || cfg.Passwd == "" || cfg.DBName != "config" ||
		(cfg.Net != "tcp" && cfg.Net != "unix") || cfg.MultiStatements || cfg.AllowAllFiles {
		return nil, ErrUnavailable
	}
	cfg.ParseTime = true
	cfg.Loc = time.UTC
	cfg.Timeout = 2 * time.Second
	cfg.ReadTimeout = 3 * time.Second
	cfg.WriteTimeout = 3 * time.Second
	connector, err := mysql.NewConnector(cfg)
	if err != nil {
		return nil, ErrUnavailable
	}
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(2)
	db.SetConnMaxLifetime(5 * time.Minute)
	return NewStore(db), nil
}

// NewStore takes ownership of the Lab database pool.
func NewStore(db *sql.DB) *Store { return &Store{db: db} }

func (s *Store) Close() error { return s.db.Close() }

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
