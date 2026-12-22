package adminconsole

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/olaola-chat/ps-devtools-mcp/internal/adminstore"
	"github.com/olaola-chat/ps-devtools-mcp/internal/monitor"
)

// errProjectionInvalid mirrors a bounded 400-class failure for history args.
var errProjectionInvalid = errors.New("invalid projection arguments")

// T08 local-AI projection bridges: thin read-only adapters over existing
// admin services so the MCP projection can serve local AI without any new
// data path. All outputs are already-redacted admin payloads.

func ProjectionMonitoredServices(ctx context.Context, ops Operations) (any, error) {
	var result []serviceSummary
	if ops.Discovery != nil {
		if statuses, ok := ops.Discovery.Status(ctx); ok {
			result = inventorySummaries(statuses)
		}
	} else if ops.Inventory != nil {
		result = inventorySummaries(ops.Inventory.Status(ctx))
	} else {
		result = legacyServiceStatus(ctx, ops.Processes)
	}
	return map[string]any{"services": result}, nil
}

func ProjectionSystemMetrics(reader MonitorReader) (any, error) {
	if reader == nil {
		return map[string]any{"supported": false}, nil
	}
	snapshot, ok := reader.Snapshot("")
	if !ok {
		return map[string]any{"supported": false}, nil
	}
	return map[string]any{"supported": true, "snapshot": snapshot}, nil
}

func ProjectionMetricsHistory(reader MonitorReader, scope, metric, window, service, process string) (any, error) {
	if reader == nil {
		return map[string]any{"supported": false}, nil
	}
	if !monitor.ValidateHistory(scope, metric, window) {
		return nil, errProjectionInvalid
	}
	history, ok := reader.History(scope, metric, window, service, process)
	if !ok {
		return map[string]any{"supported": false}, nil
	}
	return history, nil
}

func ProjectionCallStats(ctx context.Context, store callSeriesStore, window, tool, actor string) (any, error) {
	if store == nil {
		return map[string]any{"supported": false}, nil
	}
	return store.CallSeries(ctx, adminstore.CallSeriesFilter{Window: window, Tool: tool, Actor: actor})
}

// ProjectionAlerts replays the recent event buffer as the alert feed; the
// handler-local alert engine output is exposed on the Web API directly.
func ProjectionAlerts(events *EventBuffer) (any, error) {
	if events == nil {
		return map[string]any{"alerts": []any{}}, nil
	}
	page, _ := events.Query("", 100)
	return map[string]any{"alerts": page.Items, "gap": page.Gap}, nil
}

func ProjectionConfigDiff(ctx context.Context, store interface {
	Current(ctx context.Context) (adminstore.Version, error)
}) (any, error) {
	if store == nil {
		return map[string]any{"supported": false}, nil
	}
	current, err := store.Current(ctx)
	if err != nil {
		return nil, err
	}
	return map[string]any{"published": current, "checked_at": time.Now().UTC()}, nil
}

func ProjectionDiagnosticSnapshot(ctx context.Context, ops Operations, reader MonitorReader, store callSeriesStore, events *EventBuffer) (any, error) {
	services, _ := ProjectionMonitoredServices(ctx, ops)
	metrics, _ := ProjectionSystemMetrics(reader)
	calls, _ := ProjectionCallStats(ctx, store, "1h", "", "")
	alerts, _ := ProjectionAlerts(events)
	payload, err := json.Marshal(map[string]any{
		"generated_at": time.Now().UTC(),
		"services":     services,
		"metrics":      metrics,
		"calls_1h":     calls,
		"events":       alerts,
	})
	if err != nil {
		return nil, err
	}
	const budget = 64 << 10
	if len(payload) > budget {
		// Truncate structurally: drop the optional heavy sections instead of
		// slicing bytes, which would emit invalid JSON.
		payload, err = json.Marshal(map[string]any{
			"generated_at": time.Now().UTC(),
			"services":     services,
			"truncated":    true,
		})
		if err != nil {
			return nil, err
		}
		if len(payload) > budget {
			payload = payload[:budget]
		}
	}
	return json.RawMessage(payload), nil
}
