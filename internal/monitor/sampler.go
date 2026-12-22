package monitor

import (
	"context"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	hostEvery    = 5 * time.Second
	processEvery = 10 * time.Second
	statusEvery  = 15 * time.Second
	maxTargets   = 500
)

type provider interface {
	Host(context.Context) HostReading
	Process(context.Context, int) ProcessReading
}

// Target comes exclusively from the server-side service inventory.
type Target struct {
	Service, Process, Group, State, Expected, Quality string
	PID                                               int
	ObservedStart                                     *time.Time
	RequireObservedStart                              bool
}

type monitoredProcess struct {
	target                            Target
	authorizedAt                      time.Time
	reading                           Process
	start, ticks, hostTicks           uint64
	boot                              int64
	cores                             int
	identified, baseline, quarantined bool
}

type monitoredService struct {
	at      time.Time
	quality string
	gap     bool
}

type SkippedRounds struct {
	Host    uint64
	Self    uint64
	Status  uint64
	Process uint64
}

type eventHookHolder struct {
	fn func(at time.Time, kind, subject, outcome string)
}

type Sampler struct {
	provider   provider
	status     func(context.Context) ([]Target, error)
	self       func() Module
	now        func() time.Time
	hostPeriod time.Duration

	started      atomic.Bool
	skipped      [4]atomic.Uint64
	eventHook    atomic.Value
	mu           sync.RWMutex
	host, local  Module
	hostScope    string
	devices      []DeviceReading
	hostTicks    uint64
	hostBoot     int64
	hostCores    int
	hostHasTotal bool
	services     map[string]monitoredService
	processes    map[SeriesKey]monitoredProcess
	history      *history
}

func (s *Sampler) SetEventHook(fn func(at time.Time, kind, subject, outcome string)) {
	s.eventHook.Store(eventHookHolder{fn: fn})
}

func (s *Sampler) emitEvents(at time.Time, events [][3]string) {
	if len(events) == 0 {
		return
	}
	if holder, ok := s.eventHook.Load().(eventHookHolder); ok && holder.fn != nil {
		for _, ev := range events {
			holder.fn(at, ev[0], ev[1], ev[2])
		}
	}
}

func New(p provider, status func(context.Context) ([]Target, error), self func() Module) *Sampler {
	return &Sampler{
		provider: p, status: status, self: self, now: time.Now, hostPeriod: hostEvery,
		services: make(map[string]monitoredService), processes: make(map[SeriesKey]monitoredProcess),
		history: newHistory(),
	}
}

// Run owns the only sampling lifecycle. Cancellation joins all in-flight work.
func (s *Sampler) Run(ctx context.Context) {
	if !s.started.CompareAndSwap(false, true) {
		return
	}
	var tasks sync.WaitGroup
	tasks.Go(func() { s.schedule(ctx, s.hostPeriod, 2*time.Second, 0, s.collectHost) })
	tasks.Go(func() { s.schedule(ctx, hostEvery, 2*time.Second, 1, s.collectSelf) })
	tasks.Go(func() { s.schedule(ctx, statusEvery, 5*time.Second, 2, s.collectStatus) })
	tasks.Go(func() { s.schedule(ctx, processEvery, 5*time.Second, 3, s.collectProcesses) })
	tasks.Wait()
}

func (s *Sampler) Skipped() SkippedRounds {
	return SkippedRounds{
		Host: s.skipped[0].Load(), Self: s.skipped[1].Load(),
		Status: s.skipped[2].Load(), Process: s.skipped[3].Load(),
	}
}

func (s *Sampler) schedule(ctx context.Context, period, budget time.Duration, index int, collect func(context.Context) bool) {
	ticker := time.NewTicker(period)
	defer ticker.Stop()
	result := make(chan bool, 1)
	running := false
	var next time.Time
	backoff := period
	start := func() {
		running = true
		go func() {
			round, cancel := context.WithTimeout(ctx, budget)
			defer cancel()
			result <- collect(round)
		}()
	}
	if ctx.Err() == nil {
		start()
	}
	for {
		select {
		case <-ctx.Done():
			if running {
				<-result
			}
			return
		case ok := <-result:
			running = false
			if ok {
				next = time.Time{}
				backoff = period
			} else {
				backoff = min(2*backoff, 60*time.Second)
				next = time.Now().Add(backoff - period)
			}
		case at := <-ticker.C:
			if running {
				s.skipped[index].Add(1)
			} else if ctx.Err() == nil && !at.Before(next) {
				start()
			}
		}
	}
}

func (s *Sampler) collectHost(ctx context.Context) bool {
	if s.provider == nil || ctx.Err() != nil {
		return false
	}
	reading := s.provider.Host(ctx)
	at := s.now()
	module := Module{Quality: reading.Quality, Values: numericValues(reading.Values), Error: errorCode(reading.Error)}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.host = updateModule(s.host, module, at)
	if usable(module.Quality) || s.hostScope == "" {
		s.hostScope, s.devices = reading.Scope, cloneDevices(reading.Devices)
	}
	s.hostBoot = reading.BootID
	s.hostTicks, s.hostCores, s.hostHasTotal = reading.TotalTicks, reading.Cores, reading.HasTotal && ctx.Err() == nil
	if usable(module.Quality) {
		s.history.append(at, SeriesKey{Scope: "host"}, module.Values)
	}
	return usable(module.Quality)
}

