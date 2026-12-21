package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadAdminSettings(t *testing.T) {
	for _, k := range []string{"PS_DEVTOOLS_ADMIN_CONFIG", "PS_DEVTOOLS_ADMIN_SOCKET", "PS_DEVTOOLS_ADMIN_ORIGIN", "PS_DEVTOOLS_ADMIN_MYSQL_DSN", "PS_DEVTOOLS_ADMIN_LOCAL_TOKEN"} {
		t.Setenv(k, "")
	}
	t.Setenv("PS_DEVTOOLS_ADMIN_SOCKET", "/legacy.sock")
	t.Setenv("PS_DEVTOOLS_ADMIN_MYSQL_DSN", "legacy-fixture")
	got, err := loadAdminSettings()
	if err != nil || got.Socket != "/legacy.sock" || got.MySQLDSN != "legacy-fixture" {
		t.Fatal("legacy settings no longer work")
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "admin.json")
	const valid = `{"socket":"/fixture.sock","origin":"https://admin.example.invalid","mysql_dsn":"fixture:synthetic-secret@tcp(127.0.0.1:3307)/config?tls=true"}`
	if err := os.WriteFile(file, []byte(valid), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PS_DEVTOOLS_ADMIN_CONFIG", file)
	got, err = loadAdminSettings()
	if err != nil || got.Socket != "/fixture.sock" || got.Origin != "https://admin.example.invalid" || !strings.Contains(got.MySQLDSN, "synthetic-secret") {
		t.Fatalf("private file was not selected: %v", err)
	}
	if err := os.Chmod(file, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadAdminSettings(); err == nil {
		t.Fatal("accepted group/world-readable config")
	}
	if err := os.Chmod(file, 0600); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{valid + `{}`, strings.Replace(valid, `"origin"`, `"unknown"`, 1), `{"mysql_dsn":"synthetic-secret"}`, `{"mysql_dsn":"synthetic-secret`} {
		if err := os.WriteFile(file, []byte(invalid), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := loadAdminSettings(); err == nil || strings.Contains(err.Error(), "synthetic-secret") {
			t.Fatal("invalid file was accepted or exposed a credential")
		}
	}
	link := filepath.Join(dir, "admin-link.json")
	if err := os.Symlink(file, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PS_DEVTOOLS_ADMIN_CONFIG", link)
	if _, err := loadAdminSettings(); err == nil {
		t.Fatal("accepted symlink")
	}
	t.Setenv("PS_DEVTOOLS_ADMIN_CONFIG", filepath.Join(dir, "missing.json"))
	if _, err := loadAdminSettings(); err == nil {
		t.Fatal("silently fell back to legacy settings")
	}
}
