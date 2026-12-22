package monitor

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSystemHostFixture(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1000, 0)
	files := map[string]string{
		"stat":      "cpu 200 0 100 500 100 0 0 0 30 1\ncpu0 0\ncpu1 0\nbtime 100\n",
		"meminfo":   "MemTotal: 1024 kB\nMemAvailable: 256 kB\n",
		"loadavg":   "0.5 1.0 2.0 1/3 55\n",
		"uptime":    "900.0 0\n",
		"net/dev":   "eth0: 100 0 0 0 0 0 0 0 200 0 0 0 0 0 0 0\neth1: 999 0 0 0 0 0 0 0 999 0 0 0 0 0 0 0\n",
		"diskstats": "8 0 sda 0 0 10 0 0 0 20 0 0 0 0\n8 1 sda1 0 0 100 0 0 0 200 0 0 0 0\n",
		"net/tcp":   "sl local_address rem_address st\n0: private-local private-remote 01\n1: private-local private-remote 0A\n",
		"net/tcp6":  "sl local_address rem_address st\n0: private-local private-remote 01\n",
	}
	deviceID := "2"
	source := procSource{
		read: func(_ context.Context, name string) (string, error) {
			if data, ok := files[name]; ok {
				return data, nil
			}
			return "", fs.ErrNotExist
		},
		disk:     func(context.Context) (float64, float64, error) { return 1000, 2000, nil },
		deviceID: func(_ context.Context, _, _ string) (string, error) { return deviceID, nil },
	}
	p := newProcProvider(source, func() time.Time { return now }, DeviceAllowlist{Interfaces: []string{"eth0"}, BlockDevices: []string{"sda"}})
	first := p.Host(ctx)
	if first.Scope != "namespace" || !first.HasTotal || first.TotalTicks != 900 || first.Cores != 2 {
		t.Fatalf("first host identity: %+v", first)
	}
	for _, key := range []string{"cpu_pct", "read_bps", "write_bps", "rx_bps", "tx_bps"} {
		if _, ok := first.Values[key]; ok {
			t.Errorf("first sample has %s", key)
		}
	}
	assertProviderValues(t, first.Values, map[string]float64{"memory_total_bytes": 1048576, "memory_used_bytes": 786432, "load1": 0.5, "load5": 1, "load15": 2, "uptime_sec": 900, "disk_used_bytes": 1000, "disk_total_bytes": 2000, "tcp_established": 2})

	now = now.Add(2 * time.Second)
	files["stat"] = "cpu 230 0 100 560 110 0 0 0 300 10\ncpu0 0\ncpu1 0\nbtime 100\n"
	files["net/dev"] = "eth0: 120 0 0 0 0 0 0 0 240 0 0 0 0 0 0 0\neth1: 9999 0 0 0 0 0 0 0 9999 0 0 0 0 0 0 0\n"
	files["diskstats"] = "8 0 sda 0 0 14 0 0 0 26 0 0 0 0\n8 1 sda1 0 0 1000 0 0 0 2000 0 0 0 0\n"
	second := p.Host(ctx)
	assertProviderValues(t, second.Values, map[string]float64{"cpu_pct": 30, "rx_bps": 10, "tx_bps": 20, "read_bps": 1024, "write_bps": 1536})
	if len(second.Devices) != 2 || second.Devices[0].Name != "eth0" || second.Devices[1].Name != "sda" {
		t.Fatalf("unexpected devices %+v", second.Devices)
	}

	now = now.Add(2 * time.Second)
	deviceID = "3"
	files["stat"] = "cpu 229 0 100 660 110 0 0 0 0 0\ncpu0 0\ncpu1 0\nbtime 100\n"
	third := p.Host(ctx)
	for _, key := range []string{"cpu_pct", "read_bps", "rx_bps"} {
		if _, ok := third.Values[key]; ok {
			t.Errorf("counter reset or replacement retained %s", key)
		}
	}
	now = now.Add(2 * time.Second)
	files["net/dev"] = "eth0: 99 0 0 0 0 0 0 0 300 0 0 0 0 0 0 0\n"
	if v := p.Host(ctx).Values; v["tcp_established"] != 2 || hasProviderMetric(v, "cpu_pct") || hasProviderMetric(v, "rx_bps") {
		t.Fatalf("zero denominator or unchanged topology with wrap: %v", v)
	}
}