func (s *Sampler) collectSelf(ctx context.Context) bool {
	if ctx.Err() != nil {
		return false
	}
	module := Module{Quality: "unsupported", Error: errorCode("probe_unsupported")}
	if s.self != nil {
		module = s.self()
	}
	at := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.local = updateModule(s.local, module, at)
	if usable(module.Quality) {
		s.history.append(at, SeriesKey{Scope: "self"}, module.Values)
	}
	return usable(module.Quality)
}

func (s *Sampler) collectStatus(ctx context.Context) bool {
	if s.status == nil || ctx.Err() != nil {
		return false
	}
	targets, err := s.status(ctx)
	at := s.now()
	var emitted [][3]string
	ok := func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		if err != nil || ctx.Err() != nil {
			for key, service := range s.services {
				service.gap, service.quality = true, "unavailable"
				s.services[key] = service
			}
			return false
		}
		services := make(map[string]monitoredService)
		processes := make(map[SeriesKey]monitoredProcess)
		for _, t := range targets {
			if t.Service == "" || t.Process != "" {
				continue
			}
			previous := s.services[t.Service]
			service := monitoredService{quality: statusQuality(t.Quality), at: at, gap: previous.quality == "unavailable"}
			if service.quality == "unavailable" {
				service.at, service.gap = previous.at, true
			} else if !previous.at.IsZero() && previous.quality == "unavailable" {
				emitted = append(emitted, [3]string{"observation_gap", t.Service, "recovered"})
			}
			services[t.Service] = service
			if len(services) == maxTargets {
				break
			}
		}
		for _, t := range targets {
			if t.Service == "" || t.Process == "" {
				continue
			}
			key := SeriesKey{Scope: "process", Service: t.Service, Process: t.Process}
			previous := s.processes[key]
			if _, exists := services[t.Service]; !exists {
				if len(services) == maxTargets {
					continue
				}
				prevSvc := s.services[t.Service]
				svc := monitoredService{quality: statusQuality(t.Quality), at: at, gap: prevSvc.quality == "unavailable"}
				if !prevSvc.at.IsZero() && prevSvc.quality == "unavailable" && usable(svc.quality) {
					emitted = append(emitted, [3]string{"observation_gap", t.Service, "recovered"})
				}
				services[t.Service] = svc
			}
			svc := services[t.Service]
			if !previous.authorizedAt.IsZero() && !svc.gap && usable(svc.quality) &&
				previous.target.State != "" && previous.target.State != "UNKNOWN" &&
				t.State != "" && t.State != "UNKNOWN" {
				if previous.target.State != t.State {
					emitted = append(emitted, [3]string{"process_state", t.Service + "/" + t.Process, t.State})
				} else if t.State == "RUNNING" && previous.target.PID > 0 && t.PID > 0 && previous.target.PID != t.PID {
					emitted = append(emitted, [3]string{"process_state", t.Service + "/" + t.Process, "restarted"})
				}
			}
			if previous.target.PID != t.PID || previous.target.State != t.State {
				previous.identified, previous.baseline, previous.quarantined = false, false, false
				previous.reading = Process{}
			}
			previous.target, previous.authorizedAt = t, at
			if t.State != "RUNNING" {
				previous.reading = Process{Module: Module{Quality: statusQuality(t.Quality), SampledAt: timestamp(at)}}
			}
			processes[key] = previous
			if len(processes) == maxTargets {
				break
			}
		}
		// A partial inventory cannot establish that an omitted process has stopped.
		for key, previous := range s.processes {
			service, authorized := services[key.Service]
			if _, exists := processes[key]; !exists && authorized && service.quality != "ok" && len(processes) < maxTargets {
				previous.authorizedAt = time.Time{}
				previous.baseline = false
				processes[key] = previous
			}
		}
		for key, process := range processes {
			if services[key.Service].gap {
				process.baseline = false
				processes[key] = process
			}
		}
		s.services, s.processes = services, processes
		for _, service := range services {
			if usable(service.quality) {
				return true
			}
		}
		return false
	}()
	s.emitEvents(at, emitted)
	return ok
}

func statusQuality(q string) string {
	if q == "" {
		return "ok"
	}
	return quality(q)
}

type processJob struct {
	key      SeriesKey
	previous monitoredProcess
	next     ProcessReading
}

