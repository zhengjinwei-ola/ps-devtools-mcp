package adminstore

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"os"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
)

func TestLocalMySQLAdminStore(t *testing.T) {
	if os.Getenv("PS_DEVTOOLS_LOCAL_MYSQL_APP_DSN") == "" && os.Getenv("PS_DEVTOOLS_LOCAL_MYSQL_ROOT_DSN") == "" {
		t.Skip("run with the isolated local MySQL fixture script")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	db, appAddress := openMySQLFixture(t, ctx, "PS_DEVTOOLS_LOCAL_MYSQL_APP_DSN", "ps_devtools_app")
	root, rootAddress := openMySQLFixture(t, ctx, "PS_DEVTOOLS_LOCAL_MYSQL_ROOT_DSN", "root")
	if appAddress != rootAddress {
		t.Fatal("fixture connections must use the same isolated server")
	}
	var check int
	if err := root.QueryRowContext(ctx, `SELECT COUNT(*) FROM ps_devtools_local_fixture.marker`).Scan(&check); err != nil || check != 1 {
		t.Fatalf("disposable fixture marker missing: count=%d err=%v", check, err)
	}
	for _, schema := range []string{"xianshi", "config"} {
		if _, err := root.ExecContext(ctx, `CREATE DATABASE IF NOT EXISTS `+schema); err != nil {
			t.Fatal(err)
		}
		if _, err := root.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS `+schema+`.fixture_data (id INT PRIMARY KEY)`); err != nil {
			t.Fatal(err)
		}
	}
	for _, statement := range []string{
		`SELECT id FROM xianshi.fixture_data`,
		`SELECT id FROM config.fixture_data`,
		`CREATE DATABASE ps_devtools_unexpected`,
		`CREATE TABLE config.unexpected (id INT PRIMARY KEY)`,
		`UPDATE ps_devtools_config_versions SET query_max_rows = 1 WHERE id = 0`,
		`DELETE FROM ps_devtools_admin_audit WHERE id = 0`,
	} {
		_, err := db.ExecContext(ctx, statement)
		var denied *mysql.MySQLError
		if !errors.As(err, &denied) || (denied.Number != 1044 && denied.Number != 1142 && denied.Number != 1143) {
			t.Fatalf("expected grant denial for %q, got %v", statement, err)
		}
	}

	store := New(db)
	current, err := store.Current(ctx)
	if err != nil || current.ID != 0 {
		t.Fatalf("fresh migration current=%+v err=%v", current, err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for _, query := range []string{
			`DROP TRIGGER IF EXISTS force_admin_audit_failure`,
			`DELETE FROM ps_devtools_mcp_calls`,
			`DELETE FROM ps_devtools_ops_audit`,
			`DELETE FROM ps_devtools_admin_audit`,
			`UPDATE ps_devtools_config_current SET version_id = NULL WHERE id = 1`,
			`DELETE FROM ps_devtools_config_versions WHERE rollback_from IS NOT NULL`,
			`DELETE FROM ps_devtools_config_versions`,
		} {
			if _, err := root.ExecContext(ctx, query); err != nil {
				t.Errorf("cleanup %q: %v", query, err)
			}
		}
	})

	start := make(chan struct{})
	type publication struct {
		version Version
		err     error
	}
	done := make(chan publication, 2)
	for _, limit := range []int{25, 50} {
		go func() {
			<-start
			version, err := store.Publish(ctx, "local-admin", 0, limit)
			done <- publication{version, err}
		}()
	}
	close(start)
	first, second := <-done, <-done
	if first.err != nil {
		first, second = second, first
	}
	if first.err != nil || !errors.Is(second.err, ErrConflict) {
		t.Fatalf("concurrent publications: %+v %+v", first, second)
	}
	original := first.version
	if _, err := root.ExecContext(ctx, `CREATE TRIGGER force_admin_audit_failure BEFORE INSERT ON ps_devtools_admin_audit
		FOR EACH ROW SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = 'local fixture failure'`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Publish(ctx, "local-admin", original.ID, 1); err == nil {
		t.Fatal("publication unexpectedly succeeded while audit insert failed")
	}
	current, err = store.Current(ctx)
	if err != nil || current.ID != original.ID || current.MaxRows != original.MaxRows {
		t.Fatalf("after rollback current=%+v err=%v", current, err)
	}
	history, err := store.ListVersions(ctx, 0, 10)
	if err != nil || len(history.Items) != 2 || history.Items[0].ID != original.ID || history.Items[1].MaxRows != 23 {
		t.Fatalf("failed publication left a version: %+v err=%v", history, err)
	}
	if _, err := root.ExecContext(ctx, `DROP TRIGGER force_admin_audit_failure`); err != nil {
		t.Fatal(err)
	}
	rolledBack, err := store.Rollback(ctx, "local-admin", original.ID, original.ID)
	if err != nil || rolledBack.ID <= original.ID || rolledBack.MaxRows != original.MaxRows ||
		rolledBack.RollbackFrom == nil || *rolledBack.RollbackFrom != original.ID {
		t.Fatalf("rollback version=%+v err=%v", rolledBack, err)
	}
	audit, err := store.ListAdminAudit(ctx, 0, 10)
	if err != nil || len(audit.Items) != 2 || audit.Items[0].VersionID != rolledBack.ID ||
		audit.Items[0].Action != "rollback" || audit.Items[1].VersionID != original.ID || audit.Items[1].Action != "publish" {
		t.Fatalf("publication audit=%+v err=%v", audit, err)
	}
	legacy := history.Items[1]
	if err := root.QueryRowContext(ctx, `SELECT settings_json IS NULL FROM ps_devtools_config_versions WHERE id = ?`, legacy.ID).Scan(&check); err != nil || check != 1 {
		t.Fatalf("legacy settings must be SQL NULL: %v", err)
	}
	current, err = store.Rollback(ctx, "local-admin", rolledBack.ID, legacy.ID)
	if err != nil || current.MaxRows != 23 || current.RollbackFrom == nil || *current.RollbackFrom != legacy.ID {
		t.Fatalf("legacy rollback=%+v err=%v", current, err)
	}
	now := time.Now().UTC()
	for _, outcome := range []string{"success", "disabled"} {
		if err := store.InsertOpsAudit(ctx, OpsAudit{Actor: "local-admin", Action: "flow_start", Service: "psl-be-room", Targets: []string{"http"}, Outcome: outcome, CreatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	ops, err := store.ListOpsAudit(ctx, 0, 1)
	if err != nil || len(ops.Items) != 1 || ops.Items[0].Outcome != "disabled" || ops.Next == "" {
		t.Fatalf("ops audit: %+v err=%v", ops, err)
	}
	older, err := store.ListOpsAudit(ctx, ops.Items[0].ID, 1)
	if err != nil || len(older.Items) != 1 || older.Items[0].Outcome != "success" || older.Next != "" {
		t.Fatalf("previous ops audit: %+v err=%v", older, err)
	}
	for i, outcome := range []string{"success", "disabled", "tool_error"} {
		if err := store.InsertCall(ctx, Call{RequestID: []string{
			"00000000000000000000000000000001",
			"00000000000000000000000000000002",
			"00000000000000000000000000000003",
		}[i], Tool: "query_test_db", Actor: "local", Outcome: outcome, StartedAt: now, DurationMS: uint32(10 * (i + 1))}); err != nil {
			t.Fatal(err)
		}
	}
	stats, err := store.CallStats(ctx, now.Add(-time.Second), now.Add(time.Second))
	if err != nil || stats.Total.Count != 3 || stats.Total.Success != 1 || stats.Total.Outcomes["disabled"] != 1 ||
		stats.Total.AvgMS != 20 || stats.Total.P95MS == nil || *stats.Total.P95MS != 30 ||
		len(stats.ByTool) != 1 || len(stats.ByActor) != 1 {
		t.Fatalf("call stats: %+v err=%v", stats, err)
	}
	series, err := store.callSeriesAt(ctx, CallSeriesFilter{Window: "15m", Tool: "query_test_db", Actor: "local"}, now.Add(time.Second))
	if err != nil || series.Total.Total != stats.Total.Count || series.Total.Success != stats.Total.Success ||
		series.Total.Disabled != 1 || series.Total.ToolError != 1 || series.PercentileState != "exact" ||
		series.Total.P50MS == nil || *series.Total.P50MS != 20 || series.Total.P95MS == nil || *series.Total.P95MS != 30 ||
		len(series.SlowCalls) != 3 || series.SlowCalls[0].DurationMS != 30 {
		t.Fatalf("call series reconciliation failed: %+v err=%v", series, err)
	}
	explainRows, err := root.QueryContext(ctx,
		`EXPLAIN SELECT TIMESTAMPDIFF(SECOND, '1970-01-01 00:00:00', started_at) DIV 15 AS bucket_idx, outcome, COUNT(*)
		FROM config.ps_devtools_mcp_calls WHERE started_at >= ? AND started_at < ? GROUP BY bucket_idx, outcome`,
		now.Add(-15*time.Minute), now.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	defer explainRows.Close()
	cols, err := explainRows.Columns()
	if err != nil || !explainRows.Next() {
		t.Fatalf("explain columns/rows: cols=%v err=%v", cols, err)
	}
	vals := make([]sql.RawBytes, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	if err := explainRows.Scan(ptrs...); err != nil {
		t.Fatal(err)
	}
	usedTimeIndex := false
	for i, col := range cols {
		if (col == "key" || col == "possible_keys") && string(vals[i]) == "idx_mcp_calls_time" {
			usedTimeIndex = true
		}
	}
	if !usedTimeIndex {
		t.Fatalf("expected idx_mcp_calls_time in EXPLAIN, got cols=%v", cols)
	}
}

func openMySQLFixture(t *testing.T, ctx context.Context, key, user string) (*sql.DB, string) {
	t.Helper()
	config, err := mysql.ParseDSN(os.Getenv(key))
	if err != nil || config == nil || config.Net != "tcp" || config.DBName != "config" ||
		config.User != user || !config.ParseTime || config.Loc != time.UTC {
		t.Fatalf("%s must identify the local %s fixture database with parseTime=true and loc=UTC", key, user)
	}
	host, port, err := net.SplitHostPort(config.Addr)
	if err != nil || host != "127.0.0.1" || port == "" || port == "3306" {
		t.Fatalf("%s must point to the isolated loopback port", key)
	}
	connector, err := mysql.NewConnector(config)
	if err != nil {
		t.Fatal(err)
	}
	db := sql.OpenDB(connector)
	t.Cleanup(func() { _ = db.Close() })
	if err := db.PingContext(ctx); err != nil {
		t.Fatal(err)
	}
	return db, config.Addr
}
