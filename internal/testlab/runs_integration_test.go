package testlab

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
)

// These tests expect a fresh, isolated MySQL 8 config schema with migration 003 applied.
func TestMySQLRunLedger(t *testing.T) {
	dsn := os.Getenv("TEST_LAB_MYSQL_SOCKET_DSN")
	if dsn == "" {
		t.Skip("TEST_LAB_MYSQL_SOCKET_DSN is unset")
	}
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil || cfg.Net != "unix" {
		t.Fatal("an isolated temporary Unix socket is required")
	}
	path, err := filepath.EvalSymlinks(cfg.Addr)
	if err != nil || (!strings.HasPrefix(path, "/private/tmp/") && !strings.HasPrefix(path, "/tmp/")) {
		t.Fatal("an isolated temporary Unix socket is required")
	}
	if cfg.DBName != "config" || cfg.User == "" || cfg.Passwd == "" || cfg.MultiStatements || cfg.AllowAllFiles {
		t.Fatal("an isolated config schema and restricted database user are required")
	}
	cfg.ParseTime = true
	cfg.Loc = time.UTC
	cfg.Timeout = 2 * time.Second
	cfg.ReadTimeout = 3 * time.Second
	cfg.WriteTimeout = 3 * time.Second
	connector, err := mysql.NewConnector(cfg)
	if err != nil {
		t.Fatal(err)
	}
	openStore := func() *Store {
		db := sql.OpenDB(connector)
		t.Cleanup(func() { _ = db.Close() })
		return NewStore(db)
	}
	store := openStore()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	for _, table := range []string{"bot", "run", "step"} {
		var count int
		if err := store.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM ps_devtools_lab_"+table).Scan(&count); err != nil || count != 0 {
			t.Fatal("a migrated empty schema is required", table, err)
		}
	}
	if err := store.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	// This fixture starts empty and has no pre-restart legacy traffic.
	store.appCooldownUntil = time.Time{}
	for uid := 1; uid <= 3; uid++ {
		key := [32]byte{byte(uid)}
		_, err := store.db.ExecContext(ctx, "INSERT INTO ps_devtools_lab_bot(uid, account_key,tags,note) VALUES(?,?,JSON_ARRAY(),'')", uid, key[:])
		if err != nil {
			t.Fatal(err)
		}
	}

	type creation struct {
		run Run
		err error
	}
	ready := make(chan struct{})
	results := make(chan creation, 2)
	for i, uids := range [][]string{{"1", "2"}, {"2", "3"}} {
		go func() {
			<-ready
			run, err := store.CreateRun(ctx, CreateRunInput{CreateKey: testOp(i + 1), Title: "comparison", UIDs: uids, Budget: 1})
			results <- creation{run, err}
		}()
	}
	close(ready)
	first, second := <-results, <-results
	if first.err != nil {
		first, second = second, first
	}
	if first.err != nil || !errors.Is(second.err, ErrBotBusy) {
		t.Fatalf("overlapping create results: [%v %v]", first.err, second.err)
	}
	run := first.run
	var leased int
	if err := store.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM ps_devtools_lab_bot WHERE lease_run IS NOT NULL").Scan(&leased); err != nil || leased != 2 {
		t.Fatalf("leased=%d err=%v", leased, err)
	}
	if release, err := store.BeginLegacyApp(ctx, 2, 0); err == nil {
		release()
		t.Fatal("legacy call acquired a leased UID")
	}

	input := StepInput{RunID: run.RunID, OpID: testOp(3), UID: "2", Kind: "app", Fingerprint: strings.Repeat("a", 64),
		Evidence: Evidence{RequestID: "tb-1234567890abcdef", ClientVersion: "3.14.0.0", Language: "zh_cn", Platform: "ios"}}
	step, duplicate, err := store.BeginStep(ctx, input)
	if err != nil || duplicate || step.Outcome != "pending" {
		t.Fatalf("reservation %+v duplicate=%v err=%v", step, duplicate, err)
	}
	other := input
	other.OpID = testOp(4)
	if _, _, err := store.BeginStep(ctx, other); !errors.Is(err, ErrBlocked) {
		t.Fatalf("expected pending to block another request: %v", err)
	}
	stopping, err := store.UpdateRun(ctx, UpdateRunInput{RunID: run.RunID, OpID: testOp(5), ExpectedSeq: 1, Action: "stop"})
	if err != nil || stopping.Status != "stopping" {
		t.Fatalf("stop during transport: %+v err=%v", stopping, err)
	}

	reopened := openStore()
	if err := reopened.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	recorded, found, err := reopened.LookupStep(ctx, run.RunID, input.OpID, input.Kind, input.Fingerprint)
	if err != nil || !found || recorded.Outcome != "unknown" || recorded.Evidence.ReasonCode != "restart" {
		t.Fatalf("restart lookup: %+v found=%v err=%v", recorded, found, err)
	}
	if _, _, err := reopened.BeginStep(ctx, other); !errors.Is(err, ErrBlocked) {
		t.Fatalf("frozen run accepted a fresh operation: %v", err)
	}
	if err := reopened.CompleteStep(ctx, run.RunID, step.Seq, "passed", input.Evidence, time.Second); !errors.Is(err, ErrBlocked) {
		t.Fatalf("late response changed frozen step: %v", err)
	}
	_, err = reopened.UpdateRun(ctx, UpdateRunInput{RunID: run.RunID, OpID: testOp(6), Action: "resolve", Result: "not_applied", TargetSeq: 1,
		ExpectedSeq: 2, EvidenceRef: "ledger:123"})
	if err != nil {
		t.Fatal(err)
	}
	verified := []string{run.Actors[0].UID, run.Actors[1].UID}
	resumed, err := reopened.UpdateRun(ctx, UpdateRunInput{RunID: run.RunID, OpID: testOp(7), Action: "resume", ExpectedSeq: 3, VerifiedUIDs: verified})
	if err != nil || resumed.Status != "running" || resumed.Used != 1 {
		t.Fatalf("resume %+v err=%v", resumed, err)
	}
	if _, _, err := reopened.BeginStep(ctx, other); !errors.Is(err, ErrBudget) {
		t.Fatalf("expired reservation was refunded: %v", err)
	}
	report, err := reopened.Report(ctx, run.RunID, 0)
	if err != nil || len(report.Steps) != 4 || strings.Contains(report.Markdown, input.Fingerprint) ||
		report.Steps[0].Outcome != "unknown" || report.Steps[0].Evidence.RequestID != input.Evidence.RequestID {
		t.Fatalf("report %+v err=%v", report, err)
	}

	if _, err := reopened.db.ExecContext(ctx, "UPDATE ps_devtools_lab_run SET touched_at=UTC_TIMESTAMP(6)-INTERVAL 30 MINUTE WHERE run_id=?", run.RunID); err != nil {
		t.Fatal(err)
	}
	if err := reopened.Reap(ctx); err != nil {
		t.Fatal(err)
	}
	report, err = reopened.Report(ctx, run.RunID, 0)
	if err != nil || report.Run.Status != "expired" {
		t.Fatalf("reaped report %+v err=%v", report, err)
	}
	if err := reopened.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM ps_devtools_lab_bot WHERE lease_run IS NOT NULL").Scan(&leased); err != nil || leased != 0 {
		t.Fatalf("expired run retained %d leases: %v", leased, err)
	}
	if _, err := reopened.db.ExecContext(ctx, "UPDATE ps_devtools_lab_run SET touched_at=UTC_TIMESTAMP(6)-INTERVAL 30 DAY WHERE run_id=?", run.RunID); err != nil {
		t.Fatal(err)
	}
	if err := reopened.Reap(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.Report(ctx, run.RunID, 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired historical report remained: %v", err)
	}
}

func testOp(suffix int) string {
	return "aaaaaaaa-aaaa-4aaa-aaaa-aaaaaaaaaaa" + string(rune('0'+suffix))
}
