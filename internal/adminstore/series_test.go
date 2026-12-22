package adminstore

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestCallSeriesWindowsAndValidation(t *testing.T) {
	store := New(nil)
	for _, bad := range []CallSeriesFilter{
		{Window: "5m"},
		{Window: "30d"},
		{Window: "1h", Tool: string(make([]byte, 97))},
		{Window: "1h", Actor: string([]byte{0xff})},
	} {
		if _, err := store.CallSeries(context.Background(), bad); !errors.Is(err, ErrInvalid) && !errors.Is(err, ErrStatsWindow) {
			t.Fatalf("filter %+v: expected validation error, got %v", bad, err)
		}
	}
}

func TestCallSeriesEmptyWindowPrepopulatesAlignedBuckets(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// Unaligned end time: 10:02:30 -> 15m window [09:47:30, 10:02:30), step 15s -> 60 buckets, first & last not needed unless unaligned to 15s.
	// Use 10:02:20 -> [09:47:20, 10:02:20), 15s grid starts at 09:47:15 (partial) through 10:02:15 (partial) = 61 buckets.
	now := time.Date(2026, 12, 22, 10, 2, 20, 0, time.UTC)
	from := now.Add(-15 * time.Minute)

	mock.ExpectBegin()
	mock.ExpectQuery("SELECT TIMESTAMPDIFF\\(SECOND").
		WithArgs(int64(15), from, now).
		WillReturnRows(sqlmock.NewRows([]string{"bucket_idx", "outcome", "count"}))
	mock.ExpectCommit()

	series, err := New(db).callSeriesAt(context.Background(), CallSeriesFilter{Window: "15m"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if series.StepSec != 15 || series.PercentileState != "empty" || series.Total.Total != 0 {
		t.Fatalf("unexpected empty series summary: %+v", series)
	}
	if len(series.Buckets) != 61 || !series.Buckets[0].Partial || series.Buckets[1].Partial || !series.Buckets[60].Partial {
		t.Fatalf("expected 61 buckets with partial head/tail, got len=%d first=%+v second=%+v last=%+v",
			len(series.Buckets), series.Buckets[0], series.Buckets[1], series.Buckets[len(series.Buckets)-1])
	}
	if len(series.SlowCalls) != 0 || series.SlowCalls == nil {
		t.Fatalf("slow_calls must be empty non-nil slice: %#v", series.SlowCalls)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestCallSeriesOutcomesPercentilesAndSlowCalls(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// Cross-day 1h window ending at 2026-12-22 00:30:00 UTC -> [2026-12-21 23:30:00, 2026-12-22 00:30:00), step 60s -> 60 exact aligned buckets.
	now := time.Date(2026, 12, 22, 0, 30, 0, 0, time.UTC)
	from := now.Add(-time.Hour)
	firstIdx := from.Unix() / 60
	lastIdx := (now.Unix() / 60) - 1

	mock.ExpectBegin()
	mock.ExpectQuery("SELECT TIMESTAMPDIFF\\(SECOND").
		WithArgs(int64(60), from, now, "query_test_db", "hermes").
		WillReturnRows(sqlmock.NewRows([]string{"bucket_idx", "outcome", "count"}).
			AddRow(firstIdx, "success", 2).
			AddRow(firstIdx, "disabled", 1).
			AddRow(lastIdx, "tool_error", 1).
			AddRow(lastIdx, "protocol_error", 1).
			AddRow(lastIdx, "mystery_state", 1))

	// 6 durations sorted ASC: 10, 20, 20, 40, 80, 150
	// Overall (n=6): p50 -> ceil(3.0)=3rd -> 20; p95 -> ceil(5.7)=6th -> 150; p99 -> ceil(5.94)=6th -> 150.
	// Bucket firstIdx (n=3: 10, 20, 80): p50 -> 2nd=20, p95 -> 3rd=80, p99 -> 3rd=80.
	// Bucket lastIdx (n=3: 20, 40, 150): p50 -> 2nd=40, p95 -> 3rd=150, p99 -> 3rd=150.
	mock.ExpectQuery("SELECT TIMESTAMPDIFF\\(SECOND.*duration_ms FROM ps_devtools_mcp_calls").
		WithArgs(int64(60), from, now, "query_test_db", "hermes", percentileSampleLimit+1).
		WillReturnRows(sqlmock.NewRows([]string{"bucket_idx", "duration_ms"}).
			AddRow(firstIdx, 10).
			AddRow(firstIdx, 20).
			AddRow(lastIdx, 20).
			AddRow(lastIdx, 40).
			AddRow(firstIdx, 80).
			AddRow(lastIdx, 150))

	mock.ExpectQuery("SELECT request_id, tool, duration_ms, started_at, outcome FROM ps_devtools_mcp_calls").
		WithArgs(from, now, "query_test_db", "hermes", slowCallLimit).
		WillReturnRows(sqlmock.NewRows([]string{"request_id", "tool", "duration_ms", "started_at", "outcome"}).
			AddRow("req-slow-1", "query_test_db", 150, now.Add(-10*time.Second), "tool_error").
			AddRow("req-slow-2", "query_test_db", 80, from.Add(5*time.Second), "success"))
	mock.ExpectCommit()

	series, err := New(db).callSeriesAt(context.Background(), CallSeriesFilter{
		Window: "1h", Tool: "query_test_db", Actor: "hermes",
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	if series.PercentileState != "exact" || len(series.Buckets) != 60 {
		t.Fatalf("unexpected series meta: state=%s buckets=%d", series.PercentileState, len(series.Buckets))
	}
	if series.Total.Total != 6 || series.Total.Success != 2 || series.Total.Disabled != 1 ||
		series.Total.ToolError != 1 || series.Total.ProtocolError != 1 || series.Total.Other != 1 {
		t.Fatalf("unexpected total outcomes: %+v", series.Total)
	}
	if series.Total.P50MS == nil || *series.Total.P50MS != 20 ||
		series.Total.P95MS == nil || *series.Total.P95MS != 150 ||
		series.Total.P99MS == nil || *series.Total.P99MS != 150 {
		t.Fatalf("unexpected total percentiles: p50=%v p95=%v p99=%v", series.Total.P50MS, series.Total.P95MS, series.Total.P99MS)
	}
	b0 := series.Buckets[0]
	bLast := series.Buckets[59]
	if b0.Partial || bLast.Partial || b0.Total != 3 || *b0.P50MS != 20 || *b0.P95MS != 80 ||
		bLast.Total != 3 || bLast.Other != 1 || *bLast.P50MS != 40 || *bLast.P95MS != 150 {
		t.Fatalf("unexpected bucket values: b0=%+v bLast=%+v", b0, bLast)
	}
	if len(series.SlowCalls) != 2 || series.SlowCalls[0].RequestID != "req-slow-1" || series.SlowCalls[0].DurationMS != 150 {
		t.Fatalf("unexpected slow_calls: %+v", series.SlowCalls)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestCallSeriesSampleLimitBoundary(t *testing.T) {
	for _, tc := range []struct {
		name      string
		count     int64
		wantState string
		expectPct bool
	}{
		{name: "exact_10000", count: 10000, wantState: "exact", expectPct: true},
		{name: "exceeded_10001", count: 10001, wantState: "sample_limit_exceeded", expectPct: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()

			now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
			from := now.Add(-7 * 24 * time.Hour)
			idx := from.Unix() / 3600

			mock.ExpectBegin()
			mock.ExpectQuery("SELECT TIMESTAMPDIFF\\(SECOND").
				WithArgs(int64(3600), from, now).
				WillReturnRows(sqlmock.NewRows([]string{"bucket_idx", "outcome", "count"}).
					AddRow(idx, "success", tc.count))
			if tc.expectPct {
				durRows := sqlmock.NewRows([]string{"bucket_idx", "duration_ms"})
				for i := int64(1); i <= tc.count; i++ {
					durRows.AddRow(idx, i)
				}
				mock.ExpectQuery("SELECT TIMESTAMPDIFF\\(SECOND.*duration_ms FROM ps_devtools_mcp_calls").
					WithArgs(int64(3600), from, now, percentileSampleLimit+1).
					WillReturnRows(durRows)
			}
			mock.ExpectQuery("SELECT request_id, tool, duration_ms, started_at, outcome FROM ps_devtools_mcp_calls").
				WithArgs(from, now, slowCallLimit).
				WillReturnRows(sqlmock.NewRows([]string{"request_id", "tool", "duration_ms", "started_at", "outcome"}).
					AddRow("req-max", "query_test_db", tc.count, from.Add(time.Minute), "success"))
			mock.ExpectCommit()

			series, err := New(db).callSeriesAt(context.Background(), CallSeriesFilter{Window: "7d"}, now)
			if err != nil {
				t.Fatal(err)
			}
			if series.PercentileState != tc.wantState || series.Total.Total != tc.count {
				t.Fatalf("state=%s total=%d, want %s/%d", series.PercentileState, series.Total.Total, tc.wantState, tc.count)
			}
			if tc.expectPct {
				if series.Total.P50MS == nil || *series.Total.P50MS != 5000 || *series.Total.P95MS != 9500 || *series.Total.P99MS != 9900 {
					t.Fatalf("unexpected 10000 percentiles: p50=%v p95=%v p99=%v", series.Total.P50MS, series.Total.P95MS, series.Total.P99MS)
				}
			} else if series.Total.P50MS != nil || series.Total.P95MS != nil || series.Total.P99MS != nil || series.Buckets[0].P95MS != nil {
				t.Fatalf("percentiles must be nil when >10000: %+v", series.Total)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
