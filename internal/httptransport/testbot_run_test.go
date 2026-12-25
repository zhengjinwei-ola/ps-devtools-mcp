package httptransport

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/olaola-chat/ps-devtools-mcp/internal/mcpserver"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testbot"
)

func TestTestBotRunAcceptsAllAuthenticatedTokens(t *testing.T) {
	client := &http.Client{Transport: preflightRoundTrip(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path != "/account/passwordLogin" {
			t.Fatalf("unexpected upstream path: %s", req.URL.Path)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"success":true,"data":{"uid":42,"token":"fixture-token"}}`))}, nil
	})}
	run, err := testbot.NewDevMobileRun(client, "99", []testbot.PreflightRange{{Prefix: "55501000", From: 1, To: 1}}, "582901", "")
	if err != nil {
		t.Fatal(err)
	}
	server := mcpserver.New(mcpserver.Services{TestBotMobileRun: run, TestBotPrincipal: Principal})
	handler := NewHandler(server, map[string]string{"alice": "alice-secret", "bob": "bob-secret"}, 1, nil)
	call := func(token, tool, args string) (int, string) {
		body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, tool, args)
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		return res.Code, res.Body.String()
	}
	if _, body := call("alice-secret", "create_testbot", `{"mobile":"5550100001","mode":"login","password":"fixture-password","confirm_side_effect":true}`); !strings.Contains(body, `"bot-001"`) {
		t.Fatalf("authorized enrollment failed: %s", body)
	}
	for _, token := range []string{"alice-secret", "bob-secret"} {
		if status, body := call(token, "get_testbot_run_report", "{}"); status != http.StatusOK || !strings.Contains(body, `"run_id"`) {
			t.Fatalf("report unavailable to valid token: %d %s", status, body)
		}
		if _, body := call(token, "create_testbot", `{"confirm_side_effect":false}`); !strings.Contains(body, "required to enroll") {
			t.Fatalf("unexpected enrollment result: %s", body)
		}
		if _, body := call(token, "call_testbot_request", `{"bot_id":"bot-001","method":"GET","path":"/go/ps/example","confirm_side_effect":false}`); !strings.Contains(body, "confirm_side_effect is required") {
			t.Fatalf("unexpected business request result: %s", body)
		}
	}
	for _, token := range []string{"", "invalid"} {
		if status, body := call(token, "get_testbot_run_report", "{}"); status != http.StatusUnauthorized || strings.Contains(body, "run_id") {
			t.Fatalf("unauthenticated report response: %d %s", status, body)
		}
	}
}

func TestLabDiscoveryAndLegacyReportOverHTTP(t *testing.T) {
	mobile, err := testbot.NewDevMobileRun(http.DefaultClient, "99",
		[]testbot.PreflightRange{{Prefix: "55501000", From: 1, To: 1}}, "582901", "")
	if err != nil {
		t.Fatal(err)
	}
	server := mcpserver.New(mcpserver.Services{
		TestBotMobileRun: mobile, TestBotPrincipal: Principal, TestLabEnabled: true,
	})
	handler := NewHandler(server, map[string]string{"alice": "alice-secret", "bob": "bob-secret"}, 1, nil)
	call := func(token, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		return res
	}
	for _, token := range []string{"alice-secret", "bob-secret"} {
		list := call(token, `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)
		if list.Code != http.StatusOK || !strings.Contains(list.Body.String(), `"name":"create_test_run"`) {
			t.Fatalf("Lab discovery: %d %s", list.Code, list.Body.String())
		}
		report := call(token, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"get_testbot_run_report"}}`)
		if report.Code != http.StatusOK || !strings.Contains(report.Body.String(), `"structuredContent":{"report":`) {
			t.Fatalf("legacy report: %d %s", report.Code, report.Body.String())
		}
	}
	revoked := call("revoked-token", `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"list_testbots"}}`)
	if revoked.Code != http.StatusUnauthorized {
		t.Fatalf("revoked identity response: %d %s", revoked.Code, revoked.Body.String())
	}
}
