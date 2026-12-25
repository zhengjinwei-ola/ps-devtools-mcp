// Package adminconsole serves the management API and its embedded browser UI.
package adminconsole

import (
	"context"
	"crypto/rand"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/olaola-chat/ps-devtools-mcp/internal/adminstore"
	"github.com/olaola-chat/ps-devtools-mcp/internal/runtimeconfig"
)

const (
	maxWriteBody = 8192
)

//go:embed static
var assets embed.FS

type Store interface {
	Current(context.Context) (adminstore.Version, error)
	Publish(context.Context, string, uint64, int) (adminstore.Version, error)
	PublishSettings(context.Context, string, uint64, int, json.RawMessage) (adminstore.Version, error)
	Rollback(context.Context, string, uint64, uint64) (adminstore.Version, error)
	ListVersions(context.Context, uint64, int) (adminstore.Page[adminstore.Version], error)
	ListAdminAudit(context.Context, uint64, int) (adminstore.Page[adminstore.AdminAudit], error)
	ListCalls(context.Context, adminstore.CallFilter) (adminstore.Page[adminstore.Call], error)
}

type Options struct {
	Lab                  LabService
	TestLabStatus        func() TestLabStatus
	LabAudit             LabAudit
	Operations           Operations
	Monitor              MonitorReader
	Events               *EventBuffer
	Origin               string
	LocalToken           string
	Store                Store
	Runtime              func(context.Context) any
	FlowHistory          func(context.Context) (any, error)
	AuditStats           func() any
	ConfigStatus         func() any
	Supported            bool
	BaselineRows         int
	QueryRowsUnsupported bool
	ToolNames            []string
}

type Handler struct {
	opts           Options
	routes         *http.ServeMux
	csrfSecret     [32]byte
	monitorReads   chan struct{}
	series         *seriesCache
	fallbackEvents *EventBuffer
	alertsEngine   *alertEngine
	probeOutcomes  probeOutcomeStore
}

