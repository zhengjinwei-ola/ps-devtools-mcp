package monitor

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fixtureProvider struct {
	host    func(context.Context) HostReading
	process func(context.Context, int) ProcessReading
}

func (f fixtureProvider) Host(ctx context.Context) HostReading { return f.host(ctx) }
func (f fixtureProvider) Process(ctx context.Context, pid int) ProcessReading {
	return f.process(ctx, pid)
}

func TestSamplerProcessIdentityAndQuality(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	host := HostReading{Quality: "ok", HasTotal: true, TotalTicks: 1000, Cores: 4}
	process := ProcessReading{Quality: "ok", Valid: true, StartTicks: 100, CPUTicks: 10}
	target := Target{Service: "svc", Process: "worker", State: "RUNNING", PID: 424242}
	s := New(fixtureProvider{
		host: func(context.Context) HostReading { return host },
		process: func(_ context.Context, pid int) ProcessReading {
			if pid != 424242 {
				t.Errorf("unexpected PID %d", pid)
			}
			return process
		},
	}, func(context.Context) ([]Target, error) { return []Target{target}, nil }, nil)
	s.now = func() time.Time { return now }
	run := func() Process {
		s.collectStatus(ctx)
		s.collectHost(ctx)
		s.collectProcesses(ctx)
		snap, ok := s.Snapshot("svc")
		if !ok || len(snap.Services) != 1 || len(snap.Services[0].Processes) != 1 {
			t.Fatalf("unexpected snapshot %+v", snap)
		}
		return snap.Services[0].Processes[0]
	}
	if p := run(); p.Values["cpu_pct"] != nil {
		t.Fatal("first CPU observation must be missing")
	}
	now = now.Add(10 * time.Second)
	host.TotalTicks = 1400
	process.CPUTicks = 110
	if p := run(); p.Values["cpu_pct"] == nil || *p.Values["cpu_pct"] != 100 {
		t.Fatalf("CPU delta %+v", p)
	}
	now = now.Add(10 * time.Second)
	host.TotalTicks = 1800
	process.StartTicks++
	if p := run(); p.Values["cpu_pct"] != nil || p.Error == nil || *p.Error != "identity_changed" {
		t.Fatalf("PID reuse %+v", p)
	}
	now = now.Add(10 * time.Second)
	process = ProcessReading{Quality: "unavailable", Error: "process_exited"}
	if p := run(); p.SampledAt == nil || !p.SampledAt.Equal(now.Add(-20*time.Second)) {
		t.Fatalf("last successful time lost: %+v", p)
	}
	snap, _ := s.Snapshot("")
	body, _ := json.Marshal(snap)
	if strings.Contains(string(body), "424242") || strings.Contains(string(body), `"pid"`) {
		t.Fatalf("PID exposed: %s", body)
	}
	if _, ok := s.History("process", "cpu_pct", "15m", "svc", "alien"); ok {
		t.Fatal("unauthorized process history")
	}
	now = now.Add(31 * time.Second)
	snap, _ = s.Snapshot("")
	if snap.Services[0].Quality != "stale" {
		t.Fatalf("stale status: %+v", snap.Services[0])
	}
}

func TestSamplerSingleFlightAndCancel(t *testing.T) {
	called := make(chan struct{}, 1)
	var count atomic.Int32
	s := New(fixtureProvider{
		host: func(ctx context.Context) HostReading {
			count.Add(1)
			called <- struct{}{}
			<-ctx.Done()
			return HostReading{Quality: "unavailable"}
		},
	}, nil, nil)
	s.hostPeriod = time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); s.Run(ctx) }()
	select {
	case <-called:
	case <-time.After(time.Second):
		t.Fatal("collector did not start")
	}
	var readers sync.WaitGroup
	for range 10 {
		readers.Go(func() {
			for range 20 {
				s.Snapshot("")
				s.History("host", "cpu_pct", "15m", "", "")
			}
		})
	}
	deadline := time.After(time.Second)
	for s.Skipped().Host == 0 {
		select {
		case <-deadline:
			t.Fatal("slow round not counted")
		case <-time.After(time.Millisecond):
		}
	}
	readers.Wait()
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("collector did not stop")
	}
	if n := count.Load(); n != 1 {
		t.Fatalf("host collected %d times", n)
	}
}

