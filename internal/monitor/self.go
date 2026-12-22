package monitor

import (
	"database/sql"
	"math"
	"net/http"
	"runtime/metrics"
	"sync/atomic"
	"time"
)

// HTTPMetrics counts requests reaching the MCP HTTP entry point.
type HTTPMetrics struct {
	total    atomic.Uint64
	inflight atomic.Int64
}

func (m *HTTPMetrics) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/mcp" {
			m.total.Add(1)
			m.inflight.Add(1)
			defer m.inflight.Add(-1)
		}
		next.ServeHTTP(w, r)
	})
}

type selfProbe struct {
	db            *sql.DB
	http          *HTTPMetrics
	previousAt    time.Time
	previousTotal uint64
}

// NewSelfProbe samples local runtime and existing connection-pool state without querying dependencies.
// The sampler calls the returned function serially.
func NewSelfProbe(db *sql.DB, http *HTTPMetrics) func() Module {
	probe := newSelfProbe(db, http)
	return func() Module { return probe.sample(time.Now()) }
}

func newSelfProbe(db *sql.DB, http *HTTPMetrics) *selfProbe {
	return &selfProbe{db: db, http: http}
}

func (p *selfProbe) sample(at time.Time) Module {
	samples := []metrics.Sample{
		{Name: "/sched/goroutines:goroutines"},
		{Name: "/memory/classes/heap/objects:bytes"},
		{Name: "/gc/cycles/total:gc-cycles"},
		{Name: "/sched/pauses/total/gc:seconds"},
	}
	keys := []string{"goroutines", "heap_bytes", "gc_count"}
	metrics.Read(samples)
	m := Module{Quality: "ok", Values: make(map[string]*float64, len(selfMetrics))}
	for i, key := range keys {
		if samples[i].Value.Kind() == metrics.KindUint64 {
			v := float64(samples[i].Value.Uint64())
			m.Values[key] = &v
		} else {
			m.Quality, m.Error = "partial", errorCode("probe_unsupported")
		}
	}
	if samples[3].Value.Kind() == metrics.KindFloat64Histogram {
		m.Values["gc_pause_p95_ms"] = pausePercentile(samples[3].Value.Float64Histogram())
	} else {
		m.Quality, m.Error = "partial", errorCode("probe_unsupported")
	}
	if p.db != nil {
		stats := p.db.Stats()
		open, idle, wait := float64(stats.OpenConnections), float64(stats.Idle), float64(stats.WaitCount)
		m.Values["db_open"], m.Values["db_idle"], m.Values["db_wait_count"] = &open, &idle, &wait
	} else {
		m.Quality, m.Error = "partial", errorCode("probe_unsupported")
	}
	if p.http != nil {
		total := p.http.total.Load()
		inflight := float64(p.http.inflight.Load())
		m.Values["inflight"] = &inflight
		seconds := at.Sub(p.previousAt).Seconds()
		if !p.previousAt.IsZero() && seconds > 0 && total >= p.previousTotal {
			qps := float64(total-p.previousTotal) / seconds
			m.Values["http_qps"] = &qps
		}
		p.previousAt, p.previousTotal = at, total
	} else {
		m.Quality, m.Error = "partial", errorCode("probe_unsupported")
	}
	return m
}

func pausePercentile(histogram *metrics.Float64Histogram) *float64 {
	var total uint64
	for _, n := range histogram.Counts {
		total += n
	}
	if total == 0 {
		return nil
	}
	// Runtime gives a histogram, so use the selected bucket's finite upper bound.
	rank := total - total/20
	for i, n := range histogram.Counts {
		if n >= rank {
			hi := histogram.Buckets[i+1]
			if math.IsInf(hi, 0) {
				return nil
			}
			v := hi * 1000
			return &v
		}
		rank -= n
	}
	return nil
}
