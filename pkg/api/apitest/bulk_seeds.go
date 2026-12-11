package apitest

import (
	"fmt"
	"sort"
	"strings"

	"github.com/gabemahoney/agent-director/internal/store"
)

// SeedHistoricalSpawns is the reusable bulk terminal/uncovered history fixture.
// Use SeedSpawn for live or covered rows.
func SeedHistoricalSpawns(dbPath, prefix string, count int, opts ...SpawnOption) ([]string, error) {
	if count < 1 || prefix == "" {
		return nil, fmt.Errorf("SeedHistoricalSpawns: need a prefix and positive count")
	}
	o := &spawnOpts{}
	for _, opt := range opts {
		opt(o)
	}
	if len(o.history) != 0 || o.busyCapabilitiesSet {
		return nil, fmt.Errorf("SeedHistoricalSpawns: use SeedSpawn for history or coverage")
	}
	for _, col := range []string{"launch_token", "busy_conversation_id", "busy_send", "pane_id", "pane_pid", "pane_starttime", "pid", "proc_starttime", "parent_id", "state"} {
		if o.has(col) {
			return nil, fmt.Errorf("SeedHistoricalSpawns: unsupported identity/state override %s", col)
		}
	}
	defaults := map[string]any{
		"cwd": "/tmp", "relay_mode": "off", "agent": store.AgentClaude,
		"tmux_socket": TestSocket, "family_state": familySeedState(store.StateEnded),
		"family_settled_state": familySeedState(store.StateEnded), "family_changed_ms": int64(0),
		"state_changed_ms": int64(0), "ended_at": "2026-11-10 00:00:00",
		"started_at": "2026-11-09 00:00:00", "last_seen_at": "2026-11-10 00:00:00",
	}
	for col, value := range defaults {
		if !o.has(col) {
			o.set(col, value)
		}
	}
	cols := make([]string, 0, len(o.cols))
	for col := range o.cols {
		cols = append(cols, col)
	}
	sort.Strings(cols)
	raw, err := openRawStore(dbPath)
	if err != nil {
		return nil, err
	}
	defer raw.Close()
	tx, err := raw.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	q := "INSERT INTO spawns (instance_id,parent_id,state,settled_state,tmux_session_name," + strings.Join(cols, ",") + ") VALUES (?" + strings.Repeat(",?", len(cols)+4) + ")"
	stmt, err := tx.Prepare(q)
	if err != nil {
		return nil, err
	}
	defer stmt.Close()
	ids := make([]string, count)
	for i := range ids {
		ids[i] = fmt.Sprintf("%s-%05d", prefix, i)
		state := store.StateEnded
		if i%10 == 9 {
			state = store.StateMissing
		}
		var parent any
		if i%100 != 0 {
			parent = ids[i-i%100]
		}
		args := []any{ids[i], parent, state, state, "ts-" + ids[i]}
		for _, col := range cols {
			args = append(args, o.cols[col])
		}
		if _, err := stmt.Exec(args...); err != nil {
			return nil, fmt.Errorf("SeedHistoricalSpawns: row %d: %w", i, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return ids, nil
}