func TestSystemProcessFixture(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name       string
		readError  error
		fdError    error
		secondStat string
		quality    string
		code       string
		valid      bool
	}{
		{name: "same process", secondStat: fixtureProcessStat(89), quality: "ok", valid: true},
		{name: "reused PID", secondStat: fixtureProcessStat(99), quality: "unavailable", code: "process_changed"},
		{name: "exit during read", readError: fs.ErrNotExist, quality: "unavailable", code: "process_exited"},
		{name: "fd access denied", secondStat: fixtureProcessStat(89), fdError: fs.ErrPermission, quality: "partial", code: "permission_denied", valid: true},
		{name: "stat access denied", readError: fs.ErrPermission, quality: "unavailable", code: "permission_denied"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads := 0
			source := procSource{process: func(_ context.Context, pid int) (procProcess, error) {
				if pid != 42 {
					t.Fatalf("read unauthorized pid %d", pid)
				}
				return procProcess{
					stat: func(context.Context) (string, error) {
						reads++
						if reads == 1 && !errors.Is(tc.readError, fs.ErrPermission) {
							return fixtureProcessStat(89), nil
						}
						return tc.secondStat, tc.readError
					},
					fdCount: func(context.Context) (int, error) { return 3, tc.fdError },
					close:   func() {},
				}, nil
			}}
			p := newProcProvider(source, time.Now, DeviceAllowlist{})
			p.bootSeconds.Store(100)
			got := p.Process(ctx, 42)
			if got.Quality != tc.quality || got.Error != tc.code || got.Valid != tc.valid {
				t.Fatalf("got %+v", got)
			}
			if tc.valid {
				if got.StartTicks != 89 || got.CPUTicks != 102 || got.StartedAt == nil || !got.StartedAt.Equal(time.Unix(100, 890000000)) {
					t.Fatalf("process stat %+v", got)
				}
				assertProviderValues(t, got.Values, map[string]float64{"threads": 8})
				if got.Values["rss_bytes"] <= 0 || hasProviderMetric(got.Values, "fd_count") != (tc.fdError == nil) {
					t.Fatalf("process gauges %v", got.Values)
				}
			} else if len(got.Values) != 0 {
				t.Fatalf("unvalidated process leaked metrics %+v", got)
			}
		})
	}
}

func TestSystemProcessRejectsUnverifiedIdentityBeforeFD(t *testing.T) {
	source := procSource{process: func(context.Context, int) (procProcess, error) {
		return procProcess{
			stat: func(context.Context) (string, error) { return fixtureProcessStat(89), nil },
			fdCount: func(context.Context) (int, error) {
				t.Fatal("FD directory opened before process identity was verified")
				return 0, nil
			},
			close: func() {},
		}, nil
	}}
	p := newProcProvider(source, time.Now, DeviceAllowlist{})
	p.bootSeconds.Store(100)
	expected := time.Unix(50, 0)
	got := p.processAuthorized(context.Background(), 42, &expected)
	if got.Valid || got.Error != "identity_changed" {
		t.Fatalf("reused PID accepted: %+v", got)
	}
}

func fixtureProcessStat(start uint64) string {
	return fmt.Sprintf("42 (worker ) process) S 1 1 1 0 0 0 0 0 0 0 100 2 0 0 0 0 8 0 %d 2048 4\n", start)
}

func TestSystemFilesystemFixture(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	write := func(name, content string) {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("proc/42/stat", fixtureProcessStat(89))
	write("proc/42/environ", "fixture-secret")
	write("proc/42/cmdline", "fixture-secret")
	if err := os.Mkdir(filepath.Join(root, "proc/42/fd"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/fixture-missing-fd-target", filepath.Join(root, "proc/42/fd/11")); err != nil {
		t.Fatal(err)
	}
	write("proc/stat", "cpu 1 1 1 1 1 1 1 1\ncpu0 0\nbtime 100\n")
	write("proc/meminfo", "MemTotal: 1024 kB\nMemAvailable: 0 kB\n")
	write("proc/loadavg", "0 0 0\n")
	write("proc/uptime", "90 0\n")
	write("proc/net/tcp", "sl local_address rem_address st\n0: fixture-private fixture-private 01\n")
	write("proc/net/tcp6", "sl local_address rem_address st\n")
	write("proc/diskstats", "8 0 sda 0 0 10 0 0 0 20 0 0 0 0\n8 1 sda1 0 0 100 0 0 0 200 0 0 0 0\n")
	write("sys/block/sda/dev", "8:0\n")
	write("sys/block/sda/diskseq", "2\n")
	write("sys/block/sda/sda1/dev", "8:1\n")
	source := linuxProcSource(filepath.Join(root, "proc"), filepath.Join(root, "sys"), func(context.Context) (float64, float64, error) { return 0, 100, nil })
	p := newProcProvider(source, time.Now, DeviceAllowlist{BlockDevices: []string{"sda", "sda1", "../private"}})
	host := p.Host(ctx)
	if len(host.Devices) != 1 || host.Devices[0].Name != "sda" || host.Quality != "partial" {
		t.Fatalf("unexpected block authorization: %+v", host)
	}
	proc := p.Process(ctx, 42)
	if !proc.Valid || proc.Values["fd_count"] != 1 {
		t.Fatalf("dangling FD target must count as a name: %+v", proc)
	}
	withoutApprovedDevices := newProcProvider(source, time.Now, DeviceAllowlist{}).Host(ctx)
	if withoutApprovedDevices.Quality != "partial" || withoutApprovedDevices.Error != "devices_unconfigured" {
		t.Fatalf("missing IO probes did not affect quality: %+v", withoutApprovedDevices)
	}
	write("proc/net/tcp", strings.Repeat("a", maxProcRead+1))
	if got := p.Host(ctx); got.Quality != "partial" || hasProviderMetric(got.Values, "tcp_established") {
		t.Fatalf("truncated TCP sample retained a count: %+v", got)
	}
	ctx, cancel := context.WithCancel(ctx)
	cancel()
	if got := p.Process(ctx, 42); got.Error != "canceled" || got.Valid {
		t.Fatalf("canceled process read: %+v", got)
	}
}

func hasProviderMetric(values map[string]float64, key string) bool {
	_, ok := values[key]
	return ok
}

func assertProviderValues(t *testing.T, got, want map[string]float64) {
	t.Helper()
	for key, value := range want {
		if actual, ok := got[key]; !ok || actual < value-0.00001 || actual > value+0.00001 {
			t.Errorf("metric %s = %v (present %t), want %v", key, actual, ok, value)
		}
	}
}
