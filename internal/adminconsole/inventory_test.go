package adminconsole

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/olaola-chat/ps-devtools-mcp/internal/testdeploy"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testlogs"
)

type inventoryFixture struct{}

func (inventoryFixture) Status(context.Context) []testdeploy.InventoryStatus {
	return []testdeploy.InventoryStatus{{
		Service: "demo", LogSources: []string{"approved"},
		Processes: []testdeploy.InventoryProcess{{
			ProcessStatus: testdeploy.ProcessStatus{Process: "demo.cmd.worker", State: "STOPPED"},
			Group:         "cmd", Expected: "stopped",
		}},
	}}
}

func (inventoryFixture) ListRuntimeSources(context.Context, testlogs.ListRuntimeSourcesInput) (testlogs.ListRuntimeSourcesOutput, error) {
	return testlogs.ListRuntimeSourcesOutput{Sources: []testlogs.SourceInfo{{Name: "demo"}, {Name: "hidden"}}}, nil
}

func (inventoryFixture) GetRuntime(context.Context, testlogs.GetRuntimeInput) (testlogs.GetRuntimeOutput, error) {
	return testlogs.GetRuntimeOutput{}, errors.New("private version failure")
}

func TestAdminInventoryStatusAndRestart(t *testing.T) {
	const origin = "https://admin.example.invalid"
	ops := &opsFixture{}
	h, err := New(Options{Origin: origin, Store: ops, Operations: Operations{
		Processes: ops, Inventory: inventoryFixture{}, Runtime: inventoryFixture{},
	}})
	if err != nil {
		t.Fatal(err)
	}
	request := func(prefix, method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r = r.WithContext(context.WithValue(r.Context(), unixConnKey{}, true))
		r.Header.Set(actorHeader, "alice")
		r.Header.Set(roleHeader, "admin")
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set(csrfHeader, h.csrfToken(identity{Actor: "alice", Role: "admin"}))
		w := httptest.NewRecorder()
		http.StripPrefix(prefix, h).ServeHTTP(w, r)
		return w
	}
	for _, prefix := range []string{"", "/ps-devtools/admin"} {
		w := request(prefix, "GET", prefix+"/api/services/status", "")
		body := w.Body.String()
		for _, expected := range []string{`"service":"demo"`, `"state":"STOPPED"`, `"group":"cmd"`, `"expected":"stopped"`, `"log_sources":["approved"]`, `"runtime_error":"runtime_failed"`} {
			if w.Code != 200 || !strings.Contains(body, expected) {
				t.Fatalf("missing %s in %d %s", expected, w.Code, body)
			}
		}
		for _, forbidden := range []string{"hidden", "private version failure", "status_error"} {
			if strings.Contains(body, forbidden) {
				t.Fatalf("unexpected %s in %s", forbidden, body)
			}
		}
		w = request(prefix, "POST", prefix+"/api/ops/processes/restart", `{"service":"demo","processes":["all"]}`)
		if w.Code != 400 || ops.restarts != 0 {
			t.Fatalf("restart returned %d %s", w.Code, w.Body.String())
		}
	}
}
