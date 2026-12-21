package adminconsole

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAdminAuthorization(t *testing.T) {
	h, err := New(Options{Origin: "https://admin.example.invalid"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, method, actor, role, auth, origin, csrf string
		trusted                                       bool
		want                                          int
	}{
		{name: "tcp header spoofing", method: "GET", actor: "alice", role: "admin", want: 403},
		{name: "missing identity", method: "GET", role: "admin", trusted: true, want: 401},
		{name: "missing role", method: "GET", actor: "alice", trusted: true, want: 403},
		{name: "duplicate identity", method: "GET", actor: "alice,bob", role: "admin", trusted: true, want: 401},
		{name: "MCP bearer rejected", method: "GET", actor: "alice", role: "admin", auth: "Bearer MCP-TEST", trusted: true, want: 401},
		{name: "viewer read", method: "GET", actor: "alice", role: "viewer", trusted: true, want: 200},
		{name: "viewer cannot validate", method: "POST", actor: "alice", role: "viewer", trusted: true, want: 403},
		{name: "origin required", method: "POST", actor: "alice", role: "admin", trusted: true, want: 403},
		{name: "foreign origin rejected", method: "POST", actor: "alice", role: "admin", origin: "https://foreign.example.invalid", trusted: true, want: 403},
		{name: "CSRF required", method: "POST", actor: "alice", role: "admin", origin: "https://admin.example.invalid", trusted: true, want: 403},
		{name: "CSRF bound to identity", method: "POST", actor: "bob", role: "admin", origin: "https://admin.example.invalid", csrf: "alice", trusted: true, want: 403},
		{name: "admin validates", method: "POST", actor: "alice", role: "admin", origin: "https://admin.example.invalid", csrf: "alice", trusted: true, want: 200},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := "/api/session"
			if tt.method == "POST" {
				path = "/api/config/validate"
			}
			r := httptest.NewRequest(tt.method, path, strings.NewReader(`{"query_max_rows":25}`))
			r.Header.Set(actorHeader, tt.actor)
			r.Header.Set(roleHeader, tt.role)
			r.Header.Set("Origin", tt.origin)
			if tt.auth != "" {
				r.Header.Set("Authorization", tt.auth)
			}
			r.Header.Set("Content-Type", "application/json")
			if tt.trusted {
				r = r.WithContext(context.WithValue(r.Context(), unixConnKey{}, true))
			}
			if tt.csrf != "" {
				session := httptest.NewRequest("GET", "/api/session", nil)
				session.Header.Set(actorHeader, tt.csrf)
				session.Header.Set(roleHeader, "admin")
				session = session.WithContext(context.WithValue(session.Context(), unixConnKey{}, true))
				w := httptest.NewRecorder()
				h.ServeHTTP(w, session)
				var data struct {
					CSRF string `json:"csrf_token"`
				}
				if err := json.Unmarshal(w.Body.Bytes(), &data); err != nil || data.CSRF == "" {
					t.Fatalf("session status=%d body=%s parse=%v", w.Code, w.Body, err)
				}
				r.Header.Set(csrfHeader, data.CSRF)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tt.want {
				t.Fatalf("status=%d body=%s, want %d", w.Code, w.Body, tt.want)
			}
			if w.Header().Get("Access-Control-Allow-Origin") != "" {
				t.Fatal("management endpoint unexpectedly enabled CORS")
			}
		})
	}
}

func TestLocalAuthRequiresSeparateToken(t *testing.T) {
	h, err := New(Options{Origin: "http://localhost:8091", LocalToken: "local-test-fixture-token"})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "/api/session", nil)
	r = r.WithContext(context.WithValue(r.Context(), unixConnKey{}, true))
	r.Header.Set(actorHeader, "admin")
	r.Header.Set(roleHeader, "admin")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("proxy headers in local mode returned %d", w.Code)
	}
	r.Header.Del(actorHeader)
	r.Header.Del(roleHeader)
	r.Header.Set(localTokenHeader, "local-test-fixture-token")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "local-test-admin") {
		t.Fatalf("local auth status=%d body=%s", w.Code, w.Body)
	}
}

func TestUnixListenerRejectsUnsafeDirectoryAndExistingFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "admin.sock")
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	if listener, err := ListenUnix(path); err == nil {
		listener.Close()
		t.Fatal("insecure directory accepted")
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("preserve"), 0o600); err != nil {
		t.Fatal(err)
	}
	if listener, err := ListenUnix(path); err == nil {
		listener.Close()
		t.Fatal("occupied socket path accepted")
	}
	actual, err := os.ReadFile(path)
	if err != nil || string(actual) != "preserve" {
		t.Fatalf("occupied path altered: data=%q err=%v", actual, err)
	}
}

func TestUnixListenerRecoversStaleSocket(t *testing.T) {
	path := filepath.Join(shortSocketDir(t), "admin.sock")
	old, err := ListenUnix(path)
	if err != nil {
		t.Fatal(err)
	}
	old.SetUnlinkOnClose(false) // Model an unclean process exit.
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	listener, err := ListenUnix(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	conn, err := net.DialTimeout("unix", path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
}

func TestUnixListenerPreservesLiveSocketAndSymlink(t *testing.T) {
	dir := shortSocketDir(t)
	path := filepath.Join(dir, "admin.sock")
	live, err := ListenUnix(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = live.Close() })
	alias := filepath.Join(dir, "alias.sock")
	if err := os.Symlink(path, alias); err != nil {
		t.Fatal(err)
	}
	for _, occupied := range []string{path, alias} {
		if other, err := ListenUnix(occupied); err == nil {
			_ = other.Close()
			t.Fatalf("replaced occupied path %s", occupied)
		}
	}
	if target, err := os.Readlink(alias); err != nil || target != path {
		t.Fatalf("symlink changed: target=%q err=%v", target, err)
	}
	conn, err := net.DialTimeout("unix", path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
}

func shortSocketDir(t *testing.T) string {
	t.Helper()
	// Darwin's Unix socket path limit can be shorter than t.TempDir().
	dir, err := os.MkdirTemp("/tmp", "psda-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}
