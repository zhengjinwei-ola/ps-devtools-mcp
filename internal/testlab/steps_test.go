package testlab

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

const fixtureRunID = "11111111-1111-1111-1111-111111111111"

func fixtureStep() StepInput {
	return StepInput{
		RunID: fixtureRunID, OpID: testOp(1), UID: "1", Kind: "app",
		Fingerprint: strings.Repeat("a", 64),
		Evidence:    Evidence{ClientVersion: "3.14.0.0", RequestID: "tb-1234567890abcdef", Language: "zh_cn", Platform: "ios"},
	}
}

func expectRun(mock sqlmock.Sqlmock, status string, budget int) {
	now := time.Now().UTC()
	mock.ExpectQuery("SELECT run_id,title,actors,status,budget,created_at,touched_at FROM ps_devtools_lab_run").
		WithArgs(fixtureRunID).WillReturnRows(sqlmock.NewRows(strings.Split(runColumns, ",")).
		AddRow(fixtureRunID, "comparison", `[{"uid":"1"}]`, status, budget, now, now))
}

func expectReservation(mock sqlmock.Sqlmock, input StepInput) {
	mock.ExpectBegin()
	expectRun(mock, "running", 1)
	mock.ExpectQuery("SELECT seq, CAST").WithArgs(input.RunID, input.OpID).
		WillReturnRows(sqlmock.NewRows([]string{"seq", "uid", "kind", "outcome", "started_at", "elapsed_ms", "evidence"}))
	mock.ExpectExec("UPDATE ps_devtools_lab_step SET outcome='unknown'").WithArgs(input.RunID).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery("SELECT touched_at <=").WithArgs(int64(1800), input.RunID).
		WillReturnRows(sqlmock.NewRows([]string{"expired"}).AddRow(false))
	mock.ExpectQuery("SELECT lease_run FROM ps_devtools_lab_bot").WithArgs(input.UID).
		WillReturnRows(sqlmock.NewRows([]string{"lease_run"}).AddRow(input.RunID))
	mock.ExpectQuery("SELECT COUNT[(]CASE").WithArgs(input.RunID).
		WillReturnRows(sqlmock.NewRows([]string{"pending", "unresolved"}).AddRow(0, 0))
	mock.ExpectQuery("SELECT COALESCE").WithArgs(input.RunID).
		WillReturnRows(sqlmock.NewRows([]string{"last_seq", "used"}).AddRow(0, 0))
	mock.ExpectQuery("SELECT COUNT[(][*][)] FROM ps_devtools_lab_step").WillReturnRows(sqlmock.NewRows([]string{"recent"}).AddRow(0))
}

func TestLegacyAndLabShareAppQuota(t *testing.T) {
	store, mock := newStepTestStore(t)
	ctx := context.Background()
	countQuery := "SELECT COUNT[(][*][)] FROM ps_devtools_lab_step"
	mock.ExpectQuery(countQuery).WillReturnRows(sqlmock.NewRows([]string{"recent"}).AddRow(63))
	if err := store.ReserveLegacyApp(ctx); err != nil {
		t.Fatal(err)
	}
	mock.ExpectQuery(countQuery).WillReturnRows(sqlmock.NewRows([]string{"recent"}).AddRow(63))
	if err := store.ReserveLegacyApp(ctx); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("legacy admission at shared capacity: %v", err)
	}

	now := time.Now()
	store.legacyAppTimes = make([]time.Time, 64)
	for i := range store.legacyAppTimes {
		store.legacyAppTimes[i] = now
	}
	input := fixtureStep()
	expectReservation(mock, input)
	mock.ExpectRollback()
	if _, _, err := store.BeginStep(ctx, input); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("Lab admission at shared capacity: %v", err)
	}

	for i := range store.legacyAppTimes {
		store.legacyAppTimes[i] = now.Add(-time.Minute)
	}
	mock.ExpectQuery(countQuery).WillReturnRows(sqlmock.NewRows([]string{"recent"}).AddRow(63))
	if err := store.ReserveLegacyApp(ctx); err != nil || len(store.legacyAppTimes) != 1 {
		t.Fatalf("admission after legacy quota expired: %v, %d reservations", err, len(store.legacyAppTimes))
	}
	store.appCooldownUntil = time.Now().Add(time.Minute)
	if err := store.ReserveLegacyApp(ctx); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("admission during restart cooldown: %v", err)
	}
}

