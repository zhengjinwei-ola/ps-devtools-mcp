package adminconsole

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/olaola-chat/ps-devtools-mcp/internal/adminstore"
	"github.com/olaola-chat/ps-devtools-mcp/internal/runtimeconfig"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testlab"
)

type TestLabStatus struct {
	Available bool                          `json:"available"`
	State     string                        `json:"state"`
	Settings  runtimeconfig.TestLabSettings `json:"settings"`
}

func (h *Handler) testLabStatus() TestLabStatus {
	if h.opts.TestLabStatus != nil {
		return h.opts.TestLabStatus()
	}
	return TestLabStatus{State: "unavailable", Settings: runtimeconfig.BaselineSettings().TestLab}
}

func (h *Handler) labStatus(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, h.testLabStatus())
}

// LabService adapts the shared MCP Lab service to the console. Return the same
// report page used by MCP and, when available, a pending count from the same
// snapshot. The console projects out Markdown and viewer evidence.
// Actor is the authenticated console identity. The service owns authorization
// of domain operations, idempotency, lease checks and atomic stop semantics.
type LabService interface {
	ListBots(context.Context, LabBotQuery) (LabPage[LabBot], error)
	ListRuns(context.Context, LabRunQuery) (LabPage[LabRun], error)
	Report(context.Context, string, int) (testlab.Report, *int, error)
	Profiles(context.Context) ([]LabProfile, error)
	EditBot(context.Context, string, LabEditBot) (LabBot, error)
	CreateRun(context.Context, string, LabCreateRun) (LabRun, error)
	StopRun(context.Context, string, LabStopRun) (LabRun, error)
}

type LabAudit interface {
	InsertOpsAudit(context.Context, adminstore.OpsAudit) error
}

type LabBotQuery struct {
	Q, Tag, Cursor string
	Free, Refresh  bool
}

type LabRunQuery struct {
	Status, Cursor string
}

type LabPage[T any] struct {
	Items      []T    `json:"items"`
	NextCursor string `json:"next_cursor,omitempty"`
}

// Human-readable strings must be scrubbed by the adapter, including notes,
// account labels and evidence identifiers. Never map raw upstream bodies here.
type LabBot struct {
	UID       string     `json:"uid"`
	Alias     string     `json:"alias,omitempty"`
	Tags      []string   `json:"tags,omitempty"`
	Note      string     `json:"note,omitempty"`
	Revision  uint64     `json:"revision,omitempty,string"`
	LeaseRun  string     `json:"lease_run,omitempty"`
	Nickname  string     `json:"nickname,omitempty"`
	BigareaID string     `json:"bigarea_id,omitempty"`
	Balance   *string    `json:"balance,omitempty"`
	CPStatus  string     `json:"cp_status,omitempty"`
	SampledAt *time.Time `json:"sampled_at,omitempty"`
}

type LabRun = testlab.Run

type labReportRun struct {
	LabRun
	InFlight *int `json:"in_flight,omitempty"`
}

type labReport struct {
	Run     labReportRun   `json:"run"`
	Steps   []testlab.Step `json:"steps,omitempty"`
	NextSeq int            `json:"next_seq,omitempty"`
}

type LabProfile struct {
	Platform      string `json:"platform"`
	Language      string `json:"language"`
	ClientVersion string `json:"client_version,omitempty"`
}

type LabEditBot struct {
	UID      string   `json:"uid"`
	Revision uint64   `json:"revision,string"`
	Alias    string   `json:"alias"`
	Tags     []string `json:"tags"`
	Note     string   `json:"note"`
	Confirm  bool     `json:"confirm_side_effect"`
}

type LabCreateRun struct {
	CreateKey string   `json:"create_key"`
	Title     string   `json:"title"`
	UIDs      []string `json:"uids"`
	Budget    *int     `json:"budget,omitempty"`
	Confirm   bool     `json:"confirm_side_effect"`
}

type LabStopRun struct {
	RunID       string `json:"run_id"`
	OpID        string `json:"op_id"`
	ExpectedSeq *int   `json:"expected_seq"`
	Confirm     bool   `json:"confirm_side_effect"`
}

