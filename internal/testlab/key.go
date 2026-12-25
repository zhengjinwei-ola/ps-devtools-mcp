package testlab

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strconv"

	"github.com/go-sql-driver/mysql"
	"golang.org/x/sys/unix"
)

const (
	accountKeyFile = "account.key"
	minKeySize     = 32
	maxKeySize     = 4096
)

var (
	ErrAccountKeyMissing = errors.New("account_key_missing_with_history")
	ErrAccountKeyInvalid = errors.New("account_key_invalid")
	ErrLabNotMigrated    = errors.New("lab_not_migrated")
)

// ServiceStateDir resolves persistent state for the effective service account.
func ServiceStateDir() (string, error) {
	account, err := user.LookupId(strconv.Itoa(os.Geteuid()))
	if err != nil || !filepath.IsAbs(account.HomeDir) {
		return "", ErrAccountKeyInvalid
	}
	var home unix.Stat_t
	if err := unix.Lstat(account.HomeDir, &home); err != nil ||
		home.Uid != uint32(os.Geteuid()) || home.Mode&unix.S_IFMT != unix.S_IFDIR || home.Mode&0022 != 0 {
		return "", ErrAccountKeyInvalid
	}
	return filepath.Join(account.HomeDir, ".ps-devtools-testlab"), nil
}

// CheckTables probes the migration's three tables without changing storage.
func (s *Store) CheckTables(ctx context.Context) error {
	missing := 0
	for _, query := range []string{
		"SELECT uid FROM ps_devtools_lab_bot LIMIT 0",
		"SELECT run_id FROM ps_devtools_lab_run LIMIT 0",
		"SELECT seq FROM ps_devtools_lab_step LIMIT 0",
	} {
		rows, err := s.db.QueryContext(ctx, query)
		if err != nil {
			var mysqlErr *mysql.MySQLError
			if errors.As(err, &mysqlErr) && mysqlErr.Number == 1146 {
				missing++
				continue
			}
			return ErrUnavailable
		}
		if err := rows.Close(); err != nil {
			return ErrUnavailable
		}
	}
	if missing == 3 {
		return ErrLabNotMigrated
	}
	if missing != 0 {
		return ErrUnavailable
	}
	return nil
}

// HasHistory detects persisted Lab state after checking the schema.
func (s *Store) HasHistory(ctx context.Context) (bool, error) {
	var exists bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM ps_devtools_lab_bot)
		OR EXISTS (SELECT 1 FROM ps_devtools_lab_run)
		OR EXISTS (SELECT 1 FROM ps_devtools_lab_step)`).Scan(&exists)
	if err != nil {
		return false, ErrUnavailable
	}
	return exists, nil
}

// LoadAccountKey loads raw legacy bytes or provisions a key for an empty pool.
func (s *Store) LoadAccountKey(ctx context.Context, stateDir string) ([]byte, error) {
	if err := s.CheckTables(ctx); err != nil {
		return nil, err
	}
	return loadAccountKey(stateDir, func() (bool, error) {
		return s.HasHistory(ctx)
	})
}

func loadAccountKey(stateDir string, hasHistory func() (bool, error)) ([]byte, error) {
	if err := os.Mkdir(stateDir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, ErrAccountKeyInvalid
	}
	dir, err := unix.Open(stateDir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, ErrAccountKeyInvalid
	}
	defer unix.Close(dir)
	var info unix.Stat_t
	if err := unix.Fstat(dir, &info); err != nil || info.Uid != uint32(os.Geteuid()) || info.Mode&07777 != 0700 {
		return nil, ErrAccountKeyInvalid
	}

	key, err := readAccountKey(dir)
	if !errors.Is(err, os.ErrNotExist) {
		return key, err
	}
	exists, err := hasHistory()
	if err != nil {
		return nil, err
	}
	if exists {
		// A concurrent first launch can publish the key and enroll a bot while we check.
		key, err := readAccountKey(dir)
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrAccountKeyMissing
		}
		return key, err
	}
	if err := writeAccountKey(dir); err != nil {
		return nil, err
	}
	return readAccountKey(dir)
}

func readAccountKey(dir int) ([]byte, error) {
	fd, err := unix.Openat(dir, accountKeyFile, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		return nil, os.ErrNotExist
	}
	if err != nil {
		return nil, ErrAccountKeyInvalid
	}
	file := os.NewFile(uintptr(fd), accountKeyFile)
	defer file.Close()
	var info unix.Stat_t
	if err := unix.Fstat(fd, &info); err != nil ||
		info.Uid != uint32(os.Geteuid()) || info.Mode&unix.S_IFMT != unix.S_IFREG ||
		info.Mode&07777 != 0600 || info.Size < minKeySize || info.Size > maxKeySize {
		return nil, ErrAccountKeyInvalid
	}
	key, err := io.ReadAll(io.LimitReader(file, maxKeySize+1))
	if err != nil || int64(len(key)) != info.Size {
		return nil, ErrAccountKeyInvalid
	}
	return key, nil
}

func writeAccountKey(dir int) error {
	var key [minKeySize]byte
	var suffix [16]byte
	rand.Read(key[:])
	rand.Read(suffix[:])
	tempName := ".account.key-" + hex.EncodeToString(suffix[:])
	fd, err := unix.Openat(dir, tempName, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_CLOEXEC, 0600)
	if err != nil {
		return ErrAccountKeyInvalid
	}
	defer unix.Unlinkat(dir, tempName, 0)
	file := os.NewFile(uintptr(fd), tempName)
	defer file.Close()
	if err := file.Chmod(0600); err != nil {
		return ErrAccountKeyInvalid
	}
	if _, err := file.Write(key[:]); err != nil {
		return ErrAccountKeyInvalid
	}
	if err := file.Sync(); err != nil {
		return ErrAccountKeyInvalid
	}
	// Linking the complete file elects a single writer without replacing its key.
	if err := unix.Linkat(dir, tempName, dir, accountKeyFile, 0); err != nil && !errors.Is(err, unix.EEXIST) {
		return ErrAccountKeyInvalid
	}
	if err := unix.Fsync(dir); err != nil {
		return ErrAccountKeyInvalid
	}
	return nil
}
