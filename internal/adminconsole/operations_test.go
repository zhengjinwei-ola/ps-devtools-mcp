package adminconsole

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/olaola-chat/ps-devtools-mcp/internal/adminstore"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testdeploy"
)

type opsFixture struct {
	Store
	audits           []adminstore.OpsAudit
	auditError       error
	starts, restarts int
}

func (f *opsFixture) InsertOpsAudit(_ context.Context, entry adminstore.OpsAudit) error {
	f.audits = append(f.audits, entry)
	return f.auditError
}

func (f *opsFixture) ListOpsAudit(context.Context, uint64, int) (adminstore.Page[adminstore.OpsAudit], error) {
	return adminstore.Page[adminstore.OpsAudit]{Items: f.audits}, nil
}

func (f *opsFixture) ListServices(context.Context, testdeploy.ListServicesInput) (testdeploy.ListServicesOutput, error) {
	return testdeploy.ListServicesOutput{Services: []string{"room"}}, nil
}

func (f *opsFixture) Plan(context.Context, testdeploy.DeploymentInput) (testdeploy.CommandOutput, error) {
	return testdeploy.CommandOutput{Output: "fixture plan"}, nil
}

func (f *opsFixture) Start(ctx context.Context, _ testdeploy.DeploymentInput) (testdeploy.StartDeploymentOutput, error) {
	f.starts++
	deadline, ok := ctx.Deadline()
	if !ok || time.Until(deadline) < 14*time.Second || time.Until(deadline) > 15*time.Second {
		return testdeploy.StartDeploymentOutput{}, errors.New("wrong flow deadline")
	}
	return testdeploy.StartDeploymentOutput{Status: testdeploy.FlowTriggered}, nil
}

func (f *opsFixture) Status(_ context.Context, input testdeploy.ProcessActionInput) (testdeploy.ProcessStatusOutput, error) {
	if input.Service == "psl-be-room" {
		return testdeploy.ProcessStatusOutput{}, errors.New("private failure details")
	}
	return testdeploy.ProcessStatusOutput{Processes: []testdeploy.ProcessStatus{{Process: input.Processes[0], State: "RUNNING"}}}, nil
}

func (f *opsFixture) Restart(ctx context.Context, _ testdeploy.ProcessActionInput) (testdeploy.RestartProcessesOutput, error) {
	f.restarts++
	deadline, ok := ctx.Deadline()
	if !ok || time.Until(deadline) < 44*time.Second || time.Until(deadline) > 45*time.Second {
		return testdeploy.RestartProcessesOutput{}, errors.New("wrong restart deadline")
	}
	return testdeploy.RestartProcessesOutput{}, nil
}

func TestAdminOperations(t *testing.T) {
	const origin = "https://admin.example.invalid"
	fixture := &opsFixture{}
	h, err := New(Options{
		Origin: origin, Store: fixture,
		Operations: Operations{Processes: fixture, Flow: fixture, Probes: []ModuleProbe{
			{Name: "fixture", Check: func(context.Context) error { return errors.New("private failure details") }},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	request := func(method, path, body, role string, csrf bool, status int, expected string) {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r = r.WithContext(context.WithValue(r.Context(), unixConnKey{}, true))
		r.Header.Set(actorHeader, "alice")
		r.Header.Set(roleHeader, role)
		r.Header.Set("Origin", origin)
		if csrf {
			r.Header.Set(csrfHeader, h.csrfToken(identity{Actor: "alice", Role: role}))
		}
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != status || !strings.Contains(w.Body.String(), expected) || strings.Contains(w.Body.String(), "private failure details") {
			t.Fatalf("%s %s: status=%d body=%s", method, path, w.Code, w.Body.String())
		}
	}
	const target = `{"service":"psl-be-room","processes":["http"]}`
	request("GET", "/api/services/status", "", "viewer", false, 200, `"status_error":"status_failed"`)
	request("GET", "/api/services/status", "", "viewer", false, 200,
		`{"services":[{"service":"psl-be-partystar","processes":[{"process":"all","state":"RUNNING"}]},{"service":"psl-be-room","processes":[],"status_error":"status_failed"},{"service":"ps-devtools-mcp","processes":[{"process":"ps-devtools-mcp","state":"RUNNING"}]}]}`)
	request("GET", "/api/health/modules", "", "viewer", false, 200, `"ok":false`)
	request("GET", "/api/logs/tail?source=x&file=y", "", "viewer", false, 400, "invalid_log_target")
	request("GET", "/api/ops/flow/plan?service=room&processes=http", "", "viewer", false, 200, "fixture plan")
	request("POST", "/api/ops/flow/start", target, "viewer", true, 403, "write_forbidden")
	request("POST", "/api/ops/flow/start", target, "admin", false, 403, "write_forbidden")
	request("POST", "/api/ops/processes/restart", `{"service":"psl-be-room","processes":["cmd.ps-devtools-mcp"]}`, "admin", true, 400, "self_restart_forbidden")
	request("POST", "/api/ops/processes/restart", `{"service":"ps-devtools-mcp","processes":["all"]}`, "admin", true, 400, "self_restart_forbidden")
	request("POST", "/api/ops/flow/start", target, "admin", true, 200, `"outcome":"triggered","audit_recorded":true`)
	request("GET", "/api/ops/audit", "", "viewer", false, 200, `"actor":"alice"`)
	fixture.auditError = errors.New("private failure details")
	request("POST", "/api/ops/processes/restart", target, "admin", true, 200, `"outcome":"success","audit_recorded":false`)
	if fixture.starts != 1 || fixture.restarts != 1 || len(fixture.audits) != 2 || fixture.audits[1].Action != "process_restart" {
		t.Fatal("unexpected operations or audit calls")
	}
}

func TestCleanLogText(t *testing.T) {
	input := "password=opaque1 dsn=opaque2 token=opaque3 verify_code=opaque4 link=https://example.invalid/opaque5 user:opaque6@tcp(loopback:3306)/config"
	value := cleanLogText(input)
	if strings.Contains(value, "opaque") || strings.Contains(value, "example.invalid") {
		t.Fatal("credential retained in log text")
	}
}
