package store

// b.5to: relay-off records are observational, launch-scoped data. These
// fixtures use the real ordinary writer; raw SQL only observes or ages facts.
import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

type offRecord struct {
	id            int64
	instance      string
	launch, agent sql.NullString
	tool, input   string
	eligible      bool
	created       time.Time
}

func offRecords(t *testing.T, s *Store, id string) []offRecord {
	t.Helper()
	// Absence is a valid empty store; let callers assert the missing record.
	if tables := queryStrings(t, s.db, `SELECT name FROM sqlite_master WHERE type = 'table' AND name = 'relay_off_prompts'`); len(tables) == 0 {
		return nil
	}
	rows, err := s.db.Query(`SELECT record_id, instance_id, launch_token, agent_id, tool_name, tool_input,
		main_turn_end_eligible, created_at FROM relay_off_prompts WHERE instance_id = ? ORDER BY record_id`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []offRecord
	for rows.Next() {
		var r offRecord
		if err := rows.Scan(&r.id, &r.instance, &r.launch, &r.agent, &r.tool, &r.input, &r.eligible, &r.created); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func recordOff(t *testing.T, s *Store, id, child string) offRecord {
	t.Helper()
	p := RelayOffPrompt{ToolName: "Bash", ToolInput: `{"n":9007199254740993,"path":"a\u002fb"}`, AgentID: child}
	out, applied, err := s.ApplyRelayOffPermission(id, agentGate("PermissionRequest", ""), p, "", false)
	if err != nil || out != UpsertUpdated || !applied.Applied {
		t.Fatalf("record off = %s, %+v, %v; want applied", out, applied, err)
	}
	records := offRecords(t, s, id)
	if len(records) == 0 {
		t.Fatal("applied permission has no relay-off record")
	}
	return records[len(records)-1]
}

func wantOffRecords(t *testing.T, s *Store, id string, want ...offRecord) {
	t.Helper()
	if got := offRecords(t, s, id); !slices.Equal(got, want) {
		t.Errorf("relay-off records = %+v; want %+v", got, want)
	}
}

func wantOffAbsent(t *testing.T, s *Store) {
	t.Helper()
	if objects := queryStrings(t, s.db, `SELECT name FROM sqlite_master WHERE name IN ('relay_off_prompts', 'relay_off_prompts_instance_id')`); len(objects) != 0 {
		t.Fatalf("nonrecord operation created feature objects: %v", objects)
	}
}

func ageOff(t *testing.T, s *Store, id int64, at time.Time) {
	t.Helper()
	mustExec(t, s.db, `UPDATE relay_off_prompts SET created_at = ? WHERE record_id = ?`, storeTimestamp(at), id)
}

// The NULL token cases model historical rows, including both cleanup directions.
func TestRelayOffStoreRecord(t *testing.T) {
	for _, agent := range []string{AgentClaude, AgentCodex} {
		for _, nullLaunch := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/null=%v", agent, nullLaunch), func(t *testing.T) {
				s, _ := newRelayRow(t, "off", StateWaiting)
				if agent == AgentCodex {
					makeRelayRowCodex(t, s, false)
				}
				if nullLaunch {
					mustExec(t, s.db, `UPDATE spawns SET launch_token = NULL WHERE instance_id = ?`, relayID)
				}
				before := mustGetSpawn(t, s, relayID)
				main := recordOff(t, s, relayID, "")
				child := recordOff(t, s, relayID, "child")
				for _, r := range []offRecord{main, child} {
					if r.instance != relayID || r.launch.Valid == nullLaunch || r.launch.String != before.Identity.Token ||
						r.tool != "Bash" || r.input != `{"n":9007199254740993,"path":"a\u002fb"}` || r.created.IsZero() || r.created.Nanosecond() != 0 {
						t.Errorf("record payload/launch/time = %+v", r)
					}
				}
				if main.agent.Valid || !main.eligible || child.agent.String != "child" || !child.agent.Valid || child.eligible || child.id <= main.id {
					t.Errorf("record attribution/identity = %+v, %+v", main, child)
				}
				row := mustGetSpawn(t, s, relayID)
				if row.State != StateCheckPermission || row.RowVersion != before.RowVersion+2 || len(openTokens(t, s, relayID)) != 0 {
					t.Errorf("record state/version/request effects = %+v", row)
				}
				// A real proof empties the table; the next prompt must never reuse its ID.
				if _, err := s.ProveRelayOffPromptsGone(relayID, agentGate("Stop", ""), turnEndProof()); err != nil {
					t.Fatal(err)
				}
				mustExec(t, s.db, `DELETE FROM relay_off_prompts WHERE instance_id = ?`, relayID)
				next := recordOff(t, s, relayID, "")
				if next.id <= child.id {
					t.Errorf("record id reused: %d after deleted %d", next.id, child.id)
				}
			})
		}
	}
}

