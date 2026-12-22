package testdeploy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

const (
	defaultScriptPath = "/home/ecs-user/sh/deploy-server.sh"
	maxOutputBytes    = 64 << 10
	deployPhaseMarker = "[deploy-server] phase=deploying"
)

var selectorPattern = regexp.MustCompile(`^(?:all|http|rpc|cmd\.[A-Za-z0-9_.-]+|go\.ps_(?:http|rpc|cmd\.[A-Za-z0-9_-]+)|room\.(?:http|rpc|cmd\.[A-Za-z0-9_.-]+)|xs\.[A-Za-z0-9_.-]+|ps-devtools-mcp)$`)

type ListServicesInput struct{}
type ListServicesOutput struct {
	Services []string `json:"services"`
}
type ProcessesInput struct {
	Service string `json:"service" jsonschema:"Allowlisted test service name."`
}
type ProcessesOutput struct {
	Processes []string `json:"processes"`
	Message   string   `json:"message,omitempty"`
}
type DeploymentInput struct {
	Service     string   `json:"service" jsonschema:"Allowlisted test service name."`
	Processes   []string `json:"processes,omitempty" jsonschema:"Flow process selectors forwarded to DEPLOY_SERVER. Omit or use an empty list only for a fixed target."`
	SkipTests   bool     `json:"skip_tests,omitempty" jsonschema:"Deprecated compatibility field; ignored by Flow."`
	KeepBackups int      `json:"keep_backups,omitempty" jsonschema:"Deprecated compatibility field; only omitted, 0, or the former default 3 is accepted. Flow controls backups."`
}
type CommandOutput struct {
	Output string `json:"output"`
}

type ProcessActionInput struct {
	Service   string   `json:"service" jsonschema:"Allowlisted test service name."`
	Processes []string `json:"processes" jsonschema:"One or more allowlisted process selectors."`
}

type ProcessStatus struct {
	Process        string         `json:"process"`
	State          string         `json:"state"`
	PID            int            `json:"pid,omitempty"`
	Detail         string         `json:"detail,omitempty"`
	ObservedUptime *time.Duration `json:"-"`
}

type ProcessStatusOutput struct {
	Processes []ProcessStatus `json:"processes"`
	Quality   string          `json:"quality,omitempty"`
}

type RestartProcessesOutput struct {
	Processes []ProcessDeploymentResult `json:"processes"`
}

type Runner interface {
	Run(context.Context, func(), ...string) (string, error)
}

type DeploymentStatus string

const (
	DeploymentCompiling         DeploymentStatus = "compiling"
	DeploymentDeploying         DeploymentStatus = "deploying"
	DeploymentSucceeded         DeploymentStatus = "succeeded"
	DeploymentCompileFailed     DeploymentStatus = "compile_failed"
	DeploymentFailed            DeploymentStatus = "failed"
	DeploymentCanceled          DeploymentStatus = "canceled"
	DeploymentDeployedUnhealthy DeploymentStatus = "deployed_unhealthy"
	notificationTimeout                          = 5 * time.Second
)

type DeploymentNotification struct {
	Status    DeploymentStatus
	Service   string
	Processes []string
	SkipTests bool
	Duration  time.Duration
	Smoke     *SmokeSummary
}

type NotificationDelivery struct {
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
}

type DeploymentEvent struct {
	Notification DeploymentNotification
	Delivery     NotificationDelivery
}

type DeploymentNotifier interface {
	Notify(context.Context, DeploymentNotification) error
}

type commandRunner struct{ path string }

