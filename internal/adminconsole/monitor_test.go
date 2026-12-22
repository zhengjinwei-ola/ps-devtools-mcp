package adminconsole

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/olaola-chat/ps-devtools-mcp/internal/monitor"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testdeploy"
)

func TestMonitorRoutesDisabledAndRejectUnexpectedParameters(t *testing.T) {
	h, err := New(Options{Origin: "https://admin.example.invalid"})
	if err != nil {
		t.Fatal(err)
	}
	for _, mount := range []string{"", "/ps-devtools/admin"} {
		for _, test := range []struct {
			path    string
			trusted bool
			status  int
			code    string
		}{
			{"/snapshot", false, 403, "trusted_socket_required"},
			{"/snapshot", true, 503, "monitor_unavailable"},
			{"/snapshot?pid=1", true, 400, "invalid_monitor_filter"},
			{"/snapshot?service=%2Fproc%2F1", true, 400, "invalid_monitor_filter"},
			{"/history?scope=process&metric=cpu_pct&window=15m&service=demo", true, 400, "invalid_monitor_filter"},
			{"/history?scope=host&metric=cpu_pct&window=15m&path=%2Fproc", true, 400, "invalid_monitor_filter"},
			{"/history?scope=host&metric=cpu_pct&window=15m&window=6h", true, 400, "invalid_monitor_filter"},
			{"/history?scope=host&metric=cpu_pct&window=15m", true, 503, "monitor_unavailable"},
		} {
			req := httptest.NewRequest(http.MethodGet, mount+"/api/monitor"+test.path, nil)
			if test.trusted {
				req = req.WithContext(context.WithValue(req.Context(), unixConnKey{}, true))
			}
			req.Header.Set(actorHeader, "fixture")
			req.Header.Set(roleHeader, "viewer")
			w := httptest.NewRecorder()
			http.StripPrefix(mount, h).ServeHTTP(w, req)
			if w.Code != test.status || strings.TrimSpace(w.Body.String()) != `{"error":"`+test.code+`"}` {
				t.Errorf("route %s%s: got %d %s", mount, test.path, w.Code, w.Body.String())
			}
		}
	}
}

type monitorReaderFixture struct{}

func (monitorReaderFixture) Snapshot(service string) (monitor.Snapshot, bool) {
	if service != "" && service != "demo" {
		return monitor.Snapshot{}, false
	}
	return monitor.Snapshot{Quality: "partial", Services: []monitor.Service{
		{Service: "demo", Quality: "partial", Processes: []monitor.Process{{Process: "demo.cmd.worker"}}},
	}}, true
}

func (monitorReaderFixture) History(scope, metric, window, service, process string) (monitor.History, bool) {
	if scope != "process" || service != "demo" || process != "demo.cmd.worker" {
		return monitor.History{}, false
	}
	return monitor.History{Unit: "percent", Points: []monitor.HistoryPoint{}}, true
}

func TestMonitorRoutesAuthorizeOpaqueTargets(t *testing.T) {
	h, err := New(Options{Origin: "https://admin.example.invalid", Monitor: monitorReaderFixture{}})
	if err != nil {
		t.Fatal(err)
	}
	for _, mount := range []string{"", "/ps-devtools/admin"} {
		for _, role := range []string{"viewer", "admin"} {
			for _, fixture := range []struct {
				path   string
				status int
				want   string
			}{
				{"/snapshot?service=demo", 200, `"process":"demo.cmd.worker"`},
				{"/snapshot?service=hidden", 403, `"error":"monitor_target_forbidden"`},
				{"/history?scope=process&metric=cpu_pct&window=15m&service=demo&process=hidden", 403, `"error":"monitor_target_forbidden"`},
				{"/history?scope=process&metric=cpu_pct&window=15m&service=demo&process=demo.cmd.worker", 200, `"points":[]`},
			} {
				r := httptest.NewRequest(http.MethodGet, mount+"/api/monitor"+fixture.path, nil)
				r = r.WithContext(context.WithValue(r.Context(), unixConnKey{}, true))
				r.Header.Set(actorHeader, "fixture")
				r.Header.Set(roleHeader, role)
				w := httptest.NewRecorder()
				http.StripPrefix(mount, h).ServeHTTP(w, r)
				body := w.Body.String()
				if w.Code != fixture.status || !strings.Contains(body, fixture.want) ||
					strings.Contains(body, `"pid"`) || strings.Contains(body, `"path"`) {
					t.Errorf("%s %s %s: got %d %s", role, mount, fixture.path, w.Code, body)
				}
			}
		}
	}
}

func TestMonitorRoutesBoundConcurrentReads(t *testing.T) {
	h, err := New(Options{Origin: "https://admin.example.invalid", Monitor: monitorReaderFixture{}})
	if err != nil {
		t.Fatal(err)
	}
	for range cap(h.monitorReads) {
		h.monitorReads <- struct{}{}
	}
	r := httptest.NewRequest(http.MethodGet, "/api/monitor/snapshot", nil)
	r = r.WithContext(context.WithValue(r.Context(), unixConnKey{}, true))
	r.Header.Set(actorHeader, "fixture")
	r.Header.Set(roleHeader, "viewer")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusTooManyRequests || !slices.Equal(w.Header().Values("Retry-After"), []string{"1"}) ||
		strings.TrimSpace(w.Body.String()) != `{"error":"monitor_busy"}` {
		t.Fatalf("busy response: %d %+v %s", w.Code, w.Header(), w.Body.String())
	}
}

type monitorInventoryFixture []testdeploy.InventoryStatus

func (fixture monitorInventoryFixture) Status(context.Context) []testdeploy.InventoryStatus {
	return fixture
}

func TestMonitorTargetsUseOnlyAuthorizedStatusRows(t *testing.T) {
	uptime := time.Hour
	ops := Operations{Inventory: monitorInventoryFixture{
		{Service: "empty"},
		{Service: "demo", Quality: "partial", Processes: []testdeploy.InventoryProcess{
			{ProcessStatus: testdeploy.ProcessStatus{Process: "demo.cmd", State: "RUNNING", PID: 42, ObservedUptime: &uptime}, Group: "cmd", Expected: "running"},
			{ProcessStatus: testdeploy.ProcessStatus{Process: "demo.stop", State: "STOPPED", PID: 43}, Expected: "stopped"},
		}},
	}}
	now := time.Now().Add(-uptime)
	results, err := ops.MonitorTargets(context.Background())
	if err != nil || len(results) != 4 {
		t.Fatalf("targets: %+v, %v", results, err)
	}
	if results[0].Service != "empty" || results[0].Quality != "unavailable" || results[1].Quality != "partial" {
		t.Fatalf("service declarations: %+v", results[:2])
	}
	start := results[2].ObservedStart
	if results[2].PID != 42 || !results[2].RequireObservedStart || start == nil || start.Before(now) || start.After(time.Now().Add(-uptime)) || results[3].PID != 0 {
		t.Fatalf("process targets: %+v", results[2:])
	}
}