func New(opts Options) (*Handler, error) {
	if err := checkOrigin(opts.Origin, opts.LocalToken != ""); err != nil {
		return nil, err
	}
	if opts.LocalToken != "" && len(opts.LocalToken) < 16 {
		return nil, fmt.Errorf("local admin fixture token must be at least 16 bytes")
	}
	if opts.BaselineRows == 0 {
		opts.BaselineRows = adminstore.MaxQueryRows
	}
	if err := adminstore.ValidateRows(opts.BaselineRows); err != nil {
		return nil, fmt.Errorf("admin baseline rows must be between 1 and %d", adminstore.MaxQueryRows)
	}
	opts.ToolNames = slices.DeleteFunc(append([]string{}, opts.ToolNames...), func(name string) bool {
		return name == "get_mcp_info"
	})
	slices.Sort(opts.ToolNames)
	h := &Handler{
		opts:           opts,
		routes:         http.NewServeMux(),
		monitorReads:   make(chan struct{}, 16),
		series:         newSeriesCache(),
		fallbackEvents: NewEventBuffer(),
		alertsEngine:   newAlertEngine(),
		probeOutcomes:  newProbeOutcomeStore(),
	}
	if _, err := rand.Read(h.csrfSecret[:]); err != nil {
		return nil, err
	}
	static, err := fs.Sub(assets, "static")
	if err != nil {
		return nil, err
	}
	files := http.FileServerFS(static)
	h.routes.Handle("GET /{$}", files)
	h.routes.Handle("GET /app.js", files)
	h.routes.Handle("GET /lab.js", files)
	h.routes.Handle("GET /style.css", files)
	h.routes.HandleFunc("GET /api/overview", h.overview)
	h.routes.HandleFunc("GET /api/config/current", h.current)
	h.routes.HandleFunc("GET /api/lab/status", h.labStatus)
	h.routes.HandleFunc("GET /api/config/versions", h.versions)
	h.routes.HandleFunc("GET /api/config/audit", h.adminAudit)
	h.routes.HandleFunc("GET /api/calls", h.calls)
	h.routes.HandleFunc("GET /api/calls/stats", h.callStats)
	h.routes.HandleFunc("GET /api/calls/series", h.callSeries)
	h.routes.HandleFunc("GET /api/events", h.events)
	h.routes.HandleFunc("GET /api/services/status", h.serviceStatus)
	h.routes.HandleFunc("GET /api/monitor/snapshot", h.monitorSnapshot)
	h.routes.HandleFunc("GET /api/monitor/history", h.monitorHistory)
	h.routes.HandleFunc("GET /api/logs/sources", h.logSources)
	h.routes.HandleFunc("GET /api/logs/tail", h.logTail)
	h.routes.HandleFunc("GET /api/logs/follow", h.logFollow)
	h.routes.HandleFunc("GET /api/alerts", h.alerts)
	h.routes.HandleFunc("POST /api/logs/search", h.logSearch)
	h.routes.HandleFunc("GET /api/ops/flow/services", h.flowServices)
	h.routes.HandleFunc("GET /api/ops/flow/plan", h.flowPlan)
	h.routes.HandleFunc("GET /api/ops/audit", h.opsAudit)
	h.routes.HandleFunc("GET /api/health/modules", h.moduleHealth)
	return h, nil
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	header := w.Header()
	header.Set("Cache-Control", "no-store")
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("X-Frame-Options", "DENY")
	header.Set("Referrer-Policy", "no-referrer")
	header.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
	if trusted, _ := r.Context().Value(unixConnKey{}).(bool); !trusted {
		writeError(w, http.StatusForbidden, "trusted_socket_required")
		return
	}
	user, status := h.authenticate(r)
	if status != 0 {
		writeError(w, status, "access_denied")
		return
	}
	timeout := 5 * time.Second
	if r.Method == http.MethodPost {
		switch r.URL.Path {
		case "/api/ops/flow/start":
			timeout = 15 * time.Second
		case "/api/ops/processes/restart":
			timeout = 45 * time.Second
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	r = r.WithContext(ctx)
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/session":
		writeJSON(w, http.StatusOK, struct {
			identity
			CSRF      string `json:"csrf_token,omitempty"`
			LogSearch bool   `json:"log_search,omitempty"`
		}{identity: user, CSRF: h.sessionCSRF(user), LogSearch: user.Role == "admin" && h.labLogSearchAvailable()})
	case r.Method == http.MethodPost:
		if !h.validWrite(r, user) {
			writeError(w, http.StatusForbidden, "write_forbidden")
			return
		}
		switch r.URL.Path {
		case "/api/lab/bots/edit", "/api/lab/runs/create", "/api/lab/runs/stop":
			h.labWrite(w, r, user)
		case "/api/ops/flow/start":
			h.runOperation(w, r, user, true)
		case "/api/ops/processes/restart":
			h.runOperation(w, r, user, false)
		case "/api/logs/search":
			h.logSearch(w, r)
		case "/api/alerts/acknowledge":
			h.alertAcknowledge(w, r, user)
		default:
			h.write(w, r, user)
		}
	case r.Method == http.MethodGet && slices.Contains(labReads, r.URL.Path):
		h.labRead(w, r, user)
	default:
		h.routes.ServeHTTP(w, r)
	}
}

func (h *Handler) sessionCSRF(user identity) string {
	if user.Role == "admin" {
		return h.csrfToken(user)
	}
	return ""
}

type configCurrent struct {
	Supported          bool                   `json:"supported"`
	BaselineRows       int                    `json:"baseline_rows"`
	Published          *adminstore.Version    `json:"published"`
	PublishState       string                 `json:"publish_state"`
	Effective          any                    `json:"effective"`
	Settings           runtimeconfig.Settings `json:"settings"`
	BaselineSettings   runtimeconfig.Settings `json:"baseline_settings"`
	DisableableTools   []string               `json:"disableable_tools"`
	QueryRowsSupported bool                   `json:"query_rows_supported"`
	TestLabStatus      TestLabStatus          `json:"test_lab_status"`
}

func (h *Handler) config(ctx context.Context) configCurrent {
	settings := configCurrent{
		Supported: h.opts.Supported, BaselineRows: h.opts.BaselineRows, PublishState: "unavailable",
		Settings: runtimeconfig.BaselineSettings(), BaselineSettings: runtimeconfig.BaselineSettings(),
		DisableableTools:   h.opts.ToolNames,
		QueryRowsSupported: h.opts.Supported && !h.opts.QueryRowsUnsupported,
		TestLabStatus:      h.testLabStatus(),
	}
	if h.opts.ConfigStatus != nil {
		settings.Effective = h.opts.ConfigStatus()
	}
	if h.opts.Store != nil {
		version, err := h.opts.Store.Current(ctx)
		if err == nil {
			settings.Published = &version
			settings.PublishState = "published"
			if version.ID == 0 {
				settings.PublishState = "baseline"
				settings.Published.MaxRows = h.opts.BaselineRows
				settings.Published.Settings = settings.BaselineSettings
			}
			settings.Settings = settings.Published.Settings
		}
	}
	return settings
}

func (h *Handler) current(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, h.config(r.Context()))
}

