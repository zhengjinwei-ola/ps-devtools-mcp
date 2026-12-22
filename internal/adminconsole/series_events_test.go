package adminconsole

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/olaola-chat/ps-devtools-mcp/internal/adminstore"
	"github.com/olaola-chat/ps-devtools-mcp/internal/monitor"
)

type seriesStoreFixture struct {
	Store
	calls   atomic.Int32
	barrier chan struct{}
	result  adminstore.CallTimeSeries
	err     error
}

func (s *seriesStoreFixture) CallSeries(ctx context.Context, filter adminstore.CallSeriesFilter) (adminstore.CallTimeSeries, error) {
	s.calls.Add(1)
	if s.barrier != nil {
		select {
		case <-s.barrier:
		case <-ctx.Done():
			return adminstore.CallTimeSeries{}, ctx.Err()
		}
	}
	if s.err != nil {
		return adminstore.CallTimeSeries{}, s.err
	}
	out := s.result
	out.StepSec = 60
	if filter.Window == "15m" {
		out.StepSec = 15
	}
	return out, nil
}

func (s *seriesStoreFixture) Publish(_ context.Context, _ string, _ uint64, rows int) (adminstore.Version, error) {
	return adminstore.Version{ID: 9, MaxRows: rows}, nil
}

type degradedFlag struct{ degraded bool }

func (d degradedFlag) IsAuditDegraded() bool { return d.degraded }

