package store

import (
	"context"
	"database/sql"
	"sync"
	"testing"
)

// HoldReadBlockingLockFD9ForTest holds a real rollback-journal exclusive lock.
// A WAL writer cannot prove reader contention. Release is unconditional and
// idempotent; production readers still use their own normal connector/admission.
func HoldReadBlockingLockFD9ForTest(t *testing.T, s *Store, path string) func() {
	t.Helper()
	var mode string
	if err := s.db.QueryRow("PRAGMA journal_mode=DELETE").Scan(&mode); err != nil || mode != "delete" {
		t.Fatalf("rollback journal mode: %q, %v", mode, err)
	}
	db := sql.OpenDB(sqliteConnector{driver: s.db.Driver(), path: path, busyTimeoutMs: 0})
	conn, err := db.Conn(context.Background())
	if err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(context.Background(), "BEGIN EXCLUSIVE"); err != nil {
		_ = conn.Close()
		_ = db.Close()
		t.Fatal(err)
	}
	var once sync.Once
	release := func() {
		once.Do(func() {
			_, err := conn.ExecContext(context.Background(), "ROLLBACK")
			if err != nil {
				t.Errorf("release exclusive lock: %v", err)
			}
			_ = conn.Close()
			_ = db.Close()
		})
	}
	t.Cleanup(release)
	return release
}
