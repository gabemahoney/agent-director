package spawn

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"net/url"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

func readCodexGoalStore(path, threadID string) (result CodexGoalResult) {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return codexGoalExcluded("store_missing")
	}
	if err != nil || !info.Mode().IsRegular() {
		return codexGoalExcluded("store_unavailable")
	}
	// URL encoding protects filenames containing ?, #, % or spaces. mode=ro
	// forbids creation and writes; normal locking must see committed WAL data.
	query := url.Values{"mode": {"ro"}, "_pragma": {"busy_timeout(0)", "query_only(1)"}}
	u := url.URL{Scheme: "file", Path: path, RawQuery: query.Encode()}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return codexGoalExcluded("store_unavailable")
	}
	db.SetMaxOpenConns(1)
	defer func() {
		if db.Close() != nil {
			result = codexGoalExcluded("store_close_failed")
		}
	}()
	// One short snapshot covers schema validation and the single bound lookup.
	// No busy retry, journal-mode change, migration or checkpoint is permitted.
	tx, err := db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return codexGoalReadFailure(err)
	}
	defer func() {
		if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			result = codexGoalReadFailure(err)
		}
	}()
	valid, err := codexGoalSchema(tx)
	if err != nil {
		return codexGoalReadFailure(err)
	}
	if !valid {
		return codexGoalExcluded("schema_mismatch")
	}
	var row [9]any
	err = tx.QueryRow(`SELECT thread_id, goal_id, objective, status, token_budget,
        tokens_used, time_used_seconds, created_at_ms, updated_at_ms
        FROM thread_goals WHERE thread_id = ?`, threadID).Scan(
		&row[0], &row[1], &row[2], &row[3], &row[4], &row[5], &row[6], &row[7], &row[8])
	if errors.Is(err, sql.ErrNoRows) {
		return CodexGoalResult{Cause: "no_goal"}
	}
	if err != nil {
		return codexGoalReadFailure(err)
	}
	status, valid := decodeCodexGoal(row, threadID)
	if !valid {
		return codexGoalExcluded("row_undecodable")
	}
	switch status {
	case "paused", "blocked", "usage_limited":
		return codexGoalExcluded("goal_" + status)
	default:
		return CodexGoalResult{Cause: "goal_" + status}
	}
}

// Match rust-v0.166.0's declared column shapes, including nullability, primary
// key, defaults and absence of hidden/generated columns. Fixture DDL lives only
// in codexfix; product code validates the provider rather than importing tests.
func codexGoalSchema(tx *sql.Tx) (bool, error) {
	expected := []struct {
		name, kind       string
		notNull, primary int
		defaultZero      bool
	}{
		{"thread_id", "TEXT", 1, 1, false},
		{"goal_id", "TEXT", 1, 0, false},
		{"objective", "TEXT", 1, 0, false},
		{"status", "TEXT", 1, 0, false},
		{"token_budget", "INTEGER", 0, 0, false},
		{"tokens_used", "INTEGER", 1, 0, true},
		{"time_used_seconds", "INTEGER", 1, 0, true},
		{"created_at_ms", "INTEGER", 1, 0, false},
		{"updated_at_ms", "INTEGER", 1, 0, false},
	}
	rows, err := tx.Query("PRAGMA table_xinfo('thread_goals')")
	if err != nil {
		return false, err
	}
	defer rows.Close()
	i := 0
	for rows.Next() {
		var cid, notNull, primary, hidden int
		var name, kind string
		var defaultValue sql.NullString
		if err := rows.Scan(&cid, &name, &kind, &notNull, &defaultValue, &primary, &hidden); err != nil {
			return false, err
		}
		if i >= len(expected) {
			return false, nil
		}
		want := expected[i]
		if cid != i || name != want.name || strings.ToUpper(kind) != want.kind || notNull != want.notNull || primary != want.primary || hidden != 0 ||
			defaultValue.Valid != want.defaultZero || (want.defaultZero && defaultValue.String != "0") {
			return false, nil
		}
		i++
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	if err := rows.Close(); err != nil {
		return false, err
	}
	return i == len(expected), nil
}

func decodeCodexGoal(row [9]any, threadID string) (string, bool) {
	// database/sql's conversions (for example TEXT to int64) are more permissive
	// than Codex's typed row. Inspect SQLite storage values before converting.
	for _, value := range row[:4] {
		text, ok := value.(string)
		if !ok || !utf8.ValidString(text) {
			return "", false
		}
	}
	id, err := uuid.Parse(row[0].(string))
	if err != nil || id.String() != threadID || row[0] != threadID {
		return "", false
	}
	if row[4] != nil {
		if _, ok := row[4].(int64); !ok {
			return "", false
		}
	}
	for _, value := range row[5:] {
		if _, ok := value.(int64); !ok {
			return "", false
		}
	}
	if !codexGoalTimestamp(row[7].(int64)) || !codexGoalTimestamp(row[8].(int64)) {
		return "", false
	}
	status := row[3].(string)
	switch status {
	case "active", "paused", "blocked", "usage_limited", "budget_limited", "complete":
		return status, true
	}
	return "", false
}

// Codex's epoch_millis_to_datetime treats values below 2020's epoch millis as
// legacy seconds (saturating multiplication), then checks chrono's date range.
// Go accepts a much wider date range, so merely calling UnixMilli is insufficient.
func codexGoalTimestamp(value int64) bool {
	const firstModernMillis = int64(1577836800000)
	if value < firstModernMillis {
		if value < math.MinInt64/1000 {
			return false // saturation is outside chrono's range too
		}
		value *= 1000
	}
	year := time.UnixMilli(value).Year()
	return year >= -262143 && year <= 262142
}

func codexGoalReadFailure(err error) CodexGoalResult {
	var sqliteErr *sqlite.Error
	if errors.As(err, &sqliteErr) {
		switch sqliteErr.Code() & 0xff {
		case sqlite3.SQLITE_BUSY, sqlite3.SQLITE_LOCKED:
			return codexGoalExcluded("store_busy")
		}
	}
	return codexGoalExcluded("store_read_failed")
}
