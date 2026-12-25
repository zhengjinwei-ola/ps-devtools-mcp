package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/olaola-chat/ps-devtools-mcp/internal/adminaudit"
	"github.com/olaola-chat/ps-devtools-mcp/internal/mcpinfo"
	"github.com/olaola-chat/ps-devtools-mcp/internal/processlogs"
	"github.com/olaola-chat/ps-devtools-mcp/internal/redisinspect"
	"github.com/olaola-chat/ps-devtools-mcp/internal/runtimeconfig"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testapi"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testbot"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testdb"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testdeploy"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testlab"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testlogs"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testredis"
	"github.com/olaola-chat/ps-devtools-mcp/internal/usersnapshot"
)

const (
	Name    = "ps-devtools"
	Version = "v0.4.0"
)

type queryService interface {
	Query(ctx context.Context, input testdb.QueryInput) (testdb.QueryOutput, error)
	ExecDDL(ctx context.Context, input testdb.ExecDDLInput) (testdb.ExecDDLOutput, error)
}

type redisQueryService interface {
	Query(ctx context.Context, input testredis.QueryInput) (testredis.QueryOutput, error)
}

type userSnapshotService interface {
	Get(context.Context, usersnapshot.GetInput) (usersnapshot.GetOutput, error)
}

type redisInspectorService interface {
	Inspect(context.Context, redisinspect.InspectInput) (redisinspect.InspectOutput, error)
}

type readOnlyAPIService interface {
	Call(context.Context, testapi.CallInput) (testapi.CallOutput, error)
}

type testBotService interface {
	List(context.Context, testbot.ListInput) (testbot.ListOutput, error)
	Call(context.Context, testbot.CallInput) (testbot.CallOutput, error)
}

type testLogService interface {
	ListSources(context.Context, testlogs.ListSourcesInput) (testlogs.ListSourcesOutput, error)
	Search(context.Context, testlogs.SearchInput) (testlogs.SearchOutput, error)
	Trace(context.Context, testlogs.TraceInput) (testlogs.TraceOutput, error)
	ListRuntimeSources(context.Context, testlogs.ListRuntimeSourcesInput) (testlogs.ListRuntimeSourcesOutput, error)
	GetRuntime(context.Context, testlogs.GetRuntimeInput) (testlogs.GetRuntimeOutput, error)
}

type testDeployService interface {
	Status(context.Context, testdeploy.ProcessActionInput) (testdeploy.ProcessStatusOutput, error)
	Restart(context.Context, testdeploy.ProcessActionInput) (testdeploy.RestartProcessesOutput, error)
}

type testDeploymentJobService interface {
	Get(context.Context, testdeploy.DeploymentIDInput) (testdeploy.DeploymentStatusOutput, error)
	Logs(context.Context, testdeploy.DeploymentIDInput) (testdeploy.DeploymentLogsOutput, error)
	Recent(context.Context, testdeploy.RecentDeploymentsInput) (testdeploy.RecentDeploymentsOutput, error)
}

type mcpInfoService interface {
	Get(context.Context, mcpinfo.Input) (mcpinfo.Info, error)
}

type processLogService interface {
	Tail(context.Context, processlogs.TailInput) (processlogs.TailOutput, error)
	List(context.Context, processlogs.ListInput) (processlogs.ListOutput, error)
}

type Services struct {
	Audit          *adminaudit.Queue
	AuditPrincipal func(context.Context) string
	Snapshot       func() runtimeconfig.Snapshot

	TestBotRun       *testbot.Run
	TestBotMobileRun *testbot.MobileRun
	TestLab          *testlab.Store
	TestLabEnabled   bool
	TestLabReady     func() bool
	TestBotPreflight *testbot.DevPreflight

	TestBotPrincipal func(context.Context) string
	DB               queryService
	Redis            redisQueryService
	UserSnapshot     userSnapshotService
	RedisInspector   redisInspectorService
	ReadOnlyAPI      readOnlyAPIService
	TestBot          testBotService
	TestLogs         testLogService
	TestDeploy       testDeployService
	TestDeployJobs   testDeploymentJobService
	TestFlow         *testdeploy.FlowService
	MCPInfo          mcpInfoService
	ProcessLogs      processLogService
}

