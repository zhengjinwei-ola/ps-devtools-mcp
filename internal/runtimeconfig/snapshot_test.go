package runtimeconfig

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
)

func TestRefreshRetainsBoundSnapshotAndLastGoodVersion(t *testing.T) {
	original := Snapshot{Version: 1, MaxRows: 2, Settings: BaselineSettings()}
	current := original
	var loadErr error
	state := New(true, func(context.Context) (Snapshot, error) { return current, loadErr })
	if status := state.Status(); status.Sync != "not_loaded" || status.Snapshot.Version != 0 {
		t.Fatalf("startup: %+v", status)
	}
	state.Refresh(context.Background())
	bound := Bind(context.Background(), state.Status().Snapshot)
	updated := Snapshot{Version: 2, MaxRows: 3, Settings: BaselineSettings()}
	current = updated
	var readers sync.WaitGroup
	for range 8 {
		readers.Go(func() {
			for range 100 {
				got := state.Status().Snapshot
				if !reflect.DeepEqual(got, original) && !reflect.DeepEqual(got, updated) {
					t.Errorf("inconsistent snapshot: %+v", got)
				}
			}
		})
	}
	state.Refresh(context.Background())
	readers.Wait()
	if got := FromContext(bound); !reflect.DeepEqual(got, original) {
		t.Fatalf("bound: %+v", got)
	}
	current.MaxRows = 501
	state.Refresh(context.Background())
	loadErr = errors.New("offline")
	state.Refresh(context.Background())
	if status := state.Status(); status.Sync != "failed" || !reflect.DeepEqual(status.Snapshot, updated) {
		t.Fatalf("failed refresh: %+v", status)
	}
}

func TestUnsupportedDoesNotLoad(t *testing.T) {
	state := New(false, func(context.Context) (Snapshot, error) { t.Fatal("unexpected load"); return Snapshot{}, nil })
	state.Refresh(context.Background())
	if status := state.Status(); status.Sync != "unsupported" || !reflect.DeepEqual(status.Snapshot, Snapshot{}) {
		t.Fatalf("unsupported: %+v", status)
	}
}
