package runtimeconfig

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

const MaxRows = 500

type Snapshot struct {
	Version uint64 `json:"version"`
	MaxRows int    `json:"max_rows"`
}

type Status struct {
	Snapshot  Snapshot   `json:"snapshot"`
	Sync      string     `json:"sync"`
	CheckedAt *time.Time `json:"checked_at,omitempty"`
}

type State struct {
	supported bool
	load      func(context.Context) (Snapshot, error)
	refresh   sync.Mutex
	status    atomic.Value
}

func New(supported bool, load func(context.Context) (Snapshot, error)) *State {
	s := &State{supported: supported, load: load}
	status := Status{Sync: "unsupported"}
	if supported {
		status.Sync = "not_loaded"
		status.Snapshot.MaxRows = MaxRows
	}
	s.status.Store(status)
	return s
}

func (s *State) Status() Status {
	return s.status.Load().(Status)
}

func (s *State) Refresh(ctx context.Context) {
	if !s.supported {
		return
	}
	s.refresh.Lock()
	defer s.refresh.Unlock()
	next, err := s.load(ctx)
	status := s.Status()
	now := time.Now().UTC()
	status.CheckedAt = &now
	switch {
	case err != nil || (next.Version != 0 && (next.MaxRows < 1 || next.MaxRows > MaxRows)):
		status.Sync = "failed"
	case next.Version == 0:
		status.Sync = "baseline"
		status.Snapshot = Snapshot{MaxRows: MaxRows}
	default:
		status.Sync = "loaded"
		status.Snapshot = next
	}
	s.status.Store(status)
}

type snapshotKey struct{}

func Bind(ctx context.Context, snapshot Snapshot) context.Context {
	return context.WithValue(ctx, snapshotKey{}, snapshot)
}

func FromContext(ctx context.Context) Snapshot {
	snapshot, _ := ctx.Value(snapshotKey{}).(Snapshot)
	return snapshot
}
