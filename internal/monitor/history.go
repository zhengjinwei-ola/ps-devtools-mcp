package monitor

import (
	"container/list"
	"math"
	"strings"
	"time"
)

const (
	historyBudget     = 32 << 20
	rawRetention      = 15 * time.Minute
	minuteRetention   = 6 * time.Hour
	maxHistoryPoints  = 720
	historyEntryBytes = 256
	historyValueBytes = 64
)

// SeriesKey identifies a source in the authorized snapshot.
type SeriesKey struct {
	Scope, Service, Process string
}

type History struct {
	Unit         string         `json:"unit"`
	StepSec      int            `json:"step_sec"`
	CoverageFrom *time.Time     `json:"coverage_from"`
	Truncated    bool           `json:"truncated"`
	Points       []HistoryPoint `json:"points"`
}

type HistoryPoint struct {
	At      time.Time `json:"at"`
	Value   *float64  `json:"value"`
	Min     *float64  `json:"min"`
	Max     *float64  `json:"max"`
	Samples int       `json:"samples"`
}

type metricDefinition struct {
	name, unit string
}

var historyMetrics = map[string][]metricDefinition{
	"host": {
		{"cpu_pct", "percent"}, {"cores", "count"}, {"load1", "load"}, {"load5", "load"}, {"load15", "load"},
		{"uptime_sec", "seconds"}, {"memory_used_bytes", "bytes"}, {"memory_total_bytes", "bytes"},
		{"disk_used_bytes", "bytes"}, {"disk_total_bytes", "bytes"}, {"read_bps", "bytes_per_second"},
		{"write_bps", "bytes_per_second"}, {"rx_bps", "bytes_per_second"}, {"tx_bps", "bytes_per_second"},
		{"tcp_established", "count"},
	},
	"self": {
		{"goroutines", "count"}, {"heap_bytes", "bytes"}, {"gc_count", "count_total"},
		{"gc_pause_p95_ms", "milliseconds"}, {"db_open", "count"}, {"db_idle", "count"},
		{"db_wait_count", "count_total"}, {"http_qps", "requests_per_second"}, {"inflight", "count"},
	},
	"process": {{"cpu_pct", "percent"}, {"rss_bytes", "bytes"}, {"threads", "count"}, {"fd_count", "count"}},
}

var historyWindows = map[string]time.Duration{"15m": rawRetention, "1h": time.Hour, "6h": minuteRetention}

// ValidateHistory checks filter names independently of snapshot authorization.
func ValidateHistory(scope, metric, window string) bool {
	_, _, ok := historyMetric(scope, metric)
	return ok && historyWindows[window] != 0
}

func historyMetric(scope, metric string) (int, string, bool) {
	for index, definition := range historyMetrics[scope] {
		if definition.name == metric {
			return index, definition.unit, true
		}
	}
	return 0, "", false
}

type metricAggregate struct {
	index     int
	first     time.Time
	mean, low float64
	high      float64
	count     int
}

func (a *metricAggregate) merge(b metricAggregate) {
	if a.count == 0 {
		*a = b
		return
	}
	a.count += b.count
	fraction := float64(b.count) / float64(a.count)
	a.mean = a.mean*(1-fraction) + b.mean*fraction
	a.low = min(a.low, b.low)
	a.high = max(a.high, b.high)
	if b.first.Before(a.first) {
		a.first = b.first
	}
}

type historyEntry struct {
	key     SeriesKey
	at      time.Time
	metrics []metricAggregate
}

type historyQueues struct {
	raw, minutes list.List
}

// The sampler owns synchronization. Queues age in order and keep eviction
// independent of the number of services and metrics requested by readers.
type history struct {
	process, system historyQueues
	latest          time.Time
	observed        time.Time
	resetAt         time.Time
	minute          time.Time
	current         map[SeriesKey]*historyEntry
	limit, bytes    int
}

func newHistory() *history {
	return &history{limit: historyBudget}
}

func (h *history) queues(key SeriesKey) *historyQueues {
	if key.Scope == "process" {
		return &h.process
	}
	return &h.system
}

func (h *history) append(at time.Time, key SeriesKey, values map[string]*float64) {
	wall := at.UTC()
	if !h.observeClock(at, wall) {
		return
	}
	at = wall
	minute := at.Truncate(time.Minute)
	if at.After(h.latest) {
		h.latest = at
	}
	if minute.After(h.minute) {
		h.minute = minute
		h.current = nil
	}
	h.expire(h.latest)
	if minute.Before(h.minute.Add(-minuteRetention)) {
		return
	}
	var readings [15]metricAggregate
	metrics := readings[:0]
	for index, definition := range historyMetrics[key.Scope] {
		value := values[definition.name]
		if value != nil && !math.IsNaN(*value) && !math.IsInf(*value, 0) {
			metrics = append(metrics, metricAggregate{index: index, first: at, mean: *value, low: *value, high: *value, count: 1})
		}
	}
	if len(metrics) == 0 {
		return
	}
	// Names can be substrings of an entire status response. Copy them so the
	// byte budget accounts for the string storage kept alive by history.
	key.Service = strings.Clone(key.Service)
	key.Process = strings.Clone(key.Process)
	queues := h.queues(key)
	if !at.Before(h.latest.Add(-rawRetention)) {
		raw := &historyEntry{key: key, at: at, metrics: make([]metricAggregate, len(metrics))}
		copy(raw.metrics, metrics)
		h.insert(&queues.raw, raw)
	}
	aggregate := h.minuteEntry(&queues.minutes, minute, key)
	for _, metric := range metrics {
		aggregate.metrics[metric.index].merge(metric)
	}
	for h.bytes > h.limit {
		if !h.evictOldest(&h.process) {
			h.evictOldest(&h.system)
		}
	}
}

