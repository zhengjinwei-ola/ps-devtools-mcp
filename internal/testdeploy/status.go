package testdeploy

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

const statusOutputLimit = 1 << 20
const statusProcessLimit = 500
const supervisorStatusPath = "/usr/bin/supervisorctl"

func isExecutableFile(path string) bool {
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0
}

func resolveSupervisorctlPath() string {
	if p, err := exec.LookPath("supervisorctl"); err == nil && isExecutableFile(p) {
		return p
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if p := filepath.Join(home, ".local", "bin", "supervisorctl"); isExecutableFile(p) {
			return p
		}
	}
	for _, p := range []string{"/usr/local/bin/supervisorctl", supervisorStatusPath} {
		if isExecutableFile(p) {
			return p
		}
	}
	return ""
}

var errStatusUnavailable = errors.New("process status unavailable")

type statusOutput struct {
	buf       bytes.Buffer
	truncated bool
}

func (o *statusOutput) Write(p []byte) (int, error) {
	remaining := statusOutputLimit - o.buf.Len()
	o.truncated = o.truncated || len(p) > remaining
	o.buf.Write(p[:min(len(p), remaining)])
	return len(p), nil
}

func (o *statusOutput) lines() []string {
	data := o.buf.Bytes()
	if o.truncated {
		last := bytes.LastIndexByte(data, '\n')
		data = data[:last+1]
	}
	return nonEmptyLines(string(data))
}

func runStatusQuery(ctx context.Context, path string, args ...string) (*statusOutput, int) {
	out := &statusOutput{}
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.WaitDelay = 100 * time.Millisecond
	cmd.Stdout = out
	err := cmd.Run()
	if ctx.Err() != nil {
		return out, -1
	}
	var exit *exec.ExitError
	switch {
	case err == nil:
		return out, 0
	case errors.As(err, &exit):
		return out, exit.ExitCode()
	default:
		return out, -1
	}
}

func readLegacyStatus(ctx context.Context, path string, input ProcessActionInput) (ProcessStatusOutput, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	expected := make(map[string]bool)
	complete := true
	all := slices.Contains(input.Processes, "all")
	if all {
		list, code := runStatusQuery(ctx, path, "processes", input.Service)
		complete = code == 0 && !list.truncated
		if code == 0 {
			for _, name := range list.lines() {
				if legacyProcessAllowed(input.Service, name) && len(expected) < statusProcessLimit {
					expected[name] = true
				} else {
					complete = false
				}
			}
		}
		complete = complete && len(expected) > 0
	}
	if err := addStatusSelectors(expected, input); err != nil {
		return ProcessStatusOutput{}, err
	}
	out, code := runStatusQuery(ctx, path, append([]string{"status", input.Service}, input.Processes...)...)
	return parseStatusQuery(out, code, input, expected, !complete || code == 3, false)
}

func readSupervisorStatus(ctx context.Context, path string, input ProcessActionInput) (ProcessStatusOutput, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	expected := make(map[string]bool)
	if err := addStatusSelectors(expected, input); err != nil {
		return ProcessStatusOutput{}, err
	}
	out, code := runStatusQuery(ctx, path, "status")
	return parseStatusQuery(out, code, input, expected, false, true)
}

func addStatusSelectors(expected map[string]bool, input ProcessActionInput) error {
	for _, name := range input.Processes {
		if name == "all" {
			continue
		}
		if !legacyProcessAllowed(input.Service, legacyProcessName(input.Service, name)) {
			return errStatusUnavailable
		}
		name = legacyProcessName(input.Service, name)
		if len(expected) < statusProcessLimit {
			expected[name] = true
		} else {
			return errStatusUnavailable
		}
	}

	return nil
}

func parseStatusQuery(out *statusOutput, code int, input ProcessActionInput, expected map[string]bool, partial, batch bool) (ProcessStatusOutput, error) {
	all := slices.Contains(input.Processes, "all")
	return parseCollectedStatus(out, code, expected, partial, batch, func(rawName string) bool {
		name := rawName
		if input.Service == "oversea-server" {
			name, _, _ = strings.Cut(name, ":")
		}
		return legacyProcessAllowed(input.Service, name) && (expected[name] || all)
	}, input.Service == "oversea-server")
}