func TestSamplerStatusGapSuppressesProcessDelta(t *testing.T) {
	now := time.Now()
	total, ticks := uint64(100), uint64(5)
	statusErr := false
	var reads int
	target := Target{Service: "demo", Process: "worker", State: "RUNNING", PID: 123}
	s := New(fixtureProvider{
		host: func(context.Context) HostReading {
			return HostReading{Quality: "ok", HasTotal: true, TotalTicks: total, Cores: 2}
		},
		process: func(context.Context, int) ProcessReading {
			reads++
			return ProcessReading{Quality: "ok", Valid: true, StartTicks: 2, CPUTicks: ticks}
		},
	}, func(context.Context) ([]Target, error) {
		if statusErr {
			return nil, errors.New("private failure")
		}
		return []Target{target}, nil
	}, nil)
	s.now = func() time.Time { return now }
	ctx := context.Background()
	s.collectStatus(ctx)
	s.collectHost(ctx)
	s.collectProcesses(ctx)
	now = now.Add(10 * time.Second)
	statusErr = true
	s.collectStatus(ctx)
	s.collectProcesses(ctx)
	snap, _ := s.Snapshot("demo")
	observed := snap.Services[0]
	if reads != 1 || !observed.ObservationGap || observed.Processes[0].State != "UNKNOWN" {
		t.Fatalf("status gap reused authorization: %+v, reads=%d", observed, reads)
	}
	now = now.Add(10 * time.Second)
	statusErr = false
	total, ticks = 200, 7
	s.collectStatus(ctx)
	s.collectHost(ctx)
	s.collectProcesses(ctx)
	snap, _ = s.Snapshot("demo")
	observed = snap.Services[0]
	if !observed.ObservationGap || observed.Processes[0].Values["cpu_pct"] != nil {
		t.Fatalf("recovery bridged gap: %+v", observed)
	}
}

func TestSamplerProcessWorkersBoundedAndCanceled(t *testing.T) {
	started := make(chan struct{}, 10)
	s := New(fixtureProvider{process: func(ctx context.Context, _ int) ProcessReading {
		started <- struct{}{}
		<-ctx.Done()
		return ProcessReading{Quality: "unavailable"}
	}}, func(context.Context) ([]Target, error) {
		var targets []Target
		for i := 0; i < 10; i++ {
			targets = append(targets, Target{Service: "demo", Process: string(rune('a' + i)), State: "RUNNING", PID: i + 1})
		}
		return targets, nil
	}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.collectStatus(ctx)
	done := make(chan struct{})
	go func() { defer close(done); s.collectProcesses(ctx) }()
	for range 4 {
		select {
		case <-started:
		case <-time.After(time.Second):
			t.Fatal("four workers did not start")
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("process workers did not stop")
	}
	if len(started) != 0 {
		t.Fatal("more than four probes started")
	}
}

func TestSamplerEventHookTransitionsAndSkipsOutageInference(t *testing.T) {
	ctx := context.Background()
	state, pid := "RUNNING", 101
	var fail bool
	s := New(fixtureProvider{}, func(context.Context) ([]Target, error) {
		if fail {
			return nil, context.DeadlineExceeded
		}
		return []Target{
			{Service: "demo", Quality: "ok"},
			{Service: "demo", Process: "demo.http", State: state, PID: pid, Quality: "ok"},
		}, nil
	}, nil)
	var got []string
	s.SetEventHook(func(_ time.Time, kind, subject, outcome string) {
		got = append(got, kind+":"+subject+":"+outcome)
	})
	// Initial observation does not emit fake transitions.
	s.collectStatus(ctx)
	if len(got) != 0 {
		t.Fatalf("unexpected startup events: %v", got)
	}
	// Genuine transition RUNNING -> STOPPED emits process_state.
	state, pid = "STOPPED", 0
	s.collectStatus(ctx)
	// Outage followed by recovery with a new state must emit observation_gap, not infer process_state across gap.
	fail = true
	s.collectStatus(ctx)
	fail = false
	state, pid = "RUNNING", 202
	s.collectStatus(ctx)
	// Subsequent PID change across usable rounds emits restarted without leaking raw PID.
	pid = 303
	s.collectStatus(ctx)

	want := []string{
		"process_state:demo/demo.http:STOPPED",
		"observation_gap:demo:recovered",
		"process_state:demo/demo.http:restarted",
	}
	if len(got) != len(want) {
		t.Fatalf("events=%v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("event[%d]=%q, want %q", i, got[i], want[i])
		}
	}
}
