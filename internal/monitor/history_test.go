package monitor

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestHistoryWindowsAndMissingSamples(t *testing.T) {
	base := time.Date(2026, 1, 2, 3, 4, 0, 0, time.FixedZone("fixture", 8*3600))
	h := newHistory()
	key := SeriesKey{Scope: "host"}
	appendCPU := func(at time.Time, value *float64) {
		h.append(at, key, map[string]*float64{"cpu_pct": value})
	}
	start, end := 10.0, 30.0
	appendCPU(base, nil)
	appendCPU(base.Add(5*time.Second), &start)
	appendCPU(base.Add(10*time.Second), nil)
	appendCPU(base.Add(15*time.Second), &end)
	appendCPU(base.Add(time.Minute), &end)
	result, ok := h.query(base.Add(time.Minute), key, "cpu_pct", "15m")
	if !ok || result.Unit != "percent" || result.StepSec != 5 || !result.Truncated || result.CoverageFrom == nil || !result.CoverageFrom.Equal(base.Add(5*time.Second)) {
		t.Fatalf("raw metadata = %+v, accepted = %v", result, ok)
	}
	byTime := map[time.Time]HistoryPoint{}
	for _, point := range result.Points {
		if point.At.Location() != time.UTC || !point.At.Before(base.Add(time.Minute)) {
			t.Fatalf("raw timestamp outside UTC half-open window: %v", point.At)
		}
		byTime[point.At] = point
	}
	gap, ok := byTime[base.Add(10*time.Second).UTC()]
	if !ok || gap.Value != nil || gap.Min != nil || gap.Max != nil || gap.Samples != 0 {
		t.Fatalf("missing sample = %+v", gap)
	}
	minute, ok := h.query(base.Add(time.Minute), key, "cpu_pct", "1h")
	if !ok || minute.StepSec != 60 || len(minute.Points) == 0 {
		t.Fatalf("minute history = %+v", minute)
	}
	point := minute.Points[len(minute.Points)-1]
	if !point.At.Equal(base) || point.Samples != 2 || point.Value == nil || *point.Value != 20 || *point.Min != 10 || *point.Max != 30 {
		t.Fatalf("aggregated minute = %+v", point)
	}
	reset, ok := newHistory().query(base, key, "cpu_pct", "6h")
	if !ok || !reset.Truncated || reset.CoverageFrom != nil || reset.Points == nil || len(reset.Points) != 0 {
		t.Fatalf("restarted history = %+v", reset)
	}
	encoded, err := json.Marshal(reset)
	if err != nil || !strings.Contains(string(encoded), `"coverage_from":null`) || !strings.Contains(string(encoded), `"points":[]`) {
		t.Fatalf("restarted response = %s, err = %v", encoded, err)
	}
}

func TestHistoryBudgetEvictsOldProcessFirst(t *testing.T) {
	base := time.Date(2026, 1, 2, 3, 4, 0, 0, time.UTC)
	h := newHistory()
	h.limit = 4096
	host := SeriesKey{Scope: "host"}
	oldProcess := SeriesKey{Scope: "process", Service: "demo", Process: "demo.old"}
	newProcess := SeriesKey{Scope: "process", Service: "demo", Process: "demo.new"}
	value := 10.0
	values := map[string]*float64{"cpu_pct": &value}
	h.append(base, host, values)
	h.append(base, oldProcess, values)
	for i := 1; i <= 30; i++ {
		h.append(base.Add(time.Duration(i)*10*time.Second), newProcess, values)
		if h.bytes > h.limit {
			t.Fatalf("cache bytes = %d, limit = %d", h.bytes, h.limit)
		}
	}
	now := base.Add(6 * time.Minute)
	for _, window := range []string{"15m", "1h"} {
		hostResult, _ := h.query(now, host, "cpu_pct", window)
		oldResult, _ := h.query(now, oldProcess, "cpu_pct", window)
		newResult, _ := h.query(now, newProcess, "cpu_pct", window)
		if hostResult.CoverageFrom == nil || !hostResult.CoverageFrom.Equal(base) || oldResult.CoverageFrom != nil || !oldResult.Truncated || newResult.CoverageFrom == nil || !newResult.Truncated {
			t.Fatalf("window %s coverage: host = %v, old = %v, new = %v", window, hostResult.CoverageFrom, oldResult.CoverageFrom, newResult.CoverageFrom)
		}
	}
}