func parseCollectedStatus(out *statusOutput, code int, expected map[string]bool, partial, batch bool, allowed func(string) bool, legacyGroup bool) (ProcessStatusOutput, error) {
	if code != 0 && code != 3 {
		return ProcessStatusOutput{}, errStatusUnavailable
	}
	seen := make(map[string]ProcessStatus)
	nonrunning := false
	valid := false
	partial = partial || out.truncated
	for _, line := range out.lines() {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			partial = true
			continue
		}
		rawName := fields[0]
		state := fields[1]
		if !regexpSupervisorName.MatchString(rawName) {
			partial = true
			continue
		}
		if batch && recognizedNonrunning(state) {
			nonrunning = true
		}
		if !allowed(rawName) {
			partial = partial || !batch
			continue
		}
		status := ProcessStatus{Process: rawName, State: state}
		switch state {
		case "RUNNING":
			if len(fields) >= 4 && fields[2] == "pid" {
				pid, err := strconv.Atoi(strings.TrimSuffix(fields[3], ","))
				if err == nil {
					status.PID = pid
				}
			}
			if status.PID > 0 {
				status.ObservedUptime = supervisorUptime(fields[4:])
				if len(fields) == 6 && fields[4] == "uptime" && strings.IndexFunc(fields[5], func(r rune) bool {
					return (r < '0' || r > '9') && r != ':'
				}) == -1 {
					status.Detail = strings.Join(fields[2:], " ")
				}
			} else {
				status.State = "UNKNOWN"
				status.PID = 0
				partial = true
			}
		case "STOPPED", "STARTING", "STOPPING", "BACKOFF", "FATAL", "EXITED", "UNKNOWN":
			nonrunning = nonrunning || state != "UNKNOWN"
			partial = partial || state == "UNKNOWN"
		default:
			status.State = "UNKNOWN"
			partial = true
		}
		if _, duplicate := seen[rawName]; duplicate || len(seen) >= statusProcessLimit {
			partial = true
			continue
		}
		seen[rawName] = status
		valid = valid || status.State != "UNKNOWN"
	}
	if !valid || code == 3 && !nonrunning {
		return ProcessStatusOutput{}, errStatusUnavailable
	}
	for _, process := range seen {
		name := process.Process
		if legacyGroup {
			name, _, _ = strings.Cut(name, ":")
		}
		delete(expected, name)
	}
	missing := make([]string, 0, len(expected))
	for name := range expected {
		missing = append(missing, name)
	}
	sort.Strings(missing)
	for _, name := range missing {
		partial = true
		if len(seen) < statusProcessLimit {
			seen[name] = ProcessStatus{Process: name, State: "UNKNOWN"}
		}
	}
	result := ProcessStatusOutput{Processes: make([]ProcessStatus, 0, len(seen))}
	for _, process := range seen {
		result.Processes = append(result.Processes, process)
	}
	sort.Slice(result.Processes, func(i, j int) bool { return result.Processes[i].Process < result.Processes[j].Process })
	if partial {
		result.Quality = "partial"
	}
	return result, nil
}

func supervisorUptime(fields []string) *time.Duration {
	if len(fields) < 2 || fields[0] != "uptime" {
		return nil
	}
	var days uint64
	switch len(fields) {
	case 2:
	case 4:
		var err error
		days, err = strconv.ParseUint(fields[1], 10, 18)
		if err != nil || days == 0 || days > 100000 ||
			(days == 1 && fields[2] != "day,") || (days > 1 && fields[2] != "days,") {
			return nil
		}
	default:
		return nil
	}
	clock := strings.Split(fields[len(fields)-1], ":")
	if len(clock) != 3 || len(clock[1]) != 2 || len(clock[2]) != 2 {
		return nil
	}
	hours, hourErr := strconv.ParseUint(clock[0], 10, 5)
	minutes, minuteErr := strconv.ParseUint(clock[1], 10, 6)
	seconds, secondErr := strconv.ParseUint(clock[2], 10, 6)
	if hourErr != nil || minuteErr != nil || secondErr != nil || hours >= 24 || minutes >= 60 || seconds >= 60 {
		return nil
	}
	uptime := time.Duration(((days*24+hours)*60+minutes)*60+seconds) * time.Second
	return &uptime
}

var regexpSupervisorName = regexp.MustCompile(`^[A-Za-z0-9_.-]+(?::[A-Za-z0-9_.-]+)?$`)

func recognizedNonrunning(state string) bool {
	switch state {
	case "STOPPED", "STARTING", "STOPPING", "BACKOFF", "FATAL", "EXITED":
		return true
	}
	return false
}

func legacyProcessName(service, name string) string {
	switch service {
	case "psl-be-room":
		if name == "http" || name == "rpc" || strings.HasPrefix(name, "cmd.") {
			return "room." + name
		}
	case "psl-be-partystar":
		if name == "http" || name == "rpc" || strings.HasPrefix(name, "cmd.") {
			return "go.ps_" + name
		}
	}
	return name
}

func legacyProcessAllowed(service, name string) bool {
	if !selectorPattern.MatchString(name) {
		return false
	}
	switch service {
	case "psl-be-partystar":
		return strings.HasPrefix(name, "go.ps_")
	case "psl-be-room":
		return strings.HasPrefix(name, "room.")
	case "ps-devtools-mcp":
		return name == service
	case "oversea-server":
		return strings.HasPrefix(name, "xs.")
	}
	return false
}
