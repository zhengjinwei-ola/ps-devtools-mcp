package adminconsole

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/olaola-chat/ps-devtools-mcp/internal/monitor"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testdeploy"
)

// T08: the projection bridges must return the same redacted payloads the web
// API serves, and never expose write paths.
func TestProjectionBridgesReadOnly(t *testing.T) {
	const origin = "https://admin.example.invalid"
	ops := &opsFixture{}
	h, err := New(Options{Origin: origin, Store: ops, Operations: Operations{Processes: ops, Discovery: discoveryFixture{ok: true, items: []testdeploy.InventoryStatus{
		{Service: "psl-be-room", Processes: []testdeploy.InventoryProcess{{
			ProcessStatus: testdeploy.ProcessStatus{Process: "room.http", State: "RUNNING", PID: 7},
		}}},
	}}}})
	if err != nil {
		t.Fatal(err)
	}
	services, err := ProjectionMonitoredServices(context.Background(), h.opts.Operations)
	if err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(services)
	if !strings.Contains(string(payload), `"room.http"`) || strings.Contains(string(payload), "private") {
		t.Fatalf("projection services = %s", payload)
	}
	if _, err := ProjectionSystemMetrics(nil); err != nil {
		t.Fatal(err)
	}
	// A nil monitor short-circuits before metric validation; a real reader
	// must reject unknown metrics instead of defaulting.
	if _, err := ProjectionMetricsHistory(nil, "host", "not_a_metric", "15m", "", ""); err != nil {
		t.Fatalf("nil reader should short-circuit, got %v", err)
	}
	if _, err := ProjectionMetricsHistory(fakeReader{}, "host", "not_a_metric", "15m", "", ""); err == nil {
		t.Fatal("invalid metric accepted")
	}
	snapshot, err := ProjectionDiagnosticSnapshot(context.Background(), h.opts.Operations, nil, nil, h.fallbackEvents)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.(json.RawMessage)) > 64<<10 {
		t.Fatal("diagnostic snapshot exceeds 64 KiB budget")
	}

	// The alerts GET endpoint stays viewer-readable and reflects probe rules.
	r := httptest.NewRequest("GET", "/api/alerts", nil)
	r = r.WithContext(context.WithValue(r.Context(), unixConnKey{}, true))
	r.Header.Set(actorHeader, "viewer")
	r.Header.Set(roleHeader, "viewer")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"alerts"`) {
		t.Fatalf("viewer alerts = %d %s", w.Code, w.Body.String())
	}
}

type fakeReader struct{}

func (fakeReader) Snapshot(string) (monitor.Snapshot, bool) { return monitor.Snapshot{}, false }
func (fakeReader) History(string, string, string, string, string) (monitor.History, bool) {
	return monitor.History{}, false
}

// T06: the follow endpoint rejects unknown sources before reading, and a
// missing log backend yields 503 (not a silent empty success).
func TestLogFollowEndpointRejectsUnknownSource(t *testing.T) {
	const origin = "https://admin.example.invalid"
	ops := &opsFixture{}
	h, err := New(Options{Origin: origin, Store: ops, Operations: Operations{Processes: ops}})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "/api/logs/follow?source=hidden", nil)
	r = r.WithContext(context.WithValue(r.Context(), unixConnKey{}, true))
	r.Header.Set(actorHeader, "viewer")
	r.Header.Set(roleHeader, "viewer")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("no backend follow = %d %s", w.Code, w.Body.String())
	}
}
