package adminstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"time"
	"unicode/utf8"
)

const (
	MaxQueryRows    = 500
	DefaultPageSize = 25
	MaxPageSize     = 100
)

var (
	ErrInvalid       = errors.New("invalid admin store input")
	ErrConflict      = errors.New("configuration version conflict")
	ErrNotFound      = errors.New("configuration version not found")
	ErrCommitUnknown = errors.New("publication commit outcome unknown")
)

type Store struct {
	db *sql.DB
}

func New(db *sql.DB) *Store {
	return &Store{db: db}
}

type Version struct {
	ID           uint64    `json:"id"`
	MaxRows      int       `json:"max_rows"`
	RollbackFrom *uint64   `json:"rollback_from"`
	CreatedAt    time.Time `json:"created_at"`
}

type AdminAudit struct {
	ID              uint64    `json:"id"`
	Actor           string    `json:"actor"`
	Action          string    `json:"action"`
	PreviousVersion *uint64   `json:"previous_version"`
	VersionID       uint64    `json:"version_id"`
	CreatedAt       time.Time `json:"created_at"`
}

type Page[T any] struct {
	Items []T    `json:"items"`
	Next  string `json:"next"`
}

func (s *Store) Current(ctx context.Context) (Version, error) {
	var id sql.Null[uint64]
	var rows sql.NullInt64
	var source *uint64
	var created sql.NullTime
	err := s.db.QueryRowContext(ctx, `
		SELECT c.version_id, v.query_max_rows, v.rollback_from, v.created_at
		FROM ps_devtools_config_current c LEFT JOIN ps_devtools_config_versions v ON v.id = c.version_id
		WHERE c.id = 1`).Scan(&id, &rows, &source, &created)
	if err != nil {
		return Version{}, fmt.Errorf("read published configuration: %w", err)
	}
	if !id.Valid {
		return Version{}, nil
	}
	if !rows.Valid || !created.Valid {
		return Version{}, errors.New("published configuration is incomplete")
	}
	return Version{ID: id.V, MaxRows: int(rows.Int64), RollbackFrom: source, CreatedAt: created.Time.UTC()}, nil
}

func ValidateRows(maxRows int) error {
	if maxRows < 1 || maxRows > MaxQueryRows {
		return ErrInvalid
	}
	return nil
}

func (s *Store) Publish(ctx context.Context, actor string, base uint64, maxRows int) (Version, error) {
	if err := ValidateRows(maxRows); err != nil {
		return Version{}, err
	}
	return s.publish(ctx, actor, base, maxRows, 0)
}

func (s *Store) Rollback(ctx context.Context, actor string, base, source uint64) (Version, error) {
	if source == 0 {
		return Version{}, ErrInvalid
	}
	return s.publish(ctx, actor, base, 0, source)
}

