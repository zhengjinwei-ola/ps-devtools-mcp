package testdeploy

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLegacyStatusMarksMissingProcess(t *testing.T) {
	path := filepath.Join(t.TempDir(), "deploy-server.sh")
	if err := os.WriteFile(path, []byte(`#!/bin/sh
case "$1" in
  processes) printf 'room.cmd.a\nroom.cmd.b\nroom.cmd.c\n' ;;
  status) printf 'room.cmd.a RUNNING pid 123, uptime 0:00:01\nroom.cmd.b STOPPED\n'; printf 'private diagnostic\n' >&2; exit 3 ;;
  *) exit 1 ;;
esac
`), 0700); err != nil {
		t.Fatal(err)
	}
	svc := NewServiceWithRunner(commandRunner{path: path}, nil)
	result, err := svc.Status(context.Background(), ProcessActionInput{Service: "psl-be-room", Processes: []string{"all"}})
	if err != nil || len(result.Processes) != 3 || result.Processes[2].Process != "room.cmd.c" || result.Processes[2].State != "UNKNOWN" {
		t.Fatalf("status = %#v, error = %v", result, err)
	}
}

func TestSupervisorStatusFiltersOtherServices(t *testing.T) {
	path := filepath.Join(t.TempDir(), "supervisorctl")
	if err := os.WriteFile(path, []byte(`#!/bin/sh
[ "$#" -eq 1 ] && [ "$1" = status ] || exit 2
printf 'room.cmd.b STOPPED\nroom.cmd.a RUNNING pid 123, uptime 0:00:01\nunknown.http FATAL\n'
exit 3
`), 0700); err != nil {
		t.Fatal(err)
	}
	result, err := readSupervisorStatus(context.Background(), path, ProcessActionInput{Service: "psl-be-room", Processes: []string{"all"}})
	if err != nil || result.Quality != "" || len(result.Processes) != 2 ||
		result.Processes[0].Process != "room.cmd.a" || result.Processes[1].State != "STOPPED" {
		t.Fatalf("status = %#v, error = %v", result, err)
	}
}

func TestSupervisorStatusQuality(t *testing.T) {
	for _, tc := range []struct {
		name, stdout string
		code         int
		quality      string
		wantError    bool
	}{
		{name: "all stopped", stdout: "room.cmd.a STOPPED\nroom.cmd.b STOPPED\n", code: 3},
		{name: "all errors", stdout: "room.cmd.a UNKNOWN\nroom.cmd.b UNKNOWN\n", wantError: true},
		{name: "unknown state", stdout: "room.cmd.a UNRECOGNIZED\nroom.cmd.b STOPPED\n", quality: "partial"},
		{name: "empty", wantError: true},
		{name: "permission failure", code: 1, wantError: true},
		{name: "unexpected exit three", stdout: "room.cmd.a RUNNING pid 12, uptime 0:00:01\n", code: 3, wantError: true},
		{name: "truncated", stdout: "room.cmd.a STOPPED\n" + strings.Repeat("x", statusOutputLimit), quality: "partial"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := &statusOutput{}
			_, _ = out.Write([]byte(tc.stdout))
			result, err := parseStatusQuery(out, tc.code, ProcessActionInput{
				Service: "psl-be-room", Processes: []string{"all"},
			}, nil, false, true)
			if (err != nil) != tc.wantError || result.Quality != tc.quality {
				t.Fatalf("status = %#v, error = %v", result, err)
			}
		})
	}
}

func TestSupervisorStatusCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := readSupervisorStatus(ctx, filepath.Join(t.TempDir(), "supervisorctl"), ProcessActionInput{
		Service: "psl-be-room", Processes: []string{"all"},
	})
	if err != errStatusUnavailable {
		t.Fatalf("error = %v", err)
	}
}

func TestSupervisorStatusTimesOutAfterOutput(t *testing.T) {
	path := filepath.Join(t.TempDir(), "supervisorctl")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nprintf 'room.cmd.a STOPPED\\n'\nwhile :; do :; done\n"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	result, err := readSupervisorStatus(ctx, path, ProcessActionInput{
		Service: "psl-be-room", Processes: []string{"all"},
	})
	if err != errStatusUnavailable || len(result.Processes) != 0 || ctx.Err() != context.DeadlineExceeded {
		t.Fatalf("status = %#v, error = %v, context = %v", result, err, ctx.Err())
	}
}

