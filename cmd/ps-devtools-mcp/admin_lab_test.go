package main

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/olaola-chat/ps-devtools-mcp/internal/adminconsole"
	"github.com/olaola-chat/ps-devtools-mcp/internal/adminstore"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testbot"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testlab"
)

func TestAdminLabWiring(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := t.Context()
	store := testlab.NewStore(db)
	mobile, err := testbot.NewDevMobileRun(http.DefaultClient, "99", []testbot.PreflightRange{{Prefix: "55501000", From: 1, To: 1}}, "1234", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := mobile.ConfigureLab(store, make([]byte, 32), "", ""); err != nil {
		t.Fatal(err)
	}
	opts := withConsoleLab(adminconsole.Options{}, labConsoleAdapter{store: store, mobile: mobile}, adminstore.New(db))
	if opts.Lab == nil || opts.LabAudit == nil {
		t.Fatal("Lab dependencies missing")
	}
	const runID = "11111111-1111-4111-8111-111111111111"
	const opID = "22222222-2222-4222-8222-222222222222"
	now := time.Now().UTC()
	runRow := func() *sqlmock.Rows {
		return sqlmock.NewRows(strings.Split("run_id,title,actors,status,budget,created_at,touched_at", ",")).
			AddRow(runID, "comparison", `[{"uid":"1"}]`, "running", 16, now, now)
	}
	stats := func() {
		mock.ExpectQuery("SELECT COALESCE").WithArgs(runID).
			WillReturnRows(sqlmock.NewRows([]string{"last_seq", "used"}).AddRow(102, 1))
	}
	mock.ExpectExec("INSERT INTO ps_devtools_ops_audit").
		WithArgs("alice", "lab_run_create", "test-lab", []byte(`["`+runID+`","1"]`), "attempted", "", now).
		WillReturnResult(sqlmock.NewResult(1, 1))
	if err := opts.LabAudit.InsertOpsAudit(ctx, adminstore.OpsAudit{
		Actor: "alice", Action: "lab_run_create", Service: "test-lab", Targets: []string{runID, "1"}, Outcome: "attempted", CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	mock.ExpectQuery("SELECT .* FROM ps_devtools_lab_bot").WithArgs(0).
		WillReturnRows(sqlmock.NewRows(strings.Split("uid,alias,tags,note,revision,lease_run", ",")).
			AddRow(1, "role", `[]`, "", 2, nil))
	bots, err := opts.Lab.ListBots(ctx, adminconsole.LabBotQuery{})
	if err != nil || len(bots.Items) != 1 || bots.Items[0].Revision != 2 {
		t.Fatalf("bots=%+v err=%v", bots, err)
	}

	mock.ExpectBegin()
	mock.ExpectQuery("SELECT .* FROM ps_devtools_lab_run WHERE 1=1").WillReturnRows(runRow())
	stats()
	mock.ExpectRollback()
	runs, err := opts.Lab.ListRuns(ctx, adminconsole.LabRunQuery{})
	if err != nil || len(runs.Items) != 1 || runs.Items[0].RunID != runID {
		t.Fatalf("runs=%+v err=%v", runs, err)
	}

	mock.ExpectBegin()
	mock.ExpectQuery("SELECT .* WHERE create_key=").WithArgs(runID).WillReturnRows(runRow())
	stats()
	mock.ExpectRollback()
	created, err := opts.Lab.CreateRun(ctx, "alice", adminconsole.LabCreateRun{CreateKey: runID, UIDs: []string{"1"}, Title: "comparison"})
	if err != nil || created.RunID != runID || created.Budget != 16 {
		t.Fatalf("created=%+v err=%v", created, err)
	}

	mock.ExpectBegin()
	mock.ExpectQuery("SELECT .* WHERE run_id=").WithArgs(runID).WillReturnRows(runRow())
	stats()
	mock.ExpectQuery("SELECT COUNT.*outcome='pending'").WithArgs(runID).
		WillReturnRows(sqlmock.NewRows([]string{"pending"}).AddRow(1))
	stepColumns := strings.Split("seq,uid,kind,outcome,started_at,elapsed_ms,evidence", ",")
	mock.ExpectQuery("SELECT seq, CAST").WithArgs(runID, 102).WillReturnRows(sqlmock.NewRows(stepColumns))
	mock.ExpectRollback()
	report, pending, err := opts.Lab.Report(ctx, runID, 102)
	if err != nil || report.Run.RunID != runID || pending == nil || *pending != 1 {
		t.Fatalf("report=%+v pending=%v err=%v", report, pending, err)
	}

	mock.ExpectBegin()
	mock.ExpectQuery("SELECT .* WHERE run_id=").WithArgs(runID).WillReturnRows(runRow())
	stats()
	mock.ExpectQuery("SELECT seq, CAST").WithArgs(runID, opID).WillReturnRows(sqlmock.NewRows(stepColumns))
	mock.ExpectExec("UPDATE ps_devtools_lab_step SET outcome='unknown'").WithArgs(runID).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery("SELECT touched_at <=").WithArgs(int64(1800), runID).WillReturnRows(sqlmock.NewRows([]string{"expired"}).AddRow(false))
	mock.ExpectRollback()
	seq := 101
	_, err = opts.Lab.StopRun(ctx, "alice", adminconsole.LabStopRun{RunID: runID, OpID: opID, ExpectedSeq: &seq})
	if !errors.Is(err, testlab.ErrStaleSequence) {
		t.Fatalf("stop with stale sequence: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
