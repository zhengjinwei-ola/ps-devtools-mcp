package httptransport

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/olaola-chat/ps-devtools-mcp/internal/adminaudit"
	"github.com/olaola-chat/ps-devtools-mcp/internal/adminstore"
	"github.com/olaola-chat/ps-devtools-mcp/internal/mcpinfo"
	"github.com/olaola-chat/ps-devtools-mcp/internal/mcpserver"
	"github.com/olaola-chat/ps-devtools-mcp/internal/runtimeconfig"
)

type auditStore struct{ calls chan adminstore.Call }

func (s auditStore) InsertCall(ctx context.Context, call adminstore.Call) error {
	select {
	case s.calls <- call:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (auditStore) PruneCalls(context.Context, time.Time) (int64, error) { return 0, nil }

func TestCallAuditDispatchAndPrivacy(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	store := auditStore{calls: make(chan adminstore.Call, 20)}
	audit := adminaudit.New(store, nil)
	defer audit.Close(ctx)
	server := mcpserver.New(mcpserver.Services{
		Audit: audit, AuditPrincipal: Principal,
		Snapshot: func() runtimeconfig.Snapshot {
			return runtimeconfig.Snapshot{Version: 42, MaxRows: 3, Settings: runtimeconfig.Settings{
				DisabledTools: []string{"query_test_redis"},
			}}
		},
		MCPInfo: mcpinfo.NewService(mcpserver.Version, "fixture_revision", "http", "fixture_address"),
	})
	handler := NewHandler(server, map[string]string{"fixture_actor": "fixture_token"}, 1, nil)

	request := func(token, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("X-Fixture", "fixture_header")
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)
		return recorder
	}

	seenIDs := make(map[string]bool)
	for _, tc := range []struct {
		name, args, tool, outcome, response string
	}{
		{"get_mcp_info", `{}`, "get_mcp_info", "success", "fixture_revision"},
		{"query_test_redis", `{"command":"GET fixture"}`, "query_test_redis", "disabled", "temporarily unavailable for maintenance"},
		{"cancel_test_deployment", `{"deployment_id":"fixture_arg"}`, "cancel_test_deployment", "tool_error", "retired"},
		{"get_mcp_info", `"fixture_argument"`, "get_mcp_info", "protocol_error", "isError"},
		{"plan_test_deployment", `{"service":null}`, "plan_test_deployment", "protocol_error", "invalid Flow deployment arguments"},
		{"preflight_testbot_candidates", `{}`, "unknown", "protocol_error", "unknown tool"},
		{"fixture_unknown_tool", `{}`, "unknown", "protocol_error", "unknown tool"},
	} {
		body := fmt.Sprintf(`{"jsonrpc":"2.0","id":"fixture_id","method":"tools/call","params":{"name":%q,"arguments":%s}}`, tc.name, tc.args)
		res := request("fixture_token", body)
		if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), tc.response) {
			t.Fatalf("%s response: %d %s", tc.name, res.Code, res.Body.String())
		}
		select {
		case call := <-store.calls:
			id, err := hex.DecodeString(call.RequestID)
			if err != nil || len(id) != 16 || seenIDs[call.RequestID] || call.StartedAt.IsZero() ||
				call.Tool != tc.tool || call.Outcome != tc.outcome || call.Actor != "fixture_actor" || call.ConfigVersion != 42 {
				t.Fatalf("%s audit call: %+v", tc.name, call)
			}
			seenIDs[call.RequestID] = true
			encoded, err := json.Marshal(call)
			if err != nil {
				t.Fatal(err)
			}
			for _, secret := range []string{"fixture_arg", "fixture_header", "fixture_token", "fixture_id", "fixture_unknown_tool", "fixture_address", "fixture_revision", "retired"} {
				if strings.Contains(string(encoded), secret) {
					t.Fatalf("audit retained %q: %s", secret, encoded)
				}
			}
		case <-ctx.Done():
			t.Fatalf("missing audit for %s: %v", tc.name, ctx.Err())
		}
	}

	valid := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_mcp_info"}}`
	if res := request("invalid", valid); res.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status: %d", res.Code)
	}
	request("fixture_token", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":false}`)
	request("fixture_token", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if err := audit.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if len(store.calls) != 0 || audit.Stats().Written != uint64(len(seenIDs)) {
		t.Fatalf("unexpected calls outside authenticated tools/call dispatch: %+v", audit.Stats())
	}
}

func TestCallAuditExcludesStdio(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestStdioCallAuditSubprocess$")
	cmd.Env = append(os.Environ(), "PS_MCP_AUDIT_STDIO_TEST=1")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	client := mcp.NewClient(&mcp.Implementation{Name: "audit-test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "get_mcp_info"})
	if err != nil || res.IsError {
		t.Fatalf("stdio call: %v %v", res, err)
	}
	if err := session.Close(); err != nil {
		t.Fatalf("stdio close: %v (%s)", err, stderr.String())
	}
	if stderr.String() != "audit written=0\n" {
		t.Fatalf("stdio audit stats: %s", stderr.String())
	}
}

func TestStdioCallAuditSubprocess(t *testing.T) {
	if os.Getenv("PS_MCP_AUDIT_STDIO_TEST") != "1" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	store := auditStore{calls: make(chan adminstore.Call, 1)}
	audit := adminaudit.New(store, nil)
	server := mcpserver.New(mcpserver.Services{
		Audit: audit, AuditPrincipal: Principal,
		MCPInfo: mcpinfo.NewService(mcpserver.Version, "fixture_revision", "stdio", ""),
	})
	if err := server.Run(ctx, &mcp.StdioTransport{}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := audit.Close(ctx); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Fprintf(os.Stderr, "audit written=%d\n", audit.Stats().Written)
	os.Exit(0)
}