func (h *history) observeClock(at, wall time.Time) bool {
	if at.Before(h.resetAt) {
		return false
	}
	if at.After(h.observed) {
		// Compare the original sample times before dropping their monotonic
		// readings. A newer sample on an earlier wall clock starts fresh
		// coverage, and reports still in flight cannot refill the old epoch.
		if wall.Before(h.latest) {
			*h = history{limit: h.limit, resetAt: at}
		}
		h.observed = at
	}
	return true
}

func (h *history) minuteEntry(queue *list.List, minute time.Time, key SeriesKey) *historyEntry {
	current := minute.Equal(h.minute)
	if current {
		if entry := h.current[key]; entry != nil {
			return entry
		}
	} else {
		// Independent sampling tasks can publish after a newer task finishes.
		// Look backward only for the late minute to merge into its existing row.
		for element := queue.Back(); element != nil; element = element.Prev() {
			entry := element.Value.(*historyEntry)
			if entry.at.Before(minute) {
				break
			}
			if entry.at.Equal(minute) && entry.key == key {
				return entry
			}
		}
	}
	entry := &historyEntry{key: key, at: minute, metrics: make([]metricAggregate, len(historyMetrics[key.Scope]))}
	h.insert(queue, entry)
	if current {
		if h.current == nil {
			h.current = make(map[SeriesKey]*historyEntry)
		}
		h.current[key] = entry
	}
	return entry
}

func (h *history) insert(queue *list.List, entry *historyEntry) {
	after := queue.Back()
	for after != nil && entry.at.Before(after.Value.(*historyEntry).at) {
		after = after.Prev()
	}
	if after == nil {
		queue.PushFront(entry)
	} else {
		queue.InsertAfter(entry, after)
	}
	h.bytes += entry.bytes()
}

func (e *historyEntry) bytes() int {
	// Include the list node, minute index, key strings and backing storage.
	return historyEntryBytes + len(e.key.Service) + len(e.key.Process) + cap(e.metrics)*historyValueBytes
}

func (h *history) expire(now time.Time) {
	for _, queues := range []*historyQueues{&h.process, &h.system} {
		h.expireQueue(&queues.raw, now.Add(-rawRetention))
		h.expireQueue(&queues.minutes, now.Truncate(time.Minute).Add(-minuteRetention))
	}
}

func (h *history) expireQueue(queue *list.List, from time.Time) {
	for front := queue.Front(); front != nil && front.Value.(*historyEntry).at.Before(from); front = queue.Front() {
		h.remove(queue, front)
	}
}

func (h *history) evictOldest(queues *historyQueues) bool {
	raw, minute := queues.raw.Front(), queues.minutes.Front()
	if minute != nil && (raw == nil || minute.Value.(*historyEntry).at.Before(raw.Value.(*historyEntry).at)) {
		h.remove(&queues.minutes, minute)
		return true
	}
	if raw == nil {
		return false
	}
	h.remove(&queues.raw, raw)
	return true
}

func (h *history) remove(queue *list.List, element *list.Element) {
	entry := queue.Remove(element).(*historyEntry)
	if h.current[entry.key] == entry {
		delete(h.current, entry.key)
	}
	h.bytes -= entry.bytes()
}

func (h *history) query(now time.Time, key SeriesKey, metric, window string) (History, bool) {
	index, unit, ok := historyMetric(key.Scope, metric)
	span := historyWindows[window]
	if !ok || span == 0 {
		return History{}, false
	}
	queues := h.queues(key)
	to, step, queue := now.UTC(), 5*time.Second, &queues.raw
	if key.Scope == "process" {
		step = 10 * time.Second
	}
	if span > rawRetention {
		// A stored minute is indivisible. Close the window at the latest
		// complete minute so every contributing sample is inside the window.
		to, step, queue = to.Truncate(time.Minute), time.Minute, &queues.minutes
	}
	from := to.Add(-span)
	for (span+step-1)/step+1 > maxHistoryPoints {
		step *= 2
	}
	result := History{Unit: unit, StepSec: int(step.Seconds()), Truncated: true, Points: []HistoryPoint{}}
	bucketStart := from.Truncate(step)
	var buckets []metricAggregate
	for element := queue.Front(); element != nil; element = element.Next() {
		entry := element.Value.(*historyEntry)
		if !entry.at.Before(to) {
			break
		}
		if entry.key != key {
			continue
		}
		value := entry.value(index)
		if value.count == 0 {
			continue
		}
		if !value.first.After(from) {
			result.Truncated = false
		}
		if entry.at.Before(from) {
			continue
		}
		if buckets == nil {
			buckets = make([]metricAggregate, (to.Sub(bucketStart)+step-1)/step)
			first := value.first
			result.CoverageFrom = &first
		}
		position := entry.at.Sub(bucketStart) / step
		buckets[position].merge(value)
	}
	if len(buckets) == 0 {
		result.Truncated = true
		return result, true
	}
	result.Points = make([]HistoryPoint, len(buckets))
	for index := range buckets {
		bucket := &buckets[index]
		at := bucketStart.Add(time.Duration(index) * step)
		if at.Before(from) {
			at = from
		}
		point := HistoryPoint{At: at, Samples: bucket.count}
		if bucket.count > 0 {
			point.Value, point.Min, point.Max = &bucket.mean, &bucket.low, &bucket.high
		}
		result.Points[index] = point
	}
	return result, true
}

func (e *historyEntry) value(index int) metricAggregate {
	for _, metric := range e.metrics {
		if metric.count != 0 && metric.index == index {
			return metric
		}
	}
	return metricAggregate{}
}
