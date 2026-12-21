package adminstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

type OpsAudit struct {
	ID        uint64    `json:"id"`
	Actor     string    `json:"actor"`
	Action    string    `json:"action"`
	Service   string    `json:"service"`
	Targets   []string  `json:"targets"`
	Outcome   string    `json:"outcome"`
	Detail    string    `json:"detail"`
	CreatedAt time.Time `json:"created_at"`
}

func (s *Store) InsertOpsAudit(ctx context.Context, entry OpsAudit) error {
	targets, err := json.Marshal(append([]string{}, entry.Targets...))
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO ps_devtools_ops_audit
		(actor, action, service, targets_json, outcome, detail, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		entry.Actor, entry.Action, entry.Service, targets, entry.Outcome, entry.Detail, entry.CreatedAt.UTC())
	return err
}

func (s *Store) ListOpsAudit(ctx context.Context, before uint64, limit int) (Page[OpsAudit], error) {
	return listByID(ctx, s.db, `SELECT id, actor, action, service, targets_json, outcome, detail, created_at FROM ps_devtools_ops_audit`,
		before, limit, func(rows *sql.Rows) (OpsAudit, uint64, error) {
			var entry OpsAudit
			var targets []byte
			err := rows.Scan(&entry.ID, &entry.Actor, &entry.Action, &entry.Service, &targets, &entry.Outcome, &entry.Detail, &entry.CreatedAt)
			if err == nil {
				err = json.Unmarshal(targets, &entry.Targets)
			}
			return entry, entry.ID, err
		})
}

const percentileSampleLimit = 10000

var ErrStatsWindow = errors.New("invalid call statistics time window")

type CallBucket struct {
	Name     string           `json:"name,omitempty"`
	Count    int64            `json:"count"`
	Success  int64            `json:"success"`
	Outcomes map[string]int64 `json:"outcomes"`
	AvgMS    float64          `json:"avg_ms"`
	MaxMS    int64            `json:"max_ms"`
	P95MS    *int64           `json:"p95_ms,omitempty"`
	sum      int64
}

type CallStatistics struct {
	From    time.Time    `json:"from"`
	To      time.Time    `json:"to"`
	Total   CallBucket   `json:"total"`
	ByTool  []CallBucket `json:"by_tool"`
	ByActor []CallBucket `json:"by_actor"`
}

func (b *CallBucket) add(outcome string, count, sum, maxMS int64) {
	if b.Outcomes == nil {
		b.Outcomes = make(map[string]int64)
	}
	b.Outcomes[outcome] += count
	b.Count += count
	if outcome == "success" {
		b.Success += count
	}
	b.sum += sum
	b.AvgMS = float64(b.sum) / float64(b.Count)
	b.MaxMS = max(b.MaxMS, maxMS)
}

func (s *Store) CallStats(ctx context.Context, from, to time.Time) (CallStatistics, error) {
	if to.IsZero() {
		to = time.Now().UTC()
	}
	if from.IsZero() {
		from = to.Add(-24 * time.Hour)
	}
	if !from.Before(to) || to.Sub(from) > 30*24*time.Hour {
		return CallStatistics{}, ErrStatsWindow
	}
	stats := CallStatistics{From: from.UTC(), To: to.UTC(), Total: CallBucket{Outcomes: map[string]int64{}}}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return CallStatistics{}, err
	}
	defer tx.Rollback()
	query := `SELECT tool, outcome, COUNT(*), SUM(duration_ms), MAX(duration_ms)
		FROM ps_devtools_mcp_calls WHERE started_at >= ? AND started_at < ?
		GROUP BY tool, outcome ORDER BY tool, outcome`
	stats.ByTool, err = groupCalls(ctx, tx, query, stats.From, stats.To, &stats.Total)
	if err != nil {
		return CallStatistics{}, err
	}
	query = `SELECT actor, outcome, COUNT(*), SUM(duration_ms), MAX(duration_ms)
		FROM ps_devtools_mcp_calls WHERE started_at >= ? AND started_at < ?
		GROUP BY actor, outcome ORDER BY actor, outcome`
	stats.ByActor, err = groupCalls(ctx, tx, query, stats.From, stats.To, nil)
	if err != nil {
		return CallStatistics{}, err
	}
	if stats.Total.Count > 0 && stats.Total.Count <= percentileSampleLimit {
		if err := callPercentiles(ctx, tx, &stats); err != nil {
			return CallStatistics{}, err
		}
	}
	return stats, tx.Commit()
}

func groupCalls(ctx context.Context, tx *sql.Tx, query string, from, to time.Time, total *CallBucket) ([]CallBucket, error) {
	rows, err := tx.QueryContext(ctx, query, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	buckets := make([]CallBucket, 0)
	for rows.Next() {
		var name, outcome string
		var count, sum, maxMS int64
		if err := rows.Scan(&name, &outcome, &count, &sum, &maxMS); err != nil {
			return nil, err
		}
		if len(buckets) == 0 || buckets[len(buckets)-1].Name != name {
			buckets = append(buckets, CallBucket{Name: name})
		}
		buckets[len(buckets)-1].add(outcome, count, sum, maxMS)
		if total != nil {
			total.add(outcome, count, sum, maxMS)
		}
	}
	return buckets, rows.Err()
}

func callPercentiles(ctx context.Context, tx *sql.Tx, stats *CallStatistics) error {
	rows, err := tx.QueryContext(ctx, `SELECT tool, actor, duration_ms FROM ps_devtools_mcp_calls
		WHERE started_at >= ? AND started_at < ? ORDER BY duration_ms LIMIT ?`,
		stats.From, stats.To, percentileSampleLimit+1)
	if err != nil {
		return err
	}
	defer rows.Close()
	all := make([]int64, 0, stats.Total.Count)
	tools, actors := make(map[string][]int64), make(map[string][]int64)
	for rows.Next() {
		var tool, actor string
		var duration int64
		if err := rows.Scan(&tool, &actor, &duration); err != nil {
			return err
		}
		all = append(all, duration)
		tools[tool] = append(tools[tool], duration)
		actors[actor] = append(actors[actor], duration)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(all) > percentileSampleLimit || int64(len(all)) != stats.Total.Count {
		return nil
	}
	stats.Total.P95MS = percentile95(all, stats.Total.Count)
	for i := range stats.ByTool {
		bucket := &stats.ByTool[i]
		bucket.P95MS = percentile95(tools[bucket.Name], bucket.Count)
	}
	for i := range stats.ByActor {
		bucket := &stats.ByActor[i]
		bucket.P95MS = percentile95(actors[bucket.Name], bucket.Count)
	}
	return nil
}

func percentile95(sorted []int64, count int64) *int64 {
	if count == 0 || int64(len(sorted)) != count {
		return nil
	}
	value := sorted[(95*count+99)/100-1]
	return &value
}
