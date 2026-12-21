package runtimeconfig

import (
	"context"
	"errors"
	"sync"
	"testing"
)

func TestRefreshRetainsBoundSnapshotAndLastGoodVersion(t *testing.T) {
	current := Snapshot{Version: 1, MaxRows: 2}
	var loadErr error
	state := New(true, func(context.Context) (Snapshot, error) { return current, loadErr })
	if status := state.Status(); status.Sync != "not_loaded" || status.Snapshot.Version != 0 {
		t.Fatalf("startup: %+v", status)
	}
	state.Refresh(context.Background())
	bound := Bind(context.Background(), state.Status().Snapshot)
	current = Snapshot{Version: 2, MaxRows: 3}
	var readers sync.WaitGroup
	for range 8 {
		readers.Go(func() {
			for range 100 {
				got := state.Status().Snapshot
				if got != (Snapshot{1, 2}) && got != (Snapshot{2, 3}) {
					t.Errorf("inconsistent snapshot: %+v", got)
				}
			}
		})
	}
	state.Refresh(context.Background())
	readers.Wait()
	if got := FromContext(bound); got != (Snapshot{1, 2}) {
		t.Fatalf("bound: %+v", got)
	}
	current.MaxRows = 501
	state.Refresh(context.Background())
	loadErr = errors.New("offline")
	state.Refresh(context.Background())
	if status := state.Status(); status.Sync != "failed" || status.Snapshot != (Snapshot{2, 3}) {
		t.Fatalf("failed refresh: %+v", status)
	}
}

func TestUnsupportedDoesNotLoad(t *testing.T) {
	state := New(false, func(context.Context) (Snapshot, error) { t.Fatal("unexpected load"); return Snapshot{}, nil })
	state.Refresh(context.Background())
	if status := state.Status(); status.Sync != "unsupported" || status.Snapshot != (Snapshot{}) {
		t.Fatalf("unsupported: %+v", status)
	}
}
