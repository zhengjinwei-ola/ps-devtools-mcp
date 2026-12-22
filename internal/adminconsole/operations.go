package adminconsole

import (
	"context"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/olaola-chat/ps-devtools-mcp/internal/adminstore"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testdeploy"
)

type processOperations interface {
	Status(context.Context, testdeploy.ProcessActionInput) (testdeploy.ProcessStatusOutput, error)
	Restart(context.Context, testdeploy.ProcessActionInput) (testdeploy.RestartProcessesOutput, error)
}

type flowOperations interface {
	ListServices(context.Context, testdeploy.ListServicesInput) (testdeploy.ListServicesOutput, error)
	Plan(context.Context, testdeploy.DeploymentInput) (testdeploy.CommandOutput, error)
	Start(context.Context, testdeploy.DeploymentInput) (testdeploy.StartDeploymentOutput, error)
}

type operationStore interface {
	InsertOpsAudit(context.Context, adminstore.OpsAudit) error
	ListOpsAudit(context.Context, uint64, int) (adminstore.Page[adminstore.OpsAudit], error)
}

type Operations struct {
	Processes processOperations
	Inventory interface {
		Status(context.Context) []testdeploy.InventoryStatus
	}
	Discovery interface {
		Status(context.Context) ([]testdeploy.InventoryStatus, bool)
	}
	Flow    flowOperations
	Logs    processLogReader
	Runtime runtimeReader
	Probes  []ModuleProbe
	Logger  *log.Logger
}

func (h *Handler) flowServices(w http.ResponseWriter, r *http.Request) {
	flow := h.opts.Operations.Flow
	if flow == nil {
		writeJSON(w, http.StatusOK, testdeploy.ListServicesOutput{Services: []string{}})
		return
	}
	result, err := flow.ListServices(r.Context(), testdeploy.ListServicesInput{})
	storeResponse(w, result, err)
}

func (h *Handler) flowPlan(w http.ResponseWriter, r *http.Request) {
	flow := h.opts.Operations.Flow
	if flow == nil {
		writeError(w, http.StatusServiceUnavailable, "flow_unavailable")
		return
	}
	query := r.URL.Query()
	input := testdeploy.DeploymentInput{Service: query.Get("service")}
	if selectors := query.Get("processes"); selectors != "" {
		input.Processes = strings.Split(selectors, ",")
	}
	result, err := flow.Plan(r.Context(), input)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_flow_target")
		return
	}
	writeJSON(w, http.StatusOK, result)
}

type operationResult struct {
	Outcome       string                               `json:"outcome"`
	AuditRecorded bool                                 `json:"audit_recorded"`
	DeploymentID  string                               `json:"deployment_id,omitempty"`
	Processes     []testdeploy.ProcessDeploymentResult `json:"processes,omitempty"`
}

func (h *Handler) runOperation(w http.ResponseWriter, r *http.Request, user identity, isFlow bool) {
	var input testdeploy.ProcessActionInput
	if !readBody(w, r, &input) {
		return
	}
	if len(input.Processes) > 32 || len(input.Service) > 64 || slices.ContainsFunc(input.Processes, func(p string) bool { return len(p) > 128 }) {
		writeError(w, http.StatusBadRequest, "invalid_target")
		return
	}
	store, ok := h.opts.Store.(operationStore)
	if !ok {
		writeError(w, http.StatusServiceUnavailable, "ops_audit_unavailable")
		return
	}
	ctx := r.Context()
	var result operationResult
	action := "process_restart"
	status := http.StatusOK
	if isFlow {
		action = "flow_start"
		flow := h.opts.Operations.Flow
		if flow == nil {
			writeError(w, http.StatusServiceUnavailable, "flow_unavailable")
			return
		}
		target := testdeploy.DeploymentInput{Service: input.Service, Processes: input.Processes}
		if _, err := flow.Plan(ctx, target); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_flow_target")
			return
		}
		start, err := flow.Start(ctx, target)
		if err == nil {
			result.Outcome = string(start.Status)
			result.DeploymentID = start.DeploymentID
		} else {
			result.Outcome, status = failedOperation(ctx)
		}
	} else {
		if input.Service == "ps-devtools-mcp" || slices.ContainsFunc(input.Processes, func(p string) bool {
			return strings.Contains(p, "ps-devtools-mcp")
		}) {
			writeError(w, http.StatusBadRequest, "self_restart_forbidden")
			return
		}
		if (input.Service != "psl-be-partystar" && input.Service != "psl-be-room") || testdeploy.ValidateProcessAction(input) != nil {
			writeError(w, http.StatusBadRequest, "invalid_restart_target")
			return
		}
		processes := h.opts.Operations.Processes
		if processes == nil {
			writeError(w, http.StatusServiceUnavailable, "process_operations_unavailable")
			return
		}
		restart, err := processes.Restart(ctx, input)
		result.Processes = restart.Processes
		result.Outcome = "success"
		if err != nil {
			result.Outcome, status = failedOperation(ctx)
		}
	}
	// Keep the audit write bounded while allowing it to record a timed-out action.
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	err := store.InsertOpsAudit(auditCtx, adminstore.OpsAudit{
		Actor: user.Actor, Action: action, Service: input.Service, Targets: input.Processes,
		Outcome: result.Outcome, CreatedAt: time.Now().UTC(),
	})
	result.AuditRecorded = err == nil
	if err != nil && h.opts.Operations.Logger != nil {
		h.opts.Operations.Logger.Printf("operation=%s stage=audit service=%q outcome=%s audit_recorded=false", action, input.Service, result.Outcome)
	}
	h.recordEvent("ops", input.Service, action+":"+result.Outcome)
	writeJSON(w, status, result)
}

func failedOperation(ctx context.Context) (string, int) {
	if ctx.Err() != nil {
		return "unknown", http.StatusGatewayTimeout
	}
	return "failed", http.StatusBadGateway
}

func (h *Handler) opsAudit(w http.ResponseWriter, r *http.Request) {
	limit, before, ok := historyParameters(w, r)
	if !ok {
		return
	}
	store, ok := h.opts.Store.(operationStore)
	if !ok {
		writeError(w, http.StatusServiceUnavailable, "ops_audit_unavailable")
		return
	}
	result, err := store.ListOpsAudit(r.Context(), before, limit)
	storeResponse(w, result, err)
}

func (h *Handler) callStats(w http.ResponseWriter, r *http.Request) {
	from, fromOK := filterTime(r.URL.Query().Get("from"))
	to, toOK := filterTime(r.URL.Query().Get("to"))
	if !fromOK || !toOK {
		writeError(w, http.StatusBadRequest, "invalid_filter")
		return
	}
	store, ok := h.opts.Store.(interface {
		CallStats(context.Context, time.Time, time.Time) (adminstore.CallStatistics, error)
	})
	if !ok {
		writeError(w, http.StatusServiceUnavailable, "call_stats_unavailable")
		return
	}
	result, err := store.CallStats(r.Context(), from, to)
	if err == adminstore.ErrStatsWindow {
		writeError(w, http.StatusBadRequest, "invalid_filter")
		return
	}
	storeResponse(w, result, err)
}
