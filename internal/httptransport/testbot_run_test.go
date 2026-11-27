package httptransport

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/olaola-chat/ps-devtools-mcp/internal/mcpserver"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testbot"
)

func TestTestBotRunAcceptsAllAuthenticatedTokens(t *testing.T) {
	run, err := testbot.NewDevMobileRun(http.DefaultClient, "99", []testbot.PreflightRange{{Prefix: "55501000", From: 1, To: 1}}, "582901", "")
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
	for _, token := range []string{"alice-secret", "bob-secret"} {
		if status, body := call(token, "get_testbot_run_report", "{}"); status != http.StatusOK || !strings.Contains(body, `"run_id"`) {
			t.Fatalf("report unavailable to valid token: %d %s", status, body)
		}
		if _, body := call(token, "create_testbot", `{"confirm_side_effect":false}`); !strings.Contains(body, "required to enroll") {
			t.Fatalf("unexpected enrollment result: %s", body)
		}
		if _, body := call(token, "call_testbot_request", `{"bot_id":"unused","method":"GET","path":"/go/ps/example","confirm_side_effect":false}`); !strings.Contains(body, "confirm_side_effect is required") {
			t.Fatalf("unexpected business request result: %s", body)
		}
	}
	for _, token := range []string{"", "invalid"} {
		if status, body := call(token, "get_testbot_run_report", "{}"); status != http.StatusUnauthorized || strings.Contains(body, "run_id") {
			t.Fatalf("unauthenticated report response: %d %s", status, body)
		}
	}
}
