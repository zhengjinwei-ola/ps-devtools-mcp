package testlab

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

func expectKeyTables(mock sqlmock.Sqlmock) {
	for _, column := range []string{"uid", "run_id", "seq"} {
		mock.ExpectQuery("SELECT " + column + " FROM ps_devtools_lab_").WillReturnRows(sqlmock.NewRows([]string{column}))
	}
}

func TestAccountKeyMissingWithHistory(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	expectKeyTables(mock)
	mock.ExpectQuery("SELECT EXISTS").WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))
	stateDir := filepath.Join(t.TempDir(), "lab")
	if _, err := NewStore(db).LoadAccountKey(context.Background(), stateDir); !errors.Is(err, ErrAccountKeyMissing) {
		t.Fatalf("load missing key with history: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(stateDir, accountKeyFile)); !os.IsNotExist(err) {
		t.Fatalf("history must prevent key creation: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestAccountKeyMissingTableDoesNotProvision(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mock.ExpectQuery("SELECT uid FROM ps_devtools_lab_bot LIMIT 0").WillReturnError(errors.New("missing table"))
	stateDir := filepath.Join(t.TempDir(), "lab")
	if _, err := NewStore(db).LoadAccountKey(context.Background(), stateDir); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("missing table: %v", err)
	}
	if _, err := os.Stat(stateDir); !os.IsNotExist(err) {
		t.Fatalf("unavailable storage must not create a state directory: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestAccountKeyConcurrentCreationAndRestart(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "lab")
	type result struct {
		key []byte
		err error
	}
	const callers = 16
	results := make(chan result, callers)
	for range callers {
		go func() {
			key, err := loadAccountKey(stateDir, func() (bool, error) { return false, nil })
			results <- result{key, err}
		}()
	}
	first := <-results
	if first.err != nil || len(first.key) != 32 {
		t.Fatalf("provisioning failed: %v", first.err)
	}
	for range callers - 1 {
		current := <-results
		if current.err != nil || !bytes.Equal(first.key, current.key) {
			t.Fatalf("concurrent callers did not read the same key: %v", current.err)
		}
	}
	restarted, err := loadAccountKey(stateDir, func() (bool, error) { return true, nil })
	if err != nil || !bytes.Equal(first.key, restarted) {
		t.Fatalf("restart changed key: %v", err)
	}
	info, err := os.Stat(filepath.Join(stateDir, accountKeyFile))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("key mode = %v", info.Mode())
	}
}

func TestAccountKeyRejectsUnsafeFilesAndPreservesMigrationBytes(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "lab")
	if err := os.Mkdir(stateDir, 0700); err != nil {
		t.Fatal(err)
	}
	history := func() (bool, error) { return true, nil }
	path := filepath.Join(stateDir, accountKeyFile)
	raw := []byte("legacy-key-material-must-be-preserved\n\r\x00")
	target := filepath.Join(stateDir, "original")
	if err := os.WriteFile(target, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if _, err := loadAccountKey(stateDir, history); !errors.Is(err, ErrAccountKeyInvalid) {
		t.Fatalf("accepted symlink: %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadAccountKey(stateDir, history); !errors.Is(err, ErrAccountKeyInvalid) {
		t.Fatalf("accepted accessible file: %v", err)
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	key, err := loadAccountKey(stateDir, history)
	if err != nil || !bytes.Equal(key, raw) {
		t.Fatalf("legacy key bytes changed: %v", err)
	}
	if err := os.WriteFile(path, bytes.Repeat([]byte("x"), 4097), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadAccountKey(stateDir, history); !errors.Is(err, ErrAccountKeyInvalid) {
		t.Fatalf("accepted oversized key: %v", err)
	}
}
