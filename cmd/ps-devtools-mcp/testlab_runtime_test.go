package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/go-sql-driver/mysql"
	"github.com/olaola-chat/ps-devtools-mcp/internal/appconfig"
	"github.com/olaola-chat/ps-devtools-mcp/internal/mcpserver"
	"github.com/olaola-chat/ps-devtools-mcp/internal/runtimeconfig"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testbot"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testlab"
)

func expectLabTables(mock sqlmock.Sqlmock) {
	mock.ExpectQuery("SELECT uid FROM ps_devtools_lab_bot LIMIT 0").WillReturnRows(sqlmock.NewRows([]string{"uid"}))
	mock.ExpectQuery("SELECT .* FROM ps_devtools_lab_run LIMIT 0").WillReturnRows(sqlmock.NewRows([]string{"run_id"}))
	mock.ExpectQuery("SELECT seq FROM ps_devtools_lab_step LIMIT 0").WillReturnRows(sqlmock.NewRows([]string{"seq"}))
}

func TestLabRuntimeDisabledRetriesUnknownHistoryAndKeepsLegacyAvailableOnEmptyPool(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	dir := filepath.Join(t.TempDir(), "state")
	var guarded bool
	r := &labRuntime{store: testlab.NewStore(db), stateDir: func() (string, error) { return dir, nil }, require: func(on bool) { guarded = on }}
	ctx := context.Background()
	settings := runtimeconfig.BaselineSettings().TestLab
	mock.ExpectQuery("SELECT uid FROM ps_devtools_lab_bot LIMIT 0").WillReturnError(errors.New("temporary DB error"))
	r.apply(ctx, settings)
	if !guarded || r.status().State != "unavailable" {
		t.Fatalf("unknown history: guard=%t status=%+v", guarded, r.status())
	}
	expectLabTables(mock)
	mock.ExpectQuery("SELECT EXISTS").WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
	r.apply(ctx, settings)
	if guarded || r.status().State != "disabled" || r.ready() {
		t.Fatalf("empty disabled pool: guard=%t status=%+v", guarded, r.status())
	}
	for i := 0; i < settings.RequestsPerMinute+1; i++ {
		if err := r.store.ReserveUncoordinatedApp(ctx); err != nil {
			t.Fatalf("legacy app throttled on call %d: %v", i+1, err)
		}
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("disabled empty pool touched the key directory: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestLabRuntimeDisabledWithHistoryWaitsForOriginalKey(t *testing.T) {
	ctx := context.Background()
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	dir := filepath.Join(t.TempDir(), "state")
	var guarded bool
	r := &labRuntime{store: testlab.NewStore(db), stateDir: func() (string, error) { return dir, nil }, require: func(on bool) { guarded = on }}
	settings := runtimeconfig.BaselineSettings().TestLab
	probe := func() {
		expectLabTables(mock)
		mock.ExpectQuery("SELECT EXISTS").WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))
		expectLabTables(mock)
	}
	probe()
	mock.ExpectQuery("SELECT EXISTS").WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))
	r.apply(ctx, settings)
	if !guarded || r.ready() || r.status().State != "unavailable" {
		t.Fatalf("missing original key: guard=%t status=%+v", guarded, r.status())
	}
	if err := os.WriteFile(filepath.Join(dir, "account.key"), make([]byte, 32), 0600); err != nil {
		t.Fatal(err)
	}
	probe()
	mock.ExpectBegin()
	mock.ExpectQuery("SELECT uid FROM ps_devtools_lab_bot LIMIT 0").WillReturnRows(sqlmock.NewRows([]string{"uid"}))
	mock.ExpectQuery("SELECT seq FROM ps_devtools_lab_step LIMIT 0").WillReturnRows(sqlmock.NewRows([]string{"seq"}))
	mock.ExpectExec("UPDATE ps_devtools_lab_run").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("UPDATE ps_devtools_lab_step").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	r.apply(ctx, settings)
	if !r.ready() || r.store.Accepting() || r.status().State != "disabled" {
		t.Fatalf("restored key must recover storage without opening admission: %+v", r.status())
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestLabRuntimePublishesAndRollsBackWithoutRepeatingRecovery(t *testing.T) {
	ctx := context.Background()
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mobile, err := testbot.NewDevMobileRun(http.DefaultClient, "99",
		[]testbot.PreflightRange{{Prefix: "55501000", From: 1, To: 1}}, "582901", "")
	if err != nil {
		t.Fatal(err)
	}
	services := mcpserver.Services{TestBotMobileRun: mobile}
	runtime := wireLab(db, &services, appconfig.Config{})
	dir := filepath.Join(t.TempDir(), "state")
	runtime.stateDir = func() (string, error) { return dir, nil }
	if services.TestLab != runtime.store || services.TestLabReady() || services.TestLab.Accepting() {
		t.Fatal("Lab admission or readiness before loading config")
	}

	settings := runtimeconfig.BaselineSettings()
	next := runtimeconfig.Snapshot{}
	state := runtimeconfig.New(true, func(context.Context) (runtimeconfig.Snapshot, error) { return next, nil })
	expectLabTables(mock)
	mock.ExpectQuery("SELECT EXISTS").WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
	refreshConfig(ctx, state, runtime)
	if services.TestLabReady() || services.TestLab.Accepting() || runtime.status().State != "disabled" {
		t.Fatalf("fresh disabled baseline: %+v", runtime.status())
	}
	settings.TestLab.Enabled = true
	settings.TestLab.DefaultBudget = 7
	next = runtimeconfig.Snapshot{Version: 1, MaxRows: 500, Settings: settings}
	expectLabTables(mock)
	mock.ExpectQuery("SELECT EXISTS").WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
	mock.ExpectBegin()
	mock.ExpectQuery("SELECT uid FROM ps_devtools_lab_bot LIMIT 0").WillReturnRows(sqlmock.NewRows([]string{"uid"}))
	mock.ExpectQuery("SELECT seq FROM ps_devtools_lab_step LIMIT 0").WillReturnRows(sqlmock.NewRows([]string{"seq"}))
	mock.ExpectExec("UPDATE ps_devtools_lab_run").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("UPDATE ps_devtools_lab_step").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectCommit()
	refreshConfig(ctx, state, runtime)
	if !services.TestLab.Accepting() || runtime.status().Settings.DefaultBudget != 7 {
		t.Fatalf("published policy: %+v", runtime.status())
	}
	next = runtimeconfig.Snapshot{Version: 2, MaxRows: 500, Settings: runtimeconfig.BaselineSettings()}
	expectLabTables(mock)
	refreshConfig(ctx, state, runtime)
	if !services.TestLabReady() || services.TestLab.Accepting() {
		t.Fatalf("rolled back policy: %+v", runtime.status())
	}
	next = runtimeconfig.Snapshot{Version: 3, MaxRows: 500, Settings: settings}
	expectLabTables(mock)
	refreshConfig(ctx, state, runtime)
	if !services.TestLab.Accepting() {
		t.Fatalf("reopened policy: %+v", runtime.status())
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func expectMissingLabTables(mock sqlmock.Sqlmock) {
	for _, query := range []string{"SELECT uid FROM ps_devtools_lab_bot LIMIT 0", "SELECT run_id FROM ps_devtools_lab_run LIMIT 0", "SELECT seq FROM ps_devtools_lab_step LIMIT 0"} {
		mock.ExpectQuery(query).WillReturnError(&mysql.MySQLError{Number: 1146})
	}
}

func TestLabRuntimeMissingTablesKeepsBaseline(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	dir := t.TempDir()
	runtime := &labRuntime{store: testlab.NewStore(db), stateDir: func() (string, error) { return dir, nil }}
	baseline := runtimeconfig.BaselineSettings().TestLab
	expectMissingLabTables(mock)
	runtime.apply(context.Background(), baseline)
	if status := runtime.status(); status.Available || status.State != "disabled" {
		t.Fatalf("disabled with missing tables: %+v", status)
	}
	baseline.Enabled = true
	expectMissingLabTables(mock)
	runtime.apply(context.Background(), baseline)
	if status := runtime.status(); status.Available || status.State != "unavailable" {
		t.Fatalf("published on with missing tables: %+v", status)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