// Whole-store dumps include session, family, display and candidate publication
// effects as well as the new table. Rejected and failed writes emit no success.
func TestRelayOffStoreAtomic(t *testing.T) {
	for _, phase := range []string{"foreign", "no-pane", "absent", "ddl", "insert", "cleanup", "commit-new", "commit-existing"} {
		t.Run(phase, func(t *testing.T) {
			s, path := newRelayRow(t, "off", StateWaiting)
			addOtherRelayRow(t, s)
			if err := s.SetParentID(relayID, otherRelayID); err != nil {
				t.Fatal(err)
			}
			if phase == "cleanup" || phase == "commit-existing" {
				r := recordOff(t, s, relayID, "")
				mustExec(t, s.db, `UPDATE relay_off_prompts SET launch_token = NULL WHERE record_id = ?`, r.id)
			}
			// A legacy terminal writer left its data. Resume creates a genuine
			// unpublished candidate for the permission write to publish.
			endRelayRowUnclosed(t, path)
			trailMove(t, s, mustGetSpawn(t, s, relayID))
			// Historical lost-publication facts: the pane was recorded but the
			// candidate was not published. Reuse the shared pane identity.
			pane := testPane()
			mustExec(t, s.db, `UPDATE spawns SET pane_id = ?, pane_pid = ?, pane_starttime = ? WHERE instance_id = ?`,
				pane.PaneID, pane.PanePID, pane.PaneStarttime, relayID)
			if phase == "no-pane" {
				mustExec(t, s.db, `UPDATE spawns SET pane_pid = NULL WHERE instance_id = ?`, relayID)
			}
			if phase == "ddl" {
				mustExec(t, s.db, `CREATE TABLE relay_off_prompts_instance_id (blocked TEXT)`)
			}
			if phase == "cleanup" {
				mustExec(t, s.db, `CREATE TRIGGER off_fail_delete BEFORE DELETE ON relay_off_prompts BEGIN SELECT RAISE(ABORT, 'off cleanup failed'); END`)
			}
			b := installDeadlineBoundary(t, s, path)
			injected := errors.New("off boundary failed")
			reached := false
			b.before = func(_ context.Context, q string) error {
				if phase == "insert" && strings.HasPrefix(q, "INSERT INTO relay_off_prompts") || strings.HasPrefix(phase, "commit-") && q == "COMMIT" {
					reached = true
					return injected
				}
				return nil
			}
			before, mark := dbDump(t, path), TrailMark(t)
			id, gate := relayID, agentGate("PermissionRequest", "new-session")
			if phase == "foreign" {
				gate = foreignGate("PermissionRequest", "new-session")
			}
			if phase == "absent" {
				id = "no-such-row"
			}
			out, applied, err := s.ApplyRelayOffPermission(id, gate, RelayOffPrompt{ToolName: "Bash", ToolInput: "null"}, "/tmp/new.jsonl", true)
			failed := phase == "ddl" || phase == "insert" || phase == "cleanup" || strings.HasPrefix(phase, "commit-")
			if (err != nil) != failed || applied.Applied || failed && out != UpsertError || !failed && out != UpsertNoChange {
				t.Errorf("record result = %s, %+v, %v; want no applied write, error=%v", out, applied, err, failed)
			}
			if (phase == "insert" || strings.HasPrefix(phase, "commit-")) && (!reached || !errors.Is(err, injected)) {
				t.Errorf("injected boundary not reached: %v, %v", reached, err)
			}
			if after := dbDump(t, path); !reflect.DeepEqual(after, before) {
				t.Error("failed/rejected record changed database/schema/candidate/family")
			}
			if lines := TrailEventsSince(t, mark, "ad.spawn.state_transition", relayID); len(lines) != 0 {
				t.Errorf("failed record published successful transition: %v", lines)
			}
		})
	}
}

