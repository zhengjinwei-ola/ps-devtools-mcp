package mcpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/olaola-chat/ps-devtools-mcp/internal/testbot"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testlab"
)

func connectLabTestClient(t *testing.T, services Services) *mcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverSession, err := New(services).Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { serverSession.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "lab-test", Version: "v1"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })
	return session
}

func TestLabMCPDiscoveryAndUnavailableStore(t *testing.T) {
	ctx := context.Background()
	mobile, err := testbot.NewDevMobileRun(http.DefaultClient, "99",
		[]testbot.PreflightRange{{Prefix: "55501000", From: 1, To: 1}}, "582901", "")
	if err != nil {
		t.Fatal(err)
	}
	services := Services{
		TestBotMobileRun: mobile, TestLabEnabled: true,
		TestBotPrincipal: func(context.Context) string { return "lab-test" },
	}
	session := connectLabTestClient(t, services)
	list, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	labNames := map[string]bool{
		"list_testbots": false, "save_testbot": false, "create_test_run": false,
		"list_test_runs": false, "update_test_run": false, "create_testbot": false,
		"call_testbot_request": false, "get_testbot_run_report": false,
	}
	for _, tool := range list.Tools {
		if _, ok := labNames[tool.Name]; !ok {
			continue
		}
		labNames[tool.Name] = true
		for _, schema := range []any{tool.InputSchema, tool.OutputSchema} {
			properties, ok := schema.(map[string]any)
			if !ok || properties["type"] != "object" {
				t.Fatalf("%s: expected object schema, got %#v", tool.Name, schema)
			}
		}
	}
	for name, seen := range labNames {
		if !seen {
			t.Errorf("missing %s", name)
		}
	}

	call := func(name string, arguments map[string]any) *mcp.CallToolResult {
		t.Helper()
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: arguments})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	report, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "get_testbot_run_report"})
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(report.StructuredContent)
	var oldReport runReportOutput
	if err != nil || report.IsError || json.Unmarshal(encoded, &oldReport) != nil || oldReport.Report.ID == "" || oldReport.Markdown == "" {
		t.Fatalf("legacy report: %s, %v", encoded, err)
	}
	for _, test := range []struct {
		name string
		tool string
		args map[string]any
		code string
	}{
		{"legacy enrollment fails closed", "create_testbot", map[string]any{"confirm_side_effect": true}, "store_unavailable"},
		{"new write fails closed", "create_test_run", map[string]any{"confirm_side_effect": true, "create_key": "00000000-0000-4000-8000-000000000001", "title": "local", "uids": []string{"1"}}, "store_unavailable"},
		{"empty run ID cannot downgrade", "get_testbot_run_report", map[string]any{"run_id": ""}, "invalid_arguments"},
		{"null run ID cannot downgrade", "get_testbot_run_report", map[string]any{"run_id": nil}, "invalid_arguments"},
		{"argument error omits password", "create_testbot", map[string]any{"password": "canary-secret", "confirm_side_effect": "true"}, "invalid_arguments"},
	} {
		t.Run(test.name, func(t *testing.T) {
			res := call(test.tool, test.args)
			body, err := json.Marshal(res)
			if err != nil || !res.IsError || !strings.Contains(string(body), test.code) || strings.Contains(string(body), "canary-secret") {
				t.Fatalf("expected safe %s, got %s, %v", test.code, body, err)
			}
		})
	}
}

func TestLabMCPToolsAreMobileAndFeatureScoped(t *testing.T) {
	ctx := context.Background()
	mobile, err := testbot.NewDevMobileRun(http.DefaultClient, "99",
		[]testbot.PreflightRange{{Prefix: "55501000", From: 1, To: 1}}, "582901", "")
	if err != nil {
		t.Fatal(err)
	}
	principal := func(context.Context) string { return "lab-test" }
	for _, services := range []Services{
		{TestBotMobileRun: mobile, TestBotPrincipal: principal},
		{TestLabEnabled: true, TestBotPrincipal: principal},
		{TestLabEnabled: true, TestBotMobileRun: mobile},
	} {
		session := connectLabTestClient(t, services)
		list, err := session.ListTools(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, tool := range list.Tools {
			if tool.Name == "list_testbots" {
				t.Fatal("Lab tools registered outside the enabled authenticated mobile setup")
			}
			if tool.Name == "call_testbot_request" {
				schema, err := json.Marshal(tool.InputSchema)
				if err != nil || strings.Contains(string(schema), `"run_id"`) {
					t.Fatalf("legacy App request advertised Lab arguments: %s, %v", schema, err)
				}
			}
		}
	}
}

func TestLabMCPDiscoveryAndHotAdmission(t *testing.T) {
	ctx := context.Background()
	mobile, err := testbot.NewDevMobileRun(http.DefaultClient, "99",
		[]testbot.PreflightRange{{Prefix: "55501000", From: 1, To: 1}}, "582901", "")
	if err != nil {
		t.Fatal(err)
	}
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store := testlab.NewStore(db)
	store.SetPolicy(testlab.Policy{})
	session := connectLabTestClient(t, Services{
		TestBotMobileRun: mobile, TestLab: store,
		TestBotPrincipal: func(context.Context) string { return "lab-test" },
	})
	list, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var discovered bool
	for _, tool := range list.Tools {
		discovered = discovered || tool.Name == "create_test_run"
	}
	if !discovered {
		t.Fatal("create_test_run disappeared while disabled")
	}
	call := func() *mcp.CallToolResult {
		t.Helper()
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "create_test_run", Arguments: map[string]any{
			"confirm_side_effect": true, "create_key": "00000000-0000-4000-8000-000000000001",
			"title": "local", "uids": []string{"1"},
		}})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	assertCode := func(code string) {
		t.Helper()
		res := call()
		body, err := json.Marshal(res)
		if err != nil || !res.IsError || !strings.Contains(string(body), code) {
			t.Fatalf("want %s, got %s, %v", code, body, err)
		}
	}
	assertCode("store_unavailable")
	store.SetPolicy(testlab.Policy{Enabled: true, Concurrency: 1})
	mock.ExpectBegin()
	mock.ExpectQuery("SELECT run_id,title,actors,status,budget,created_at,touched_at FROM ps_devtools_lab_run").
		WillReturnRows(sqlmock.NewRows([]string{"run_id", "title", "actors", "status", "budget", "created_at", "touched_at"}))
	mock.ExpectQuery("SELECT COUNT").WillReturnRows(sqlmock.NewRows([]string{"active"}).AddRow(1))
	mock.ExpectRollback()
	assertCode("rate_limited")
	store.SetPolicy(testlab.Policy{})
	assertCode("store_unavailable")
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
