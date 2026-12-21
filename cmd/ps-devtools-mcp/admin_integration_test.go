package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/olaola-chat/ps-devtools-mcp/internal/adminstore"
	"github.com/olaola-chat/ps-devtools-mcp/internal/runtimeconfig"
)

type fixtureBearer struct{ transport http.RoundTripper }

func (b fixtureBearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer fixture-mcp")
	return b.transport.RoundTrip(r)
}

func TestLocalAdminMCP(t *testing.T) {
	binary := os.Getenv("PS_DEVTOOLS_LOCAL_BINARY")
	if binary == "" {
		t.Skip("run with scripts/test-admin-local.sh")
	}
	dsn := os.Getenv("PS_DEVTOOLS_LOCAL_MYSQL_APP_DSN")
	mysqlCfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		t.Fatal(err)
	}
	host, port, err := net.SplitHostPort(mysqlCfg.Addr)
	if err != nil || host != "127.0.0.1" || port == "3306" || mysqlCfg.Net != "tcp" || mysqlCfg.User != "ps_devtools_app" {
		t.Fatal("expected isolated local fixture")
	}
	rootDSN := os.Getenv("PS_DEVTOOLS_LOCAL_MYSQL_ROOT_DSN")
	rootCfg, err := mysql.ParseDSN(rootDSN)
	if err != nil || rootCfg.Net != "tcp" || rootCfg.Addr != mysqlCfg.Addr || rootCfg.User != "root" {
		t.Fatal("expected root on the same isolated local fixture")
	}
	root, err := openAdminDB(rootDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	var marker int
	if err := root.QueryRowContext(ctx, "SELECT id FROM ps_devtools_local_fixture.marker").Scan(&marker); err != nil || marker != 1 {
		t.Fatalf("disposable fixture marker missing: %v", err)
	}
	reserved, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := reserved.Addr().String()
	reserved.Close()
	dir, err := os.MkdirTemp("/tmp", "psdt-test.")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "admin.sock")
	// Exercise service startup with a socket entry left by an earlier unclean exit.
	stale, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	stale.SetUnlinkOnClose(false)
	if err := stale.Close(); err != nil {
		t.Fatal(err)
	}
	const origin = "https://admin.example.invalid"
	settingsPath := filepath.Join(dir, "admin-console.json")
	settings, err := json.Marshal(adminSettings{Socket: socket, Origin: origin, MySQLDSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settingsPath, settings, 0600); err != nil {
		t.Fatal(err)
	}
	logFile, err := os.Create(filepath.Join(dir, "server.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer logFile.Close()
	cmd := exec.CommandContext(ctx, binary, "--transport", "http")
	cmd.Env = []string{
		"PS_MCP_LISTEN_ADDR=" + addr, "PS_MCP_AUTH_TOKEN=fixture-mcp",
		"PS_TEST_DB_HOST=127.0.0.1", "PS_TEST_DB_PORT=" + port,
		"PS_TEST_DB_USER=fixture_reader", "PS_TEST_DB_PASSWORD=fixture-reader",
		"PS_DEVTOOLS_ADMIN_CONFIG=" + settingsPath,
	}
	cmd.Stdout, cmd.Stderr = logFile, logFile
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Signal(os.Interrupt)
		_ = cmd.Wait()
		if t.Failed() {
			logs, _ := os.ReadFile(logFile.Name())
			t.Logf("local server output:\n%s", logs)
		}
	}()
	adminTransport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	admin := &http.Client{Transport: adminTransport, Timeout: 6 * time.Second}
	defer adminTransport.CloseIdleConnections()
	var csrf string
	request := func(method, path, body string, out any) error {
		// The proxy terminates HTTPS; its upstream connection is HTTP over the Unix socket.
		req, err := http.NewRequestWithContext(ctx, method, "http://admin.example.invalid"+path, strings.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("X-Devtools-Admin-Actor", "fixture-admin")
		req.Header.Set("X-Devtools-Admin-Role", "admin")
		if method == http.MethodPost {
			req.Header.Set("Origin", origin)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Devtools-CSRF", csrf)
		}
		res, err := admin.Do(req)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			return fmt.Errorf("%s %s: %s", method, path, res.Status)
		}
		return json.NewDecoder(res.Body).Decode(out)
	}
	wait := func(label string, fn func() bool) {
		t.Helper()
		until := time.Now().Add(8 * time.Second)
		for !fn() {
			if time.Now().After(until) || ctx.Err() != nil {
				t.Fatalf("timeout waiting for %s", label)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	wait("admin session", func() bool {
		var session struct {
			CSRF string `json:"csrf_token"`
		}
		if request(http.MethodGet, "/api/session", "", &session) != nil {
			return false
		}
		csrf = session.CSRF
		return csrf != ""
	})
	tcpTransport := &http.Transport{}
	defer tcpTransport.CloseIdleConnections()
	tcp := &http.Client{Transport: fixtureBearer{tcpTransport}, Timeout: 5 * time.Second}
	endpoint := "http://" + addr
	wait("MCP HTTP health", func() bool {
		res, err := tcp.Get(endpoint + "/healthz")
		if err != nil {
			return false
		}
		defer res.Body.Close()
		return res.StatusCode == http.StatusOK
	})
	for _, path := range []string{"/api/session", "/api/config/current"} {
		res, err := tcp.Get(endpoint + path)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusNotFound {
			t.Fatalf("MCP TCP exposed %s: %s", path, res.Status)
		}
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "local-fixture", Version: "1"}, nil).Connect(ctx,
		&mcp.StreamableClientTransport{Endpoint: endpoint + "/mcp", HTTPClient: tcp, DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	const statement = "SELECT id FROM fixture_data ORDER BY id LIMIT 2"
	query := func(wantError bool) {
		t.Helper()
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "query_test_db",
			Arguments: map[string]any{"engine": 1, "statement": statement}})
		if err != nil || result == nil || result.IsError != wantError {
			t.Fatalf("query: result=%+v err=%v", result, err)
		}
		raw, _ := json.Marshal(result)
		expected := `"row_count":2`
		if wantError {
			expected = "exceeds 1 rows"
		}
		if !strings.Contains(string(raw), expected) {
			t.Fatalf("response lacks %q: %s", expected, raw)
		}
	}
	publish := func(path, body string) adminstore.Version {
		t.Helper()
		var version adminstore.Version
		if err := request(http.MethodPost, "/api/config/"+path, body, &version); err != nil || version.ID == 0 {
			t.Fatalf("%s: version=%+v err=%v", path, version, err)
		}
		wait(fmt.Sprintf("effective version %d", version.ID), func() bool {
			var current struct {
				Published *adminstore.Version
				Effective runtimeconfig.Status
			}
			return request(http.MethodGet, "/api/config/current", "", &current) == nil && current.Published != nil &&
				current.Published.ID == version.ID && current.Effective.Snapshot.Version == version.ID &&
				current.Effective.Snapshot.MaxRows == version.MaxRows
		})
		return version
	}
	audited := func(version uint64, outcome string) {
		t.Helper()
		wait(fmt.Sprintf("audit %d %s", version, outcome), func() bool {
			var calls adminstore.Page[adminstore.Call]
			if request(http.MethodGet, "/api/calls?tool=query_test_db&actor=legacy", "", &calls) != nil {
				return false
			}
			for _, call := range calls.Items {
				if call.ConfigVersion == version && call.Outcome == outcome && len(call.RequestID) == 32 {
					return true
				}
			}
			return false
		})
	}
	baseline := publish("publish", `{"base_version":0,"query_max_rows":500}`)
	query(false)
	tight := publish("publish", fmt.Sprintf(`{"base_version":%d,"query_max_rows":1}`, baseline.ID))
	query(true)
	audited(tight.ID, "tool_error")
	restored := publish("rollback", fmt.Sprintf(`{"base_version":%d,"source_version":%d}`, tight.ID, baseline.ID))
	query(false)
	audited(restored.ID, "success")
	disabled := publish("publish", fmt.Sprintf(`{"base_version":%d,"query_max_rows":500,"settings":{"disabled_tools":["query_test_db"]}}`, restored.ID))
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "query_test_db",
		Arguments: map[string]any{"engine": 1, "statement": statement}})
	if err != nil || result == nil || !result.IsError {
		t.Fatal("disabled tool did not return a maintenance error")
	}
	audited(disabled.ID, "disabled")
	restored = publish("rollback", fmt.Sprintf(`{"base_version":%d,"source_version":%d}`, disabled.ID, restored.ID))
	query(false)
	audited(restored.ID, "success")

	_, err = root.ExecContext(ctx, `CREATE TRIGGER force_call_audit_failure BEFORE INSERT ON ps_devtools_mcp_calls
		FOR EACH ROW SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = 'local fixture failure'`)
	if err != nil {
		t.Fatal(err)
	}
	query(false)
	wait("audit store failure count", func() bool {
		var overview struct {
			Stats struct {
				WriteFailed uint64 `json:"write_failed"`
			} `json:"audit_stats"`
		}
		if request(http.MethodGet, "/api/overview", "", &overview) != nil {
			return false
		}
		return overview.Stats.WriteFailed > 0
	})
}