// The scheduler supplies a c922c122-built TestMixedVersionStoreDriver. Its
// unchanged protocol creates the base store; normal unit runs still cover fresh.
// test/driver/busy-send-mixed/runtime.sh builds two stamps of candidate source,
// not a base revision, so it cannot supply this historical fixture. Reproduce
// this check inside the scheduler sandbox, from the candidate checkout with
// c922c122 in Git and its modules cached (never run this recipe on the host):
//
//	relay_off_build=$(mktemp -d)
//	trap 'rm -rf "$relay_off_build"' EXIT
//	git archive c922c122 -o "$relay_off_build/base.tar"
//	mkdir "$relay_off_build/base"
//	tar -xf "$relay_off_build/base.tar" -C "$relay_off_build/base"
//	go -C "$relay_off_build/base" test -c -ldflags='-X github.com/gabemahoney/agent-director/internal/version.Commit=c922c122' -o "$relay_off_build/store-driver" ./internal/store/
//	AD_RELAY_OFF_BASE_DRIVER="$relay_off_build/store-driver" go test -count=1 -race -run '^TestRelayOffStoreFirstUse$' ./internal/store/
func TestRelayOffStoreFirstUse(t *testing.T) {
	for _, base := range []bool{false, true} {
		t.Run(fmt.Sprintf("base=%v", base), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "state.db")
			if base {
				driver := os.Getenv("AD_RELAY_OFF_BASE_DRIVER")
				if driver == "" {
					t.Skip("base-v21 check requires scheduler-built c922c122 mixed-version driver")
				}
				cmd := exec.Command(driver, "-test.run=^TestMixedVersionStoreDriver$")
				cmd.Env = append(os.Environ(), "AD_MIXED_STORE_PATH="+path)
				output, err := cmd.CombinedOutput()
				if err != nil || !strings.Contains(string(output), `"commit":"c922c122"`) || !strings.Contains(string(output), `"ready":true`) {
					t.Fatalf("base store driver: %v, %s", err, output)
				}
			}
			s, err := OpenOrInit(path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close() })
			wantOffAbsent(t, s)
			shape := schemaShape(t, s.db)
			meta := queryStrings(t, s.db, `SELECT key || '=' || value FROM store_meta ORDER BY key`)
			if _, got := BusySendCoreContractIdentity(); got != "1ac85adca8b51496fec7e8e05c54bccfc20d5d83889e8fbe5295f9212461f70a" {
				t.Fatalf("base/current core identity = %v; want main's v21 declarations", got)
			}
			if got := queryStrings(t, s.db, `SELECT name FROM pragma_table_info('spawns') WHERE name = 'template_name'`); !slices.Equal(got, []string{"template_name"}) {
				t.Fatalf("base/current Template column = %v; want template_name", got)
			}
			version := queryStrings(t, s.db, `PRAGMA user_version`)
			if !slices.Equal(version, []string{"21"}) {
				t.Fatalf("base/current core version = %v; want frozen v21", version)
			}
			seedSpawnForPerm(t, s, relayID, "off")
			insertRelay(t, s, mainReq(tokenA))
			if _, err := s.ProveRequestsGone(relayID, agentGate("Stop", ""), turnEndProof()); err != nil {
				t.Fatal(err)
			}
			if _, err := s.ProveRelayOffPromptsGone(relayID, agentGate("Stop", ""), turnEndProof()); err != nil {
				t.Fatal(err)
			}
			endRelayRow(t, s)
			wantOffAbsent(t, s)
			if err := agentHook(s, relayID, StateWorking, false, "PreToolUse"); err != nil {
				t.Fatal(err)
			}
			a, b := recordOff(t, s, relayID, ""), recordOff(t, s, relayID, "child")
			wantOffRecords(t, s, relayID, a, b)
			gotShape := schemaShape(t, s.db)
			if got := queryStrings(t, s.db, `SELECT name || ':' || type || ':' || "notnull" || ':' || COALESCE(dflt_value, '') || ':' || pk FROM pragma_table_info('relay_off_prompts') ORDER BY cid`); !slices.Equal(got, []string{
				"record_id:INTEGER:0::1", "instance_id:TEXT:1::0", "launch_token:TEXT:0::0", "tool_name:TEXT:1::0",
				"tool_input:TEXT:1::0", "agent_id:TEXT:0::0", "main_turn_end_eligible:INTEGER:1::0", "created_at:TIMESTAMP:1:CURRENT_TIMESTAMP:0",
			}) {
				t.Errorf("feature column contract = %v", got)
			}
			if !reflect.DeepEqual(gotShape["fk relay_off_prompts"], []string{"instance_id -> spawns(instance_id) on delete CASCADE"}) ||
				!reflect.DeepEqual(gotShape["index relay_off_prompts_instance_id"], []string{"instance_id"}) {
				t.Error("feature foreign key/cascade/lookup index differs")
			}
			for _, key := range []string{"table relay_off_prompts", "fk relay_off_prompts", "index relay_off_prompts_instance_id"} {
				delete(gotShape, key)
			}
			if !reflect.DeepEqual(gotShape, shape) || !slices.Equal(meta, queryStrings(t, s.db, `SELECT key || '=' || value FROM store_meta ORDER BY key`)) ||
				!slices.Equal(version, queryStrings(t, s.db, `PRAGMA user_version`)) {
				t.Error("feature creation changed permanent schema/core/authority/version")
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			s, err = Open(path)
			if err != nil {
				t.Fatalf("core recognition after first-use: %v", err)
			}
			wantOffRecords(t, s, relayID, a, b)
			if _, err := s.db.Exec(`UPDATE relay_off_prompts SET instance_id = 'absent' WHERE record_id = ?`, a.id); err == nil {
				t.Error("feature foreign key accepted an absent owner")
			}
			if err := busyDeleteWithExit(t, s, relayID); err != nil {
				t.Fatal(err)
			}
			wantOffRecords(t, s, relayID)
		})
	}
}