func New(services Services) *mcp.Server {
	server, _ := NewWithToolNames(services)
	return server
}

// NewWithRegistry returns the MCP server together with its live tool
// registry, so the T08 local-AI projection can add tools to the same
// audited instance that serves requests.
func NewWithRegistry(services Services) (*mcp.Server, *toolRegistry, []string) {
	server := &toolRegistry{
		Server:     mcp.NewServer(&mcp.Implementation{Name: Name, Version: Version}, nil),
		typedTools: make(map[string]bool),
	}
	fillTools(server, services)
	if services.Audit != nil || services.Snapshot != nil {
		server.AddReceivingMiddleware(server.callMiddleware(services))
	}
	return server.Server, server, slices.Sorted(maps.Keys(server.typedTools))
}

// NewWithToolNames returns the MCP server and the names actually registered on it.
func NewWithToolNames(services Services) (*mcp.Server, []string) {
	server := &toolRegistry{
		Server:     mcp.NewServer(&mcp.Implementation{Name: Name, Version: Version}, nil),
		typedTools: make(map[string]bool),
	}
	fillTools(server, services)
	if services.Audit != nil || services.Snapshot != nil {
		server.AddReceivingMiddleware(server.callMiddleware(services))
	}
	return server.Server, slices.Sorted(maps.Keys(server.typedTools))
}