type LabError struct {
	Code         string
	ConflictUIDs []string
}

func (e *LabError) Error() string { return e.Code }

var labReads = []string{"/api/lab/bots", "/api/lab/runs", "/api/lab/report", "/api/lab/profiles"}
var labID = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func (h *Handler) labLogSearchAvailable() bool {
	_, ok := h.opts.Operations.Logs.(logSearchReader)
	return ok
}

func labUID(s string) bool {
	n, err := strconv.ParseUint(s, 10, 64)
	return err == nil && n > 0 && strconv.FormatUint(n, 10) == s
}

func labFailure(err error) (int, string, []string) {
	var failure *LabError
	if errors.As(err, &failure) && failure != nil {
		switch failure.Code {
		case "invalid_input":
			return 400, failure.Code, nil
		case "access_denied":
			return 403, failure.Code, nil
		case "not_found":
			return 404, failure.Code, nil
		case "bot_busy":
			var uids []string
			for _, uid := range failure.ConflictUIDs {
				if labUID(uid) && len(uids) < 16 {
					uids = append(uids, uid)
				}
			}
			return 409, failure.Code, uids
		case "stale_revision", "stale_sequence", "run_blocked", "key_conflict":
			return 409, failure.Code, nil
		case "rate_limited":
			return 429, failure.Code, nil
		case "commit_unknown":
			return 503, failure.Code, nil
		}
	}
	switch {
	case errors.Is(err, testlab.ErrInvalid), errors.Is(err, testlab.ErrInvalidBot):
		return 400, "invalid_input", nil
	case errors.Is(err, testlab.ErrNotFound):
		return 404, "not_found", nil
	case errors.Is(err, testlab.ErrBotBusy):
		return 409, "bot_busy", nil
	case errors.Is(err, testlab.ErrStaleRevision):
		return 409, "stale_revision", nil
	case errors.Is(err, testlab.ErrStaleSequence):
		return 409, "stale_sequence", nil
	case errors.Is(err, testlab.ErrConflict), errors.Is(err, testlab.ErrBotConflict):
		return 409, "key_conflict", nil
	case errors.Is(err, testlab.ErrBlocked):
		return 409, "run_blocked", nil
	case errors.Is(err, testlab.ErrRateLimited):
		return 429, "rate_limited", nil
	}
	return 503, "store_unavailable", nil
}

func (h *Handler) labRead(w http.ResponseWriter, r *http.Request, user identity) {
	lab := h.opts.Lab
	if lab == nil {
		writeError(w, 503, "lab_unavailable")
		return
	}
	ctx := r.Context()
	q := r.URL.Query()
	admin := user.Role == "admin"
	var result any
	var err error
	switch r.URL.Path {
	case "/api/lab/bots":
		// Viewer filter and cursor inputs must only operate on public fields.
		input := LabBotQuery{Cursor: q.Get("cursor"), Free: q.Get("free") == "true"}
		if admin {
			input.Q, input.Tag, input.Refresh = q.Get("q"), q.Get("tag"), q.Get("refresh") == "true"
		}
		var page LabPage[LabBot]
		page, err = lab.ListBots(ctx, input)
		if !admin && err == nil {
			items := make([]LabBot, 0, len(page.Items))
			for _, bot := range page.Items {
				items = append(items, LabBot{UID: bot.UID, Alias: bot.Alias, LeaseRun: bot.LeaseRun})
			}
			page.Items = items
		}
		result = page
	case "/api/lab/runs":
		result, err = lab.ListRuns(ctx, LabRunQuery{Status: q.Get("status"), Cursor: q.Get("cursor")})
	case "/api/lab/report":
		after := 0
		id := q.Get("run_id")
		if q.Has("after_seq") {
			after, err = strconv.Atoi(q.Get("after_seq"))
		}
		if err != nil || after < 0 || !labID.MatchString(id) {
			writeError(w, 400, "invalid_input")
			return
		}
		if !admin {
			after = 0
		}
		page, pending, reportErr := lab.Report(ctx, id, after)
		err = reportErr
		view := labReport{Run: labReportRun{LabRun: page.Run}}
		if admin {
			if pending == nil && after == 0 && page.NextSeq == 0 && len(page.Steps) == page.Run.LastSeq {
				count := 0
				for _, step := range page.Steps {
					if step.Outcome == "pending" {
						count++
					}
				}
				pending = &count
			}
			view.Run.InFlight, view.Steps, view.NextSeq = pending, page.Steps, page.NextSeq
		}
		result = view
	case "/api/lab/profiles":
		result, err = lab.Profiles(ctx)
	}
	if err != nil {
		status, code, _ := labFailure(err)
		writeError(w, status, code)
		return
	}
	writeJSON(w, 200, result)
}