func (r commandRunner) Run(ctx context.Context, onDeploying func(), args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, r.path, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
			return err
		}
		return nil
	}
	cmd.WaitDelay = 5 * time.Second
	capture := &commandOutputCapture{onDeploying: onDeploying}
	cmd.Stdout = capture
	cmd.Stderr = capture
	err := cmd.Run()
	output := capture.Bytes()
	if len(output) > maxOutputBytes {
		output = output[len(output)-maxOutputBytes:]
		// The cut may start in the middle of a multi-byte character; drop the
		// leading partial rune so the truncated output stays valid UTF-8.
		for len(output) > 0 && !utf8.Valid(output) {
			output = output[1:]
		}
	}
	if err != nil {
		message := strings.TrimSpace(string(output))
		if message == "" {
			return "", fmt.Errorf("deploy command failed: %w", err)
		}
		// MCP error responses do not serialize CommandOutput. Include the bounded
		// command output in the error so callers can diagnose failed deployments.
		return string(output), fmt.Errorf("deploy command failed: %w\n%s", err, message)
	}
	return string(output), nil
}

type commandOutputCapture struct {
	mu          sync.Mutex
	buffer      bytes.Buffer
	onDeploying func()
	deployOnce  sync.Once
}

func (c *commandOutputCapture) Write(p []byte) (int, error) {
	c.mu.Lock()
	n, err := c.buffer.Write(p)
	deploying := c.onDeploying != nil && bytes.Contains(c.buffer.Bytes(), []byte(deployPhaseMarker))
	c.mu.Unlock()
	if deploying {
		c.deployOnce.Do(c.onDeploying)
	}
	return n, err
}

func (c *commandOutputCapture) Bytes() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]byte(nil), c.buffer.Bytes()...)
}

type Service struct {
	runner           Runner
	logger           *log.Logger
	notifier         DeploymentNotifier
	smoke            *SmokeChecker
	supervisorStatus bool
}

// NewServiceWithSupervisorStatus enables the fixed, read-only Supervisor query.
func NewServiceWithSupervisorStatus(logger *log.Logger) *Service {
	s := NewService(logger)
	s.supervisorStatus = true
	return s
}

func NewService(logger *log.Logger) *Service {
	return NewServiceWithOptions(nil, nil, nil, logger)
}

func NewServiceWithRunner(runner Runner, logger *log.Logger) *Service {
	return NewServiceWithOptions(runner, nil, nil, logger)
}

func NewServiceWithNotifier(notifier DeploymentNotifier, logger *log.Logger) *Service {
	return NewServiceWithOptions(nil, notifier, nil, logger)
}

func NewServiceWithRunnerAndNotifier(runner Runner, notifier DeploymentNotifier, logger *log.Logger) *Service {
	return NewServiceWithOptions(runner, notifier, nil, logger)
}

// NewServiceWithOptions 组装部署服务；runner 为 nil 时使用固定脚本路径，
// notifier/smoke 为 nil 时分别关闭 Slack 通知与部署后健康探针。
func NewServiceWithOptions(runner Runner, notifier DeploymentNotifier, smoke *SmokeChecker, logger *log.Logger) *Service {
	if runner == nil {
		runner = commandRunner{path: defaultScriptPath}
	}
	return &Service{runner: runner, logger: logger, notifier: notifier, smoke: smoke}
}

func (s *Service) ListServices(ctx context.Context, _ ListServicesInput) (ListServicesOutput, error) {
	output, err := s.runner.Run(ctx, nil, "list")
	if err != nil {
		return ListServicesOutput{}, err
	}
	return ListServicesOutput{Services: nonEmptyLines(output)}, nil
}

func (s *Service) ListProcesses(ctx context.Context, input ProcessesInput) (ProcessesOutput, error) {
	if err := validateService(input.Service); err != nil {
		return ProcessesOutput{}, err
	}
	output, err := s.runner.Run(ctx, nil, "processes", input.Service)
	if err != nil {
		return ProcessesOutput{}, err
	}
	return ProcessesOutput{Processes: nonEmptyLines(output)}, nil
}

func (s *Service) Plan(ctx context.Context, input DeploymentInput) (CommandOutput, error) {
	return s.runDeploymentCommand(ctx, "plan", input)
}

