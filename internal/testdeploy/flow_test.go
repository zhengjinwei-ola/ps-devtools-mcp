package testdeploy

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const fakeFlowURL = "https://flow-openapi.aliyun.com/pipeline/webhook/fake-secret"

func TestFlowRejectsUnsafeConfigWithoutEcho(t *testing.T) {
	for name, env := range map[string]map[string]string{
		"http":                               {"PS_MCP_FLOW_PARTYSTAR_WEBHOOK_URL": "http://flow-openapi.aliyun.com/pipeline/webhook/fake-secret"},
		"incorrect host":                     {"PS_MCP_FLOW_PARTYSTAR_WEBHOOK_URL": "https://example.invalid/pipeline/webhook/fake-secret"},
		"query":                              {"PS_MCP_FLOW_PARTYSTAR_WEBHOOK_URL": fakeFlowURL + "?branch=dev"},
		"arbitrary variable":                 {FlowVerifiedTargetsEnv: `{"partystar":[{"processes":["http"],"variable":"fake-secret"}]}`},
		"alternate deployment variable":      {FlowVerifiedTargetsEnv: `{"partystar":[{"processes":["http"],"variable":"DEPLOY_SERVER_OVERRIDE"}]}`},
		"conflicting defaults":               {FlowVerifiedTargetsEnv: `{"partystar":[{"processes":["http"]},{"processes":["rpc"]}]}`},
		"fixed requires explicit empty list": {FlowVerifiedTargetsEnv: `{"partystar-item":[{}]}`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := NewFlowService(func(key string) string { return env[key] }, nil, nil)
			if err == nil || strings.Contains(err.Error(), "fake-secret") {
				t.Fatalf("expected sanitized configuration error, got %v", err)
			}
		})
	}
}

type flowTransport func(*http.Request) (*http.Response, error)

func (f flowTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestFlowRoutesVerifiedSelections(t *testing.T) {
	for _, tc := range []struct {
		service, key, selection, body string
		processes                     []string
	}{
		{"psl-be-partystar", "PARTYSTAR", `{"processes":["http"]}`, `{}`, []string{"http"}},
		{"psl-be-room", "ROOM", `{"processes":["http","rpc"],"variable":"DEPLOY_SERVER"}`, `{"DEPLOY_SERVER":"[\"http\",\"rpc\"]"}`, []string{"rpc", "http"}},
		{"oversea-server", "OVERSEA", `{"processes":["http"]}`, `{}`, []string{"http"}},
		{"banban_server", "BANBAN_SERVER", `{"processes":["cli_room_message"],"variable":"DEPLOY_SERVER"}`, `{"DEPLOY_SERVER":"cli_room_message"}`, []string{"cli_room_message"}},
		{"partystar-item", "PARTYSTAR_ITEM", `{"processes":[]}`, `{}`, nil},
	} {
		t.Run(tc.service, func(t *testing.T) {
			calls := 0
			endpoint := fakeFlowURL + "-" + tc.key
			path := filepath.Join(t.TempDir(), "history.jsonl")
			history := NewManagerWithHistory(nil, path, nil)
			svc, err := NewFlowService(func(k string) string {
				switch k {
				case "PS_MCP_FLOW_" + tc.key + "_WEBHOOK_URL":
					return endpoint
				case "PS_MCP_FLOW_VERIFIED_TARGETS_JSON":
					return fmt.Sprintf(`{%q:[%s]}`, tc.service, tc.selection)
				}
				return ""
			}, flowTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Fatal(err)
				}
				if r.Method != "POST" || r.URL.String() != endpoint || r.Header.Get("Content-Type") != "application/json" || string(body) != tc.body {
					t.Fatalf("unexpected request: %s %s %s", r.Method, r.URL, body)
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"successful":true}`))}, nil
			}), history)
			if err != nil {
				t.Fatal(err)
			}
			input := DeploymentInput{Service: tc.service, Processes: tc.processes}
			if out, err := svc.Plan(t.Context(), input); err != nil || strings.Contains(out.Output, "fake-secret") || calls != 0 {
				t.Fatalf("plan = %+v / %v; calls=%d", out, err, calls)
			}
			result, err := svc.Start(t.Context(), input)
			if err != nil || result.Status != "triggered" || result.DeploymentID == "" || calls != 1 {
				t.Fatalf("start = %+v / %v; calls=%d", result, err, calls)
			}
			reloaded := NewManagerWithHistory(nil, path, nil)
			record, err := reloaded.Get(t.Context(), DeploymentIDInput{DeploymentID: result.DeploymentID})
			if err != nil || record.Deployment.Status != "triggered" || record.Deployment.Revision != "" || !strings.Contains(strings.Join(record.Deployment.Logs, " "), "Flow") {
				t.Fatalf("record = %+v / %v", record, err)
			}
		})
	}
}

func TestFlowNeverRetriesOrExposesUpstream(t *testing.T) {
	for _, tc := range []struct {
		name       string
		code       int
		body, want string
	}{
		{"business rejection", 200, `{"successful":false,"errorCode":"fake-secret"}`, "rejected"},
		{"redirect", 307, ``, "unknown"},
		{"missing success", 200, `{}`, "unknown"},
		{"server error", 503, `{"successful":true}`, "unknown"},
		{"timeout", 0, ``, "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			history := NewManager(nil)
			svc, err := NewFlowService(func(k string) string {
				switch k {
				case "PS_MCP_FLOW_PARTYSTAR_WEBHOOK_URL":
					return fakeFlowURL
				case "PS_MCP_FLOW_VERIFIED_TARGETS_JSON":
					return `{"partystar":[{"processes":["http"]}]}`
				}
				return ""
			}, flowTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				if tc.code == 0 {
					<-r.Context().Done()
					return nil, fmt.Errorf("%s: %w", fakeFlowURL, r.Context().Err())
				}
				return &http.Response{StatusCode: tc.code, Header: http.Header{"Location": []string{"https://example.invalid/"}}, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			}), history)
			if err != nil {
				t.Fatal(err)
			}
			ctx := t.Context()
			if tc.code == 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 20*time.Millisecond)
				defer cancel()
			}
			out, err := svc.Start(ctx, DeploymentInput{Service: "partystar", Processes: []string{"http"}})
			if err != nil || string(out.Status) != tc.want || calls != 1 || !strings.Contains(out.Message, "Flow") || strings.Contains(out.Message, "fake-secret") {
				t.Fatalf("got %+v / %v (%d calls)", out, err, calls)
			}
			logs, err := history.Logs(t.Context(), DeploymentIDInput{DeploymentID: out.DeploymentID})
			if err != nil || strings.Contains(strings.Join(logs.Lines, " "), "fake-secret") {
				t.Fatalf("logs = %+v / %v", logs, err)
			}
		})
	}
}