func adminRequest(t *testing.T, h *Handler, method, target, role, body string) *httptest.ResponseRecorder {
	t.Helper()
	const origin = "https://admin.example.invalid"
	var reader *strings.Reader
	if body != "" {
		reader = strings.NewReader(body)
	} else {
		reader = strings.NewReader("")
	}
	r := httptest.NewRequest(method, target, reader)
	r = r.WithContext(context.WithValue(r.Context(), unixConnKey{}, true))
	r.Header.Set(actorHeader, "alice")
	r.Header.Set(roleHeader, role)
	if method == http.MethodPost {
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set(csrfHeader, h.csrfToken(identity{Actor: "alice", Role: role}))
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestCallSeriesEndpointCacheCoalescingAndAuditQuality(t *testing.T) {
	const origin = "https://admin.example.invalid"
	release := make(chan struct{})
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	store := &seriesStoreFixture{
		barrier: release,
		result: adminstore.CallTimeSeries{
			From:            now.Add(-time.Hour),
			To:              now,
			StepSec:         60,
			Total:           adminstore.SeriesCounts{Total: 4, Success: 3, ToolError: 1},
			Buckets:         []adminstore.TimeSeriesBucket{{At: now.Add(-time.Minute), SeriesCounts: adminstore.SeriesCounts{Total: 4, Success: 3, ToolError: 1}}},
			PercentileState: "exact",
			SlowCalls:       []adminstore.SlowCall{{RequestID: "req1", Tool: "query_test_db", DurationMS: 42, StartedAt: now.Add(-time.Second), Outcome: "success"}},
		},
	}
	var auditDegraded atomic.Bool
	h, err := New(Options{
		Origin: origin,
		Store:  store,
		AuditStats: func() any {
			return degradedFlag{degraded: auditDegraded.Load()}
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// 8 concurrent identical viewer requests must coalesce into 1 store query.
	var wg sync.WaitGroup
	responses := make([]*httptest.ResponseRecorder, 8)
	for i := range responses {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			responses[idx] = adminRequest(t, h, http.MethodGet, "/api/calls/series?window=1h&tool=query_test_db", "viewer", "")
		}(i)
	}
	time.Sleep(30 * time.Millisecond)
	close(release)
	wg.Wait()

	if got := store.calls.Load(); got != 1 {
		t.Fatalf("expected 1 coalesced store call, got %d", got)
	}
	for i, w := range responses {
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"audit_quality":"ok"`) {
			t.Fatalf("response %d status=%d body=%s", i, w.Code, w.Body.String())
		}
	}

	// Subsequent hit within 15s uses cache, yet reflects live degraded audit quality immediately.
	auditDegraded.Store(true)
	cached := adminRequest(t, h, http.MethodGet, "/api/calls/series?window=1h&tool=query_test_db", "viewer", "")
	if cached.Code != http.StatusOK || store.calls.Load() != 1 || !strings.Contains(cached.Body.String(), `"audit_quality":"degraded"`) {
		t.Fatalf("cached response=%d calls=%d body=%s", cached.Code, store.calls.Load(), cached.Body.String())
	}

	// Different filter key must be isolated in cache.
	other := adminRequest(t, h, http.MethodGet, "/api/calls/series?window=15m&tool=query_test_db", "viewer", "")
	if other.Code != http.StatusOK || store.calls.Load() != 2 || !strings.Contains(other.Body.String(), `"step_sec":15`) {
		t.Fatalf("isolated filter status=%d calls=%d body=%s", other.Code, store.calls.Load(), other.Body.String())
	}

	// Invalid window or duplicate query params must return 400 invalid_filter.
	for _, bad := range []string{
		"/api/calls/series?window=2h",
		"/api/calls/series?window=1h&window=24h",
		"/api/calls/series?unknown=1",
	} {
		w := adminRequest(t, h, http.MethodGet, bad, "viewer", "")
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "invalid_filter") {
			t.Fatalf("bad query %s: code=%d body=%s", bad, w.Code, w.Body.String())
		}
	}
}

func TestEventsRingCursorEvictionRestartAndPublishHook(t *testing.T) {
	const origin = "https://admin.example.invalid"
	events := NewEventBuffer()
	store := &seriesStoreFixture{}
	h, err := New(Options{Origin: origin, Store: store, Events: events, Supported: true})
	if err != nil {
		t.Fatal(err)
	}

	// Publishing config emits a redacted config event.
	pub := adminRequest(t, h, http.MethodPost, "/api/config/publish", "admin", `{"base_version":0,"query_max_rows":50}`)
	if pub.Code != http.StatusOK {
		t.Fatalf("publish status=%d body=%s", pub.Code, pub.Body.String())
	}

	w1 := adminRequest(t, h, http.MethodGet, "/api/events?limit=10", "viewer", "")
	if w1.Code != http.StatusOK {
		t.Fatalf("events status=%d body=%s", w1.Code, w1.Body.String())
	}
	var page1 EventPage
	if err := json.Unmarshal(w1.Body.Bytes(), &page1); err != nil {
		t.Fatal(err)
	}
	if page1.Gap || len(page1.Items) != 1 || page1.Items[0].Kind != "config" || page1.Next == "" {
		t.Fatalf("unexpected initial events page: %+v", page1)
	}

	// Incremental cursor with no new items returns empty items and same cursor.
	w2 := adminRequest(t, h, http.MethodGet, "/api/events?after="+page1.Next, "viewer", "")
	var page2 EventPage
	if err := json.Unmarshal(w2.Body.Bytes(), &page2); err != nil || page2.Gap || len(page2.Items) != 0 || page2.Next != page1.Next {
		t.Fatalf("empty incremental poll: %+v err=%v", page2, err)
	}

	// Overflow 1000 capacity -> old cursor page1.Next must report gap=true and resync to latest items.
	for i := 0; i < 1005; i++ {
		events.Record("mcp_call", "query_test_db", "success")
	}
	w3 := adminRequest(t, h, http.MethodGet, "/api/events?after="+page1.Next+"&limit=5", "viewer", "")
	var page3 EventPage
	if err := json.Unmarshal(w3.Body.Bytes(), &page3); err != nil || !page3.Gap || len(page3.Items) != 5 {
		t.Fatalf("evicted cursor must flag gap=true with latest 5 items: %+v err=%v", page3, err)
	}

	// Foreign boot cursor (simulating server restart) must flag gap=true.
	w4 := adminRequest(t, h, http.MethodGet, "/api/events?after=deadbeefcafebabe:3&limit=2", "viewer", "")
	var page4 EventPage
	if err := json.Unmarshal(w4.Body.Bytes(), &page4); err != nil || !page4.Gap || len(page4.Items) != 2 {
		t.Fatalf("foreign boot cursor must flag gap=true: %+v err=%v", page4, err)
	}

	// Syntactically invalid cursor or out-of-range limit returns 400 invalid_filter.
	for _, bad := range []string{"/api/events?limit=0", "/api/events?limit=101", "/api/events?after=bad%20cursor"} {
		wb := adminRequest(t, h, http.MethodGet, bad, "viewer", "")
		if wb.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for %s, got %d", bad, wb.Code)
		}
	}
}

func TestConcurrentDashboardViewersShareSingleSamplerAndCoalesceSeries(t *testing.T) {
	const origin = "https://admin.example.invalid"
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	store := &seriesStoreFixture{
		result: adminstore.CallTimeSeries{
			From: now.Add(-time.Hour), To: now, StepSec: 60,
			Total:           adminstore.SeriesCounts{Total: 10, Success: 10},
			Buckets:         []adminstore.TimeSeriesBucket{{At: now.Add(-time.Minute), SeriesCounts: adminstore.SeriesCounts{Total: 10, Success: 10}}},
			PercentileState: "exact",
			SlowCalls:       []adminstore.SlowCall{},
		},
	}
	var samplerRounds atomic.Int32
	sampler := monitor.New(nil, func(context.Context) ([]monitor.Target, error) {
		samplerRounds.Add(1)
		return []monitor.Target{
			{Service: "demo", Quality: "ok"},
			{Service: "demo", Process: "demo.cmd.worker", Group: "cmd", State: "RUNNING", PID: 42, Quality: "ok"},
		}, nil
	}, func() monitor.Module {
		v := 12.0
		return monitor.Module{Quality: "ok", Values: map[string]*float64{"goroutines": &v}}
	})
	samplerCtx, cancelSampler := context.WithCancel(context.Background())
	samplerDone := make(chan struct{})
	go func() {
		defer close(samplerDone)
		sampler.Run(samplerCtx)
	}()
	defer func() {
		cancelSampler()
		<-samplerDone
	}()
	// Wait briefly for the initial background collection round.
	deadline := time.Now().Add(time.Second)
	for samplerRounds.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}

	events := NewEventBuffer()
	events.Record("mcp_call", "query_test_db", "success")
	h, err := New(Options{
		Origin:  origin,
		Store:   store,
		Monitor: sampler,
		Events:  events,
	})
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	for client := 0; client < 10; client++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for round := 0; round < 5; round++ {
				for _, path := range []string{
					"/api/monitor/snapshot",
					"/api/monitor/history?scope=self&metric=goroutines&window=15m",
					"/api/calls/series?window=1h",
					"/api/events?limit=30",
				} {
					w := adminRequest(t, h, http.MethodGet, path, "viewer", "")
					if w.Code != http.StatusOK && w.Code != http.StatusTooManyRequests {
						t.Errorf("path %s returned unexpected status %d: %s", path, w.Code, w.Body.String())
					}
				}
			}
		}()
	}
	wg.Wait()
	if got := store.calls.Load(); got != 1 {
		t.Fatalf("10 concurrent dashboard clients should hit cached/coalesced series once, got %d", got)
	}
	if rounds := samplerRounds.Load(); rounds != 1 {
		t.Fatalf("10 concurrent dashboard clients must not trigger per-request sampling, got %d rounds", rounds)
	}
}
