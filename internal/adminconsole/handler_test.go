package adminconsole

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/olaola-chat/ps-devtools-mcp/internal/adminstore"
)

type publishStore struct {
	Store
	calls int
	err   error
}

func (s *publishStore) Publish(_ context.Context, actor string, base uint64, rows int) (adminstore.Version, error) {
	s.calls++
	if actor != "alice" || base != 4 || rows != 12 {
		return adminstore.Version{}, fmt.Errorf("unexpected publication input")
	}
	return adminstore.Version{ID: 5, MaxRows: rows}, s.err
}

func TestPublishUsesAuthenticatedIdentityAndReportsUncertainty(t *testing.T) {
	for _, tt := range []struct {
		name, input, expected string
		storeErr              error
		supported             bool
		status, calls         int
	}{
		{"publish", `{"base_version":4,"query_max_rows":12}`, `"id":5`, nil, true, 200, 1},
		{"conflict", `{"base_version":4,"query_max_rows":12}`, "version_conflict", adminstore.ErrConflict, true, 409, 1},
		{"unknown commit", `{"base_version":4,"query_max_rows":12}`, "commit_unknown_read_current", adminstore.ErrCommitUnknown, true, 503, 1},
		{"unavailable", `{"base_version":4,"query_max_rows":12}`, "storage_unavailable", fmt.Errorf("private storage error"), true, 503, 1},
		{"actor spoofing in body", `{"base_version":4,"query_max_rows":12,"actor":"bob"}`, "invalid_input", nil, true, 400, 0},
		{"base required", `{"query_max_rows":12}`, "invalid_input", nil, true, 400, 0},
		{"unsupported backend", `{"base_version":4,"query_max_rows":12}`, "backend_unsupported", nil, false, 409, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			const origin = "https://admin.example.invalid"
			store := &publishStore{err: tt.storeErr}
			handler, err := New(Options{Origin: origin, Store: store, Supported: tt.supported})
			if err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequest(http.MethodPost, "/api/config/publish", strings.NewReader(tt.input))
			r = r.WithContext(context.WithValue(r.Context(), unixConnKey{}, true))
			r.Header.Set(actorHeader, "alice")
			r.Header.Set(roleHeader, "admin")
			r.Header.Set("Origin", origin)
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set(csrfHeader, handler.csrfToken(identity{Actor: "alice", Role: "admin"}))
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != tt.status || !strings.Contains(w.Body.String(), tt.expected) || store.calls != tt.calls {
				t.Fatalf("status=%d body=%s store calls=%d", w.Code, w.Body, store.calls)
			}
			if strings.Contains(w.Body.String(), "private storage error") {
				t.Fatal("storage details exposed")
			}
		})
	}
}

func TestValidateExpandedSettings(t *testing.T) {
	const origin = "https://admin.example.invalid"
	handler, err := New(Options{Origin: origin, ToolNames: []string{"query_test_redis", "get_mcp_info"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		settings string
		status   int
		want     string
	}{
		{`{"redis_max_items":12,"disabled_tools":["query_test_redis","query_test_redis"],"testbot_ranges":[]}`,
			http.StatusOK, `"disabled_tools":["query_test_redis"],"testbot_ranges":[]`},
		{`{"disabled_tools":["get_mcp_info"]}`, http.StatusBadRequest, "invalid_input"},
		{`{"readonly_api_max_kb":4}`, http.StatusBadRequest, "invalid_input"},
	} {
		body := `{"query_max_rows":30,"settings":` + tc.settings + "}"
		r := httptest.NewRequest(http.MethodPost, "/api/config/validate", strings.NewReader(body))
		r = r.WithContext(context.WithValue(r.Context(), unixConnKey{}, true))
		r.Header.Set(actorHeader, "alice")
		r.Header.Set(roleHeader, "admin")
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set(csrfHeader, handler.csrfToken(identity{Actor: "alice", Role: "admin"}))
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.want) {
			t.Fatalf("status=%d body=%s", w.Code, w.Body)
		}
	}
}