func (h *Handler) labWrite(w http.ResponseWriter, r *http.Request, user identity) {
	lab := h.opts.Lab
	if lab == nil || h.opts.LabAudit == nil {
		writeError(w, 503, "lab_unavailable")
		return
	}
	ctx := r.Context()
	audit := adminstore.OpsAudit{Actor: user.Actor, Service: "test-lab", Outcome: "attempted", CreatedAt: time.Now().UTC()}
	var execute func() (any, error)
	switch r.URL.Path {
	case "/api/lab/bots/edit":
		var input LabEditBot
		if !readBody(w, r, &input) {
			return
		}
		if input.Confirm && labUID(input.UID) && input.Revision > 0 {
			audit.Action, audit.Targets = "lab_bot_edit", []string{input.UID}
			execute = func() (any, error) { return lab.EditBot(ctx, user.Actor, input) }
		}
	case "/api/lab/runs/create":
		var input LabCreateRun
		if !readBody(w, r, &input) {
			return
		}
		if input.Confirm && labID.MatchString(input.CreateKey) && len(input.UIDs) > 0 && len(input.UIDs) <= 16 &&
			!slices.ContainsFunc(input.UIDs, func(uid string) bool { return !labUID(uid) }) {
			audit.Action, audit.Targets = "lab_run_create", append([]string{input.CreateKey}, input.UIDs...)
			execute = func() (any, error) { return lab.CreateRun(ctx, user.Actor, input) }
		}
	case "/api/lab/runs/stop":
		var input LabStopRun
		if !readBody(w, r, &input) {
			return
		}
		if input.Confirm && labID.MatchString(input.RunID) && labID.MatchString(input.OpID) && input.ExpectedSeq != nil && *input.ExpectedSeq >= 0 {
			audit.Action, audit.Targets = "lab_run_stop", []string{input.RunID, input.OpID}
			execute = func() (any, error) { return lab.StopRun(ctx, user.Actor, input) }
		}
	}
	if execute == nil {
		writeError(w, 400, "invalid_input")
		return
	}
	// Require a durable attempt record before dispatch. Record the outcome even
	// when the request context is canceled, without retrying the mutation.
	if err := h.opts.LabAudit.InsertOpsAudit(ctx, audit); err != nil {
		writeError(w, 503, "lab_audit_unavailable")
		return
	}
	result, err := execute()
	status, code, uids := 200, "", []string(nil)
	audit.Outcome = "success"
	if err != nil {
		status, code, uids = labFailure(err)
		audit.Outcome = "rejected"
		if status == 503 {
			audit.Outcome = "unknown"
		}
		audit.Detail = code
	}
	audit.CreatedAt = time.Now().UTC()
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if err := h.opts.LabAudit.InsertOpsAudit(auditCtx, audit); err != nil {
		if h.opts.Operations.Logger != nil {
			h.opts.Operations.Logger.Printf("operation=%s stage=audit audit_recorded=false", audit.Action)
		}
		writeError(w, 503, "lab_audit_outcome_unknown")
		return
	}
	if code != "" {
		writeJSON(w, status, struct {
			Error        string   `json:"error"`
			ConflictUIDs []string `json:"conflict_uids,omitempty"`
		}{code, uids})
		return
	}
	writeJSON(w, status, result)
}
