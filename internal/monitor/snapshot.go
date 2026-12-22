package monitor

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"
)

var hostMetrics = []string{"cpu_pct", "cores", "load1", "load5", "load15", "uptime_sec", "memory_used_bytes", "memory_total_bytes", "disk_used_bytes", "disk_total_bytes", "read_bps", "write_bps", "rx_bps", "tx_bps", "tcp_established"}
var selfMetrics = []string{"goroutines", "heap_bytes", "gc_count", "gc_pause_p95_ms", "db_open", "db_idle", "db_wait_count", "http_qps", "inflight"}
var processMetrics = []string{"cpu_pct", "rss_bytes", "threads", "fd_count"}

type Module struct {
	SampledAt *time.Time
	Quality   string
	Error     *string
	Values    map[string]*float64
}

type Host struct {
	Module
	Scope   string
	Devices []DeviceReading
}

type Process struct {
	Module
	Process, Group, State, Expected string
	StartedAt                       *time.Time
}

type Service struct {
	Service        string     `json:"service"`
	SampledAt      *time.Time `json:"sampled_at"`
	Quality        string     `json:"quality"`
	Error          *string    `json:"error"`
	ObservationGap bool       `json:"observation_gap"`
	Processes      []Process  `json:"processes"`
}

type Snapshot struct {
	SampledAt *time.Time `json:"sampled_at"`
	Quality   string     `json:"quality"`
	Host      Host       `json:"host"`
	Self      Module     `json:"self"`
	Services  []Service  `json:"services"`
}

func (m Module) fields(metrics []string) map[string]any {
	fields := map[string]any{"sampled_at": m.SampledAt, "quality": m.Quality, "error": m.Error}
	for _, metric := range metrics {
		fields[metric] = m.Values[metric]
	}
	return fields
}

func (m Module) MarshalJSON() ([]byte, error) {
	fields := m.fields(selfMetrics)
	fields["downstream_quality"] = "unsupported"
	return json.Marshal(fields)
}

func (h Host) MarshalJSON() ([]byte, error) {
	fields := h.Module.fields(hostMetrics)
	fields["scope"], fields["devices"] = h.Scope, h.Devices
	return json.Marshal(fields)
}

func (p Process) MarshalJSON() ([]byte, error) {
	fields := p.Module.fields(processMetrics)
	fields["process"], fields["group"], fields["state"], fields["expected"] = p.Process, p.Group, p.State, p.Expected
	fields["started_at"] = p.StartedAt
	return json.Marshal(fields)
}

func (s *Sampler) Snapshot(service string) (Snapshot, bool) {
	at := s.now()
	s.mu.RLock()
	defer s.mu.RUnlock()
	if _, ok := s.services[service]; service != "" && !ok {
		return Snapshot{}, false
	}
	out := Snapshot{
		Host: Host{Module: projectModule(s.host, at, hostEvery), Scope: s.hostScope, Devices: cloneDevices(s.devices)},
		Self: projectModule(s.local, at, hostEvery), Services: []Service{},
	}
	quality := []string{out.Host.Quality, out.Self.Quality}
	out.SampledAt = latest(out.Host.SampledAt, out.Self.SampledAt)
	grouped := make(map[string][]SeriesKey, len(s.services))
	for key := range s.processes {
		if service == "" || key.Service == service {
			grouped[key.Service] = append(grouped[key.Service], key)
		}
	}
	for name, sampled := range s.services {
		if service != "" && service != name {
			continue
		}
		item := Service{Service: name, SampledAt: timestamp(sampled.at), Quality: sampled.quality, ObservationGap: sampled.gap, Processes: []Process{}}
		if !sampled.at.IsZero() && at.Sub(sampled.at) > 2*statusEvery {
			item.Quality = "stale"
		}
		if item.Quality == "unavailable" || item.Quality == "stale" {
			item.Error = errorCode("status_unavailable")
		}
		for _, key := range grouped[name] {
			state := s.processes[key]
			p := state.reading
			p.StartedAt = clonePtr(p.StartedAt)
			p.Process, p.Group, p.State, p.Expected = key.Process, state.target.Group, state.target.State, state.target.Expected
			period := processEvery
			if p.State != "RUNNING" {
				period = statusEvery
			}
			p.Module = projectModule(p.Module, at, period)
			if !usable(item.Quality) || state.authorizedAt.IsZero() {
				p.State, p.Quality, p.Error = "UNKNOWN", item.Quality, errorCode("status_unavailable")
				if usable(p.Quality) {
					p.Quality = "stale"
				}
			}
			if item.Quality == "ok" && p.Quality != "ok" {
				item.Quality = "partial"
			}
			item.Processes = append(item.Processes, p)
			out.SampledAt = latest(out.SampledAt, p.SampledAt)
		}
		slices.SortFunc(item.Processes, func(a, b Process) int { return strings.Compare(a.Process, b.Process) })
		out.Services = append(out.Services, item)
		out.SampledAt = latest(out.SampledAt, item.SampledAt)
		quality = append(quality, item.Quality)
	}
	slices.SortFunc(out.Services, func(a, b Service) int { return strings.Compare(a.Service, b.Service) })
	out.Quality = overallQuality(quality)
	return out, true
}