func TestHistoryRetentionAndWhitelist(t *testing.T) {
	base := time.Date(2026, 1, 2, 3, 4, 0, 0, time.UTC)
	h := newHistory()
	key := SeriesKey{Scope: "self"}
	val := 20.0
	values := map[string]*float64{"db_wait_count": &val}
	h.append(base, key, values)
	h.append(base.Add(16*time.Minute), key, values)
	raw, _ := h.query(base.Add(17*time.Minute), key, "db_wait_count", "15m")
	if raw.Unit != "count_total" || raw.CoverageFrom == nil || !raw.CoverageFrom.Equal(base.Add(16*time.Minute)) {
		t.Fatalf("raw retention = %+v", raw)
	}
	minute, _ := h.query(base.Add(17*time.Minute), key, "db_wait_count", "6h")
	if minute.CoverageFrom == nil || !minute.CoverageFrom.Equal(base) || len(minute.Points) > 720 {
		t.Fatalf("minute retention = %+v", minute)
	}
	h.append(base.Add(7*time.Hour), key, nil)
	restarted, _ := h.query(base.Add(7*time.Hour), key, "db_wait_count", "6h")
	if h.bytes != 0 || restarted.CoverageFrom != nil || len(restarted.Points) != 0 {
		t.Fatalf("expired history retained: %d bytes, %+v", h.bytes, restarted)
	}
	for _, input := range [][3]string{{"host", "fd_count", "15m"}, {"self", "db_wait_count", "5m"}, {"process", "pid", "1h"}, {"unknown", "cpu_pct", "15m"}} {
		if ValidateHistory(input[0], input[1], input[2]) {
			t.Fatalf("unexpected history parameters accepted: %v", input)
		}
	}
}

func TestHistoryOrdersSamplesPublishedOutOfOrder(t *testing.T) {
	base := time.Date(2026, 1, 2, 3, 4, 0, 0, time.UTC)
	h := newHistory()
	key := SeriesKey{Scope: "process", Service: "demo", Process: "demo.worker"}
	values := []float64{20, 30, 10, 15}
	for index, offset := range []time.Duration{5 * time.Second, time.Minute, 0, 10 * time.Second} {
		h.append(base.Add(offset), key, map[string]*float64{"cpu_pct": &values[index]})
	}
	for _, window := range []string{"15m", "1h"} {
		result, ok := h.query(base.Add(time.Minute), key, "cpu_pct", window)
		if !ok || result.CoverageFrom == nil || !result.CoverageFrom.Equal(base) {
			t.Fatalf("%s coverage = %v", window, result.CoverageFrom)
		}
		sampleCount := 0
		for _, point := range result.Points {
			sampleCount += point.Samples
		}
		if sampleCount != 3 {
			t.Fatalf("%s sample count = %d, want 3", window, sampleCount)
		}
	}
}

func TestHistoryClockRollbackStartsNewCoverage(t *testing.T) {
	h := newHistory()
	key := SeriesKey{Scope: "host"}
	base := time.Now()
	value := 10.0
	h.append(base, key, map[string]*float64{"cpu_pct": &value})
	reset := base.Add(15 * time.Second)
	backwardWall := base.UTC().Add(-time.Hour)
	if !h.observeClock(reset, backwardWall) || h.bytes != 0 {
		t.Fatalf("rollback did not clear the previous coverage: %d bytes", h.bytes)
	}
	if h.observeClock(base.Add(5*time.Second), base.UTC().Add(5*time.Second)) {
		t.Fatal("late result from before the clock rollback was accepted")
	}
	result, ok := h.query(backwardWall.Add(time.Second), key, "cpu_pct", "15m")
	if !ok || !result.Truncated || result.CoverageFrom != nil || len(result.Points) != 0 {
		t.Fatalf("rollback result = %+v", result)
	}
}

func BenchmarkHistoryQueryAtCapacity(b *testing.B) {
	base := time.Date(2026, 1, 2, 3, 4, 0, 0, time.UTC)
	h := newHistory()
	keys := make([]SeriesKey, 500)
	for index := range keys {
		keys[index] = SeriesKey{Scope: "process", Service: "demo", Process: "demo.worker." + strconv.Itoa(index)}
	}
	value := 10.0
	values := map[string]*float64{"cpu_pct": &value, "rss_bytes": &value, "threads": &value, "fd_count": &value}
	for i := range 120 {
		at := base.Add(time.Duration(i) * 10 * time.Second)
		for _, key := range keys {
			h.append(at, key, values)
		}
	}
	now := base.Add(20 * time.Minute)
	b.ReportAllocs()
	b.ResetTimer()
	for index := range b.N {
		result, ok := h.query(now, keys[index%len(keys)], "cpu_pct", "15m")
		if !ok || result.CoverageFrom == nil {
			b.Fatal("history unexpectedly missing")
		}
	}
}
