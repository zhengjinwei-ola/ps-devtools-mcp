package adminstore

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/olaola-chat/ps-devtools-mcp/internal/runtimeconfig"
)

func TestPublishAndRollbackTestLabSettings(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	store := New(db)
	for _, tc := range []struct {
		action       string
		base, source uint64
		enabled      bool
	}{
		{action: "publish", base: 4, enabled: true},
		{action: "rollback", base: 5, source: 4},
	} {
		mock.ExpectBegin()
		mock.ExpectQuery("SELECT version_id FROM ps_devtools_config_current").
			WillReturnRows(sqlmock.NewRows([]string{"version_id"}).AddRow(tc.base))
		if tc.source != 0 {
			mock.ExpectQuery("SELECT query_max_rows, settings_json FROM ps_devtools_config_versions").
				WithArgs(tc.source).WillReturnRows(sqlmock.NewRows([]string{"query_max_rows", "settings_json"}).AddRow(25, `{}`))
		}
		mock.ExpectExec("INSERT INTO ps_devtools_config_versions").
			WithArgs(25, sqlmock.AnyArg(), nullableID(tc.source), sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(int64(tc.base+1), 1))
		mock.ExpectExec("UPDATE ps_devtools_config_current").
			WithArgs(tc.base+1, tc.base).WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectExec("INSERT INTO ps_devtools_admin_audit").
			WithArgs("alice", tc.action, tc.base, tc.base+1, sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectCommit()
		var v Version
		if tc.source == 0 {
			v, err = store.PublishSettings(ctx, "alice", tc.base, 25, []byte(`{"test_lab":{"enabled":true,"concurrency":2}}`))
		} else {
			v, err = store.Rollback(ctx, "alice", tc.base, tc.source)
		}
		want := runtimeconfig.BaselineSettings().TestLab
		if tc.enabled {
			want.Enabled, want.Concurrency = true, 2
		}
		if err != nil || v.ID != tc.base+1 || v.Settings.TestLab != want {
			t.Fatalf("%s: version=%+v err=%v", tc.action, v, err)
		}
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestPublishTransaction(t *testing.T) {
	for _, scenario := range []struct {
		name                    string
		base                    uint64
		auditError, commitError bool
		want                    error
	}{
		{name: "success", base: 6},
		{name: "stale", base: 5, want: ErrConflict},
		{name: "audit failure", base: 6, auditError: true, want: errDB},
		{name: "commit unknown", base: 6, commitError: true, want: ErrCommitUnknown},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			mock.ExpectBegin()
			mock.ExpectQuery("SELECT version_id FROM ps_devtools_config_current WHERE id = 1 FOR UPDATE").
				WillReturnRows(sqlmock.NewRows([]string{"version_id"}).AddRow(6))
			if scenario.want == ErrConflict {
				mock.ExpectRollback()
			} else {
				mock.ExpectQuery("SELECT query_max_rows, settings_json FROM ps_devtools_config_versions").WithArgs(uint64(6)).
					WillReturnRows(sqlmock.NewRows([]string{"query_max_rows", "settings_json"}).AddRow(30, nil))
				mock.ExpectExec("INSERT INTO ps_devtools_config_versions").WithArgs(25, sqlmock.AnyArg(), nil, sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(7, 1))
				mock.ExpectExec("UPDATE ps_devtools_config_current").WithArgs(uint64(7), uint64(6)).WillReturnResult(sqlmock.NewResult(0, 1))
				audit := mock.ExpectExec("INSERT INTO ps_devtools_admin_audit").WithArgs("admin", "publish", uint64(6), uint64(7), sqlmock.AnyArg())
				if scenario.auditError {
					audit.WillReturnError(errDB)
					mock.ExpectRollback()
				} else {
					audit.WillReturnResult(sqlmock.NewResult(1, 1))
					commit := mock.ExpectCommit()
					if scenario.commitError {
						commit.WillReturnError(errDB)
					}
				}
			}
			got, err := New(db).Publish(context.Background(), "admin", scenario.base, 25)
			if !errors.Is(err, scenario.want) || (scenario.want == nil && (got.ID != 7 || got.MaxRows != 25)) {
				t.Fatalf("published %+v, error %v, want error %v", got, err, scenario.want)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

var errDB = errors.New("store unavailable")

func TestRejectInvalidPublishBeforeOpeningTransaction(t *testing.T) {
	store := New(nil)
	for _, rows := range []int{-1, 0, 501} {
		if _, err := store.Publish(context.Background(), "admin", 0, rows); !errors.Is(err, ErrInvalid) {
			t.Fatalf("rows %d: %v", rows, err)
		}
	}
}

func TestRollbackCreatesNewVersionWithSource(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mock.ExpectBegin()
	mock.ExpectQuery("SELECT version_id FROM ps_devtools_config_current WHERE id = 1 FOR UPDATE").
		WillReturnRows(sqlmock.NewRows([]string{"version_id"}).AddRow(6))
	mock.ExpectQuery("SELECT query_max_rows, settings_json FROM ps_devtools_config_versions").WithArgs(uint64(3)).
		WillReturnRows(sqlmock.NewRows([]string{"query_max_rows", "settings_json"}).AddRow(40, nil))
	mock.ExpectExec("INSERT INTO ps_devtools_config_versions").
		WithArgs(40, sqlmock.AnyArg(), uint64(3), sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(7, 1))
	mock.ExpectExec("UPDATE ps_devtools_config_current").
		WithArgs(uint64(7), uint64(6)).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("INSERT INTO ps_devtools_admin_audit").
		WithArgs("admin", "rollback", uint64(6), uint64(7), sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()

	version, err := New(db).Rollback(context.Background(), "admin", 6, 3)
	if err != nil || version.ID != 7 || version.MaxRows != 40 || version.RollbackFrom == nil || *version.RollbackFrom != 3 {
		t.Fatalf("rollback version=%+v err=%v", version, err)
	}
	if settings := version.Settings; settings.RedisMaxItems != 500 || settings.ReadOnlyAPITimeoutSec != 12 ||
		settings.ReadOnlyAPIMaxKB != 2048 || settings.TestBotRanges != nil || len(settings.DisabledTools) != 0 {
		t.Fatal("rollback of a legacy version did not restore startup defaults")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestCallPaginationPreservesWindowAndTieBreaker(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	to := time.Date(2026, 12, 21, 10, 10, 0, 0, time.UTC)
	from := to.Add(-time.Hour)
	started := to.Add(-time.Minute)
	cols := []string{"id", "request_id", "tool", "actor", "started_at", "duration_ms", "outcome", "config_version"}
	mock.ExpectQuery("SELECT id, request_id").
		WithArgs(from, to, "query_test_db", 2).WillReturnRows(sqlmock.NewRows(cols).
		AddRow(5, "first", "query_test_db", "local", started, 1, "success", nil).
		AddRow(4, "second", "query_test_db", "local", started, 2, "success", 7))
	store := New(db)
	page, err := store.ListCalls(context.Background(), CallFilter{From: from, To: to, Tool: "query_test_db", Limit: 1})
	if err != nil || len(page.Items) != 1 || page.Items[0].RequestID != "first" || page.Next == "" {
		t.Fatalf("page = %+v, error = %v", page, err)
	}
	mock.ExpectQuery("SELECT id, request_id").
		WithArgs(from, to, "query_test_db", started, started, uint64(5), 2).WillReturnRows(sqlmock.NewRows(cols).
		AddRow(4, "second", "query_test_db", "local", started, 2, "success", 7))
	next, err := store.ListCalls(context.Background(), CallFilter{Tool: "query_test_db", Limit: 1, Cursor: page.Next})
	if err != nil || len(next.Items) != 1 || next.Items[0].RequestID != "second" || next.Next != "" {
		t.Fatalf("next = %+v, error = %v", next, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
