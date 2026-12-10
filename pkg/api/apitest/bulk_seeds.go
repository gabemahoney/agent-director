package apitest

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/gabemahoney/agent-director/internal/store"
)

// SeedHistoricalSpawns is the reusable bulk terminal/uncovered history fixture.
// Live or covered rows use SeedSpawn.
func SeedHistoricalSpawns(dbPath, prefix string, count int, opts ...SpawnOption) ([]string, error) {
	if count < 1 {
		return nil, fmt.Errorf("SeedHistoricalSpawns: count must be positive")
	}
	o := &spawnOpts{}
	for _, opt := range opts {
		opt(o)
	}
	if len(o.history) != 0 || o.busyCapabilitiesSet {
		return nil, fmt.Errorf("SeedHistoricalSpawns: history and coverage require SeedSpawn")
	}
	cols := map[string]any{
		"instance_id": "", "parent_id": nil, "state": store.StateEnded,
		"settled_state": store.StateEnded, "state_changed_ms": int64(0),
		"family_state": store.StateWaiting, "family_settled_state": store.StateWaiting, "family_changed_ms": int64(0),
		"cwd": "/tmp", "tmux_session_name": "", "relay_mode": "off",
		"agent": store.AgentCodex, "busy_send": string(store.BusySendNotCovered),
		"agent_args": "[]", "labels": "{}", "extra_env": "{}",
		"started_at":   time.Unix(1700000000, 0).UTC().Format(storeTimestampLayout),
		"last_seen_at": time.Unix(1700000000, 0).UTC().Format(storeTimestampLayout),
		"ended_at":     time.Unix(1700000100, 0).UTC().Format(storeTimestampLayout),
		"launch_token": "", "tmux_socket": TestSocket,
	}
	for col, value := range o.cols {
		cols[col] = value
	}
	// These define the deliberately terminal fixture and cannot be overridden.
	cols["agent"], cols["busy_send"] = store.AgentCodex, string(store.BusySendNotCovered)
	names := make([]string, 0, len(cols))
	for col := range cols {
		names = append(names, col)
	}
	sort.Strings(names)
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
	stmt, err := tx.Prepare("INSERT INTO spawns (" + strings.Join(names, ",") + ") VALUES (?" + strings.Repeat(",?", len(names)-1) + ")")
	if err != nil {
		return nil, err
	}
	defer stmt.Close()
	ids := make([]string, count)
	args := make([]any, len(names))
	for i := range ids {
		ids[i] = fmt.Sprintf("%s%05d", prefix, i)
		cols["instance_id"], cols["tmux_session_name"] = ids[i], "ts-"+ids[i]
		cols["parent_id"] = nil
		if i > 0 {
			cols["parent_id"] = ids[0]
		}
		state := store.StateEnded
		if i%10 == 0 {
			state = store.StateMissing
		}
		cols["state"], cols["settled_state"] = state, state
		token, err := newLaunchToken()
		if err != nil {
			return nil, err
		}
		cols["launch_token"] = token
		for j, name := range names {
			args[j] = cols[name]
		}
		if _, err := stmt.Exec(args...); err != nil {
			return nil, fmt.Errorf("SeedHistoricalSpawns: row %d: %w", i, err)
		}
	}
	// Every member is terminal, so the final family facts above are waiting;
	// no repeated recursive refresh (or invented live authority) is needed.
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return ids, nil
}