func (h *Handler) overview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	result := struct {
		Runtime          any           `json:"runtime"`
		Config           configCurrent `json:"config"`
		FlowHistory      any           `json:"flow_history"`
		FlowHistoryState string        `json:"flow_history_state"`
		AuditStats       any           `json:"audit_stats"`
	}{Config: h.config(ctx), FlowHistoryState: "disabled"}
	if h.opts.FlowHistory != nil {
		history, err := h.opts.FlowHistory(ctx)
		if err != nil {
			result.FlowHistoryState = "unavailable"
		} else {
			result.FlowHistory = history
			result.FlowHistoryState = "available"
		}
	}
	if h.opts.Runtime != nil {
		result.Runtime = h.opts.Runtime(ctx)
	}
	if h.opts.AuditStats != nil {
		result.AuditStats = h.opts.AuditStats()
	}
	writeJSON(w, http.StatusOK, result)
}

type rowLimitBody struct {
	MaxRows  int             `json:"query_max_rows"`
	Settings json.RawMessage `json:"settings,omitempty"`
}

type publishBody struct {
	BaseVersion *uint64 `json:"base_version"`
	rowLimitBody
}

type rollbackBody struct {
	BaseVersion   *uint64 `json:"base_version"`
	SourceVersion uint64  `json:"source_version"`
}

func (h *Handler) write(w http.ResponseWriter, r *http.Request, user identity) {
	var version adminstore.Version
	var err error
	ctx := r.Context()
	switch r.URL.Path {
	case "/api/config/validate":
		var input rowLimitBody
		if !readBody(w, r, &input) {
			return
		}
		settings, err := runtimeconfig.ParseSettings(input.Settings, h.opts.ToolNames)
		if !h.validRows(input.MaxRows) || err != nil {
			writeError(w, http.StatusBadRequest, "invalid_input")
			return
		}
		if len(input.Settings) == 0 {
			writeJSON(w, http.StatusOK, input)
		} else {
			writeJSON(w, http.StatusOK, struct {
				MaxRows  int                    `json:"query_max_rows"`
				Settings runtimeconfig.Settings `json:"settings"`
			}{input.MaxRows, settings})
		}
		return
	case "/api/config/publish":
		var input publishBody
		if !readBody(w, r, &input) {
			return
		}
		if input.BaseVersion == nil || !h.validRows(input.MaxRows) {
			writeError(w, http.StatusBadRequest, "invalid_input")
			return
		}
		if !h.writable(w) {
			return
		}
		if len(input.Settings) == 0 {
			version, err = h.opts.Store.Publish(ctx, user.Actor, *input.BaseVersion, input.MaxRows)
		} else {
			version, err = h.opts.Store.PublishSettings(ctx, user.Actor, *input.BaseVersion, input.MaxRows, input.Settings)
		}
		if err == nil {
			h.recordEvent("config", fmt.Sprintf("v%d", version.ID), "publish")
		}
	case "/api/config/rollback":
		var input rollbackBody
		if !readBody(w, r, &input) {
			return
		}
		if input.BaseVersion == nil {
			writeError(w, http.StatusBadRequest, "invalid_input")
			return
		}
		if !h.writable(w) {
			return
		}
		version, err = h.opts.Store.Rollback(ctx, user.Actor, *input.BaseVersion, input.SourceVersion)
		if err == nil {
			h.recordEvent("config", fmt.Sprintf("v%d", version.ID), "rollback")
		}
	default:
		writeError(w, http.StatusNotFound, "not_found")
		return
	}
	storeResponse(w, version, err)
}

