package storefix

import (
	"fmt"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/internal/store"
)

// SeedRawLifecycleState changes only a seeded row's raw lifecycle state
// (reusable fixture). Use it for deliberately inconsistent lifecycle snapshots,
// such as a competing state observation with existing delivery metadata. It
// performs no hook, evidence rebuild, launch-end cleanup or wait refresh; tests
// of those effects must use the actual guarded lifecycle writers instead.
func SeedRawLifecycleState(t *testing.T, dbPath, instanceID, state string) {
	t.Helper()
	if !store.IsLiveState(state) && state != store.StateEnded && state != store.StateMissing {
		t.Fatalf("storefix.SeedRawLifecycleState: invalid state %q", state)
	}
	raw := openRawStore(t, dbPath, "SeedRawLifecycleState")
	defer func() { _ = raw.Close() }()
	r, err := raw.Exec(`UPDATE spawns SET state=? WHERE instance_id=?`, state, instanceID)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := r.RowsAffected(); err != nil || n != 1 {
		t.Fatalf("storefix.SeedRawLifecycleState(%s): changed %d rows, %v; want one", instanceID, n, err)
	}
}

// ProtectResumeSourceWrites rejects even same-value Source writes during
// adoption, allowing only derived family refresh. Store and API tests must
// reuse it after seeding the Source and Notes in a temporary database.
// Triggers are database-wide so they cover every connection to that file.
func ProtectResumeSourceWrites(t *testing.T, dbPath, instanceID string) {
	t.Helper()
	db := openRawStore(t, dbPath, "ProtectResumeSourceWrites")
	defer func() { _ = db.Close() }()
	if _, err := db.Exec("CREATE TABLE protected_source AS SELECT instance_id FROM spawns WHERE instance_id = ?", instanceID); err != nil {
		t.Fatal(err)
	}
	var owned string
	if err := db.QueryRow(`SELECT group_concat(printf('"%w"', name)) FROM pragma_table_info('spawns')
		WHERE name NOT IN ('family_state','family_settled_state','family_changed_ms')`).Scan(&owned); err != nil {
		t.Fatal(err)
	}
	// Only fixed fixture identifiers enter the trigger definitions. Resolve
	// child ownership through the same protected launch, hand-over or force.
	var triggers strings.Builder
	for _, table := range []string{"spawns", "notes", "session_history", "permission_requests", "subagents", "subagent_launches",
		"busy_conversations", "busy_send_launches", "busy_send_launch_modes", "busy_send_launch_escapes", "busy_send_launch_processes",
		"busy_send_messages", "busy_send_results", "busy_send_handovers", "busy_send_prompts", "busy_send_handover_members",
		"busy_send_forces", "busy_send_force_members", "busy_send_pause_claims"} {
		match := "instance_id IN (SELECT instance_id FROM protected_source)"
		switch table {
		case "busy_send_launch_modes", "busy_send_launch_escapes", "busy_send_launch_processes":
			match = "launch_id IN (SELECT launch_id FROM busy_send_launches WHERE " + match + ")"
		case "busy_send_prompts", "busy_send_handover_members":
			match = "handover_id IN (SELECT handover_id FROM busy_send_handovers WHERE " + match + ")"
		case "busy_send_force_members":
			match = "force_id IN (SELECT force_id FROM busy_send_forces WHERE " + match + ")"
		}
		for _, op := range []string{"INSERT", "UPDATE", "DELETE"} {
			event, when := op, "NEW."+match
			if op == "DELETE" {
				when = "OLD." + match
			}
			if op == "UPDATE" {
				when += " OR OLD." + match
				if table == "spawns" {
					event += " OF " + owned
				}
			}
			fmt.Fprintf(&triggers, `CREATE TRIGGER protect_%s_%s BEFORE %s ON %s WHEN %s
				BEGIN SELECT RAISE(ROLLBACK, 'Source write to %s'); END;`, table, op, event, table, when, table)
		}
	}
	if _, err := db.Exec(triggers.String()); err != nil {
		t.Fatal(err)
	}
}
