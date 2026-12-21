package runtimeconfig

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

const MaxRows = 500

type Snapshot struct {
	Version uint64 `json:"version"`
	MaxRows int    `json:"max_rows"`
	Settings
}

func (s Snapshot) IsToolDisabled(name string) bool {
	return name != "get_mcp_info" && slices.Contains(s.DisabledTools, name)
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
		status.Snapshot = Snapshot{MaxRows: MaxRows, Settings: BaselineSettings()}
	}
	s.status.Store(status)
	return s
}

func (s *State) Status() Status {
	status := s.status.Load().(Status)
	status.Snapshot.Settings = status.Snapshot.Settings.clone()
	return status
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
	case err != nil || (next.Version != 0 && (next.MaxRows < 1 || next.MaxRows > MaxRows || !next.Settings.valid())):
		status.Sync = "failed"
	case next.Version == 0:
		status.Sync = "baseline"
		status.Snapshot = Snapshot{MaxRows: MaxRows, Settings: BaselineSettings()}
	default:
		status.Sync = "loaded"
		next.Settings = next.Settings.clone()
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