func fillTools(server *toolRegistry, services Services) {
	if services.TestBotRun != nil && services.TestBotPrincipal != nil {
		addRunTools(server, services.TestBotRun, services.TestBotPrincipal)
	}
	if services.TestBotMobileRun != nil && services.TestBotPrincipal != nil {
		if services.TestLabEnabled || services.TestLab != nil {
			addLabTools(server, services.TestBotMobileRun, services.TestLab, services.TestLabReady, services.TestBotPrincipal)
		} else {
			addMobileRunTools(server, services.TestBotMobileRun, services.TestBotPrincipal)
		}
	}
	if services.TestBotPreflight != nil && services.TestBotPrincipal != nil {
		addCandidatePreflightTool(server, services.TestBotPreflight, services.TestBotPrincipal)
	}
	addTool(server, &mcp.Tool{
		Name: "query_test_db",
		Description: "Run one bounded read-only SQL query against the approved PSL test xianshi (engine 1) " +
			"or config (engine 3) database. SELECT and WITH queries must include LIMIT.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input testdb.QueryInput) (*mcp.CallToolResult, testdb.QueryOutput, error) {
		output, err := services.DB.Query(ctx, input)
		return nil, output, err
	})
	addTool(server, &mcp.Tool{
		Name: "exec_test_db_ddl",
		Description: "Execute ONE restricted DDL statement on the PSL test xianshi (engine 1) database only. " +
			"Only CREATE TABLE [IF NOT EXISTS] and ALTER TABLE ... ADD [COLUMN] are allowed; " +
			"DROP/DELETE/UPDATE/INSERT/RENAME/MODIFY/CHANGE and comments are rejected. Intended for applying migration SQL to the test database.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input testdb.ExecDDLInput) (*mcp.CallToolResult, testdb.ExecDDLOutput, error) {
		output, err := services.DB.ExecDDL(ctx, input)
		return nil, output, err
	})
	addFlowTool(server, &mcp.Tool{
		Name: "start_test_deployment", Description: "Trigger a configured PSL 004 Flow pipeline once. Triggered means accepted, not deployed. The deployment ID identifies only the local trigger record. Check the target pipeline in Flow before retrying an unknown result.",
		OutputSchema: json.RawMessage(`{"type":"object","required":["deployment_id","status"],"properties":{"deployment_id":{"type":"string"},"status":{"type":"string","enum":["triggered","rejected","unknown"]},"message":{"type":"string"}}}`),
	}, services.TestFlow.Start)
	addTool(server, &mcp.Tool{
		Name: "get_test_deployment_status", Description: "Read a local Flow trigger record or legacy deployment history. Flow run status is available only in the target pipeline's run history.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input testdeploy.DeploymentIDInput) (*mcp.CallToolResult, testdeploy.DeploymentStatusOutput, error) {
		output, err := services.TestDeployJobs.Get(ctx, input)
		return nil, output, err
	})
	addTool(server, &mcp.Tool{
		Name: "get_test_deployment_logs", Description: "Read local Flow trigger summaries or legacy deployment logs. For Flow build and deployment logs, open the target pipeline's run history.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input testdeploy.DeploymentIDInput) (*mcp.CallToolResult, testdeploy.DeploymentLogsOutput, error) {
		output, err := services.TestDeployJobs.Logs(ctx, input)
		return nil, output, err
	})
	addTool(server, &mcp.Tool{
		Name: "get_recent_deployments", Description: "List recent local Flow trigger summaries and legacy PSL 004 deployment history, newest first.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input testdeploy.RecentDeploymentsInput) (*mcp.CallToolResult, testdeploy.RecentDeploymentsOutput, error) {
		output, err := services.TestDeployJobs.Recent(ctx, input)
		return nil, output, err
	})
	addTool(server, &mcp.Tool{
		Name: "cancel_test_deployment", Description: "Retired: cancel a run from the target pipeline in Flow instead.",
	}, func(context.Context, *mcp.CallToolRequest, testdeploy.DeploymentIDInput) (*mcp.CallToolResult, testdeploy.CancelDeploymentOutput, error) {
		return nil, testdeploy.CancelDeploymentOutput{}, errors.New("MCP deployment cancellation is retired; check and cancel the corresponding run in Flow")
	})
	addTool(server, &mcp.Tool{
		Name: "get_test_process_status", Description: "Get structured Supervisor state and PID for allowlisted PSL 004 processes.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input testdeploy.ProcessActionInput) (*mcp.CallToolResult, testdeploy.ProcessStatusOutput, error) {
		output, err := services.TestDeploy.Status(ctx, input)
		return nil, output, err
	})
	addTool(server, &mcp.Tool{
		Name: "restart_test_process", Description: "Restart allowlisted PSL 004 Supervisor processes with bounded retry and health verification, without rebuilding.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input testdeploy.ProcessActionInput) (*mcp.CallToolResult, testdeploy.RestartProcessesOutput, error) {
		output, err := services.TestDeploy.Restart(ctx, input)
		return nil, output, err
	})
	addTool(server, &mcp.Tool{
		Name: "list_test_deploy_services", Description: "List PSL 004 services with a configured triggerable Flow target.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input testdeploy.ListServicesInput) (*mcp.CallToolResult, testdeploy.ListServicesOutput, error) {
		output, err := services.TestFlow.ListServices(ctx, input)
		return nil, output, err
	})
	addTool(server, &mcp.Tool{
		Name: "list_test_deploy_processes", Description: "Report whether the configured Flow target is fixed or its process options are managed by the pipeline. Does not query Flow or Supervisor.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input testdeploy.ProcessesInput) (*mcp.CallToolResult, testdeploy.ProcessesOutput, error) {
		output, err := services.TestFlow.ListProcesses(ctx, input)
		return nil, output, err
	})
	addFlowTool(server, &mcp.Tool{
		Name: "plan_test_deployment", Description: "Preview a configured Flow request after checking argument format, without sending it or deploying.",
		Annotations:  &mcp.ToolAnnotations{ReadOnlyHint: true},
		OutputSchema: json.RawMessage(`{"type":"object","required":["output"],"properties":{"output":{"type":"string"}}}`),
	}, services.TestFlow.Plan)
	addTool(server, &mcp.Tool{
		Name: "deploy_test_service", Description: "Retired local deployment tool. Use start_test_deployment to trigger Flow.",
	}, func(context.Context, *mcp.CallToolRequest, testdeploy.DeploymentInput) (*mcp.CallToolResult, testdeploy.CommandOutput, error) {
		return nil, testdeploy.CommandOutput{}, errors.New("local code deployment is retired; use start_test_deployment to trigger Flow")
	})
	addTool(server, &mcp.Tool{
		Name: "query_test_redis",
		Description: "Run one bounded read-only Redis command against the approved PSL test environment. " +
			"Unbounded collection commands and write commands are rejected.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input testredis.QueryInput) (*mcp.CallToolResult, testredis.QueryOutput, error) {
		output, err := services.Redis.Query(ctx, input)
		return nil, output, err
	})
	addTool(server, &mcp.Tool{
		Name: "get_test_user_snapshot",
		Description: "Get a privacy-minimized PSL test user snapshot by UID, including non-sensitive profile state, VIP records, " +
			"and bounded commodity, equipped-item, and prop-card backpack rows. Sections report partial errors independently.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input usersnapshot.GetInput) (*mcp.CallToolResult, usersnapshot.GetOutput, error) {
		output, err := services.UserSnapshot.Get(ctx, input)
		return nil, output, err
	})
	addTool(server, &mcp.Tool{
		Name:         "inspect_test_redis",
		OutputSchema: inspectRedisOutputSchema(),
		Description: "Inspect one exact PSL test Redis key with TYPE, TTL, and bounded type-aware content. " +
			"Collection reads are capped and write commands are never exposed.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input redisinspect.InspectInput) (*mcp.CallToolResult, redisinspect.InspectOutput, error) {
		output, err := services.RedisInspector.Inspect(ctx, input)
		return nil, output, err
	})
	addTool(server, &mcp.Tool{
		Name: "list_test_log_sources", Description: "List allowlisted PSL test log sources through the configured remote read-only backend.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input testlogs.ListSourcesInput) (*mcp.CallToolResult, testlogs.ListSourcesOutput, error) {
		output, err := services.TestLogs.ListSources(ctx, input)
		return nil, output, err
	})
	addTool(server, &mcp.Tool{
		Name: "search_test_logs", Description: "Search one allowlisted PSL test log source using bounded literal matching and server-side sensitive-value redaction.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input testlogs.SearchInput) (*mcp.CallToolResult, testlogs.SearchOutput, error) {
		output, err := services.TestLogs.Search(ctx, input)
		return nil, output, err
	})
	addTool(server, &mcp.Tool{
		Name: "trace_test_logs", Description: "Correlate one literal trace ID across up to eight selected PSL test log sources under a shared scan/output budget.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input testlogs.TraceInput) (*mcp.CallToolResult, testlogs.TraceOutput, error) {
		output, err := services.TestLogs.Trace(ctx, input)
		return nil, output, err
	})
	addTool(server, &mcp.Tool{
		Name:         "call_test_readonly_api",
		OutputSchema: callReadOnlyAPIOutputSchema(),
		Description:  "Call an arbitrary HTTP or HTTPS URL from the PSL test MCP host. The URL, method, query, headers, and body are supplied by the caller; responses are size-bounded and sensitive fields are redacted.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input testapi.CallInput) (*mcp.CallToolResult, testapi.CallOutput, error) {
		output, err := services.ReadOnlyAPI.Call(ctx, input)
		return nil, output, err
	})
	addTool(server, &mcp.Tool{
		Name: "list_testbot_endpoints", Description: "List operator-configured PSL test endpoints available to the authenticated testbot and whether each endpoint has side effects.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input testbot.ListInput) (*mcp.CallToolResult, testbot.ListOutput, error) {
		output, err := services.TestBot.List(ctx, input)
		return nil, output, err
	})
	addTool(server, &mcp.Tool{
		Name:         "call_testbot_api",
		OutputSchema: callTestBotAPIOutputSchema(),
		Description:  "Log in the configured PSL test user when needed, call one allowlisted user API with User-Token, and return a redacted bounded response. Endpoints marked with side effects require confirm_side_effect=true.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input testbot.CallInput) (*mcp.CallToolResult, testbot.CallOutput, error) {
		output, err := services.TestBot.Call(ctx, input)
		return nil, output, err
	})
	addTool(server, &mcp.Tool{
		Name: "list_test_runtime_sources", Description: "List allowlisted PSL test service runtime sources through the configured remote read-only backend.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input testlogs.ListRuntimeSourcesInput) (*mcp.CallToolResult, testlogs.ListRuntimeSourcesOutput, error) {
		output, err := services.TestLogs.ListRuntimeSources(ctx, input)
		return nil, output, err
	})
	addTool(server, &mcp.Tool{
		Name: "get_test_service_runtime", Description: "Inspect allowlisted PSL test service binary build/VCS metadata and non-sensitive configuration values and hashes.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input testlogs.GetRuntimeInput) (*mcp.CallToolResult, testlogs.GetRuntimeOutput, error) {
		output, err := services.TestLogs.GetRuntime(ctx, input)
		return nil, output, err
	})
	addTool(server, &mcp.Tool{
		Name: "get_mcp_info", Description: "Get this MCP server's own version, build revision, transport, listen address, PID and uptime.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input mcpinfo.Input) (*mcp.CallToolResult, mcpinfo.Info, error) {
		output, err := services.MCPInfo.Get(ctx, input)
		return nil, output, err
	})
	addTool(server, &mcp.Tool{
		Name: "list_test_log_files", Description: "List log files under the server-configured log root (log_files_root) ordered by most recent modification. " +
			"Read-only metadata only; the root is fixed server-side and symlinks are skipped.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input processlogs.ListInput) (*mcp.CallToolResult, processlogs.ListOutput, error) {
		output, err := services.ProcessLogs.List(ctx, input)
		return nil, output, err
	})
	addTool(server, &mcp.Tool{
		Name: "tail_test_process_logs", Description: "Tail the last lines of allowlisted PSL 004 Supervisor process stdout/stderr log files. " +
			"Pass a source from the server-side allowlist, or a bare file name inside the configured log_files_root. " +
			"Paths are configured server-side; lines are length-bounded and redacted.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input processlogs.TailInput) (*mcp.CallToolResult, processlogs.TailOutput, error) {
		output, err := services.ProcessLogs.Tail(ctx, input)
		return nil, output, err
	})
}

