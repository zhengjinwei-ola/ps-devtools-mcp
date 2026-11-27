package testdeploy

import (
	"context"
	"errors"
	"io"
	"log"
	"reflect"
	"strings"
	"testing"
	"time"
)

type fakeRunner struct {
	args             []string
	output           string
	err              error
	reachDeployPhase bool
}

type fakeNotifier struct {
	events []DeploymentNotification
	err    error
}

func (n *fakeNotifier) Notify(_ context.Context, event DeploymentNotification) error {
	n.events = append(n.events, event)
	return n.err
}

func (r *fakeRunner) Run(_ context.Context, onDeploying func(), args ...string) (string, error) {
	r.args = append([]string(nil), args...)
	if r.reachDeployPhase && onDeploying != nil {
		onDeploying()
	}
	if r.output == "" && r.err == nil {
		return "go.ps_http\ngo.ps_rpc\n", nil
	}
	return r.output, r.err
}

func TestCommandRunnerIncludesOutputInError(t *testing.T) {
	runner := commandRunner{path: "/bin/sh"}
	_, err := runner.Run(context.Background(), nil, "-c", "printf 'git fetch failed' >&2; exit 128")
	if err == nil {
		t.Fatal("expected command failure")
	}
	if !strings.Contains(err.Error(), "exit status 128") || !strings.Contains(err.Error(), "git fetch failed") {
		t.Fatalf("error = %q, want exit status and command output", err)
	}
}

func TestCommandRunnerReportsDeployPhaseMarker(t *testing.T) {
	reached := false
	runner := commandRunner{path: "/bin/sh"}
	_, err := runner.Run(context.Background(), func() { reached = true }, "-c", "printf '[deploy-server] phase=deploying\\n'")
	if err != nil {
		t.Fatal(err)
	}
	if !reached {
		t.Fatal("expected deployment phase callback")
	}
}

func TestCommandRunnerCancelsDeploymentProcessGroup(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	startedAt := time.Now()
	runner := commandRunner{path: "/bin/sh"}
	_, err := runner.Run(ctx, nil, "-c", "sleep 30")
	if err == nil {
		t.Fatal("expected canceled command error")
	}
	if elapsed := time.Since(startedAt); elapsed > 3*time.Second {
		t.Fatalf("canceled command took %s", elapsed)
	}
}

func TestDeployReturnsCommandOutputOnFailure(t *testing.T) {
	runner := &fakeRunner{output: "remote failure\n", err: errors.New("exit status 128")}
	service := NewServiceWithRunner(runner, log.New(io.Discard, "", 0))
	output, err := service.Deploy(context.Background(), DeploymentInput{
		Service: "psl-be-partystar", Processes: []string{"http"},
	})
	if err == nil {
		t.Fatal("expected deployment failure")
	}
	if output.Output != "remote failure\n" {
		t.Fatalf("output = %q, want runner output", output.Output)
	}
}

