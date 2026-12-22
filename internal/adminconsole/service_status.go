package adminconsole

import (
	"context"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/olaola-chat/ps-devtools-mcp/internal/processlogs"
	"github.com/olaola-chat/ps-devtools-mcp/internal/redact"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testdeploy"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testlogs"
)

var logCredentials = regexp.MustCompile(`(?i)(?:[a-z][a-z0-9+.-]*://[^\s"'<>]+|[^\s"'<>]+@(?:tcp|unix)\([^)]*\)/[^\s"'<>]*|(?:dsn|token|verify[_ -]?code|webhook[_ -]?url)["']?\s*[:=]\s*["']?[^\s"',;]+)`)

func cleanLogText(value string) string {
	return logCredentials.ReplaceAllString(redact.Text(value), "[REDACTED]")
}

type processLogReader interface {
	Sources() ([]string, bool)
	List(context.Context, processlogs.ListInput) (processlogs.ListOutput, error)
	Tail(context.Context, processlogs.TailInput) (processlogs.TailOutput, error)
}

type runtimeReader interface {
	ListRuntimeSources(context.Context, testlogs.ListRuntimeSourcesInput) (testlogs.ListRuntimeSourcesOutput, error)
	GetRuntime(context.Context, testlogs.GetRuntimeInput) (testlogs.GetRuntimeOutput, error)
}

type serviceSummary struct {
	Service      string                        `json:"service"`
	Processes    []testdeploy.InventoryProcess `json:"processes"`
	LogSources   []string                      `json:"log_sources,omitempty"`
	StatusError  string                        `json:"status_error,omitempty"`
	Runtime      *runtimeSummary               `json:"runtime,omitempty"`
	RuntimeError string                        `json:"runtime_error,omitempty"`
}

type runtimeSummary struct {
	Binaries []testlogs.BinaryInfo `json:"binaries"`
}

func inventorySummaries(statuses []testdeploy.InventoryStatus) []serviceSummary {
	result := make([]serviceSummary, 0, len(statuses))
	for _, status := range statuses {
		procs := make([]testdeploy.InventoryProcess, 0, len(status.Processes))
		for _, p := range status.Processes {
			p.Detail = cleanLogText(p.Detail)
			procs = append(procs, p)
		}
		item := serviceSummary{Service: status.Service, Processes: procs, LogSources: status.LogSources}
		if status.Error != nil {
			item.StatusError = "status_failed"
		} else if status.Quality == "partial" {
			item.StatusError = "status_partial"
		}
		result = append(result, item)
	}
	return result
}

func (h *Handler) serviceStatus(w http.ResponseWriter, r *http.Request) {
	ops := h.opts.Operations
	ctx := r.Context()
	var result []serviceSummary
	if ops.Inventory != nil {
		result = inventorySummaries(ops.Inventory.Status(ctx))
	} else if ops.Discovery != nil {
		if statuses, ok := ops.Discovery.Status(ctx); ok {
			result = inventorySummaries(statuses)
		} else {
			result = legacyServiceStatus(ctx, ops.Processes)
		}
	} else {
		result = legacyServiceStatus(ctx, ops.Processes)
	}
	addServiceRuntime(ctx, result, ops.Runtime)
	writeJSON(w, http.StatusOK, map[string]any{"services": result})
}

func legacyServiceStatus(ctx context.Context, processes processOperations) []serviceSummary {
	names := []string{"psl-be-partystar", "psl-be-room", "ps-devtools-mcp"}
	result := make([]serviceSummary, len(names))
	var pending sync.WaitGroup
	for i, name := range names {
		item := &result[i]
		item.Service = name
		item.Processes = []testdeploy.InventoryProcess{}
		pending.Go(func() {
			if processes == nil {
				item.StatusError = "status_unavailable"
				return
			}
			selector := "all"
			if name == "ps-devtools-mcp" {
				selector = name
			}
			status, err := processes.Status(ctx, testdeploy.ProcessActionInput{Service: name, Processes: []string{selector}})
			if err != nil {
				item.StatusError = "status_failed"
				return
			}
			if status.Quality == "partial" {
				item.StatusError = "status_partial"
			}
			for _, process := range status.Processes {
				process.Detail = cleanLogText(process.Detail)
				item.Processes = append(item.Processes, testdeploy.InventoryProcess{ProcessStatus: process})
			}
		})
	}
	pending.Wait()
	return result
}

