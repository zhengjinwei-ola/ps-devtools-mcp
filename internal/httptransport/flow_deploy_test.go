package httptransport

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/olaola-chat/ps-devtools-mcp/internal/mcpserver"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testdeploy"
)

type flowSupervisorRunner struct {
	t     *testing.T
	calls *atomic.Int32
}

func (s flowSupervisorRunner) Run(_ context.Context, _ func(), args ...string) (string, error) {
	s.calls.Add(1)
	if strings.Join(args, " ") != "status psl-be-room http" {
		s.t.Errorf("unexpected legacy command: %v", args)
	}
	return "room.http RUNNING pid 321, uptime 0:01:00", nil
}

func TestFlowDeploymentThroughAuthenticatedMCP(t *testing.T) {
	const secret = "fake-webhook-credential"
	const endpoint = "https://flow-openapi.aliyun.com/pipeline/webhook/" + secret
	var webhookCalls, statusCalls atomic.Int32
	history := testdeploy.NewManager(nil)
	flow, err := testdeploy.NewFlowService(func(key string) string {
		return map[string]string{
			"PS_MCP_FLOW_PARTYSTAR_ITEM_WEBHOOK_URL": endpoint,
			"PS_MCP_FLOW_ROOM_WEBHOOK_URL":           endpoint + "-room",
			"PS_MCP_FLOW_VERIFIED_TARGETS_JSON":      `invalid legacy configuration (ignored)`,
		}[key]
	}, preflightRoundTrip(func(r *http.Request) (*http.Response, error) {
		webhookCalls.Add(1)
		body, err := io.ReadAll(r.Body)
		if err != nil || !((r.URL.String() == endpoint && string(body) == "{}") || (r.URL.String() == endpoint+"-room" && string(body) == `{"DEPLOY_SERVER":"[\"http\",\"rpc\"]"}`)) {
			t.Errorf("unexpected Flow request")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"successful":true,"message":"` + secret + `"}`))}, nil
	}), history)
	if err != nil {
		t.Fatal(err)
	}
	handler := NewHandler(mcpserver.New(mcpserver.Services{
		TestFlow: flow, TestDeployJobs: history,
		TestDeploy: testdeploy.NewServiceWithRunner(flowSupervisorRunner{t, &statusCalls}, nil),
	}), map[string]string{"dev": "fake-mcp-token"}, 1, nil)
	invoke := func(token, method, params string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"`+method+`","params":`+params+`}`))
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if strings.Contains(res.Body.String(), secret) {
			t.Fatal("MCP response leaked webhook credential")
		}
		return res
	}
	const valid = `{"name":"start_test_deployment","arguments":{"service":"partystar-item"}}`
	for _, token := range []string{"", "wrong"} {
		if res := invoke(token, "tools/call", valid); res.Code != http.StatusUnauthorized {
			t.Fatalf("unauthorized status %d", res.Code)
		}
	}
	call := func(tool, args string, wantError bool) string {
		t.Helper()
		res := invoke("fake-mcp-token", "tools/call", `{"name":"`+tool+`","arguments":`+args+`}`)
		body := res.Body.String()
		if res.Code != 200 || strings.Contains(body, `"isError":true`) != wantError {
			t.Fatalf("%s: %d %s", tool, res.Code, body)
		}
		return body
	}
	for _, args := range []string{
		`{"service":"partystar-item","url":"` + endpoint + `"}`,
		`{"service":"partystar-item","branch":"dev"}`,
		`{"service":"partystar-item","processes":["http"]}`,
		`{"service":"partystar-item","keep_backups":5}`,
		`{"service":"room"}`,
		`{"service":"room","processes":["http","http"]}`,
		`{"service":"room","processes":["http;rpc"]}`,
		`{"service":"psl-be-partystar","processes":["http"]}`,
		`{"service":"ps-devtools-mcp","processes":["all"]}`,
		`{"service":{"` + secret + `":true}}`,
	} {
		call("start_test_deployment", args, true)
	}
	if out := call("list_test_deploy_services", `{}`, false); !strings.Contains(out, `"services":["room","partystar-item"]`) {
		t.Fatal(out)
	}
	if out := call("list_test_deploy_processes", `{"service":"partystar-item"}`, false); !strings.Contains(out, `"processes":[]`) {
		t.Fatal(out)
	}
	if out := call("plan_test_deployment", `{"service":"partystar-item"}`, false); !strings.Contains(out, "no request sent") {
		t.Fatal(out)
	}
	if out := call("get_test_process_status", `{"service":"psl-be-room","processes":["http"]}`, false); !strings.Contains(out, `"state":"RUNNING"`) || statusCalls.Load() != 1 {
		t.Fatal(out)
	}
	if webhookCalls.Load() != 0 {
		t.Fatalf("invalid/read-only calls reached Flow: %d", webhookCalls.Load())
	}
	if out := call("start_test_deployment", `{"service":"partystar-item"}`, false); !strings.Contains(out, `"status":"triggered"`) || webhookCalls.Load() != 1 {
		t.Fatal(out)
	}
	if out := call("list_test_deploy_processes", `{"service":"room"}`, false); !strings.Contains(out, "managed by the Flow pipeline") || webhookCalls.Load() != 1 {
		t.Fatal(out)
	}
	if out := call("plan_test_deployment", `{"service":"room","processes":["http","rpc"]}`, false); !strings.Contains(out, "DEPLOY_SERVER") || webhookCalls.Load() != 1 {
		t.Fatal(out)
	}
	if out := call("start_test_deployment", `{"service":"room","processes":["http","rpc"]}`, false); !strings.Contains(out, `"status":"triggered"`) || webhookCalls.Load() != 2 {
		t.Fatal(out)
	}
	if out := call("get_recent_deployments", `{}`, false); !strings.Contains(out, `"status":"triggered"`) || strings.Contains(out, `"revision":`) {
		t.Fatal(out)
	}
	res := invoke("fake-mcp-token", "tools/list", `{}`)
	var list struct {
		Result struct {
			Tools []struct {
				Name                      string
				InputSchema, OutputSchema struct {
					Type       string
					Required   []string
					Properties map[string]json.RawMessage
				}
			}
		}
	}
	if err := json.Unmarshal(res.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	for _, tool := range list.Result.Tools {
		if tool.Name != "start_test_deployment" {
			continue
		}
		if tool.InputSchema.Type != "object" || tool.OutputSchema.Type != "object" || strings.Join(tool.InputSchema.Required, ",") != "service" || len(tool.InputSchema.Properties["processes"]) == 0 || len(tool.OutputSchema.Properties["status"]) == 0 {
			t.Fatalf("unexpected schema: %+v", tool)
		}
		return
	}
	t.Fatal("start_test_deployment missing from tools/list")
}