func (s *Store) publish(ctx context.Context, actor string, base uint64, maxRows int, source uint64) (Version, error) {
	if actor == "" || !utf8.ValidString(actor) || utf8.RuneCountInString(actor) > 128 {
		return Version{}, ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Version{}, fmt.Errorf("begin configuration publication: %w", err)
	}
	defer tx.Rollback()

	// Lock the singleton so a waiting administrator sees the latest committed pointer.
	var current sql.Null[uint64]
	err = tx.QueryRowContext(ctx, `SELECT version_id FROM ps_devtools_config_current WHERE id = 1 FOR UPDATE`).Scan(&current)
	if err != nil {
		return Version{}, fmt.Errorf("lock published configuration: %w", err)
	}
	if current.V != base {
		return Version{}, ErrConflict
	}

	action := "publish"
	version := Version{MaxRows: maxRows, CreatedAt: time.Now().UTC().Truncate(time.Microsecond)}
	if source != 0 {
		action = "rollback"
		version.RollbackFrom = &source
		err = tx.QueryRowContext(ctx, `SELECT query_max_rows FROM ps_devtools_config_versions WHERE id = ?`, source).Scan(&version.MaxRows)
		if errors.Is(err, sql.ErrNoRows) {
			return Version{}, ErrNotFound
		}
		if err != nil {
			return Version{}, fmt.Errorf("read rollback configuration: %w", err)
		}
		if err := ValidateRows(version.MaxRows); err != nil {
			return Version{}, err
		}
	}
	result, err := tx.ExecContext(ctx, `
		INSERT INTO ps_devtools_config_versions (query_max_rows, rollback_from, created_at) VALUES (?, ?, ?)`,
		version.MaxRows, nullableID(source), version.CreatedAt)
	if err != nil {
		return Version{}, fmt.Errorf("insert configuration version: %w", err)
	}
	id, err := result.LastInsertId()
	if err != nil {
		return Version{}, fmt.Errorf("read inserted configuration version: %w", err)
	}
	version.ID = uint64(id)
	result, err = tx.ExecContext(ctx, `
		UPDATE ps_devtools_config_current SET version_id = ? WHERE id = 1 AND version_id <=> ?`, version.ID, nullableID(base))
	if err != nil {
		return Version{}, fmt.Errorf("update published configuration: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return Version{}, fmt.Errorf("read published pointer update count: %w", err)
	}
	if affected != 1 {
		return Version{}, ErrConflict
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO ps_devtools_admin_audit (actor, action, previous_version, version_id, created_at) VALUES (?, ?, ?, ?, ?)`,
		actor, action, nullableID(base), version.ID, version.CreatedAt)
	if err != nil {
		return Version{}, fmt.Errorf("insert administrator audit record: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Version{}, fmt.Errorf("%w: %w", ErrCommitUnknown, err)
	}
	return version, nil
}

func nullableID(id uint64) any {
	if id == 0 {
		return nil
	}
	return id
}

func pageSize(limit int) int {
	if limit <= 0 {
		return DefaultPageSize
	}
	return min(limit, MaxPageSize)
}

func (s *Store) ListVersions(ctx context.Context, before uint64, limit int) (Page[Version], error) {
	const query = `SELECT id, query_max_rows, rollback_from, created_at FROM ps_devtools_config_versions`
	return listByID(ctx, s.db, query, before, limit, func(rows *sql.Rows) (Version, uint64, error) {
		var item Version
		err := rows.Scan(&item.ID, &item.MaxRows, &item.RollbackFrom, &item.CreatedAt)
		return item, item.ID, err
	})
}

func (s *Store) ListAdminAudit(ctx context.Context, before uint64, limit int) (Page[AdminAudit], error) {
	const query = `SELECT id, actor, action, previous_version, version_id, created_at FROM ps_devtools_admin_audit`
	return listByID(ctx, s.db, query, before, limit, func(rows *sql.Rows) (AdminAudit, uint64, error) {
		var item AdminAudit
		err := rows.Scan(&item.ID, &item.Actor, &item.Action, &item.PreviousVersion, &item.VersionID, &item.CreatedAt)
		return item, item.ID, err
	})
}

func listByID[T any](ctx context.Context, db *sql.DB, query string, before uint64, limit int, read func(*sql.Rows) (T, uint64, error)) (Page[T], error) {
	limit = pageSize(limit)
	args := make([]any, 0, 2)
	if before != 0 {
		query += ` WHERE id < ?`
		args = append(args, before)
	}
	rows, err := db.QueryContext(ctx, query+` ORDER BY id DESC LIMIT ?`, append(args, limit+1)...)
	if err != nil {
		return Page[T]{}, err
	}
	defer rows.Close()
	page := Page[T]{Items: make([]T, 0, limit)}
	var lastID uint64
	for rows.Next() {
		if len(page.Items) == limit {
			page.Next = strconv.FormatUint(lastID, 10)
			break
		}
		item, id, err := read(rows)
		if err != nil {
			return Page[T]{}, err
		}
		page.Items = append(page.Items, item)
		lastID = id
	}
	return page, rows.Err()
}
