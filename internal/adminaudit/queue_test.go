package adminaudit

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/olaola-chat/ps-devtools-mcp/internal/adminstore"
)

type blockedStore struct {
	called  chan struct{}
	release chan struct{}
}

func (s blockedStore) InsertCall(ctx context.Context, _ adminstore.Call) error {
	select {
	case s.called <- struct{}{}:
	default:
	}
	select {
	case <-s.release:
		return errors.New("fixture storage unavailable")
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (blockedStore) PruneCalls(context.Context, time.Time) (int64, error) { return 0, nil }

func TestQueueBoundsFailureAndClose(t *testing.T) {
	store := blockedStore{called: make(chan struct{}, 1), release: make(chan struct{})}
	q := New(store, nil)
	q.Record(adminstore.Call{StartedAt: time.Now()})
	select {
	case <-store.called:
	case <-time.After(time.Second):
		t.Fatal("audit worker did not start")
	}
	for i := 0; i < queueCapacity+1; i++ {
		q.Record(adminstore.Call{StartedAt: time.Now()})
	}
	if got := q.Stats(); got.QueueFull != 1 || !got.Degraded {
		t.Fatalf("queue did not expose saturation: %+v", got)
	}
	close(store.release)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := q.Close(ctx); err != nil {
		t.Fatal(err)
	}
	q.Record(adminstore.Call{StartedAt: time.Now()})
	if got := q.Stats(); got.WriteFailed != queueCapacity+1 || got.Closed != 1 ||
		got.Dropped != queueCapacity+3 || got.Written != 0 || !got.Degraded {
		t.Fatalf("audit loss after closing: %+v", got)
	}
}

func TestQueueCloseDeadlineCancelsAndDiscardsPendingWrites(t *testing.T) {
	store := blockedStore{called: make(chan struct{}, 1), release: make(chan struct{})}
	q := New(store, nil)
	q.Record(adminstore.Call{StartedAt: time.Now()})
	select {
	case <-store.called:
	case <-time.After(time.Second):
		t.Fatal("audit worker did not start")
	}
	for i := 0; i < 3; i++ {
		q.Record(adminstore.Call{StartedAt: time.Now()})
	}
	expired, cancel := context.WithCancel(context.Background())
	cancel()
	if err := q.Close(expired); !errors.Is(err, context.Canceled) {
		t.Fatalf("Close returned %v", err)
	}
	ctx, cancelWait := context.WithTimeout(context.Background(), time.Second)
	defer cancelWait()
	if err := q.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if got := q.Stats(); got.Dropped != 4 || got.Closed != 3 || got.WriteFailed != 1 {
		t.Fatalf("audit loss after forced close: %+v", got)
	}
}

func TestQueueObserverReceivesRedactedCallAndDropEvents(t *testing.T) {
	store := blockedStore{called: make(chan struct{}, 1), release: make(chan struct{})}
	q := New(store, nil)
	var mu sync.Mutex
	var kinds []string
	q.SetObserver(func(kind, subject, outcome string) {
		mu.Lock()
		kinds = append(kinds, kind+":"+subject+":"+outcome)
		mu.Unlock()
	})
	q.Record(adminstore.Call{Tool: "query_test_db", Outcome: "success", StartedAt: time.Now()})
	<-store.called
	for i := 0; i < queueCapacity+1; i++ {
		q.Record(adminstore.Call{Tool: "query_test_db", Outcome: "tool_error", StartedAt: time.Now()})
	}
	close(store.release)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = q.Close(ctx)
	hasCall, hasDrop := false, false
	for _, entry := range kinds {
		if entry == "mcp_call:query_test_db:success" {
			hasCall = true
		}
		if entry == "audit_drop:mcp_call_audit:queue_full" {
			hasDrop = true
		}
	}
	if !hasCall || !hasDrop {
		t.Fatalf("observer missed expected events: hasCall=%v hasDrop=%v total=%d", hasCall, hasDrop, len(kinds))
	}
}
