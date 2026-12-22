package monitor

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestSelfMetricsUseObservedCountersAndMissingProbes(t *testing.T) {
	m := newSelfProbe(nil, nil)
	base := time.Unix(100, 0)
	first := m.sample(base)
	if first.Values["db_open"] != nil || first.Values["inflight"] != nil || first.Values["http_qps"] != nil || first.Quality != "partial" || first.Values["goroutines"] == nil {
		t.Fatalf("unexpected sample: %+v", first)
	}
	traffic := &HTTPMetrics{}
	m = newSelfProbe(&sql.DB{}, traffic)
	first = m.sample(base)
	if first.Values["db_open"] == nil || *first.Values["db_open"] != 0 || first.Values["http_qps"] != nil {
		t.Fatalf("first sample: %+v", first)
	}
	entered, finish, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	handler := traffic.Wrap(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		close(entered)
		<-finish
	}))
	go func() {
		defer close(done)
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/mcp", nil).WithContext(context.Background()))
	}()
	<-entered
	second := m.sample(base.Add(2 * time.Second))
	close(finish)
	<-done
	third := m.sample(base.Add(4 * time.Second))
	if second.Values["inflight"] == nil || *second.Values["inflight"] != 1 || second.Values["http_qps"] == nil || *second.Values["http_qps"] != .5 {
		t.Fatalf("second sample: %+v", second)
	}
	if *third.Values["inflight"] != 0 || *third.Values["http_qps"] != 0 {
		t.Fatalf("third sample: %+v", third)
	}
}
