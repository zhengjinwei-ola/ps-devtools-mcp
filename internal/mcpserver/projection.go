package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// errProjectionInvalid signals rejected projection arguments (mirrors the
// web-side 400 semantics without importing adminconsole).
var errProjectionInvalid = errors.New("invalid projection arguments")

// ProjectionBackends is the public wiring surface used by cmd to attach
// admin-side read services to the local-AI tool projection.
type ProjectionBackends struct {
	ListMonitoredServices func(ctx context.Context) (any, error)
	GetSystemMetrics      func(ctx context.Context) (any, error)
	GetMetricsHistory     func(ctx context.Context) (any, error)
	GetMCPCallStats       func(ctx context.Context) (any, error)
	ListActiveAlerts      func(ctx context.Context) (any, error)
	GetConfigDiff         func(ctx context.Context) (any, error)
	GetDiagnosticSnapshot func(ctx context.Context) (any, error)
}

// RegisterProjection adds the read-only local-AI tools to the live registry
// (audit middleware and tool accounting apply) and returns the full sorted
// tool-name list. Nil backends skip their tool registration entirely.
func RegisterProjection(server *toolRegistry, backends ProjectionBackends) []string {
	addAny := func(name, description string, handler func(ctx context.Context) (any, error)) {
		if handler == nil {
			return
		}
		addTool(server, &mcp.Tool{
			Name:        name,
			Description: description,
		}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, json.RawMessage, error) {
			value, err := handler(ctx)
			if err != nil {
				return nil, nil, err
			}
			payload, err := json.Marshal(value)
			if err != nil {
				return nil, nil, err
			}
			return nil, json.RawMessage(payload), nil
		})
	}
	addAny("list_monitored_services",
		"List services visible to the read-only monitoring projection with process counts and quality markers.",
		backends.ListMonitoredServices)
	addAny("get_system_metrics",
		"Get the latest host CPU/memory/disk snapshot plus self Go-runtime metrics.",
		backends.GetSystemMetrics)
	addAny("get_metrics_history",
		"Get a bounded metric history for host, self or one process (window capped server-side).",
		backends.GetMetricsHistory)
	addAny("get_mcp_call_stats",
		"Get aggregated MCP call statistics for a recent window, optionally filtered by tool or actor.",
		backends.GetMCPCallStats)
	addAny("list_active_alerts",
		"List currently pending, firing or recently resolved alerts.",
		backends.ListActiveAlerts)
	addAny("get_config_diff",
		"Get a redacted field-level comparison of baseline, published and effective configuration.",
		backends.GetConfigDiff)
	addAny("get_diagnostic_snapshot",
		"Get a redacted bounded diagnostic JSON snapshot (max 64 KiB) covering health, versions and metrics.",
		backends.GetDiagnosticSnapshot)
	return slices.Sorted(maps.Keys(server.typedTools))
}
