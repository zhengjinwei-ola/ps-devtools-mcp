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

type FlowService struct {
	targets map[string]string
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
			if s.targets[def.name] != "" {
				out.Services = append(out.Services, def.name)
			}
		}
	}
	return out, nil
}

func (s *FlowService) ListProcesses(_ context.Context, input ProcessesInput) (ProcessesOutput, error) {
	name, _, err := s.target(input.Service)
	if err != nil {
		return ProcessesOutput{}, err
	}
	out := ProcessesOutput{Processes: []string{}}
	if name != "partystar-item" {
		out.Message = "Process options are managed by the Flow pipeline; this tool does not list them."
	}
	return out, nil
}

func knownFlowService(name string) bool {
	return slices.ContainsFunc(flowServices, func(def flowServiceDefinition) bool { return def.name == name })
}

func (s *FlowService) target(service string) (string, string, error) {
	name := canonicalFlowService(service)
	if !knownFlowService(name) {
		return "", "", errors.New("service is not allowlisted for Flow")
	}
	if s == nil || s.targets[name] == "" {
		return "", "", errors.New("Flow webhook is not configured for this service")
	}
	return name, s.targets[name], nil
}

func (s *FlowService) request(input DeploymentInput) (string, string, map[string]string, error) {
	if input.KeepBackups != 0 && input.KeepBackups != 3 {
		return "", "", nil, errors.New("Flow does not support non-default keep_backups")
	}
	name, endpoint, err := s.target(input.Service)
	if err != nil {
		return "", "", nil, err
	}
	processes := input.Processes
	if name == "partystar-item" {
		if len(processes) != 0 {
			return "", "", nil, errors.New("fixed Flow target does not accept processes")
		}
		return name, endpoint, map[string]string{}, nil
	}
	if len(processes) == 0 || len(processes) > 32 {
		return "", "", nil, errors.New("provide 1 to 32 Flow process selectors")
	}
	for i, p := range processes {
		if !flowOptionPattern.MatchString(p) || slices.Contains(processes[:i], p) {
			return "", "", nil, errors.New("invalid or duplicate Flow process selector")
		}
	}
	value := processes[0]
	if len(processes) > 1 {
		encoded, _ := json.Marshal(processes)
		value = string(encoded)
	}
	return name, endpoint, map[string]string{"DEPLOY_SERVER": value}, nil
}

func (s *FlowService) Plan(_ context.Context, input DeploymentInput) (CommandOutput, error) {
	name, _, payload, err := s.request(input)
	if err != nil {
		return CommandOutput{}, err
	}
	body, _ := json.Marshal(payload)
	return CommandOutput{Output: fmt.Sprintf("Flow service=%s payload=%s; no request sent", name, body)}, nil
}

func (s *FlowService) Start(ctx context.Context, input DeploymentInput) (StartDeploymentOutput, error) {
	name, endpoint, payload, err := s.request(input)
	if err != nil {
		return StartDeploymentOutput{}, err
	}
	id, err := newDeploymentID()
	if err != nil {
		return StartDeploymentOutput{}, err
	}
	started := time.Now().UTC()
	status, message := s.client.trigger(ctx, endpoint, payload)
	completed := time.Now().UTC()
	task := DeploymentTask{DeploymentID: id, Service: name, Processes: append([]string{}, input.Processes...), Status: status, Stage: "flow_trigger", StartedAt: started, CompletedAt: &completed, DurationMS: completed.Sub(started).Milliseconds(), Slack: map[string]NotificationDelivery{}, Logs: []string{message}}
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