func TestDeployNotifiesCompilingDeployingAndSucceeded(t *testing.T) {
	runner := &fakeRunner{output: "deployed\n", reachDeployPhase: true}
	notifier := &fakeNotifier{}
	service := NewServiceWithRunnerAndNotifier(runner, notifier, log.New(io.Discard, "", 0))
	_, err := service.Deploy(context.Background(), DeploymentInput{
		Service: "psl-be-partystar", Processes: []string{"http"}, SkipTests: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(notifier.events) != 3 || notifier.events[0].Status != DeploymentCompiling || notifier.events[1].Status != DeploymentDeploying || notifier.events[2].Status != DeploymentSucceeded {
		t.Fatalf("events = %#v", notifier.events)
	}
	if notifier.events[2].Duration < 0 {
		t.Fatalf("duration = %s", notifier.events[2].Duration)
	}
}

func TestSelfDeployDoesNotDuplicateScriptSuccessNotification(t *testing.T) {
	runner := &fakeRunner{output: "[deploy-server] self-deploy Slack success sent\n", reachDeployPhase: true}
	notifier := &fakeNotifier{}
	service := NewServiceWithRunnerAndNotifier(runner, notifier, log.New(io.Discard, "", 0))
	var delivery NotificationDelivery
	_, err := service.deploy(context.Background(), DeploymentInput{
		Service: "ps-devtools-mcp", Processes: []string{"ps-devtools-mcp"},
	}, func(event DeploymentEvent) {
		if event.Notification.Status == DeploymentSucceeded {
			delivery = event.Delivery
		}
	})
	if err != nil || len(notifier.events) != 2 || delivery.Status != "sent" {
		t.Fatalf("err=%v, notifications=%v, success delivery=%+v", err, notifier.events, delivery)
	}
}

func TestDeployFailureNotificationDoesNotReplaceDeployError(t *testing.T) {
	deployErr := errors.New("exit status 128")
	runner := &fakeRunner{output: "remote failure\n", err: deployErr}
	notifier := &fakeNotifier{err: errors.New("Slack unavailable")}
	service := NewServiceWithRunnerAndNotifier(runner, notifier, log.New(io.Discard, "", 0))
	_, err := service.Deploy(context.Background(), DeploymentInput{
		Service: "psl-be-partystar", Processes: []string{"rpc"},
	})
	if !errors.Is(err, deployErr) {
		t.Fatalf("error = %v, want deployment error", err)
	}
	if len(notifier.events) != 2 || notifier.events[1].Status != DeploymentCompileFailed {
		t.Fatalf("events = %#v", notifier.events)
	}
}

func TestDeployNotifiesDeploymentFailureAfterDeployPhase(t *testing.T) {
	runner := &fakeRunner{output: "restart failed\n", err: errors.New("exit status 1"), reachDeployPhase: true}
	notifier := &fakeNotifier{}
	service := NewServiceWithRunnerAndNotifier(runner, notifier, log.New(io.Discard, "", 0))
	_, err := service.Deploy(context.Background(), DeploymentInput{Service: "psl-be-partystar", Processes: []string{"http"}})
	if err == nil {
		t.Fatal("expected deployment failure")
	}
	if len(notifier.events) != 3 || notifier.events[2].Status != DeploymentFailed {
		t.Fatalf("events = %#v", notifier.events)
	}
}

func TestDeployBuildsOnlyValidatedArguments(t *testing.T) {
	runner := &fakeRunner{}
	service := NewServiceWithRunner(runner, log.New(io.Discard, "", 0))
	_, err := service.Deploy(context.Background(), DeploymentInput{
		Service: "psl-be-partystar", Processes: []string{"http", "cmd.activity"}, SkipTests: true, KeepBackups: 5,
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"deploy", "psl-be-partystar", "http", "cmd.activity", "--skip-tests", "--keep-backups", "5"}
	if !reflect.DeepEqual(runner.args, want) {
		t.Fatalf("args = %#v, want %#v", runner.args, want)
	}
}

func TestRoomDeployBuildsOnlyValidatedArguments(t *testing.T) {
	runner := &fakeRunner{}
	service := NewServiceWithRunner(runner, log.New(io.Discard, "", 0))
	_, err := service.Deploy(context.Background(), DeploymentInput{
		Service: "psl-be-room", Processes: []string{"http", "rpc", "cmd.special.refresh"}, SkipTests: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"deploy", "psl-be-room", "http", "rpc", "cmd.special.refresh", "--skip-tests"}
	if !reflect.DeepEqual(runner.args, want) {
		t.Fatalf("args = %#v, want %#v", runner.args, want)
	}
}

func TestStatusAndRestartReturnStructuredProcesses(t *testing.T) {
	statusRunner := &fakeRunner{output: "go.ps_rpc RUNNING pid 123, uptime 0:00:01\n"}
	service := NewServiceWithRunner(statusRunner, log.New(io.Discard, "", 0))
	status, err := service.Status(context.Background(), ProcessActionInput{Service: "psl-be-partystar", Processes: []string{"rpc"}})
	if err != nil || len(status.Processes) != 1 || status.Processes[0].PID != 123 {
		t.Fatalf("status = %#v, error = %v", status, err)
	}
	if want := []string{"status", "psl-be-partystar", "rpc"}; !reflect.DeepEqual(statusRunner.args, want) {
		t.Fatalf("args = %#v, want %#v", statusRunner.args, want)
	}

	restartRunner := &fakeRunner{output: "[deploy-server] restarting go.ps_rpc (2/5)\ngo.ps_rpc RUNNING pid 456, uptime 0:00:01\n"}
	service = NewServiceWithRunner(restartRunner, log.New(io.Discard, "", 0))
	restarted, err := service.Restart(context.Background(), ProcessActionInput{Service: "psl-be-partystar", Processes: []string{"rpc"}})
	if err != nil || len(restarted.Processes) != 1 || restarted.Processes[0].RestartAttempts != 2 || restarted.Processes[0].PID != 456 {
		t.Fatalf("restart = %#v, error = %v", restarted, err)
	}
}

func TestDeployRejectsUnapprovedInput(t *testing.T) {
	tests := []DeploymentInput{
		{Service: "other", Processes: []string{"http"}},
		{Service: "psl-be-partystar", Processes: []string{"../../bin/sh"}},
		{Service: "psl-be-partystar", Processes: []string{"http"}, KeepBackups: 21},
		{Service: "psl-be-room", Processes: []string{"room.cmd../../escape"}},
	}
	for _, input := range tests {
		runner := &fakeRunner{}
		service := NewServiceWithRunner(runner, log.New(io.Discard, "", 0))
		if _, err := service.Deploy(context.Background(), input); err == nil {
			t.Fatalf("input %#v was unexpectedly accepted", input)
		}
		if runner.args != nil {
			t.Fatalf("runner called for rejected input %#v", input)
		}
	}
}

func TestListProcessesParsesLines(t *testing.T) {
	runner := &fakeRunner{}
	service := NewServiceWithRunner(runner, log.New(io.Discard, "", 0))
	output, err := service.ListProcesses(context.Background(), ProcessesInput{Service: "psl-be-partystar"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"go.ps_http", "go.ps_rpc"}; !reflect.DeepEqual(output.Processes, want) {
		t.Fatalf("processes = %#v, want %#v", output.Processes, want)
	}
}

func TestValidateServiceAllowlist(t *testing.T) {
	for _, service := range []string{"psl-be-partystar", "psl-be-room", "ps-devtools-mcp", "oversea-server"} {
		if err := validateService(service); err != nil {
			t.Fatalf("validateService(%q) = %v, want nil", service, err)
		}
	}
	for _, service := range []string{"", "unknown-service", "psl-be-oversea-server"} {
		if err := validateService(service); err == nil {
			t.Fatalf("validateService(%q) unexpectedly accepted", service)
		}
	}
}

func TestValidateDeploymentOverseaSelectors(t *testing.T) {
	for _, selector := range []string{"xs.admin", "xs.cmd", "xs.room.proc"} {
		input := DeploymentInput{Service: "oversea-server", Processes: []string{selector}}
		if err := validateDeployment(input); err != nil {
			t.Fatalf("selector %q was rejected: %v", selector, err)
		}
	}
	// Service-specific selector mapping (e.g. bare http/rpc/cmd.* for oversea)
	// is enforced by deploy-server.sh map_selector; this layer only gates the
	// generic selector shape.
	for _, selector := range []string{"xs../../escape", "admin"} {
		input := DeploymentInput{Service: "oversea-server", Processes: []string{selector}}
		if err := validateDeployment(input); err == nil {
			t.Fatalf("selector %q was unexpectedly accepted for oversea-server", selector)
		}
	}
}

func TestValidateDeploymentSelfDeploySelector(t *testing.T) {
	input := DeploymentInput{Service: "ps-devtools-mcp", Processes: []string{"ps-devtools-mcp"}}
	if err := validateDeployment(input); err != nil {
		t.Fatalf("ps-devtools-mcp selector was rejected: %v", err)
	}
}