func (h *Handler) validRows(rows int) bool {
	return rows >= 1 && rows <= h.opts.BaselineRows
}

func (h *Handler) writable(w http.ResponseWriter) bool {
	if !h.opts.Supported {
		writeError(w, http.StatusConflict, "backend_unsupported")
		return false
	}
	return h.readable(w)
}

func (h *Handler) readable(w http.ResponseWriter) bool {
	if h.opts.Store == nil {
		writeError(w, http.StatusServiceUnavailable, "storage_unavailable")
		return false
	}
	return true
}

func (h *Handler) versions(w http.ResponseWriter, r *http.Request) {
	limit, before, ok := historyParameters(w, r)
	if ok && h.readable(w) {
		page, err := h.opts.Store.ListVersions(r.Context(), before, limit)
		storeResponse(w, page, err)
	}
}

func (h *Handler) adminAudit(w http.ResponseWriter, r *http.Request) {
	limit, before, ok := historyParameters(w, r)
	if ok && h.readable(w) {
		page, err := h.opts.Store.ListAdminAudit(r.Context(), before, limit)
		storeResponse(w, page, err)
	}
}

func (h *Handler) calls(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	limit, ok := pageLimit(query.Get("limit"))
	from, fromOK := filterTime(query.Get("from"))
	to, toOK := filterTime(query.Get("to"))
	filter := adminstore.CallFilter{
		Limit: limit, From: from, To: to, Tool: query.Get("tool"), Actor: query.Get("actor"),
		Outcome: query.Get("outcome"), Cursor: query.Get("cursor"),
	}
	if !ok || !fromOK || !toOK || utf8.RuneCountInString(filter.Tool) > 96 || utf8.RuneCountInString(filter.Actor) > 128 ||
		len(filter.Outcome) > 24 || len(filter.Cursor) > 512 {
		writeError(w, http.StatusBadRequest, "invalid_filter")
		return
	}
	if h.readable(w) {
		page, err := h.opts.Store.ListCalls(r.Context(), filter)
		storeResponse(w, page, err)
	}
}

func historyParameters(w http.ResponseWriter, r *http.Request) (int, uint64, bool) {
	query := r.URL.Query()
	limit, ok := pageLimit(query.Get("limit"))
	before := uint64(0)
	if raw := query.Get("cursor"); raw != "" {
		value, err := strconv.ParseUint(raw, 10, 64)
		before = value
		ok = ok && err == nil && value > 0
	}
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid_filter")
	}
	return limit, before, ok
}

func pageLimit(raw string) (int, bool) {
	if raw == "" {
		return adminstore.DefaultPageSize, true
	}
	n, err := strconv.Atoi(raw)
	return n, err == nil && n >= 1 && n <= adminstore.MaxPageSize
}

func filterTime(raw string) (time.Time, bool) {
	if raw == "" {
		return time.Time{}, true
	}
	t, err := time.Parse(time.RFC3339Nano, raw)
	return t.UTC(), err == nil
}

func readBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	media, _, err := mime.ParseMediaType(singleHeader(r, "Content-Type"))
	if err != nil || media != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "json_required")
		return false
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxWriteBody))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_input")
		return false
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		writeError(w, http.StatusBadRequest, "invalid_input")
		return false
	}
	return true
}

func storeResponse(w http.ResponseWriter, result any, err error) {
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, result)
	case errors.Is(err, adminstore.ErrInvalid):
		writeError(w, http.StatusBadRequest, "invalid_input")
	case errors.Is(err, adminstore.ErrNotFound):
		writeError(w, http.StatusNotFound, "version_not_found")
	case errors.Is(err, adminstore.ErrConflict):
		writeError(w, http.StatusConflict, "version_conflict")
	case errors.Is(err, adminstore.ErrCommitUnknown):
		writeError(w, http.StatusServiceUnavailable, "commit_unknown_read_current")
	default:
		writeError(w, http.StatusServiceUnavailable, "storage_unavailable")
	}
}

func writeError(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, map[string]string{"error": code})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