func (s *Sampler) History(scope, metric, window, service, process string) (History, bool) {
	key := SeriesKey{Scope: scope, Service: service, Process: process}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if scope == "process" {
		if _, authorized := s.processes[key]; !authorized {
			return History{}, false
		}
	}
	return s.history.query(s.now(), key, metric, window)
}

func updateModule(old, next Module, at time.Time) Module {
	next.Quality = quality(next.Quality)
	if usable(next.Quality) {
		next.SampledAt = timestamp(at)
	} else if next.Quality != "unsupported" {
		next.SampledAt, next.Values = old.SampledAt, old.Values
	}
	return next
}

func projectModule(m Module, at time.Time, period time.Duration) Module {
	m.Quality = quality(m.Quality)
	if m.SampledAt != nil && at.Sub(*m.SampledAt) > 2*period {
		m.Quality, m.Error = "stale", errorCode("sample_stale")
	}
	m.SampledAt, m.Error = clonePtr(m.SampledAt), clonePtr(m.Error)
	m.Values = maps.Clone(m.Values)
	for k, v := range m.Values {
		m.Values[k] = clonePtr(v)
	}
	return m
}

func clonePtr[T any](v *T) *T {
	if v == nil {
		return nil
	}
	copy := *v
	return &copy
}

func cloneDevices(devices []DeviceReading) []DeviceReading {
	out := append(make([]DeviceReading, 0, len(devices)), devices...)
	for i := range out {
		out[i].Values = maps.Clone(out[i].Values)
	}
	return out
}

func numericValues(values map[string]float64) map[string]*float64 {
	if values == nil {
		return nil
	}
	out := make(map[string]*float64, len(values))
	for k, v := range values {
		out[k] = &v
	}
	return out
}

func quality(q string) string {
	switch q {
	case "ok", "partial", "stale", "unavailable", "unsupported":
		return q
	default:
		return "unavailable"
	}
}

func usable(q string) bool { return q == "ok" || q == "partial" }

func overallQuality(qualities []string) string {
	if slices.Contains(qualities, "ok") || slices.Contains(qualities, "partial") {
		for _, q := range qualities {
			if q != "ok" {
				return "partial"
			}
		}
		return "ok"
	}
	if slices.Contains(qualities, "stale") {
		return "stale"
	}
	if slices.Contains(qualities, "unavailable") {
		return "unavailable"
	}
	return "unsupported"
}

func errorCode(code string) *string {
	if code == "" {
		return nil
	}
	return &code
}

func timestamp(at time.Time) *time.Time {
	if at.IsZero() {
		return nil
	}
	utc := at.UTC()
	return &utc
}

func latest(a, b *time.Time) *time.Time {
	if a == nil || b != nil && b.After(*a) {
		return clonePtr(b)
	}
	return clonePtr(a)
}
