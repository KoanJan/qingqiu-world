package database

import (
	"database/sql"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"qingqiu-world-server/internal/config"
)

func TestInitConfiguresSQLiteJournalBusyTimeoutAndWriteLock(t *testing.T) {
	folder := "资料 #100%"
	if runtime.GOOS != "windows" {
		folder += " ?"
	}
	t.Setenv("DATA_ROOT", filepath.Join(t.TempDir(), folder))
	config.Init()
	previous := DB
	Init()
	t.Cleanup(func() {
		if sqlDB, err := DB.DB(); err == nil {
			_ = sqlDB.Close()
		}
		DB = previous
	})
	var journal string
	if err := DB.Raw("PRAGMA journal_mode").Scan(&journal).Error; err != nil {
		t.Fatal(err)
	}
	if journal != "wal" {
		t.Fatalf("journal_mode = %q, want wal", journal)
	}
	var timeout int
	if err := DB.Raw("PRAGMA busy_timeout").Scan(&timeout).Error; err != nil {
		t.Fatal(err)
	}
	if timeout != 5000 {
		t.Fatalf("busy_timeout = %d, want 5000", timeout)
	}

	// Use a separate pool so a single-connection pool cannot hide a missing
	// BEGIN IMMEDIATE lock. No read or write has occurred in the held transaction.
	if err := DB.Exec("CREATE TABLE lock_probe (id INTEGER NOT NULL PRIMARY KEY)").Error; err != nil {
		t.Fatal(err)
	}
	dsn, err := SQLiteFileURI(config.Get().DatabaseURL(), "mode=rw&_pragma=busy_timeout(1)")
	if err != nil {
		t.Fatal(err)
	}
	contender, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = contender.Close() })
	tx := DB.Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	defer tx.Rollback()
	if _, err := contender.Exec("INSERT INTO lock_probe (id) VALUES (1)"); err == nil || !strings.Contains(err.Error(), "SQLITE_BUSY") {
		t.Fatalf("write before first transaction read = %v, want SQLITE_BUSY", err)
	}
	if err := tx.Rollback().Error; err != nil {
		t.Fatal(err)
	}
	if _, err := contender.Exec("INSERT INTO lock_probe (id) VALUES (1)"); err != nil {
		t.Fatalf("write after releasing transaction lock: %v", err)
	}
}
