package codexfix

import (
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"

	"github.com/google/uuid"
	_ "modernc.org/sqlite"
)

// NoGoal is SeedGoalStore's explicit no-row status, also used by ts-helper.
const NoGoal = "none"

// The provider schema is pinned to rust-v0.166.0, state/goals_migrations/
// 0001_thread_goals.sql. Keep the DDL here alone; Go and Docker consumers reuse
// SeedGoalStore instead of copying it. The continuation-deferral table is not
// needed to read goals, and an agent-director store_meta table does not belong here.
const goalSchema = `CREATE TABLE thread_goals (
    thread_id TEXT PRIMARY KEY NOT NULL,
    goal_id TEXT NOT NULL,
    objective TEXT NOT NULL,
    status TEXT NOT NULL CHECK(status IN (
        'active', 'paused', 'blocked', 'usage_limited', 'budget_limited', 'complete'
    )),
    token_budget INTEGER,
    tokens_used INTEGER NOT NULL DEFAULT 0,
    time_used_seconds INTEGER NOT NULL DEFAULT 0,
    created_at_ms INTEGER NOT NULL,
    updated_at_ms INTEGER NOT NULL
);`

// SeedGoalStore creates a Codex 0.166.0 goals_1.sqlite in WAL mode and closes
// it before returning its path. codexHome must be an explicit absolute,
// caller-owned temporary directory; no host settings or environment are read.
// An existing database is never overwritten. status is a database spelling or
// NoGoal. Consumers own directory cleanup and use RolloutPath for transcripts.
// Go and Docker consumers must reuse this seeder for qualified goal-store
// fixtures instead of duplicating the DDL.
func SeedGoalStore(codexHome, threadID, status string) (path string, err error) {
	if !filepath.IsAbs(codexHome) {
		return "", errors.New("codexfix: an absolute temporary Codex home is required")
	}
	if err := validateGoal(threadID, status, true); err != nil {
		return "", err
	}
	if err := os.MkdirAll(codexHome, 0700); err != nil {
		return "", err
	}
	path = filepath.Join(codexHome, "goals_1.sqlite")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", err
	}
	if err := f.Close(); err != nil {
		return path, err
	}
	db, err := openGoals(path)
	if err != nil {
		return path, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	var mode string
	if err = db.QueryRow("PRAGMA journal_mode=WAL").Scan(&mode); err != nil {
		return path, err
	}
	if mode != "wal" {
		return path, errors.New("codexfix: WAL mode unavailable")
	}
	if _, err = db.Exec(goalSchema); err != nil || status == NoGoal {
		return path, err
	}
	_, err = db.Exec(`INSERT INTO thread_goals
        (thread_id, goal_id, objective, status, token_budget, tokens_used,
         time_used_seconds, created_at_ms, updated_at_ms)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		threadID, "0198f9f5-1c00-7000-8000-000000000001", "A harmless fixture goal",
		status, nil, 12, 3, int64(1756684800000), int64(1756684803000))
	return path, err
}

// UpdateGoalStatusWAL commits a status change while retaining its writer
// connection, so a read must see committed WAL state rather than the stale
// checkpointed main file. Call close before removing the caller-owned fixture.
// Reuse this for WAL visibility tests; do not copy live files or duplicate DDL.
func UpdateGoalStatusWAL(path, threadID, status string) (close func() error, err error) {
	if err := validateGoal(threadID, status, false); err != nil {
		return nil, err
	}
	db, err := openGoals(path)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, db.Close())
		}
	}()
	if _, err = db.Exec("PRAGMA wal_autocheckpoint=0"); err != nil {
		return nil, err
	}
	result, err := db.Exec("UPDATE thread_goals SET status = ?, updated_at_ms = updated_at_ms + 1 WHERE thread_id = ?", status, threadID)
	if err != nil {
		return nil, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return nil, err
	}
	if n != 1 {
		return nil, errors.New("codexfix: expected one goal to update")
	}
	return db.Close, nil
}

func openGoals(path string) (*sql.DB, error) {
	if !filepath.IsAbs(path) {
		return nil, errors.New("codexfix: an absolute fixture path is required")
	}
	u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=rw"}
	db, err := sql.Open("sqlite", u.String())
	if err == nil {
		db.SetMaxOpenConns(1)
	}
	return db, err
}

func validateGoal(threadID, status string, allowNone bool) error {
	id, err := uuid.Parse(threadID)
	if err != nil || id.String() != threadID {
		return errors.New("codexfix: thread ID must be a canonical UUID")
	}
	switch status {
	case "active", "paused", "blocked", "usage_limited", "budget_limited", "complete":
		return nil
	case NoGoal:
		if allowNone {
			return nil
		}
	}
	return fmt.Errorf("codexfix: invalid goal status %q", status)
}
