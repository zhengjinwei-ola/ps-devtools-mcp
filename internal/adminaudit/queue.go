// Package adminaudit persists MCP call metadata independently of tool execution.
package adminaudit

import (
	"context"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/olaola-chat/ps-devtools-mcp/internal/adminstore"
)

const (
	queueCapacity    = 256
	writeTimeout     = 2 * time.Second
	retentionBatches = 40
)

type Store interface {
	InsertCall(context.Context, adminstore.Call) error
	PruneCalls(context.Context, time.Time) (int64, error)
}

type Stats struct {
	Written     uint64 `json:"written"`
	Dropped     uint64 `json:"dropped"`
	QueueFull   uint64 `json:"queue_full"`
	WriteFailed uint64 `json:"write_failed"`
	Closed      uint64 `json:"closed"`
	PruneFailed uint64 `json:"prune_failed"`
	Degraded    bool   `json:"degraded"`
}

func (s Stats) IsAuditDegraded() bool { return s.Degraded }

type observerHolder struct {
	fn func(kind, subject, outcome string)
}

type Queue struct {
	store    Store
	logger   *log.Logger
	calls    chan adminstore.Call
	failures chan struct{}
	done     chan struct{}
	cancel   context.CancelFunc

	mu      sync.RWMutex
	stopped bool

	written     atomic.Uint64
	queueFull   atomic.Uint64
	writeFailed atomic.Uint64
	closed      atomic.Uint64
	pruneFailed atomic.Uint64
	observer    atomic.Value
}

func (q *Queue) SetObserver(fn func(kind, subject, outcome string)) {
	q.observer.Store(observerHolder{fn: fn})
}

func (q *Queue) emit(kind, subject, outcome string) {
	if holder, ok := q.observer.Load().(observerHolder); ok && holder.fn != nil {
		holder.fn(kind, subject, outcome)
	}
}

func New(store Store, logger *log.Logger) *Queue {
	ctx, cancel := context.WithCancel(context.Background())
	q := &Queue{
		store: store, logger: logger, calls: make(chan adminstore.Call, queueCapacity),
		failures: make(chan struct{}, 1), done: make(chan struct{}), cancel: cancel,
	}
	go q.run(ctx)
	return q
}

// Record sends only the metadata copied from the call. Queue pressure never
// makes a tool wait on storage.
func (q *Queue) Record(call adminstore.Call) {
	q.mu.RLock()
	defer q.mu.RUnlock()
	if q.stopped {
		q.closed.Add(1)
		q.emit("audit_drop", "mcp_call_audit", "closed")
		return
	}
	select {
	case q.calls <- call:
		q.emit("mcp_call", call.Tool, call.Outcome)
	default:
		q.queueFull.Add(1)
		q.emit("audit_drop", "mcp_call_audit", "queue_full")
		q.signalFailure()
	}
}

func (q *Queue) Stats() Stats {
	stats := Stats{
		Written: q.written.Load(), QueueFull: q.queueFull.Load(), WriteFailed: q.writeFailed.Load(),
		Closed: q.closed.Load(), PruneFailed: q.pruneFailed.Load(),
	}
	stats.Dropped = stats.QueueFull + stats.WriteFailed + stats.Closed
	stats.Degraded = stats.Dropped != 0 || stats.PruneFailed != 0
	return stats
}

// Close drains queued calls within ctx. On expiration the current write is
// canceled and the worker accounts for pending calls as dropped.
func (q *Queue) Close(ctx context.Context) error {
	q.mu.Lock()
	if !q.stopped {
		q.stopped = true
		close(q.calls)
	}
	q.mu.Unlock()
	select {
	case <-q.done:
		return nil
	case <-ctx.Done():
		q.cancel()
		return ctx.Err()
	}
}

func (q *Queue) signalFailure() {
	select {
	case q.failures <- struct{}{}:
	default:
	}
}

func (q *Queue) run(ctx context.Context) {
	defer close(q.done)
	defer q.cancel()
	now := time.Now().UTC()
	// Run retention at 04:00 Asia/Shanghai. Each tick permits just one batch.
	nextPrune := time.Date(now.Year(), now.Month(), now.Day(), 20, 0, 0, 0, time.UTC)
	if now.After(nextPrune.Add(time.Hour)) {
		nextPrune = nextPrune.Add(24 * time.Hour)
	}
	remaining := retentionBatches
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	var lastAlert time.Time
	var reported Stats
	report := func() {
		stats := q.Stats()
		if q.logger != nil && (reported.Dropped != stats.Dropped || reported.PruneFailed != stats.PruneFailed) {
			q.logger.Printf("operation=mcp_call_audit state=degraded dropped=%d queue_full=%d write_failed=%d closed=%d prune_failed=%d",
				stats.Dropped, stats.QueueFull, stats.WriteFailed, stats.Closed, stats.PruneFailed)
			lastAlert = time.Now()
			reported = stats
		}
	}
	defer report()
	for {
		if ctx.Err() != nil {
			// Close always closes calls before canceling the worker.
			var discarded uint64
			for range q.calls {
				discarded++
			}
			q.closed.Add(discarded)
			return
		}
		select {
		case <-ctx.Done():
			continue
		case call, ok := <-q.calls:
			if !ok {
				return
			}
			writeCtx, cancel := context.WithTimeout(ctx, writeTimeout)
			err := q.store.InsertCall(writeCtx, call)
			cancel()
			if err != nil {
				q.writeFailed.Add(1)
				q.emit("audit_drop", "mcp_call_audit", "write_failed")
				q.signalFailure()
				continue
			}
			q.written.Add(1)
		case <-q.failures:
			if time.Since(lastAlert) >= time.Minute {
				report()
			}
		case now := <-tick.C:
			report()
			if now.Before(nextPrune) || q.isStopped() {
				continue
			}
			pruneCtx, cancel := context.WithTimeout(ctx, writeTimeout)
			deleted, err := q.store.PruneCalls(pruneCtx, now.Add(-adminstore.CallRetention).UTC())
			cancel()
			if err != nil {
				q.pruneFailed.Add(1)
				q.signalFailure()
			}
			remaining--
			if deleted == 0 || remaining == 0 {
				nextPrune = nextPrune.Add(24 * time.Hour)
				remaining = retentionBatches
			}
		}
	}
}

func (q *Queue) isStopped() bool {
	q.mu.RLock()
	defer q.mu.RUnlock()
	return q.stopped
}
