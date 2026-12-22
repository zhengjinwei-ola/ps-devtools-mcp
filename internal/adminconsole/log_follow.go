package adminconsole

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/olaola-chat/ps-devtools-mcp/internal/processlogs"
)

// LogFollower and LogSearcher are satisfied by *processlogs.Service
// (structurally asserted in the processlogs package tests).
type LogFollower interface {
	Follow(ctx context.Context, input processlogs.FollowInput) (processlogs.FollowOutput, error)
}

type LogSearcher interface {
	Search(ctx context.Context, input processlogs.SearchInput) (processlogs.SearchOutput, error)
}

type logFollowReader = LogFollower

type logSearchReader = LogSearcher

// logFollow serves GET api/logs/follow — a read-only polling endpoint with an
// opaque HMAC cursor. Viewer and admin both allowed; bounded query contract.
func (h *Handler) logFollow(w http.ResponseWriter, r *http.Request) {
	if len(r.URL.RawQuery) > 1024 {
		writeError(w, http.StatusBadRequest, "invalid_log_target")
		return
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_log_target")
		return
	}
	for key, values := range q {
		if (key != "source" && key != "cursor" && key != "lines") || len(values) != 1 {
			writeError(w, http.StatusBadRequest, "invalid_log_target")
			return
		}
	}
	source, cursor := q.Get("source"), q.Get("cursor")
	if source == "" || source != strings.TrimSpace(source) || len(cursor) > 160 {
		writeError(w, http.StatusBadRequest, "invalid_log_target")
		return
	}
	lines := 0
	if q.Has("lines") {
		parsed, err := strconv.Atoi(q.Get("lines"))
		if err != nil || parsed < 1 || parsed > 200 {
			writeError(w, http.StatusBadRequest, "invalid_log_target")
			return
		}
		lines = parsed
	}
	follower, ok := h.opts.Operations.Logs.(logFollowReader)
	if !ok {
		writeError(w, http.StatusServiceUnavailable, "process_logs_unavailable")
		return
	}
	result, err := follower.Follow(r.Context(), processlogs.FollowInput{Source: source, Cursor: cursor, Lines: lines})
	if err != nil {
		writeError(w, http.StatusBadGateway, "log_follow_failed")
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// logSearch serves POST api/logs/search. It is read-only but deliberately
// routed through the admin-only write gate (CSRF + admin role) per the plan.
func (h *Handler) logSearch(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Sources []string `json:"sources"`
		From    string   `json:"from"`
		To      string   `json:"to"`
		Level   string   `json:"level"`
		Kind    string   `json:"kind"`
		Value   string   `json:"value"`
		Limit   int      `json:"limit"`
	}
	if !readBody(w, r, &body) {
		return
	}
	if len(body.Sources) < 1 || len(body.Sources) > 3 || body.From == "" || body.To == "" {
		writeError(w, http.StatusBadRequest, "invalid_log_target")
		return
	}
	searcher, ok := h.opts.Operations.Logs.(logSearchReader)
	if !ok {
		writeError(w, http.StatusServiceUnavailable, "process_logs_unavailable")
		return
	}
	result, err := searcher.Search(r.Context(), processlogs.SearchInput{
		Sources: body.Sources, From: body.From, To: body.To,
		Level: body.Level, Kind: body.Kind, Value: body.Value, Limit: body.Limit,
	})
	if err != nil {
		writeError(w, http.StatusBadGateway, "log_search_failed")
		return
	}
	writeJSON(w, http.StatusOK, result)
}
