package httptransport

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/olaola-chat/ps-devtools-mcp/internal/mcpserver"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testbot"
)

type preflightRoundTrip func(*http.Request) (*http.Response, error)

func (f preflightRoundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestCandidatePreflightTool(t *testing.T) {
	const fixture = "5550100001"
	calls := 0
	p, err := testbot.NewDevPreflight(&http.Client{Transport: preflightRoundTrip(func(r *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"success":true,"data":{"exist":false,"allow_sign_up":true}}`))}, nil
	})}, "99", []testbot.PreflightRange{{Prefix: "55501000", From: 0, To: 2}})
	if err != nil {
		t.Fatal(err)
	}
	invoke := func(handler http.Handler, token, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if strings.Contains(res.Body.String(), fixture) {
			t.Fatal("MCP response leaked a phone number")
		}
		return res
	}
	tokens := map[string]string{"alice": "alice-secret", "bob": "bob-secret"}
	handler := NewHandler(mcpserver.New(mcpserver.Services{TestBotPreflight: p, TestBotPrincipal: Principal}), tokens, 1, nil)
	const call = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"preflight_testbot_candidates","arguments":{"area":"99","numbers":["` + fixture + `"]}}}`
	for _, token := range []string{"", "invalid"} {
		if res := invoke(handler, token, call); res.Code != http.StatusUnauthorized {
			t.Fatalf("expected unauthorized, got %d", res.Code)
		}
	}
	if calls != 0 {
		t.Fatal("unauthorized call reached transport")
	}
	for _, token := range tokens {
		res := invoke(handler, token, call)
		if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"status":"candidate"`) {
			t.Fatalf("preflight unavailable to valid token: %d %s", res.Code, res.Body)
		}
	}
	for _, malformed := range []string{
		strings.Replace(call, `"`+fixture+`"`, fixture, 1),
		strings.Replace(call, `"area":"99"`, `"area":{"`+fixture+`":true}`, 1),
		strings.Replace(call, `"area":"99"`, `"area":"99","`+fixture+`":true`, 1),
	} {
		res := invoke(handler, tokens["alice"], malformed)
		if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"isError":true`) {
			t.Fatal("malformed arguments must return a sanitized tool error")
		}
	}
	brokenEnvelope := strings.Replace(call, `"name":"preflight_testbot_candidates"`, `"name":false`, 1)
	for _, malformed := range []string{brokenEnvelope, `[` + call + `,` + brokenEnvelope + `]`} {
		res := invoke(handler, tokens["alice"], malformed)
		if res.Code != http.StatusBadRequest {
			t.Fatal("malformed tool envelope must be rejected at the HTTP boundary")
		}
	}
	const outside = "5550100003"
	mixed := strings.Replace(call, `"`+fixture+`"]`, `"`+fixture+`","`+outside+`"]`, 1)
	if res := invoke(handler, tokens["alice"], mixed); res.Code != http.StatusOK ||
		!strings.Contains(res.Body.String(), `"isError":true`) || strings.Contains(res.Body.String(), outside) {
		t.Fatal("authenticated mixed batch must fail without exposing an out-of-range number")
	}
	const list = `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`
	if res := invoke(handler, tokens["alice"], list); !strings.Contains(res.Body.String(), `"name":"preflight_testbot_candidates"`) || strings.Contains(res.Body.String(), `"name":"create_testbot"`) {
		t.Fatal("preflight must be discoverable without enabling enrollment")
	}
	disabled := NewHandler(mcpserver.New(mcpserver.Services{TestBotPrincipal: Principal}), tokens, 1, nil)
	if res := invoke(disabled, tokens["alice"], list); strings.Contains(res.Body.String(), `"name":"preflight_testbot_candidates"`) {
		t.Fatal("preflight unexpectedly discoverable without reserved scope")
	}
	if calls != len(tokens) {
		t.Fatalf("expected one lookup per authenticated call, got %d", calls)
	}
}