func (s *Service) Status(ctx context.Context, input ProcessActionInput) (ProcessStatusOutput, error) {
	if err := validateProcessAction(input); err != nil {
		return ProcessStatusOutput{}, err
	}
	if s.supervisorStatus {
		supPath := resolveSupervisorctlPath()
		if supPath == "" {
			supPath = supervisorStatusPath
		}
		return readSupervisorStatus(ctx, supPath, input)
	}
	if runner, ok := s.runner.(commandRunner); ok {
		if runner.path == defaultScriptPath && os.Getenv("PS_DEVTOOLS_SUPERVISOR_STATUS") != "0" {
			if supPath := resolveSupervisorctlPath(); supPath != "" {
				if result, err := readSupervisorStatus(ctx, supPath, input); err == nil {
					return result, nil
				}
			}
		}
		return readLegacyStatus(ctx, runner.path, input)
	}
	output, err := s.runner.Run(ctx, nil, append([]string{"status", input.Service}, input.Processes...)...)
	if err != nil {
		return ProcessStatusOutput{}, err
	}
	return ProcessStatusOutput{Processes: parseProcessStatuses(output)}, nil
}

func (s *Service) Restart(ctx context.Context, input ProcessActionInput) (RestartProcessesOutput, error) {
	if err := validateProcessAction(input); err != nil {
		return RestartProcessesOutput{}, err
	}
	output, err := s.runner.Run(ctx, nil, append([]string{"restart", input.Service}, input.Processes...)...)
	_, results := parseDeploymentOutput(output)
	return RestartProcessesOutput{Processes: results}, err
}

func (s *Service) Deploy(ctx context.Context, input DeploymentInput) (CommandOutput, error) {
	return s.deploy(ctx, input, nil)
}

func (s *Service) deploy(ctx context.Context, input DeploymentInput, observe func(DeploymentEvent)) (CommandOutput, error) {
	if err := validateDeployment(input); err != nil {
		return CommandOutput{}, err
	}
	startedAt := time.Now()
	s.notifyAndObserve(DeploymentNotification{Status: DeploymentCompiling, Service: input.Service, Processes: input.Processes, SkipTests: input.SkipTests}, observe)
	deploying := false
	output, err := s.runDeploymentCommand(ctx, "deploy", input, func() {
		deploying = true
		s.notifyAndObserve(DeploymentNotification{Status: DeploymentDeploying, Service: input.Service, Processes: input.Processes, SkipTests: input.SkipTests}, observe)
	})
	status := DeploymentSucceeded
	var smoke *SmokeSummary
	if errors.Is(ctx.Err(), context.Canceled) {
		status = DeploymentCanceled
	} else if err != nil {
		status = DeploymentCompileFailed
		if deploying {
			status = DeploymentFailed
		}
	} else if s.smoke != nil {
		// 部署脚本成功后、终态通知前做健康探针：失败不回滚，仅把终态
		// 置为 deployed_unhealthy，让“部署成功但服务不健康”在部署结果中可见。
		if summary, configured := s.smoke.Check(ctx, input.Service); configured {
			smoke = &summary
			if !summary.OK {
				status = DeploymentDeployedUnhealthy
			}
		}
	}
	event := DeploymentNotification{Status: status, Service: input.Service, Processes: input.Processes, SkipTests: input.SkipTests, Duration: time.Since(startedAt), Smoke: smoke}
	if status == DeploymentSucceeded && input.Service == "ps-devtools-mcp" {
		// A new script owns the success notification. Retain the existing
		// fallback for older scripts that emit neither delivery marker.
		for _, line := range strings.Split(output.Output, "\n") {
			var delivery NotificationDelivery
			switch line {
			case "[deploy-server] self-deploy Slack success sent":
				delivery.Status = "sent"
			case "[deploy-server] self-deploy Slack success failed":
				delivery = NotificationDelivery{Status: "failed", Error: "deploy script could not confirm Slack delivery"}
			default:
				continue
			}
			if observe != nil {
				observe(DeploymentEvent{Notification: event, Delivery: delivery})
			}
			return output, err
		}
	}
	s.notifyAndObserve(event, observe)
	return output, err
}

