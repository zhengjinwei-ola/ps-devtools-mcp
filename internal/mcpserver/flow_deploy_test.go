package mcpserver

import (
	"context"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testdeploy"
)

type retiredBackendSpy struct{ t *testing.T }

func (s retiredBackendSpy) Status(context.Context, testdeploy.ProcessActionInput) (testdeploy.ProcessStatusOutput, error) {
	return testdeploy.ProcessStatusOutput{}, nil
}
func (s retiredBackendSpy) Restart(context.Context, testdeploy.ProcessActionInput) (testdeploy.RestartProcessesOutput, error) {
	return testdeploy.RestartProcessesOutput{}, nil
}
func (s retiredBackendSpy) ListServices(context.Context, testdeploy.ListServicesInput) (testdeploy.ListServicesOutput, error) {
	panic("legacy list")
}
func (s retiredBackendSpy) ListProcesses(context.Context, testdeploy.ProcessesInput) (testdeploy.ProcessesOutput, error) {
	panic("legacy list")
}
func (s retiredBackendSpy) Plan(context.Context, testdeploy.DeploymentInput) (testdeploy.CommandOutput, error) {
	panic("legacy plan")
}
func (s retiredBackendSpy) Deploy(context.Context, testdeploy.DeploymentInput) (testdeploy.CommandOutput, error) {
	s.t.Error("legacy deploy called")
	return testdeploy.CommandOutput{}, nil
}

type retiredJobsSpy struct {
	t *testing.T
	stubDeploymentJobService
}

func (s retiredJobsSpy) Start(context.Context, testdeploy.DeploymentInput) (testdeploy.StartDeploymentOutput, error) {
	s.t.Error("legacy start called")
	return testdeploy.StartDeploymentOutput{}, nil
}
func (s retiredJobsSpy) Cancel(context.Context, testdeploy.DeploymentIDInput) (testdeploy.CancelDeploymentOutput, error) {
	s.t.Error("legacy cancel called")
	return testdeploy.CancelDeploymentOutput{}, nil
}

func TestLegacyDeploymentToolsNeverCallOldBackend(t *testing.T) {
	ctx := t.Context()
	s, c := mcp.NewInMemoryTransports()
	server, err := New(Services{TestDeploy: retiredBackendSpy{t}, TestDeployJobs: retiredJobsSpy{t: t}}).Connect(ctx, s, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	client, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, c, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	for tool, want := range map[string]string{"deploy_test_service": "start_test_deployment", "cancel_test_deployment": "Flow", "start_test_deployment": "not configured"} {
		args := map[string]any{"service": "psl-be-partystar", "processes": []string{"http"}}
		if tool == "cancel_test_deployment" {
			args = map[string]any{"deployment_id": "dep_legacy"}
		}
		result, err := client.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		if !result.IsError || len(result.Content) == 0 || !strings.Contains(result.Content[0].(*mcp.TextContent).Text, want) {
			t.Errorf("%s = %+v, want tool error containing %q", tool, result, want)
		}
	}
}
