package mcpserver

import (
	"context"
	"testing"
)

// The projection must stay read-only: assert the approved tool list and that
// nothing beyond it is registered by RegisterProjection, and that registration
// really lands on the live registry (the previous no-op wiring bug).
func TestProjectionRegistersOnLiveRegistry(t *testing.T) {
	_, registry, coreNames := NewWithRegistry(Services{})
	before := len(coreNames)
	called := 0
	noop := func(ctx context.Context) (any, error) { called++; return map[string]string{"ok": "1"}, nil }
	final := RegisterProjection(registry, ProjectionBackends{
		ListMonitoredServices: noop,
		GetSystemMetrics:      noop,
		GetMetricsHistory:     noop,
		GetMCPCallStats:       noop,
		ListActiveAlerts:      noop,
		GetConfigDiff:         noop,
		GetDiagnosticSnapshot: noop,
	})
	if len(final) != before+7 {
		t.Fatalf("tool count = %d, want %d (+7 projection tools)", len(final), before+7)
	}
	want := map[string]bool{
		"list_monitored_services": true,
		"get_system_metrics":      true,
		"get_metrics_history":     true,
		"get_mcp_call_stats":      true,
		"list_active_alerts":      true,
		"get_config_diff":         true,
		"get_diagnostic_snapshot": true,
	}
	for name := range want {
		if !registry.typedTools[name] {
			t.Fatalf("missing or untyped tool %q", name)
		}
	}
	if called != 0 {
		t.Fatal("handler unexpectedly invoked during registration")
	}
	// Nil backends skip registration entirely.
	_, emptyRegistry, emptyNames := NewWithRegistry(Services{})
	same := RegisterProjection(emptyRegistry, ProjectionBackends{})
	if len(same) != len(emptyNames) {
		t.Fatalf("nil backends changed tool count: %d -> %d", len(emptyNames), len(same))
	}
}
