package adminconsole

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/olaola-chat/ps-devtools-mcp/internal/adminstore"
)

const (
	maxEventItems      = 1000
	defaultEventLimit  = 30
	maxEventLimit      = 100
	seriesCacheTTL     = 15 * time.Second
	seriesCacheMaxKeys = 64
	seriesQueryBudget  = 3 * time.Second
)

var eventCursorPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{4,64}:[0-9]{1,20}$`)

type Event struct {
	seq     uint64
	ID      string    `json:"id"`
	At      time.Time `json:"at"`
	Kind    string    `json:"kind"`
	Subject string    `json:"subject"`
	Outcome string    `json:"outcome"`
}

type EventPage struct {
	Items []Event `json:"items"`
	Next  string  `json:"next"`
	Gap   bool    `json:"gap"`
}

// EventBuffer retains a bounded in-memory ring of redacted operational metadata.
type EventBuffer struct {
	bootID string
	mu     sync.RWMutex
	seq    uint64
	items  []Event
}

func NewEventBuffer() *EventBuffer {
	var token [8]byte
	_, _ = rand.Read(token[:])
	return &EventBuffer{
		bootID: hex.EncodeToString(token[:]),
		items:  make([]Event, 0, 64),
	}
}

func (b *EventBuffer) Record(kind, subject, outcome string) {
	b.RecordAt(time.Now().UTC(), kind, subject, outcome)
}

func (b *EventBuffer) RecordAt(at time.Time, kind, subject, outcome string) {
	if b == nil {
		return
	}
	kind = cleanEventToken(kind, 32)
	subject = cleanEventToken(subject, 128)
	outcome = cleanEventToken(outcome, 64)
	if kind == "" {
		return
	}
	if at.IsZero() {
		at = time.Now().UTC()
	} else {
		at = at.UTC()
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.seq++
	ev := Event{
		seq:     b.seq,
		ID:      fmt.Sprintf("%s:%d", b.bootID, b.seq),
		At:      at,
		Kind:    kind,
		Subject: subject,
		Outcome: outcome,
	}
	if len(b.items) >= maxEventItems {
		copy(b.items, b.items[1:])
		b.items[len(b.items)-1] = ev
	} else {
		b.items = append(b.items, ev)
	}
}

func cleanEventToken(value string, maxRunes int) string {
	value = strings.TrimSpace(cleanLogText(value))
	value = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, value)
	if utf8.RuneCountInString(value) > maxRunes {
		runes := []rune(value)
		value = string(runes[:maxRunes])
	}
	return value
}

func (b *EventBuffer) Query(after string, limit int) (EventPage, bool) {
	if limit <= 0 || limit > maxEventLimit {
		return EventPage{}, false
	}
	var afterBoot string
	var afterSeq uint64
	if after != "" {
		if !eventCursorPattern.MatchString(after) {
			return EventPage{}, false
		}
		var ok bool
		var seqRaw string
		afterBoot, seqRaw, ok = strings.Cut(after, ":")
		if !ok {
			return EventPage{}, false
		}
		parsed, err := strconv.ParseUint(seqRaw, 10, 64)
		if err != nil {
			return EventPage{}, false
		}
		afterSeq = parsed
	}

	b.mu.RLock()
	defer b.mu.RUnlock()

	latestCursor := fmt.Sprintf("%s:%d", b.bootID, b.seq)
	tail := func(gap bool) EventPage {
		start := max(0, len(b.items)-limit)
		out := slices.Clone(b.items[start:])
		if out == nil {
			out = []Event{}
		}
		return EventPage{Items: out, Next: latestCursor, Gap: gap}
	}

	if after == "" {
		return tail(false), true
	}
	if afterBoot != b.bootID || afterSeq > b.seq {
		return tail(true), true
	}
	if len(b.items) == 0 {
		return EventPage{Items: []Event{}, Next: latestCursor, Gap: afterSeq > 0}, true
	}
	oldestSeq := b.items[0].seq
	if afterSeq+1 < oldestSeq {
		return tail(true), true
	}
	if afterSeq == b.seq {
		return EventPage{Items: []Event{}, Next: after, Gap: false}, true
	}
	startIdx := int(afterSeq + 1 - oldestSeq)
	endIdx := min(len(b.items), startIdx+limit)
	out := slices.Clone(b.items[startIdx:endIdx])
	next := after
	if len(out) > 0 {
		next = out[len(out)-1].ID
	}
	return EventPage{Items: out, Next: next, Gap: false}, true
}

func (h *Handler) events(w http.ResponseWriter, r *http.Request) {
	if len(r.URL.RawQuery) > 1024 {
		writeError(w, http.StatusBadRequest, "invalid_filter")
		return
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_filter")
		return
	}
	for key, values := range q {
		if (key != "after" && key != "limit") || len(values) != 1 {
			writeError(w, http.StatusBadRequest, "invalid_filter")
			return
		}
	}
	limit := defaultEventLimit
	if raw := q.Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > maxEventLimit {
			writeError(w, http.StatusBadRequest, "invalid_filter")
			return
		}
		limit = parsed
	}
	events := h.eventsBuffer()
	page, ok := events.Query(q.Get("after"), limit)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid_filter")
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func (h *Handler) recordEvent(kind, subject, outcome string) {
	h.eventsBuffer().Record(kind, subject, outcome)
}

func (h *Handler) eventsBuffer() *EventBuffer {
	if h.opts.Events != nil {
		return h.opts.Events
	}
	return h.fallbackEvents
}

type callSeriesStore interface {
	CallSeries(context.Context, adminstore.CallSeriesFilter) (adminstore.CallTimeSeries, error)
}

type auditDegradedStat interface {
	IsAuditDegraded() bool
}

type cachedSeries struct {
	expiresAt time.Time
	value     adminstore.CallTimeSeries
}

type inflightSeries struct {
	done  chan struct{}
	value adminstore.CallTimeSeries
	err   error
}

type seriesCache struct {
	mu       sync.Mutex
	entries  map[adminstore.CallSeriesFilter]cachedSeries
	inflight map[adminstore.CallSeriesFilter]*inflightSeries
}

func newSeriesCache() *seriesCache {
	return &seriesCache{
		entries:  make(map[adminstore.CallSeriesFilter]cachedSeries),
		inflight: make(map[adminstore.CallSeriesFilter]*inflightSeries),
	}
}

func (c *seriesCache) get(ctx context.Context, filter adminstore.CallSeriesFilter, load func(context.Context) (adminstore.CallTimeSeries, error)) (adminstore.CallTimeSeries, error) {
	now := time.Now()
	c.mu.Lock()
	if entry, ok := c.entries[filter]; ok && now.Before(entry.expiresAt) {
		c.mu.Unlock()
		return entry.value, nil
	}
	if flight, ok := c.inflight[filter]; ok {
		c.mu.Unlock()
		select {
		case <-flight.done:
			return flight.value, flight.err
		case <-ctx.Done():
			return adminstore.CallTimeSeries{}, ctx.Err()
		}
	}
	flight := &inflightSeries{done: make(chan struct{})}
	c.inflight[filter] = flight
	c.mu.Unlock()

	queryCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), seriesQueryBudget)
	value, err := load(queryCtx)
	cancel()

	c.mu.Lock()
	delete(c.inflight, filter)
	if err == nil {
		finished := time.Now()
		for k, v := range c.entries {
			if !finished.Before(v.expiresAt) {
				delete(c.entries, k)
			}
		}
		if len(c.entries) >= seriesCacheMaxKeys {
			var oldestKey adminstore.CallSeriesFilter
			var oldestTime time.Time
			for k, v := range c.entries {
				if oldestTime.IsZero() || v.expiresAt.Before(oldestTime) {
					oldestKey, oldestTime = k, v.expiresAt
				}
			}
			delete(c.entries, oldestKey)
		}
		c.entries[filter] = cachedSeries{expiresAt: finished.Add(seriesCacheTTL), value: value}
	}
	flight.value, flight.err = value, err
	close(flight.done)
	c.mu.Unlock()

	if ctx.Err() != nil {
		return adminstore.CallTimeSeries{}, ctx.Err()
	}
	return value, err
}

type callSeriesResponse struct {
	adminstore.CallTimeSeries
	AuditQuality string `json:"audit_quality"`
}

func (h *Handler) auditQuality() string {
	if h.opts.AuditStats == nil {
		return "disabled"
	}
	raw := h.opts.AuditStats()
	if raw == nil {
		return "disabled"
	}
	if stat, ok := raw.(auditDegradedStat); ok && stat.IsAuditDegraded() {
		return "degraded"
	}
	if m, ok := raw.(map[string]any); ok {
		if deg, _ := m["degraded"].(bool); deg {
			return "degraded"
		}
	}
	return "ok"
}

func (h *Handler) callSeries(w http.ResponseWriter, r *http.Request) {
	if len(r.URL.RawQuery) > 1024 {
		writeError(w, http.StatusBadRequest, "invalid_filter")
		return
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_filter")
		return
	}
	for key, values := range q {
		if (key != "window" && key != "tool" && key != "actor") || len(values) != 1 {
			writeError(w, http.StatusBadRequest, "invalid_filter")
			return
		}
	}
	window := q.Get("window")
	if window == "" {
		window = "24h"
	}
	switch window {
	case "15m", "1h", "6h", "24h", "7d":
	default:
		writeError(w, http.StatusBadRequest, "invalid_filter")
		return
	}
	filter := adminstore.CallSeriesFilter{
		Window: window,
		Tool:   q.Get("tool"),
		Actor:  q.Get("actor"),
	}
	if !utf8.ValidString(filter.Tool) || utf8.RuneCountInString(filter.Tool) > 96 ||
		!utf8.ValidString(filter.Actor) || utf8.RuneCountInString(filter.Actor) > 128 {
		writeError(w, http.StatusBadRequest, "invalid_filter")
		return
	}
	store, ok := h.opts.Store.(callSeriesStore)
	if !ok {
		writeError(w, http.StatusServiceUnavailable, "call_stats_unavailable")
		return
	}
	series, err := h.series.get(r.Context(), filter, func(ctx context.Context) (adminstore.CallTimeSeries, error) {
		return store.CallSeries(ctx, filter)
	})
	if errors.Is(err, adminstore.ErrStatsWindow) || errors.Is(err, adminstore.ErrInvalid) {
		writeError(w, http.StatusBadRequest, "invalid_filter")
		return
	}
	if err != nil {
		storeResponse(w, nil, err)
		return
	}
	writeJSON(w, http.StatusOK, callSeriesResponse{
		CallTimeSeries: series,
		AuditQuality:   h.auditQuality(),
	})
}
