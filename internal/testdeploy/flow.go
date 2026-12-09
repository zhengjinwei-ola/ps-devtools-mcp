package testdeploy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"time"
)

type flowServiceDefinition struct{ name, env string }

var flowServices = []flowServiceDefinition{
	{"partystar", "PS_MCP_FLOW_PARTYSTAR_WEBHOOK_URL"},
	{"room", "PS_MCP_FLOW_ROOM_WEBHOOK_URL"},
	{"oversea", "PS_MCP_FLOW_OVERSEA_WEBHOOK_URL"},
	{"banban_server", "PS_MCP_FLOW_BANBAN_SERVER_WEBHOOK_URL"},
	{"partystar-item", "PS_MCP_FLOW_PARTYSTAR_ITEM_WEBHOOK_URL"},
}

const (
	FlowTriggered DeploymentStatus = "triggered"
	FlowRejected  DeploymentStatus = "rejected"
	FlowUnknown   DeploymentStatus = "unknown"
)

type verifiedFlowSelection struct {
	Processes []string `json:"processes"`
	Variable  string   `json:"variable,omitempty"`
}

type flowTarget struct {
	url        string
	selections []verifiedFlowSelection
}

type FlowService struct {
	targets map[string]flowTarget
	client  flowClient
	history *Manager
}

func canonicalFlowService(name string) string {
	switch name {
	case "psl-be-partystar":
		return "partystar"
	case "psl-be-room":
		return "room"
	case "oversea-server":
		return "oversea"
	default:
		return name
	}
}

func (s *FlowService) ListServices(context.Context, ListServicesInput) (ListServicesOutput, error) {
	out := ListServicesOutput{Services: []string{}}
	if s != nil {
		for _, def := range flowServices {
			if target := s.targets[def.name]; target.url != "" && len(target.selections) > 0 {
				out.Services = append(out.Services, def.name)
			}
		}
	}
	return out, nil
}

func (s *FlowService) ListProcesses(_ context.Context, input ProcessesInput) (ProcessesOutput, error) {
	_, target, err := s.target(input.Service)
	if err != nil {
		return ProcessesOutput{}, err
	}
	options := []string{}
	for _, selection := range target.selections {
		for _, process := range selection.Processes {
			if !slices.Contains(options, process) {
				options = append(options, process)
			}
		}
	}
	slices.Sort(options)
	return ProcessesOutput{Processes: options}, nil
}

func knownFlowService(name string) bool {
	return slices.ContainsFunc(flowServices, func(def flowServiceDefinition) bool { return def.name == name })
}

func (s *FlowService) target(service string) (string, flowTarget, error) {
	name := canonicalFlowService(service)
	if !knownFlowService(name) {
		return "", flowTarget{}, errors.New("service is not allowlisted for Flow")
	}
	if s == nil || s.targets[name].url == "" {
		return "", flowTarget{}, errors.New("Flow webhook is not configured for this service")
	}
	target := s.targets[name]
	if len(target.selections) == 0 {
		return "", flowTarget{}, errors.New("no verified Flow target is configured for this service")
	}
	return name, target, nil
}

func (s *FlowService) selection(input DeploymentInput) (string, flowTarget, verifiedFlowSelection, error) {
	if input.KeepBackups != 0 && input.KeepBackups != 3 {
		return "", flowTarget{}, verifiedFlowSelection{}, errors.New("Flow does not support non-default keep_backups")
	}
	name, target, err := s.target(input.Service)
	if err != nil {
		return "", flowTarget{}, verifiedFlowSelection{}, err
	}
	for _, sel := range target.selections {
		if sameFlowProcesses(sel.Processes, input.Processes) {
			return name, target, sel, nil
		}
	}
	return "", flowTarget{}, verifiedFlowSelection{}, errors.New("requested processes do not match a verified Flow selection for this service")
}

func sameFlowProcesses(a, b []string) bool {
	// Config selections are already unique; check both membership directions
	// so duplicate caller options cannot stand in for a different option.
	if len(a) != len(b) {
		return false
	}
	for _, p := range a {
		if !slices.Contains(b, p) {
			return false
		}
	}
	return true
}

func (s *FlowService) Plan(_ context.Context, input DeploymentInput) (CommandOutput, error) {
	name, _, sel, err := s.selection(input)
	if err != nil {
		return CommandOutput{}, err
	}
	mode := "verified pipeline defaults"
	if sel.Variable != "" {
		mode = "verified character variable " + sel.Variable
	}
	return CommandOutput{Output: fmt.Sprintf("Flow service=%s processes=%v (%s); no request sent", name, sel.Processes, mode)}, nil
}

func (s *FlowService) Start(ctx context.Context, input DeploymentInput) (StartDeploymentOutput, error) {
	name, target, sel, err := s.selection(input)
	if err != nil {
		return StartDeploymentOutput{}, err
	}
	id, err := newDeploymentID()
	if err != nil {
		return StartDeploymentOutput{}, err
	}
	payload := map[string]string{}
	if sel.Variable != "" {
		value := sel.Processes[0]
		if len(sel.Processes) > 1 {
			encoded, _ := json.Marshal(sel.Processes)
			value = string(encoded)
		}
		payload[sel.Variable] = value
	}
	started := time.Now().UTC()
	status, message := s.client.trigger(ctx, target.url, payload)
	completed := time.Now().UTC()
	task := DeploymentTask{DeploymentID: id, Service: name, Processes: append([]string{}, sel.Processes...), Status: status, Stage: "flow_trigger", StartedAt: started, CompletedAt: &completed, DurationMS: completed.Sub(started).Milliseconds(), Slack: map[string]NotificationDelivery{}, Logs: []string{message}}
	if status != FlowTriggered {
		task.Error = message
	}
	s.history.recordFlowTrigger(task)
	// Return the ID even on rejection/ambiguity, so callers can inspect the
	// local record instead of interpreting a tool error as safe to retry.
	return StartDeploymentOutput{DeploymentID: id, Status: status, Message: message}, nil
}

func (m *Manager) recordFlowTrigger(task DeploymentTask) {
	m.mu.Lock()
	m.tasks[task.DeploymentID] = &managedTask{task: task}
	m.order = append(m.order, task.DeploymentID)
	m.pruneLocked()
	m.mu.Unlock()
	if m.history != nil {
		if err := m.history.Append(task); err != nil {
			m.logHistoryError("append", task.DeploymentID, err)
		}
	}
}

// flowConfigError intentionally omits config values, which may contain secrets.
func flowConfigError(key, problem string) error { return fmt.Errorf("%s: %s", key, problem) }
