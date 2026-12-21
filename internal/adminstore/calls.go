package adminstore

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"time"
	"unicode/utf8"
)

const (
	CallRetention     = 30 * 24 * time.Hour
	DefaultCallWindow = 24 * time.Hour
	callPruneBatch    = 500
)

type Call struct {
	RequestID     string    `json:"request_id"`
	Tool          string    `json:"tool"`
	Actor         string    `json:"actor"`
	StartedAt     time.Time `json:"started_at"`
	DurationMS    uint32    `json:"duration_ms"`
	Outcome       string    `json:"outcome"`
	ConfigVersion uint64    `json:"config_version"`
}

type CallFilter struct {
	From, To                     time.Time
	Tool, Actor, Outcome, Cursor string
	Limit                        int
}

type callCursor struct {
	From, To, At time.Time
	ID           uint64
}

func (s *Store) ListCalls(ctx context.Context, filter CallFilter) (Page[Call], error) {
	for _, field := range []struct {
		value string
		max   int
	}{{filter.Tool, 96}, {filter.Actor, 128}, {filter.Outcome, 24}} {
		if !utf8.ValidString(field.value) || utf8.RuneCountInString(field.value) > field.max {
			return Page[Call]{}, ErrInvalid
		}
	}
	var cursor callCursor
	if filter.Cursor != "" {
		if len(filter.Cursor) > 512 {
			return Page[Call]{}, ErrInvalid
		}
		raw, err := base64.RawURLEncoding.DecodeString(filter.Cursor)
		if err != nil || json.Unmarshal(raw, &cursor) != nil ||
			cursor.ID == 0 || cursor.From.IsZero() || cursor.To.IsZero() ||
			cursor.At.Before(cursor.From) || !cursor.At.Before(cursor.To) ||
			(!filter.From.IsZero() && !filter.From.Equal(cursor.From)) ||
			(!filter.To.IsZero() && !filter.To.Equal(cursor.To)) {
			return Page[Call]{}, ErrInvalid
		}
		filter.From, filter.To = cursor.From, cursor.To
	}
	if filter.To.IsZero() {
		filter.To = time.Now().UTC().Truncate(time.Microsecond)
	}
	if filter.From.IsZero() {
		filter.From = filter.To.Add(-DefaultCallWindow)
	}
	if !filter.From.Before(filter.To) || filter.To.Sub(filter.From) > CallRetention ||
		filter.From.Year() < 1000 || filter.To.Year() > 9999 {
		return Page[Call]{}, ErrInvalid
	}

	query := `SELECT id, request_id, tool, actor, started_at, duration_ms, outcome, config_version
		FROM ps_devtools_mcp_calls WHERE started_at >= ? AND started_at < ?`
	args := []any{filter.From.UTC(), filter.To.UTC()}
	for _, condition := range []struct{ sql, value string }{
		{` AND tool = ?`, filter.Tool},
		{` AND actor = ?`, filter.Actor},
		{` AND outcome = ?`, filter.Outcome},
	} {
		if condition.value != "" {
			query += condition.sql
			args = append(args, condition.value)
		}
	}
	if cursor.ID != 0 {
		query += ` AND (started_at < ? OR (started_at = ? AND id < ?))`
		args = append(args, cursor.At.UTC(), cursor.At.UTC(), cursor.ID)
	}
	limit := pageSize(filter.Limit)
	rows, err := s.db.QueryContext(ctx, query+` ORDER BY started_at DESC, id DESC LIMIT ?`, append(args, limit+1)...)
	if err != nil {
		return Page[Call]{}, err
	}
	defer rows.Close()
	page := Page[Call]{Items: make([]Call, 0, limit)}
	var id uint64
	for rows.Next() {
		if len(page.Items) == limit {
			raw, err := json.Marshal(callCursor{From: filter.From.UTC(), To: filter.To.UTC(), At: page.Items[limit-1].StartedAt, ID: id})
			if err != nil {
				return Page[Call]{}, err
			}
			page.Next = base64.RawURLEncoding.EncodeToString(raw)
			break
		}
		var call Call
		var version *uint64
		if err := rows.Scan(&id, &call.RequestID, &call.Tool, &call.Actor, &call.StartedAt, &call.DurationMS, &call.Outcome, &version); err != nil {
			return Page[Call]{}, err
		}
		if version != nil {
			call.ConfigVersion = *version
		}
		page.Items = append(page.Items, call)
	}
	return page, rows.Err()
}

func (s *Store) InsertCall(ctx context.Context, call Call) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO ps_devtools_mcp_calls
		(request_id, tool, actor, started_at, duration_ms, outcome, config_version)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, call.RequestID, call.Tool, call.Actor,
		call.StartedAt.UTC().Truncate(time.Microsecond), call.DurationMS, call.Outcome, nullableID(call.ConfigVersion))
	return err
}

func (s *Store) PruneCalls(ctx context.Context, before time.Time) (int64, error) {
	result, err := s.db.ExecContext(ctx, `DELETE FROM ps_devtools_mcp_calls WHERE started_at < ? ORDER BY started_at, id LIMIT ?`,
		before.UTC(), callPruneBatch)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}