func newStepTestStore(t *testing.T) (*Store, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Error(err)
		}
		_ = db.Close()
	})
	return &Store{db: db}, mock
}

func stepTestRow(input StepInput, sequence int, outcome string) *sqlmock.Rows {
	return sqlmock.NewRows([]string{"seq", "uid", "kind", "outcome", "started_at", "elapsed_ms", "evidence"}).
		AddRow(sequence, input.UID, input.Kind, outcome, time.Now().UTC(), nil, `{"_intent":"`+input.Fingerprint+`"}`)
}

func TestBeginStepFailedInsertCannotAuthorizeTransport(t *testing.T) {
	store, mock := newStepTestStore(t)
	input := fixtureStep()
	expectReservation(mock, input)
	mock.ExpectExec("INSERT INTO ps_devtools_lab_step").WillReturnError(errors.New("database failure"))
	mock.ExpectRollback()
	step, duplicate, err := store.BeginStep(context.Background(), input)
	if !errors.Is(err, ErrUnavailable) || duplicate || step.Seq != 0 {
		t.Fatalf("step=%+v duplicate=%v error=%v", step, duplicate, err)
	}
}

func TestBeginStepAmbiguousCommitOnlyReturnsRecorded(t *testing.T) {
	store, mock := newStepTestStore(t)
	input := fixtureStep()
	expectReservation(mock, input)
	mock.ExpectExec("INSERT INTO ps_devtools_lab_step").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("UPDATE ps_devtools_lab_run SET touched_at").WithArgs(input.RunID).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery("SELECT seq, CAST").WithArgs(input.RunID, 1).WillReturnRows(stepTestRow(input, 1, "pending"))
	mock.ExpectCommit().WillReturnError(errors.New("commit response lost"))
	mock.ExpectQuery("SELECT seq, CAST").WithArgs(input.RunID, input.OpID).WillReturnRows(stepTestRow(input, 1, "pending"))
	step, duplicate, err := store.BeginStep(context.Background(), input)
	if err != nil || !duplicate || step.Seq != 1 || step.Outcome != "pending" {
		t.Fatalf("step=%+v duplicate=%v error=%v", step, duplicate, err)
	}
}

func TestCompleteStepFailurePreservesReservationForLookup(t *testing.T) {
	store, mock := newStepTestStore(t)
	input := fixtureStep()
	mock.ExpectBegin()
	expectRun(mock, "running", 1)
	mock.ExpectQuery("SELECT seq, CAST").WithArgs(input.RunID, 1).WillReturnRows(stepTestRow(input, 1, "pending"))
	mock.ExpectExec("UPDATE ps_devtools_lab_step SET outcome=").WillReturnError(errors.New("write failed"))
	mock.ExpectRollback()
	mock.ExpectQuery("SELECT seq, CAST").WithArgs(input.RunID, input.OpID).WillReturnRows(stepTestRow(input, 1, "pending"))
	ctx := context.Background()
	if err := store.CompleteStep(ctx, input.RunID, 1, "passed", input.Evidence, time.Second); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("unexpected complete error %v", err)
	}
	step, duplicate, err := store.LookupStep(ctx, input.RunID, input.OpID, input.Kind, input.Fingerprint)
	if err != nil || !duplicate || step.Outcome != "pending" {
		t.Fatalf("step=%+v duplicate=%v error=%v", step, duplicate, err)
	}
}

func TestIngressFreezesStalePendingBeforeIdleExpiry(t *testing.T) {
	store, mock := newStepTestStore(t)
	input := fixtureStep()
	mock.ExpectBegin()
	expectRun(mock, "running", 1)
	mock.ExpectQuery("SELECT seq, CAST").WithArgs(input.RunID, input.OpID).
		WillReturnRows(sqlmock.NewRows([]string{"seq", "uid", "kind", "outcome", "started_at", "elapsed_ms", "evidence"}))
	mock.ExpectExec("UPDATE ps_devtools_lab_step SET outcome='unknown'").WithArgs(input.RunID).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("UPDATE ps_devtools_lab_run SET status=").WithArgs("blocked", input.RunID).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	if _, duplicate, err := store.BeginStep(context.Background(), input); !errors.Is(err, ErrBlocked) || duplicate {
		t.Fatalf("duplicate=%v error=%v", duplicate, err)
	}
}
