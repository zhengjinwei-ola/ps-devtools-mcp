package adminconsole

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"time"

	"github.com/olaola-chat/ps-devtools-mcp/internal/monitor"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testdeploy"
)

type MonitorReader interface {
	Snapshot(service string) (monitor.Snapshot, bool)
	History(scope, metric, window, service, process string) (monitor.History, bool)
}

var monitorNamePattern = regexp.MustCompile(`^[A-Za-z0-9_.-]+(?::[A-Za-z0-9_.-]+)?$`)

func monitorQuery(raw string, allowed ...string) (url.Values, bool) {
	if len(raw) > 2048 {
		return nil, false
	}
	q, err := url.ParseQuery(raw)
	if err != nil {
		return nil, false
	}
	for key, values := range q {
		if !slices.Contains(allowed, key) || len(values) != 1 || !monitorNamePattern.MatchString(values[0]) {
			return nil, false
		}
	}
	return q, true
}

func (h *Handler) monitorSnapshot(w http.ResponseWriter, r *http.Request) {
	q, valid := monitorQuery(r.URL.RawQuery, "service")
	if !valid {
		writeError(w, http.StatusBadRequest, "invalid_monitor_filter")
		return
	}
	if !h.acquireMonitor(w) {
		return
	}
	defer h.releaseMonitor()
	data, authorized := h.opts.Monitor.Snapshot(q.Get("service"))
	switch {
	case !authorized:
		writeError(w, http.StatusForbidden, "monitor_target_forbidden")
	case data.Quality == "unavailable":
		writeError(w, http.StatusServiceUnavailable, "monitor_unavailable")
	default:
		writeJSON(w, http.StatusOK, data)
	}
}

func (h *Handler) monitorHistory(w http.ResponseWriter, r *http.Request) {
	q, valid := monitorQuery(r.URL.RawQuery, "scope", "metric", "window", "service", "process")
	scope, metric, window := q.Get("scope"), q.Get("metric"), q.Get("window")
	service, process := q.Get("service"), q.Get("process")
	if !valid || !monitor.ValidateHistory(scope, metric, window) ||
		scope == "process" && (service == "" || process == "") ||
		scope != "process" && (service != "" || process != "") {
		writeError(w, http.StatusBadRequest, "invalid_monitor_filter")
		return
	}
	if !h.acquireMonitor(w) {
		return
	}
	defer h.releaseMonitor()
	data, authorized := h.opts.Monitor.History(scope, metric, window, service, process)
	if !authorized {
		writeError(w, http.StatusForbidden, "monitor_target_forbidden")
		return
	}
	writeJSON(w, http.StatusOK, data)
}

func (h *Handler) acquireMonitor(w http.ResponseWriter) bool {
	if h.opts.Monitor == nil {
		writeError(w, http.StatusServiceUnavailable, "monitor_unavailable")
		return false
	}
	select {
	case h.monitorReads <- struct{}{}:
		return true
	default:
		w.Header().Set("Retry-After", "1")
		writeError(w, http.StatusTooManyRequests, "monitor_busy")
		return false
	}
}

func (h *Handler) releaseMonitor() { <-h.monitorReads }

// MonitorTargets projects the T01 read-only directory without querying other modules.
func (ops Operations) MonitorTargets(ctx context.Context) ([]monitor.Target, error) {
	start := time.Now()
	var rows []testdeploy.InventoryStatus
	usedDiscovery := false
	if ops.Inventory != nil {
		rows = ops.Inventory.Status(ctx)
		usedDiscovery = true
	} else if ops.Discovery != nil {
		if discovered, ok := ops.Discovery.Status(ctx); ok {
			rows = discovered
			usedDiscovery = true
		}
	}
	if !usedDiscovery {
		for _, legacy := range legacyServiceStatus(ctx, ops.Processes) {
			quality := "ok"
			switch legacy.StatusError {
			case "status_partial":
				quality = "partial"
			case "status_unavailable", "status_failed":
				quality = "unavailable"
			}
			rows = append(rows, testdeploy.InventoryStatus{
				Service: legacy.Service, Processes: legacy.Processes, Quality: quality,
			})
		}
	}
	elapsed := time.Since(start)
	var targets []monitor.Target
	for _, row := range rows {
		quality := row.Quality
		switch {
		case row.Error != nil || len(row.Processes) == 0:
			quality = "unavailable"
		case quality == "":
			quality = "ok"
		}
		targets = append(targets, monitor.Target{Service: row.Service, Quality: quality})
		for _, process := range row.Processes {
			stateQuality := "ok"
			if process.State == "UNKNOWN" {
				stateQuality = "unavailable"
			}
			target := monitor.Target{
				Service: row.Service, Process: process.Process, Group: process.Group,
				State: process.State, Expected: process.Expected, Quality: stateQuality,
			}
			if process.State == "RUNNING" && process.PID > 0 {
				target.PID = process.PID
				target.RequireObservedStart = true
				if elapsed <= 4*time.Second && process.ObservedUptime != nil {
					observed := start.Add(elapsed/2 - *process.ObservedUptime)
					target.ObservedStart = &observed
				}
			}
			targets = append(targets, target)
		}
	}
	return targets, ctx.Err()
}