func (s *Sampler) collectProcesses(ctx context.Context) bool {
	if s.provider == nil || ctx.Err() != nil {
		return false
	}
	at := s.now()
	s.mu.RLock()
	jobs := make([]processJob, 0, len(s.processes))
	for key, process := range s.processes {
		if process.target.State == "RUNNING" && process.target.PID > 0 &&
			usable(s.services[key.Service].quality) && !process.authorizedAt.IsZero() &&
			at.Sub(process.authorizedAt) <= 2*statusEvery {
			jobs = append(jobs, processJob{key: key, previous: process})
		}
	}
	total, cores, boot, hostValid := s.hostTicks, s.hostCores, s.hostBoot, s.hostHasTotal &&
		s.host.SampledAt != nil && at.Sub(*s.host.SampledAt) <= 2*hostEvery
	s.mu.RUnlock()
	if cpu, ok := s.provider.(*SystemProvider); ok && len(jobs) > 0 {
		total, cores, boot, hostValid = cpu.processCPU(ctx)
	}
	slices.SortFunc(jobs, func(a, b processJob) int {
		if order := strings.Compare(a.key.Service, b.key.Service); order != 0 {
			return order
		}
		return strings.Compare(a.key.Process, b.key.Process)
	})
	var workers sync.WaitGroup
	probe := func(ctx context.Context, target Target) ProcessReading {
		return s.provider.Process(ctx, target.PID)
	}
	if system, ok := s.provider.(*SystemProvider); ok {
		probe = func(ctx context.Context, target Target) ProcessReading {
			return system.processAuthorized(ctx, target.PID, target.ObservedStart)
		}
	}
	stride := min(4, len(jobs))
	for worker := range stride {
		workers.Go(func() {
			for i := worker; i < len(jobs) && ctx.Err() == nil; i += stride {
				jobs[i].next = probe(ctx, jobs[i].previous.target)
			}
		})
	}
	workers.Wait()
	s.mu.Lock()
	defer s.mu.Unlock()
	anyValid := len(jobs) == 0
	for _, job := range jobs {
		current, authorized := s.processes[job.key]
		if !authorized || !usable(s.services[job.key.Service].quality) || current.authorizedAt.IsZero() ||
			current.target.PID != job.previous.target.PID || current.target.State != job.previous.target.State {
			continue
		}
		current = updateProcess(current, job.next, at, total, cores, boot, hostValid)
		s.processes[job.key] = current
		if current.reading.SampledAt != nil && current.reading.SampledAt.Equal(at) && usable(current.reading.Quality) {
			s.history.append(at, job.key, current.reading.Values)
			anyValid = true
		}
	}
	return anyValid && ctx.Err() == nil
}

func updateProcess(p monitoredProcess, reading ProcessReading, at time.Time, total uint64, cores int, boot int64, hostValid bool) monitoredProcess {
	module := Module{Quality: quality(reading.Quality), Error: errorCode(reading.Error)}
	if reading.Quality == "" && !reading.Valid {
		module.Quality, module.Error = "unavailable", errorCode("sample_incomplete")
	}
	if reading.Valid {
		corroborated := sameProcessStart(reading.StartedAt, p.target.ObservedStart)
		if p.identified && p.start != reading.StartTicks {
			p.quarantined, p.baseline = true, false
		}
		if reading.StartedAt != nil && reading.StartedAt.After(p.authorizedAt) ||
			(p.target.RequireObservedStart || p.target.ObservedStart != nil) && !corroborated {
			p.quarantined, p.baseline = true, false
		}
		if p.quarantined && corroborated && !reading.StartedAt.After(p.authorizedAt) {
			p.quarantined = false
		}
		if p.quarantined {
			code := "identity_changed"
			if p.target.RequireObservedStart && (p.target.ObservedStart == nil || reading.StartedAt == nil) {
				code = "identity_unverified"
			}
			module.Quality, module.Error = "unavailable", errorCode(code)
			p.reading.Values, p.reading.StartedAt = nil, nil
		} else {
			module.Values = numericValues(reading.Values)
			if p.baseline && hostValid && boot == p.boot && total > p.hostTicks && cores > 0 && cores == p.cores && reading.CPUTicks >= p.ticks {
				cpu := 100 * float64(cores) * float64(reading.CPUTicks-p.ticks) / float64(total-p.hostTicks)
				if module.Values == nil {
					module.Values = make(map[string]*float64)
				}
				module.Values["cpu_pct"] = &cpu
			}
			p.start, p.ticks, p.hostTicks, p.cores = reading.StartTicks, reading.CPUTicks, total, cores
			p.boot = boot
			p.identified, p.baseline = true, hostValid
			p.reading.StartedAt = reading.StartedAt
		}
	} else {
		p.baseline = false
	}
	if usable(module.Quality) && module.Values["cpu_pct"] == nil {
		module.Quality = "partial"
		if module.Error == nil {
			module.Error = errorCode("cpu_baseline_missing")
		}
	}
	p.reading.Module = updateModule(p.reading.Module, module, at)
	return p
}

func sameProcessStart(a, b *time.Time) bool {
	if a == nil || b == nil {
		return false
	}
	offset := a.Sub(*b)
	return offset >= -3*time.Second && offset <= 3*time.Second
}