func TestStatusScriptQueriesAfterStopped(t *testing.T) {
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	fixture := filepath.Join(dir, "supervisorctl")
	if err := os.WriteFile(fixture, []byte(`#!/bin/sh
printf '%s\n' "$2" >> "$CALLS"
case "$2" in
  room.cmd.b) printf '%s STOPPED\n' "$2"; exit 3 ;;
  *) printf '%s RUNNING pid 123, uptime 0:00:01\n' "$2" ;;
esac
`), 0700); err != nil {
		t.Fatal(err)
	}
	script, err := os.ReadFile("../../scripts/deploy-server.sh")
	if err != nil {
		t.Fatal(err)
	}
	_, function, found := strings.Cut(string(script), "\nprint_process_statuses() {")
	if !found {
		t.Fatal("status function missing")
	}
	function, _, found = strings.Cut(function, "\n}\n")
	if !found {
		t.Fatal("status function end missing")
	}
	cmd := exec.Command("bash", "-ec", "print_process_statuses() {"+function+"\n}\nprocesses=(room.cmd.a room.cmd.b room.cmd.c)\nprint_process_statuses")
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "CALLS="+calls)
	out, runErr := cmd.CombinedOutput()
	record, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if string(record) != "room.cmd.a\nroom.cmd.b\nroom.cmd.c\n" || runErr != nil || !strings.Contains(string(out), "room.cmd.c RUNNING") {
		t.Fatalf("calls = %q, output = %q, error = %v", record, out, runErr)
	}
}

func TestStatusScriptContinuesAfterPermissionFailure(t *testing.T) {
	dir := t.TempDir()
	fixture := filepath.Join(dir, "supervisorctl")
	if err := os.WriteFile(fixture, []byte(`#!/bin/sh
case "$2" in
  room.cmd.a) printf 'private permission diagnostic\n' >&2; exit 1 ;;
  *) printf '%s FATAL\n' "$2"; exit 3 ;;
esac
`), 0700); err != nil {
		t.Fatal(err)
	}
	script, err := os.ReadFile("../../scripts/deploy-server.sh")
	if err != nil {
		t.Fatal(err)
	}
	_, function, _ := strings.Cut(string(script), "\nprint_process_statuses() {")
	function, _, _ = strings.Cut(function, "\n}\n")
	cmd := exec.Command("bash", "-ec", "print_process_statuses() {"+function+"\n}\nprocesses=(room.cmd.a room.cmd.b)\nprint_process_statuses")
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	if err != nil || string(out) != "room.cmd.a UNKNOWN\nroom.cmd.b FATAL\n" {
		t.Fatalf("output = %q, error = %v", out, err)
	}
}

func TestStatusScriptBatchSingleInvocationForManyProcesses(t *testing.T) {
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	fixture := filepath.Join(dir, "supervisorctl")
	var statusLines strings.Builder
	var procArgs []string
	for i := 0; i < 85; i++ {
		name := "go.ps_cmd.worker_" + string(rune('a'+i/26)) + string(rune('a'+i%26))
		procArgs = append(procArgs, name)
		state := "RUNNING pid 1234, uptime 0:10:00"
		if i == 1 {
			state = "STOPPED   Dec 22 10:00 AM"
		}
		statusLines.WriteString(name + " " + state + "\n")
	}
	procArgs = append(procArgs, "go.ps_cmd.missing_one")
	scriptBody := "#!/bin/sh\nprintf 'call:%s\\n' \"$*\" >> \"$CALLS\"\nif [ \"$#\" -eq 1 ] && [ \"$1\" = status ]; then\ncat <<'EOF'\n" +
		statusLines.String() +
		"other.unrelated RUNNING pid 9999, uptime 1:00:00\nEOF\nexit 3\nfi\nexit 2\n"
	if err := os.WriteFile(fixture, []byte(scriptBody), 0700); err != nil {
		t.Fatal(err)
	}
	script, err := os.ReadFile("../../scripts/deploy-server.sh")
	if err != nil {
		t.Fatal(err)
	}
	_, function, found := strings.Cut(string(script), "\nprint_process_statuses() {")
	if !found {
		t.Fatal("status function missing")
	}
	function, _, found = strings.Cut(function, "\n}\n")
	if !found {
		t.Fatal("status function end missing")
	}
	cmd := exec.Command("bash", "-ec", "print_process_statuses() {"+function+"\n}\nprocesses=("+strings.Join(procArgs, " ")+")\nprint_process_statuses")
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "CALLS="+calls)
	out, runErr := cmd.CombinedOutput()
	if runErr != nil {
		t.Fatalf("unexpected error %v: %s", runErr, out)
	}
	record, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(record)) != "call:status" {
		t.Fatalf("expected single batch supervisorctl call, got %q", string(record))
	}
	if !strings.Contains(string(out), "go.ps_cmd.worker_ab STOPPED") || !strings.Contains(string(out), "go.ps_cmd.missing_one UNKNOWN") || strings.Contains(string(out), "other.unrelated") {
		t.Fatalf("unexpected batch output: %s", out)
	}
}