func (s *Service) notifyAndObserve(event DeploymentNotification, observe func(DeploymentEvent)) {
	delivery := s.notify(event)
	if observe != nil {
		observe(DeploymentEvent{Notification: event, Delivery: delivery})
	}
}

func (s *Service) notify(event DeploymentNotification) NotificationDelivery {
	if s.notifier == nil {
		return NotificationDelivery{Status: "disabled"}
	}
	// Notification is best-effort and must never change the deployment result.
	ctx, cancel := context.WithTimeout(context.Background(), notificationTimeout)
	defer cancel()
	if err := s.notifier.Notify(ctx, event); err != nil {
		s.logger.Printf("slack_deploy_notification status=%q service=%q error=%q", event.Status, event.Service, err)
		return NotificationDelivery{Status: "failed", Error: err.Error()}
	}
	return NotificationDelivery{Status: "sent"}
}

func (s *Service) runDeploymentCommand(ctx context.Context, action string, input DeploymentInput, onDeploying ...func()) (CommandOutput, error) {
	if err := validateDeployment(input); err != nil {
		return CommandOutput{}, err
	}
	args := []string{action, input.Service}
	args = append(args, input.Processes...)
	if input.SkipTests {
		args = append(args, "--skip-tests")
	}
	if input.KeepBackups > 0 {
		args = append(args, "--keep-backups", fmt.Sprint(input.KeepBackups))
	}
	s.logger.Printf("tool=%s_test_deployment service=%q processes=%q skip_tests=%t keep_backups=%d", action, input.Service, input.Processes, input.SkipTests, input.KeepBackups)
	var phaseCallback func()
	if len(onDeploying) > 0 {
		phaseCallback = onDeploying[0]
	}
	output, err := s.runner.Run(ctx, phaseCallback, args...)
	return CommandOutput{Output: output}, err
}

func validateService(service string) error {
	switch service {
	case "psl-be-partystar", "psl-be-room", "ps-devtools-mcp", "oversea-server":
		return nil
	}
	return errors.New("service is not allowlisted")
}

func validateDeployment(input DeploymentInput) error {
	if err := validateService(input.Service); err != nil {
		return err
	}
	if len(input.Processes) == 0 {
		return errors.New("at least one process is required")
	}
	for _, process := range input.Processes {
		if !selectorPattern.MatchString(process) {
			return fmt.Errorf("unsupported process selector: %s", process)
		}
	}
	if input.KeepBackups < 0 || input.KeepBackups > 20 {
		return errors.New("keep_backups must be between 0 and 20")
	}
	return nil
}

func validateProcessAction(input ProcessActionInput) error {
	return validateDeployment(DeploymentInput{Service: input.Service, Processes: input.Processes})
}

// ValidateProcessAction checks the same allowlist used by Status and Restart.
func ValidateProcessAction(input ProcessActionInput) error {
	return validateProcessAction(input)
}

func parseProcessStatuses(output string) []ProcessStatus {
	var statuses []ProcessStatus
	for _, line := range nonEmptyLines(output) {
		fields := strings.Fields(line)
		if len(fields) < 2 || !selectorPattern.MatchString(fields[0]) {
			continue
		}
		status := ProcessStatus{Process: fields[0], State: fields[1]}
		if status.State == "RUNNING" && len(fields) >= 4 && fields[2] == "pid" {
			status.PID, _ = strconv.Atoi(strings.TrimSuffix(fields[3], ","))
		}
		if len(fields) > 2 {
			status.Detail = strings.Join(fields[2:], " ")
		}
		statuses = append(statuses, status)
	}
	return statuses
}

func nonEmptyLines(output string) []string {
	var lines []string
	for _, line := range strings.Split(output, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}