func addServiceRuntime(ctx context.Context, result []serviceSummary, reader runtimeReader) {
	if reader != nil {
		sources, err := reader.ListRuntimeSources(ctx, testlogs.ListRuntimeSourcesInput{})
		var runtimes sync.WaitGroup
		for i := range result {
			item := &result[i]
			if err != nil {
				item.RuntimeError = "runtime_sources_failed"
				continue
			}
			if !slices.ContainsFunc(sources.Sources, func(s testlogs.SourceInfo) bool { return s.Name == item.Service }) {
				continue
			}
			runtimes.Go(func() {
				runtime, err := reader.GetRuntime(ctx, testlogs.GetRuntimeInput{Source: item.Service})
				if err != nil {
					item.RuntimeError = "runtime_failed"
					return
				}
				item.Runtime = &runtimeSummary{Binaries: make([]testlogs.BinaryInfo, 0, len(runtime.Binaries))}
				for _, bin := range runtime.Binaries {
					if bin.Error != "" {
						bin.Error = "binary_metadata_unavailable"
					}
					bin.Name = filepath.Base(bin.Name)
					item.Runtime.Binaries = append(item.Runtime.Binaries, bin)
				}
			})
		}
		runtimes.Wait()
	}
}

func (h *Handler) logSources(w http.ResponseWriter, r *http.Request) {
	result := struct {
		Sources     []string                  `json:"sources"`
		RootEnabled bool                      `json:"log_files_root_enabled"`
		Files       []processlogs.LogFileInfo `json:"files"`
		FilesError  string                    `json:"files_error,omitempty"`
	}{Sources: []string{}, Files: []processlogs.LogFileInfo{}}
	if logs := h.opts.Operations.Logs; logs != nil {
		result.Sources, result.RootEnabled = logs.Sources()
		if result.RootEnabled {
			list, err := logs.List(r.Context(), processlogs.ListInput{})
			if err != nil {
				result.FilesError = "log_files_unavailable"
			} else {
				result.Files = append(result.Files, list.Files...)
			}
		}
	}
	writeJSON(w, http.StatusOK, result)
}

func (h *Handler) logTail(w http.ResponseWriter, r *http.Request) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_log_target")
		return
	}
	lines := 100
	if q.Has("lines") {
		lines, err = strconv.Atoi(q.Get("lines"))
	}
	source, file := q.Get("source"), q.Get("file")
	if err != nil || lines < 10 || lines > 200 || q.Has("source") == q.Has("file") ||
		len(q["source"]) > 1 || len(q["file"]) > 1 || len(q["lines"]) > 1 ||
		(source == "" && file == "") || source != strings.TrimSpace(source) || file != strings.TrimSpace(file) ||
		file == "." || file == ".." || strings.ContainsAny(file, "/\\\x00") {
		writeError(w, http.StatusBadRequest, "invalid_log_target")
		return
	}
	logs := h.opts.Operations.Logs
	if logs == nil {
		writeError(w, http.StatusServiceUnavailable, "process_logs_unavailable")
		return
	}
	names, root := logs.Sources()
	if (source != "" && !slices.Contains(names, source)) || (file != "" && !root) {
		writeError(w, http.StatusBadRequest, "unknown_log_target")
		return
	}
	result, err := logs.Tail(r.Context(), processlogs.TailInput{Source: source, File: file, Lines: lines})
	if err != nil {
		writeError(w, http.StatusBadGateway, "log_tail_failed")
		return
	}
	for i := range result.Files {
		file := &result.Files[i]
		file.File = filepath.Base(file.File)
		for j := range file.Lines {
			file.Lines[j] = cleanLogText(file.Lines[j])
		}
		if file.Error != "" {
			file.Error = "log_file_unavailable"
		}
	}
	writeJSON(w, http.StatusOK, result)
}

type ModuleProbe struct {
	Name  string
	Mode  string
	Check func(context.Context) error
}

type moduleHealth struct {
	Module     string `json:"module"`
	Mode       string `json:"mode,omitempty"`
	Enabled    bool   `json:"enabled"`
	OK         bool   `json:"ok"`
	DurationMS int64  `json:"duration_ms"`
}

func (h *Handler) moduleHealth(w http.ResponseWriter, r *http.Request) {
	probes := h.opts.Operations.Probes
	result := make([]moduleHealth, len(probes))
	var pending sync.WaitGroup
	for i, probe := range probes {
		pending.Go(func() {
			state := moduleHealth{Module: probe.Name, Mode: probe.Mode, Enabled: probe.Check != nil}
			outcome := probeOutcome{enabled: state.Enabled, ok: true}
			if state.Enabled {
				start := time.Now()
				ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
				defer cancel()
				done := make(chan error, 1)
				go func() { done <- probe.Check(ctx) }()
				select {
				case err := <-done:
					state.OK = err == nil && ctx.Err() == nil
					if err != nil {
						outcome.errText = "probe_error"
					} else if ctx.Err() != nil {
						outcome.errText = "probe_timeout"
					}
				case <-ctx.Done():
					outcome.errText = "probe_timeout"
				}
				outcome.ok = state.OK
				state.DurationMS = time.Since(start).Milliseconds()
			}
			// Cache the outcome so the T09 alert engine reads state without
			// re-running live probes on every alert poll.
			h.probeOutcomes.set(probe.Name, outcome)
			result[i] = state
		})
	}
	pending.Wait()
	writeJSON(w, http.StatusOK, map[string]any{"modules": result})
}
