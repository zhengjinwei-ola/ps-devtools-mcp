package testdeploy

import (
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
)

const FlowVerifiedTargetsEnv = "PS_MCP_FLOW_VERIFIED_TARGETS_JSON"

// The documented general webhook puts its credential in one path segment.
var flowURLPattern = regexp.MustCompile(`^https://flow-openapi\.aliyun\.com/pipeline/webhook/[A-Za-z0-9_-]+$`)
var flowOptionPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

// NewFlowService loads only server-owned webhook credentials and exact,
// operator-verified selections. A URL alone never enables a trigger.
func NewFlowService(getenv func(string) string, transport http.RoundTripper, history *Manager) (*FlowService, error) {
	targets := make(map[string]flowTarget, len(flowServices))
	for _, def := range flowServices {
		endpoint := strings.TrimSpace(getenv(def.env))
		if endpoint == "" {
			continue
		}
		if !flowURLPattern.MatchString(endpoint) {
			return nil, flowConfigError(def.env, "expected the official HTTPS Flow general webhook URL")
		}
		targets[def.name] = flowTarget{url: endpoint}
	}
	if raw := strings.TrimSpace(getenv(FlowVerifiedTargetsEnv)); raw != "" {
		if err := loadFlowSelections(raw, targets); err != nil {
			return nil, err
		}
	}
	if history == nil {
		history = NewManager(nil)
	}
	return &FlowService{targets: targets, client: newFlowClient(transport), history: history}, nil
}

func loadFlowSelections(raw string, targets map[string]flowTarget) error {
	invalid := func(problem string) error { return flowConfigError(FlowVerifiedTargetsEnv, problem) }
	var selections map[string][]verifiedFlowSelection
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&selections) != nil || selections == nil || decoder.Decode(new(any)) != io.EOF {
		return invalid("expected one JSON object of verified service selections")
	}
	seen := make(map[string]bool)
	for service, options := range selections {
		name := canonicalFlowService(service)
		if !knownFlowService(name) || seen[name] {
			return invalid("unsupported or duplicate service")
		}
		seen[name] = true
		target := targets[name]
		// Keep attestations in config when disabling a URL; the service still
		// cannot be discovered or triggered without the server-owned endpoint.
		for index, opt := range options {
			if !validFlowSelection(name, opt) {
				return invalid("invalid verified process selection")
			}
			for _, prev := range options[:index] {
				if sameFlowProcesses(prev.Processes, opt.Processes) || (prev.Variable == "" && opt.Variable == "") {
					return invalid("duplicate selection or conflicting pipeline defaults")
				}
			}
		}
		target.selections = options
		targets[name] = target
	}
	return nil
}

func validFlowSelection(service string, opt verifiedFlowSelection) bool {
	// Require explicit [] for a verified fixed target, not a missing/null field.
	if opt.Processes == nil {
		return false
	}
	if service == "partystar-item" {
		return len(opt.Processes) == 0 && opt.Variable == ""
	}
	if len(opt.Processes) == 0 || len(opt.Processes) > 32 {
		return false
	}
	switch opt.Variable {
	case "", "DEPLOY_SERVER":
	default:
		return false
	}
	for i, p := range opt.Processes {
		if !flowOptionPattern.MatchString(p) || p == "all" || slices.Contains(opt.Processes[:i], p) {
			return false
		}
		if service == "banban_server" && p != "cli_room_message" && p != "cli_mysql_to_es" && p != "cli_mysql_to_nsq" {
			return false
		}
	}
	return true
}