// These schemas are explicit because jsonschema-go represents interface{} as the
// boolean schema true. Some MCP clients only accept object-form property schemas,
// even though both forms are valid JSON Schema. An empty object preserves the
// existing "any JSON value" contract while remaining compatible with those clients.
func inspectRedisOutputSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"key":         map[string]any{"type": "string"},
			"type":        map[string]any{"type": "string"},
			"ttl_seconds": map[string]any{"type": "integer"},
			"value":       map[string]any{},
			"next_cursor": map[string]any{"type": "string"},
			"truncated":   map[string]any{"type": "boolean"},
			"value_error": map[string]any{"type": "string"},
		},
		"required": []string{"key", "type", "ttl_seconds"},
	}
}

func callReadOnlyAPIOutputSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"url":          map[string]any{"type": "string"},
			"method":       map[string]any{"type": "string"},
			"status_code":  map[string]any{"type": "integer"},
			"content_type": map[string]any{"type": "string"},
			"body":         map[string]any{},
			"elapsed_ms":   map[string]any{"type": "integer"},
			"truncated":    map[string]any{"type": "boolean"},
		},
		"required": []string{"url", "method", "status_code", "elapsed_ms"},
	}
}

func callTestBotAPIOutputSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"endpoint":     map[string]any{"type": "string"},
			"request_id":   map[string]any{"type": "string"},
			"status_code":  map[string]any{"type": "integer"},
			"content_type": map[string]any{"type": "string"},
			"body":         map[string]any{},
			"elapsed_ms":   map[string]any{"type": "integer"},
			"truncated":    map[string]any{"type": "boolean"},
		},
		"required": []string{"endpoint", "request_id", "status_code", "elapsed_ms"},
	}
}
