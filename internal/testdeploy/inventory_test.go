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

func TestAutoDiscoveryGroupsAllPSLSupervisorServices(t *testing.T) {
	path := filepath.Join(t.TempDir(), "supervisorctl")
	body := `#!/bin/sh
[ "$#" = 1 ] && [ "$1" = status ] || exit 1
cat <<'EOF'
go.ps_http RUNNING pid 101, uptime 1:02:03
go.ps_cmd.activity_only STOPPED
room.http RUNNING pid 202, uptime 2 days, 03:04:05
room.rpc.busi RUNNING pid 203, uptime 0:15:00
room.rpc.theone RUNNING pid 204, uptime 0:15:00
xs.admin:xs.admin_00 RUNNING pid 301, uptime 0:45:00
xs.cmd:xs.cmd_00 STOPPED
ps.http RUNNING pid 401, uptime 3:00:00
ps.rpc.user RUNNING pid 402, uptime 3:00:00
ps.cache.profile RUNNING pid 403, uptime 3:00:00
pss_item RUNNING pid 501, uptime 4:00:00
custom.worker RUNNING pid 601, uptime 0:05:00
ps-devtools-mcp RUNNING pid 701, uptime 0:10:00
EOF
exit 3
`
	if err := os.WriteFile(path, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	approved := []string{"go.ps_http", "room.rpc.busi", "xs.admin", "ps.cache.profile", "pss_item", "ps-devtools-mcp", "unmatched.log"}
	discovery := NewAutoDiscovery(approved)
	results, ok := discovery.read(context.Background(), path)
	if !ok {
		t.Fatal("expected auto discovery to succeed")
	}
	var names []string
	byService := make(map[string]InventoryStatus, len(results))
	for _, item := range results {
		names = append(names, item.Service)
		byService[item.Service] = item
	}
	wantNames := []string{
		"psl-be-partystar",
		"psl-be-room",
		"oversea-server",
		"ps-service",
		"pss-item",
		"custom",
		"ps-devtools-mcp",
	}
	if !reflect.DeepEqual(names, wantNames) {
		t.Fatalf("discovered services = %v, want %v", names, wantNames)
	}
	if len(byService["psl-be-room"].Processes) != 3 || byService["psl-be-room"].Processes[1].Group != "rpc" {
		t.Fatalf("psl-be-room processes = %#v", byService["psl-be-room"].Processes)
	}
	if len(byService["ps-service"].Processes) != 3 || byService["ps-service"].Processes[0].Group != "cache" {
		t.Fatalf("ps-service processes = %#v", byService["ps-service"].Processes)
	}
	if !reflect.DeepEqual(byService["oversea-server"].LogSources, []string{"xs.admin"}) {
		t.Fatalf("oversea-server log_sources = %v", byService["oversea-server"].LogSources)
	}
}

func TestResolveSupervisorctlPathFindsUserLocalBin(t *testing.T) {
	home := t.TempDir()
	localBin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(localBin, 0700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(localBin, "supervisorctl")
	if err := os.WriteFile(target, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("PATH", filepath.Join(home, "empty-path"))
	if got := resolveSupervisorctlPath(); got != target {
		t.Fatalf("resolveSupervisorctlPath() = %q, want %q", got, target)
	}
}
