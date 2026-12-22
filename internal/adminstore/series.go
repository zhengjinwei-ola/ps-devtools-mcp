package adminstore

import (
	"context"
	"database/sql"
	"time"
	"unicode/utf8"
)

const slowCallLimit = 20

type CallSeriesFilter struct {
	Window string
	Tool   string
	Actor  string
}

type SeriesCounts struct {
	Total         int64  `json:"total"`
	Success       int64  `json:"success"`
	ToolError     int64  `json:"tool_error"`
	ProtocolError int64  `json:"protocol_error"`
	Disabled      int64  `json:"disabled"`
	Other         int64  `json:"other"`
	P50MS         *int64 `json:"p50_ms"`
	P95MS         *int64 `json:"p95_ms"`
	P99MS         *int64 `json:"p99_ms"`
}

func (c *SeriesCounts) addOutcome(outcome string, count int64) {
	c.Total += count
	switch outcome {
	case "success":
		c.Success += count
	case "tool_error":
		c.ToolError += count
	case "protocol_error":
		c.ProtocolError += count
	case "disabled":
		c.Disabled += count
	default:
		c.Other += count
	}
}

func (c *SeriesCounts) setPercentiles(sorted []int64) {
	n := int64(len(sorted))
	if n == 0 || n != c.Total {
		return
	}
	c.P50MS = nearestRank(sorted, n, 50)
	c.P95MS = nearestRank(sorted, n, 95)
	c.P99MS = nearestRank(sorted, n, 99)
}

type TimeSeriesBucket struct {
	At      time.Time `json:"at"`
	Partial bool      `json:"partial,omitempty"`
	SeriesCounts
}

type SlowCall struct {
	RequestID  string    `json:"request_id"`
	Tool       string    `json:"tool"`
	DurationMS uint32    `json:"duration_ms"`
	StartedAt  time.Time `json:"started_at"`
	Outcome    string    `json:"outcome"`
}

type CallTimeSeries struct {
	From            time.Time          `json:"from"`
	To              time.Time          `json:"to"`
	StepSec         int64              `json:"step_sec"`
	Total           SeriesCounts       `json:"total"`
	Buckets         []TimeSeriesBucket `json:"buckets"`
	PercentileState string             `json:"percentile_state"`
	SlowCalls       []SlowCall         `json:"slow_calls"`
}

func resolveSeriesWindow(window string) (time.Duration, int64, bool) {
	switch window {
	case "15m":
		return 15 * time.Minute, 15, true
	case "1h":
		return time.Hour, 60, true
	case "6h":
		return 6 * time.Hour, 300, true
	case "", "24h":
		return 24 * time.Hour, 900, true
	case "7d":
		return 7 * 24 * time.Hour, 3600, true
	default:
		return 0, 0, false
	}
}

// CallSeries computes UTC-aligned time buckets, nearest-rank percentiles, and top slow calls
// inside a single read-only RepeatableRead transaction without per-bucket queries.
func (s *Store) CallSeries(ctx context.Context, filter CallSeriesFilter) (CallTimeSeries, error) {
	return s.callSeriesAt(ctx, filter, time.Now().UTC().Truncate(time.Microsecond))
}

