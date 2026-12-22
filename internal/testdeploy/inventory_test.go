package testdeploy

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestInventoryDirectory(t *testing.T) {
	cfg := `[{"service":"demo","prefixes":["demo."],"expected_stopped":["demo.cmd.worker"],"log_sources":["approved"]}]`
	inventory, err := NewInventory(cfg, []string{"approved"})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "supervisorctl")
	body := "#!/bin/sh\n[ \"$#\" = 1 ] && [ \"$1\" = status ] || exit 1\nprintf '%s\\n' 'demo.rpc FATAL' 'demo.http RUNNING pid 12, uptime 0:00:01' 'demo.cmd.worker STOPPED' 'demo.other STARTING' 'hidden.http RUNNING pid 13, uptime 0:00:01'\nexit 3\n"
	if err := os.WriteFile(path, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	results := inventory.read(context.Background(), path)
	if len(results) != 1 || results[0].Service != "demo" || results[0].Error != nil ||
		!reflect.DeepEqual(results[0].LogSources, []string{"approved"}) {
		t.Fatalf("inventory = %#v", results)
	}
	var got []string
	for _, p := range results[0].Processes {
		got = append(got, p.Process+":"+p.Group+":"+p.State+":"+p.Expected)
	}
	want := []string{"demo.cmd.worker:cmd:STOPPED:stopped", "demo.http:http:RUNNING:running", "demo.other:other:STARTING:running", "demo.rpc:rpc:FATAL:running"}
	if !reflect.DeepEqual(got, want) || results[0].Processes[1].PID != 12 {
		t.Fatalf("processes = %v", got)
	}
	if _, err := NewService(nil).Restart(context.Background(), ProcessActionInput{Service: "demo", Processes: []string{"all"}}); err == nil {
		t.Fatal("display-only service accepted for restart")
	}
}

func TestInventoryRejectsConflicts(t *testing.T) {
	for name, cfg := range map[string]string{
		"duplicate service":          `[{"service":"demo","exact":["a"]},{"service":"demo","exact":["b"]}]`,
		"duplicate exact":            `[{"service":"demo","exact":["a"]},{"service":"other","exact":["a"]}]`,
		"overlapping prefixes":       `[{"service":"demo","prefixes":["demo."]},{"service":"other","prefixes":["demo.cmd."]}]`,
		"exact under prefix":         `[{"service":"demo","prefixes":["demo."]},{"service":"other","exact":["demo.http"]}]`,
		"unsafe prefix":              `[{"service":"demo","prefixes":["demo*"]}]`,
		"expected outside rule":      `[{"service":"demo","exact":["a"],"expected_stopped":["b"]}]`,
		"unapproved log source":      `[{"service":"demo","exact":["a"],"log_sources":["private"]}]`,
		"operation service mismatch": `[{"service":"psl-be-room","exact":["demo.http"]}]`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := NewInventory(cfg, []string{"approved"}); err == nil {
				t.Fatal("invalid rules accepted")
			}
		})
	}
	if inventory, err := NewInventory("", nil); err != nil || inventory != nil {
		t.Fatalf("default override = %v, error = %v", inventory, err)
	}
}

func TestInventoryExpectedStopMissingUnderPrefix(t *testing.T) {
	inventory, err := NewInventory(`[{"service":"demo","prefixes":["demo."],"expected_stopped":["demo.cmd.worker"]}]`, nil)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "supervisorctl")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nprintf 'demo.http RUNNING pid 12\\n'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	got := inventory.read(context.Background(), path)[0]
	if got.Error != nil || got.Quality != "partial" || len(got.Processes) != 2 ||
		got.Processes[0].Process != "demo.cmd.worker" || got.Processes[0].State != "UNKNOWN" {
		t.Fatalf("inventory = %#v", got)
	}
}

func TestInventoryProcessLimit(t *testing.T) {
	out := &statusOutput{}
	for i := range statusProcessLimit + 1 {
		fmt.Fprintf(out, "demo.cmd.worker%03d STOPPED\n", i)
	}
	got, err := parseCollectedStatus(out, 3, nil, false, true, func(string) bool { return true }, false)
	if err != nil || got.Quality != "partial" || len(got.Processes) != statusProcessLimit {
		t.Fatalf("process count = %d, quality = %q, error = %v", len(got.Processes), got.Quality, err)
	}
}
