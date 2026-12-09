package testdeploy

import (
	"net/http"
	"regexp"
	"strings"
)

// The documented general webhook puts its credential in one path segment.
var flowURLPattern = regexp.MustCompile(`^https://flow-openapi\.aliyun\.com/pipeline/webhook/[A-Za-z0-9_-]+$`)
var flowOptionPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

// NewFlowService loads server-owned webhook credentials. Flow owns the process options.
func NewFlowService(getenv func(string) string, transport http.RoundTripper, history *Manager) (*FlowService, error) {
	targets := make(map[string]string, len(flowServices))
	for _, def := range flowServices {
		endpoint := strings.TrimSpace(getenv(def.env))
		if endpoint == "" {
			continue
		}
		if !flowURLPattern.MatchString(endpoint) {
			return nil, flowConfigError(def.env, "expected the official HTTPS Flow general webhook URL")
		}
		targets[def.name] = endpoint
	}
	if history == nil {
		history = NewManager(nil)
	}
	return &FlowService{targets: targets, client: newFlowClient(transport), history: history}, nil
}
