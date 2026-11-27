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

func TestTestBotRunRequiresOwner(t *testing.T) {
	run, err := testbot.NewDevRun(http.DefaultClient, "99", []string{"5550100001"}, "582901")
	if err != nil {
		t.Fatal(err)
	}
	server := mcpserver.New(mcpserver.Services{TestBotRun: run, TestBotOwner: "alice", TestBotPrincipal: Principal})
	handler := NewHandler(server, map[string]string{"alice": "alice-secret", "bob": "bob-secret"}, 1, nil)
	call := func(token, tool, args string) string {
		body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, tool, args)
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		return res.Body.String()
	}
	if body := call("alice-secret", "get_testbot_run_report", "{}"); !strings.Contains(body, `"structuredContent"`) || !strings.Contains(body, `"run_id"`) {
		t.Fatalf("owner report unavailable: %s", body)
	}
	if body := call("bob-secret", "get_testbot_run_report", "{}"); !strings.Contains(body, "not available to this caller") || strings.Contains(body, "run_id") {
		t.Fatalf("non-owner authorization result: %s", body)
	}
	if body := call("alice-secret", "create_testbot", `{"confirm_side_effect":false}`); !strings.Contains(body, "required to enroll") {
		t.Fatalf("unexpected enrollment result: %s", body)
	}
}
