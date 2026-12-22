package testdeploy

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestMonitorStatusUsesValidatedSupervisorUptime(t *testing.T) {
	output := &statusOutput{}
	_, _ = output.Write([]byte("demo.a RUNNING pid 21, uptime 1 day, 2:03:04\ndemo.b RUNNING pid 22, uptime 0:00:05\ndemo.c RUNNING pid 23, uptime 1:75:00\n"))
	got, err := parseCollectedStatus(output, 0, map[string]bool{}, false, true, func(string) bool { return true }, false)
	if err != nil || len(got.Processes) != 3 {
		t.Fatalf("status: %+v, %v", got, err)
	}
	for i, want := range []time.Duration{26*time.Hour + 3*time.Minute + 4*time.Second, 5 * time.Second} {
		if got.Processes[i].ObservedUptime == nil || *got.Processes[i].ObservedUptime != want {
			t.Fatalf("row %d: %+v", i, got.Processes[i])
		}
	}
	if got.Processes[2].ObservedUptime != nil || got.Processes[0].Detail != "" || got.Processes[1].Detail != "pid 22, uptime 0:00:05" {
		t.Fatalf("unexpected status details: %+v", got.Processes)
	}
	encoded, err := json.Marshal(got)
	if err != nil || strings.Contains(strings.ToLower(string(encoded)), "observeduptime") {
		t.Fatalf("private uptime leaked: %s, %v", encoded, err)
	}
}
