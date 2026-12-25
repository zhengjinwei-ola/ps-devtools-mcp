package testlab

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestPolicyDisablePreservesAcceptedStepAndQuota(t *testing.T) {
	ctx := context.Background()
	store, mock := newStepTestStore(t)
	input := fixtureStep()
	expectReservation(mock, input)
	mock.ExpectExec("INSERT INTO ps_devtools_lab_step").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("UPDATE ps_devtools_lab_run").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery("SELECT seq, CAST").WithArgs(input.RunID, 1).
		WillReturnRows(stepTestRow(input, 1, "pending"))
	mock.ExpectCommit()
	step, _, err := store.BeginStep(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	store.SetPolicy(Policy{RequestsPerMinute: 2})
	if _, _, err := store.BeginStep(ctx, input); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("disabled admission = %v", err)
	}
	if _, err := store.CreateRun(ctx, CreateRunInput{}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("disabled new run = %v", err)
	}
	mock.ExpectBegin()
	expectRun(mock, "running", 1)
	mock.ExpectQuery("SELECT seq, CAST").WithArgs(input.RunID, step.Seq).
		WillReturnRows(stepTestRow(input, step.Seq, "pending"))
	mock.ExpectExec("UPDATE ps_devtools_lab_step SET outcome").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("UPDATE ps_devtools_lab_run SET status").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	if err := store.CompleteStep(ctx, input.RunID, step.Seq, "passed", Evidence{}, 0); err != nil {
		t.Fatal(err)
	}
	if err := store.ReserveUncoordinatedApp(ctx); err != nil {
		t.Fatal(err)
	}
	store.SetPolicy(Policy{Enabled: true, RequestsPerMinute: 2})
	mock.ExpectQuery("SELECT COUNT").WillReturnRows(sqlmock.NewRows([]string{"recent"}).AddRow(1))
	if err := store.ReserveLegacyApp(ctx); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("shared quota after re-enable = %v", err)
	}
}

func TestPolicyChangeKeepsExistingRunBudget(t *testing.T) {
	store, mock := newStepTestStore(t)
	input := CreateRunInput{CreateKey: testOp(1), Title: "comparison", UIDs: []string{"1"}}
	store.SetPolicy(Policy{Enabled: true, DefaultBudget: 2, MaxBudget: 4})
	row := func() *sqlmock.Rows {
		return sqlmock.NewRows(strings.Split(runColumns, ",")).
			AddRow(fixtureRunID, input.Title, `[{"uid":"1"}]`, "running", 12, time.Now(), time.Now())
	}
	mock.ExpectBegin()
	mock.ExpectQuery("WHERE create_key=").WithArgs(input.CreateKey).WillReturnRows(row())
	mock.ExpectQuery("SELECT COALESCE").WithArgs(fixtureRunID).
		WillReturnRows(sqlmock.NewRows([]string{"last_seq", "used"}).AddRow(7, 5))
	mock.ExpectRollback()
	run, err := store.CreateRun(context.Background(), input)
	if err != nil || run.Budget != 12 || run.Used != 5 {
		t.Fatalf("existing run = %+v, %v", run, err)
	}

	input.Budget = 5
	mock.ExpectBegin()
	mock.ExpectQuery("WHERE create_key=").WithArgs(input.CreateKey).
		WillReturnRows(sqlmock.NewRows(strings.Split(runColumns, ",")))
	mock.ExpectRollback()
	if _, err := store.CreateRun(context.Background(), input); !errors.Is(err, ErrInvalid) {
		t.Fatalf("new run above published maximum = %v", err)
	}
}

func TestPolicyConfiguresJanitorEvenWhenDisabled(t *testing.T) {
	store, mock := newStepTestStore(t)
	store.SetPolicy(Policy{IdleTimeout: 3 * time.Minute, Retention: 48 * time.Hour})
	mock.ExpectQuery("SELECT run.run_id").
		WithArgs(int64(180), int64(172800)).
		WillReturnRows(sqlmock.NewRows([]string{"run_id"}))
	if err := store.Reap(context.Background()); err != nil {
		t.Fatal(err)
	}
}