func (s *Store) callSeriesAt(ctx context.Context, filter CallSeriesFilter, now time.Time) (CallTimeSeries, error) {
	span, stepSec, ok := resolveSeriesWindow(filter.Window)
	if !ok {
		return CallTimeSeries{}, ErrStatsWindow
	}
	if !utf8.ValidString(filter.Tool) || utf8.RuneCountInString(filter.Tool) > 96 ||
		!utf8.ValidString(filter.Actor) || utf8.RuneCountInString(filter.Actor) > 128 {
		return CallTimeSeries{}, ErrInvalid
	}
	to := now.UTC().Truncate(time.Microsecond)
	from := to.Add(-span)
	if !from.Before(to) {
		return CallTimeSeries{}, ErrStatsWindow
	}

	firstIdx := floorDiv(from.Unix(), stepSec)
	endSec := to.Unix()
	if to.Nanosecond() == 0 {
		endSec--
	}
	lastIdx := floorDiv(endSec, stepSec)
	bucketCount := int(lastIdx - firstIdx + 1)

	buckets := make([]TimeSeriesBucket, bucketCount)
	stepDur := time.Duration(stepSec) * time.Second
	for i := range buckets {
		idx := firstIdx + int64(i)
		start := time.Unix(idx*stepSec, 0).UTC()
		end := start.Add(stepDur)
		buckets[i] = TimeSeriesBucket{
			At:      start,
			Partial: start.Before(from) || end.After(to),
		}
	}

	series := CallTimeSeries{
		From:            from,
		To:              to,
		StepSec:         stepSec,
		Buckets:         buckets,
		PercentileState: "empty",
		SlowCalls:       []SlowCall{},
	}

	where := ` WHERE started_at >= ? AND started_at < ?`
	filterArgs := make([]any, 0, 4)
	filterArgs = append(filterArgs, from, to)
	if filter.Tool != "" {
		where += ` AND tool = ?`
		filterArgs = append(filterArgs, filter.Tool)
	}
	if filter.Actor != "" {
		where += ` AND actor = ?`
		filterArgs = append(filterArgs, filter.Actor)
	}

	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return CallTimeSeries{}, err
	}
	defer tx.Rollback()

	// TIMESTAMPDIFF against the UTC epoch avoids MySQL session time_zone skew on DATETIME(6).
	const bucketExpr = `TIMESTAMPDIFF(SECOND, '1970-01-01 00:00:00', started_at) DIV ?`
	countArgs := append([]any{stepSec}, filterArgs...)
	rows, err := tx.QueryContext(ctx,
		`SELECT `+bucketExpr+` AS bucket_idx, outcome, COUNT(*) FROM ps_devtools_mcp_calls`+where+
			` GROUP BY bucket_idx, outcome`, countArgs...)
	if err != nil {
		return CallTimeSeries{}, err
	}
	for rows.Next() {
		var idx int64
		var outcome string
		var count int64
		if err := rows.Scan(&idx, &outcome, &count); err != nil {
			rows.Close()
			return CallTimeSeries{}, err
		}
		series.Total.addOutcome(outcome, count)
		pos := int(idx - firstIdx)
		if pos >= 0 && pos < len(series.Buckets) {
			series.Buckets[pos].addOutcome(outcome, count)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return CallTimeSeries{}, err
	}
	rows.Close()

	if series.Total.Total == 0 {
		return series, tx.Commit()
	}

	if series.Total.Total > percentileSampleLimit {
		series.PercentileState = "sample_limit_exceeded"
	} else {
		pctArgs := append([]any{stepSec}, filterArgs...)
		pctArgs = append(pctArgs, percentileSampleLimit+1)
		durRows, err := tx.QueryContext(ctx,
			`SELECT `+bucketExpr+`, duration_ms FROM ps_devtools_mcp_calls`+where+
				` ORDER BY duration_ms ASC LIMIT ?`, pctArgs...)
		if err != nil {
			return CallTimeSeries{}, err
		}
		all := make([]int64, 0, series.Total.Total)
		perBucket := make([][]int64, len(series.Buckets))
		for durRows.Next() {
			var idx, duration int64
			if err := durRows.Scan(&idx, &duration); err != nil {
				durRows.Close()
				return CallTimeSeries{}, err
			}
			all = append(all, duration)
			pos := int(idx - firstIdx)
			if pos >= 0 && pos < len(perBucket) {
				perBucket[pos] = append(perBucket[pos], duration)
			}
		}
		if err := durRows.Err(); err != nil {
			durRows.Close()
			return CallTimeSeries{}, err
		}
		durRows.Close()

		if len(all) > percentileSampleLimit {
			series.PercentileState = "sample_limit_exceeded"
		} else if int64(len(all)) == series.Total.Total {
			series.PercentileState = "exact"
			series.Total.setPercentiles(all)
			for i := range series.Buckets {
				series.Buckets[i].setPercentiles(perBucket[i])
			}
		}
	}

	slowArgs := append(append([]any{}, filterArgs...), slowCallLimit)
	slowRows, err := tx.QueryContext(ctx,
		`SELECT request_id, tool, duration_ms, started_at, outcome FROM ps_devtools_mcp_calls`+where+
			` ORDER BY duration_ms DESC, id DESC LIMIT ?`, slowArgs...)
	if err != nil {
		return CallTimeSeries{}, err
	}
	for slowRows.Next() {
		var item SlowCall
		if err := slowRows.Scan(&item.RequestID, &item.Tool, &item.DurationMS, &item.StartedAt, &item.Outcome); err != nil {
			slowRows.Close()
			return CallTimeSeries{}, err
		}
		item.StartedAt = item.StartedAt.UTC()
		series.SlowCalls = append(series.SlowCalls, item)
	}
	if err := slowRows.Err(); err != nil {
		slowRows.Close()
		return CallTimeSeries{}, err
	}
	slowRows.Close()

	return series, tx.Commit()
}

func floorDiv(a, b int64) int64 {
	q := a / b
	if (a^b) < 0 && a%b != 0 {
		q--
	}
	return q
}

func nearestRank(sorted []int64, count, pct int64) *int64 {
	if count <= 0 || int64(len(sorted)) != count {
		return nil
	}
	idx := (pct*count+99)/100 - 1
	if idx < 0 {
		idx = 0
	}
	value := sorted[idx]
	return &value
}
