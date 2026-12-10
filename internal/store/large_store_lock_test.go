package store

import (
	"database/sql"
	"sync"
	"testing"
)

// HoldSQLiteReadLockFD9ForTest holds an actual SQLite read-blocking lock.
// WAL's ordinary writer does not block readers; DELETE plus EXCLUSIVE does.
func HoldSQLiteReadLockFD9ForTest(t *testing.T, s *Store, path string) func() {
	t.Helper()
	var mode string
	if err := s.db.QueryRow("PRAGMA journal_mode=DELETE").Scan(&mode); err != nil || mode != "delete" {
		t.Fatalf("read-blocking journal mode=%q, %v", mode, err)
	}
	raw, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(0)")
	if err != nil {
		t.Fatal(err)
	}
	raw.SetMaxOpenConns(1)
	if _, err := raw.Exec("BEGIN EXCLUSIVE"); err != nil {
		_ = raw.Close()
		t.Fatal(err)
	}
	var once sync.Once
	release := func() {
		once.Do(func() {
			if _, err := raw.Exec("ROLLBACK"); err != nil {
				t.Error(err)
			}
			if err := raw.Close(); err != nil {
				t.Error(err)
			}
			if err := s.db.QueryRow("PRAGMA journal_mode=WAL").Scan(&mode); err != nil || mode != "wal" {
				t.Errorf("restore WAL=%q, %v", mode, err)
			}
		})
	}
	t.Cleanup(release)
	return release
}
