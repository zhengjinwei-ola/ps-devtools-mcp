package runtimeconfig

import (
	"context"
	"reflect"
	"testing"
)

func TestParseSettingsNormalizesAndPreservesRangeStates(t *testing.T) {
	tools := []string{"query_test_redis", "call_readonly_api", "get_mcp_info"}
	if got, err := ParseSettings(nil, tools); err != nil || !reflect.DeepEqual(got, BaselineSettings()) {
		t.Fatalf("legacy defaults: %+v, %v", got, err)
	}
	for _, tc := range []struct {
		rangeJSON string
		wantNil   bool
		wantCount int
	}{
		{"null", true, 0},
		{"[ ]", false, 0},
		{`[{"prefix":"1320","from":0,"to":5}]`, false, 1},
	} {
		raw := []byte(`{"redis_max_items":12,"readonly_api_timeout_sec":3,"readonly_api_max_kb":16,` +
			`"disabled_tools":["query_test_redis","call_readonly_api","query_test_redis"],"testbot_ranges":` + tc.rangeJSON + "}")
		got, err := ParseSettings(raw, tools)
		if err != nil || got.RedisMaxItems != 12 || got.ReadOnlyAPITimeoutSec != 3 || got.ReadOnlyAPIMaxKB != 16 ||
			!reflect.DeepEqual(got.DisabledTools, []string{"call_readonly_api", "query_test_redis"}) ||
			(got.TestBotRanges == nil) != tc.wantNil || len(got.TestBotRanges) != tc.wantCount {
			t.Fatalf("range state %q: %+v, %v", tc.rangeJSON, got, err)
		}
	}
}

func TestParseSettingsRejectsInvalidValues(t *testing.T) {
	for _, raw := range []string{
		`{"redis_max_items":null}`, `{"redis_max_items":0}`, `{"redis_max_items":501}`,
		`{"readonly_api_max_kb":15}`, `{"readonly_api_max_kb":2049}`,
		`{"readonly_api_timeout_sec":0}`, `{"readonly_api_timeout_sec":13}`,
		`{"disabled_tools":["get_mcp_info"]}`, `{"disabled_tools":["missing_tool"]}`,
		`{"testbot_ranges":[{"prefix":"1234","from":0}]}`,
		`{"testbot_ranges":[{"prefix":"1234","from":0,"to":10},{"prefix":"1234","from":10,"to":12}]}`,
		`{"testbot_ranges":[{"prefix":"1234","from":0,"to":99},{"prefix":"1235","from":0,"to":0}]}`,
		`{"unknown":false}`,
	} {
		if _, err := ParseSettings([]byte(raw), []string{"query_test_redis", "get_mcp_info"}); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
}

func TestPublishedSnapshotProtectsSettingsFromMutation(t *testing.T) {
	settings, err := ParseSettings([]byte(`{"disabled_tools":["query_test_redis"],"testbot_ranges":[{"prefix":"1234","from":0,"to":5}]}`),
		[]string{"query_test_redis"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	state := New(true, func(context.Context) (Snapshot, error) {
		return Snapshot{Version: 1, MaxRows: 300, Settings: settings}, nil
	})
	state.Refresh(ctx)
	first := state.Status().Snapshot
	settings.DisabledTools[0] = "different"
	first.TestBotRanges[0].Prefix = "1000"
	next := state.Status().Snapshot
	if !next.IsToolDisabled("query_test_redis") || next.TestBotRanges[0].Prefix != "1234" {
		t.Fatal("mutation escaped the snapshot boundary")
	}
}
