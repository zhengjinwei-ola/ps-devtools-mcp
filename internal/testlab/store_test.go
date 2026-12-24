package testlab

import (
	"context"
	"errors"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestRecoverRequiresAllTables(t *testing.T) {
	for _, missing := range []bool{true, false} {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		mock.ExpectBegin()
		probe := mock.ExpectQuery("SELECT uid FROM ps_devtools_lab_bot LIMIT 0")
		if missing {
			probe.WillReturnError(errors.New("missing table"))
			mock.ExpectRollback()
		} else {
			probe.WillReturnRows(sqlmock.NewRows([]string{"uid"}))
			mock.ExpectQuery("SELECT seq FROM ps_devtools_lab_step LIMIT 0").
				WillReturnRows(sqlmock.NewRows([]string{"seq"}))
			mock.ExpectExec("UPDATE ps_devtools_lab_run").WillReturnResult(sqlmock.NewResult(0, 2))
			mock.ExpectExec("UPDATE ps_devtools_lab_step").WillReturnResult(sqlmock.NewResult(0, 1))
			mock.ExpectCommit()
		}
		err = (&Store{db: db}).Recover(context.Background())
		if missing && !errors.Is(err, ErrUnavailable) || !missing && err != nil {
			t.Fatalf("missing=%v: %v", missing, err)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatal(err)
		}
	}
}
