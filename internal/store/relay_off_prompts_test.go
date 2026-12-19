package store

// b.5to: relay-off records are observational, launch-scoped data. These
// fixtures use the real ordinary writer; raw SQL only observes or ages facts.
import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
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
	// b.n2z: every proof/terminal/relaunch/delete oracle also checks the
	// companion globally: a deleted owner must not leave its timing row behind.
	if tables := queryStrings(t, s.db, `SELECT name FROM sqlite_master WHERE type = 'table' AND name = 'relay_off_prompt_times'`); len(tables) != 0 {
		if orphans := queryStrings(t, s.db, `SELECT CAST(t.record_id AS TEXT) FROM relay_off_prompt_times t
 LEFT JOIN relay_off_prompts p ON p.record_id = t.record_id WHERE p.record_id IS NULL`); len(orphans) != 0 {
			t.Errorf("orphan relay-off timing records: %v", orphans)
		}
	}
}

func wantOffAbsent(t *testing.T, s *Store) {
	t.Helper()
	if objects := queryStrings(t, s.db, `SELECT name FROM sqlite_master WHERE name IN ('relay_off_prompts', 'relay_off_prompts_instance_id', 'relay_off_prompt_times')`); len(objects) != 0 {
		t.Fatalf("nonrecord operation created feature objects: %v", objects)
	}
}

func offTimeIDs(t *testing.T, s *Store) []string {
	t.Helper()
	if tables := queryStrings(t, s.db, `SELECT name FROM sqlite_master WHERE type = 'table' AND name = 'relay_off_prompt_times'`); len(tables) == 0 {
		return nil
	}
	return queryStrings(t, s.db, `SELECT CAST(record_id AS TEXT) FROM relay_off_prompt_times ORDER BY record_id`)
}

func ageOff(t *testing.T, s *Store, id int64, at time.Time) {
	t.Helper()
	mustExec(t, s.db, `UPDATE relay_off_prompts SET created_at = ? WHERE record_id = ?`, storeTimestamp(at), id)
}

// b.n2z: same-second main/child turn ends delete earlier precise prompts, but
// never equal/later ones. Historical writes keep their whole-second boundary,
// including an old writer recording after a new writer has used the feature.
func TestRelayOffStoreTurnEndClock(t *testing.T) {
	start := time.Date(2026, 10, 9, 10, 0, 0, 200_000_000, time.UTC)
	for _, child := range []string{"", "child"} {
		for _, tc := range []struct {
			name         string
			insert       time.Time
			olderCreated bool
			legacy       bool
			modernFirst  bool
			want         int64
		}{
			{"precise before", start.Add(-100 * time.Millisecond), false, false, false, 1},
			{"precise equal", start, false, false, false, 0},
			{"precise later", start.Add(100 * time.Millisecond), false, false, false, 0},
			{"precise equal overrides older created_at", start, true, false, false, 0},
			{"precise later overrides older created_at", start.Add(100 * time.Millisecond), true, false, false, 0},
			{"legacy same second", start.Add(-100 * time.Millisecond), false, true, false, 0},
			{"legacy previous second", start.Add(-time.Second), false, true, false, 1},
			{"old writer after new writer same second", start.Add(-100 * time.Millisecond), false, true, true, 0},
			{"old writer after new writer previous second", start.Add(-time.Second), false, true, true, 1},
		} {
			t.Run(fmt.Sprintf("child=%s/%s", child, tc.name), func(t *testing.T) {
				s, path := newRelayRow(t, "off", StateWorking)
				beforeEachExec(t, s, path, func(string) {}, &tc.insert)
				if tc.modernFirst {
					prior := recordOff(t, s, relayID, child)
					mustExec(t, s.db, `DELETE FROM relay_off_prompts WHERE record_id = ?`, prior.id)
				}
				if tc.legacy {
					// The historical writer knows only these base-table columns;
					// it supplies no precise insert time, even after a new writer.
					mustExec(t, s.db, relayOffPromptsDDL)
					mustExec(t, s.db, `INSERT INTO relay_off_prompts
 (instance_id, launch_token, tool_name, tool_input, agent_id, main_turn_end_eligible, created_at)
 SELECT instance_id, launch_token, 'Bash', '{}', ?, ?, ? FROM spawns WHERE instance_id = ?`,
						nullableStringArg(child), child == "", storeTimestamp(tc.insert), relayID)
				} else {
					r := recordOff(t, s, relayID, child)
					// created_at's DEFAULT is a separate whole-second clock; align
					// it with the injected SQL admission, without naming its storage.
					created := tc.insert
					if tc.olderCreated {
						created = start.Add(-time.Second)
					}
					ageOff(t, s, r.id, created)
				}
				before := offRecords(t, s, relayID)
				if len(before) != 1 {
					t.Fatalf("seeded %d prompts; want 1", len(before))
				}
				shape := schemaShape(t, s.db)
				event := "Stop"
				if child != "" {
					event = "SubagentStop"
				}
				proof := RequestProof{How: ProvenGoneTurnEnd, AgentID: child, RecordedBefore: start, At: proofAt}
				if n, err := s.ProveRelayOffPromptsGone(relayID, agentGate(event, ""), proof); err != nil || n != tc.want {
					t.Errorf("turn_end deleted %d, err=%v; want %d", n, err, tc.want)
				}
				if tc.want == 0 {
					wantOffRecords(t, s, relayID, before...)
				} else {
					wantOffRecords(t, s, relayID)
				}
				if !reflect.DeepEqual(shape, schemaShape(t, s.db)) {
					t.Error("turn-end proof changed the feature schema")
				}
			})
		}
	}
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
// b.n2z: companion DDL and INSERT are part of the same atomic prompt write.
func TestRelayOffStoreAtomic(t *testing.T) {
	for _, phase := range []string{"foreign", "no-pane", "absent", "ddl", "insert", "times-ddl", "times-insert", "cleanup", "commit-new", "commit-existing"} {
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
				if phase == "insert" && strings.HasPrefix(q, "INSERT INTO relay_off_prompts") ||
					phase == "times-ddl" && strings.HasPrefix(q, "CREATE TABLE IF NOT EXISTS relay_off_prompt_times") ||
					phase == "times-insert" && strings.HasPrefix(q, "INSERT INTO relay_off_prompt_times") ||
					strings.HasPrefix(phase, "commit-") && q == "COMMIT" {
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
			failed := phase == "ddl" || phase == "insert" || strings.HasPrefix(phase, "times-") || phase == "cleanup" || strings.HasPrefix(phase, "commit-")
			if (err != nil) != failed || applied.Applied || failed && out != UpsertError || !failed && out != UpsertNoChange {
				t.Errorf("record result = %s, %+v, %v; want no applied write, error=%v", out, applied, err, failed)
			}
			if (phase == "insert" || strings.HasPrefix(phase, "times-") || strings.HasPrefix(phase, "commit-")) && (!reached || !errors.Is(err, injected)) {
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

// b.n2z: only absent precision permits a legacy cut. Broken precision storage
// must not turn an otherwise old-enough prompt into successful proof.
func TestRelayOffStoreProofRejectsInvalidTimes(t *testing.T) {
	for _, kind := range []string{"view", "missing-column", "read-error"} {
		t.Run(kind, func(t *testing.T) {
			s, path := newRelayRow(t, "off", StateWorking)
			r := recordOff(t, s, relayID, "")
			injected := errors.New("fixture: companion read unavailable")
			if kind == "read-error" {
				b := installDeadlineBoundary(t, s, path)
				b.before = func(_ context.Context, q string) error {
					if strings.Contains(q, "SELECT MAX(") && strings.Contains(q, "relay_off_prompt_times") {
						return injected
					}
					return nil
				}
			} else {
				mustExec(t, s.db, `DROP TABLE relay_off_prompt_times`)
				if kind == "view" {
					mustExec(t, s.db, `CREATE VIEW relay_off_prompt_times AS SELECT 1 AS record_id, 0 AS created_ms`)
				} else {
					mustExec(t, s.db, `CREATE TABLE relay_off_prompt_times (record_id INTEGER PRIMARY KEY, wrong_column INTEGER)`)
				}
			}
			before := dbDump(t, path)
			proof := RequestProof{How: ProvenGoneTurnEnd, RecordedBefore: r.created.Add(2 * time.Second)}
			n, err := s.ProveRelayOffPromptsGone(relayID, agentGate("Stop", ""), proof)
			if n != 0 || err == nil || kind == "read-error" && !errors.Is(err, injected) {
				t.Errorf("broken companion proof = %d, %v; want 0 and storage error", n, err)
			}
			if !reflect.DeepEqual(before, dbDump(t, path)) || !slices.Equal(offRecords(t, s, relayID), []offRecord{r}) {
				t.Error("failed precision read changed records or schema")
			}
		})
	}
}

// The scheduler may supply a c922c122 or pre-fix 3b44581e store driver. Its
// handshake creates the base store; normal unit runs still cover fresh.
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
				var hello struct {
					Ready  bool
					Commit string
				}
				decodeErr := json.NewDecoder(bytes.NewReader(output)).Decode(&hello)
				if err != nil || decodeErr != nil || !hello.Ready || hello.Commit != "c922c122" && hello.Commit != relayOffBaseCommit {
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
			// b.n2z: precision is an optional feature companion, never core DDL.
			if got := queryStrings(t, s.db, `SELECT name || ':' || type || ':' || "notnull" || ':' || COALESCE(dflt_value, '') || ':' || pk FROM pragma_table_info('relay_off_prompt_times') ORDER BY cid`); !slices.Equal(got, []string{
				"record_id:INTEGER:0::1", "created_ms:INTEGER:1::0",
			}) {
				t.Errorf("precision companion column contract = %v", got)
			}
			if !reflect.DeepEqual(gotShape["fk relay_off_prompt_times"], []string{"record_id -> relay_off_prompts(record_id) on delete CASCADE"}) {
				t.Error("precision companion foreign key/cascade differs")
			}
			if indexes := queryStrings(t, s.db, `SELECT name FROM pragma_index_list('relay_off_prompt_times')`); len(indexes) != 0 {
				t.Errorf("precision companion has redundant indexes: %v", indexes)
			}
			if got := offTimeIDs(t, s); !slices.Equal(got, []string{fmt.Sprint(a.id), fmt.Sprint(b.id)}) {
				t.Errorf("precision companion rows = %v; want both source IDs", got)
			}
			for _, key := range []string{"table relay_off_prompts", "fk relay_off_prompts", "index relay_off_prompts_instance_id", "table relay_off_prompt_times", "fk relay_off_prompt_times"} {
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

const relayOffBaseCommit = "3b44581efc0775ae140d7390a4e8372ce9096d6f"

// relayOffHistoricalCall reuses the JSON subprocess protocol with real pre-fix
// production code. A bounded one-shot process closes its store before returning.
func relayOffHistoricalCall(t *testing.T, binary, path, op string, at time.Time) json.RawMessage {
	t.Helper()
	body, err := json.Marshal(map[string]any{"op": "relay-off-" + op, "params": map[string]any{"ID": relayID, "At": at}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "-test.run=^TestMixedVersionStoreDriver$")
	cmd.Env = append(os.Environ(), "AD_MIXED_STORE_PATH="+path)
	cmd.Stdin = bytes.NewReader(body)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("historical %s: %v\n%s", op, err, output)
	}
	dec := json.NewDecoder(bytes.NewReader(output))
	var hello struct {
		Ready  bool
		Commit string
	}
	if err := dec.Decode(&hello); err != nil || !hello.Ready || hello.Commit != relayOffBaseCommit {
		t.Fatalf("historical handshake = %+v, %v; want %s", hello, err, relayOffBaseCommit)
	}
	var reply struct {
		Result json.RawMessage
		Error  string
	}
	if err := dec.Decode(&reply); err != nil || reply.Error != "" || len(reply.Result) == 0 {
		t.Fatalf("historical %s = %+v, %v\n%s", op, reply, err, output)
	}
	t.Logf("historical %s commit=%s result=%s", op, hello.Commit, reply.Result)
	return reply.Result
}

// b.n2z: actual old/new v21 binaries share a store in both directions. The
// baseline gets only test protocol overlays, never the new production writer.
func TestRelayOffStoreMixedVersion(t *testing.T) {
	binary := historicalStoreDriver(t, "AD_RELAY_OFF_BASE_DRIVER", relayOffBaseCommit,
		"busy_send_mixed_version_test.go", "relay_off_mixed_driver_test.go")
	for _, operation := range []string{"legacy", "legacy-after-modern", "proof", "terminal", "relaunch"} {
		t.Run(operation, func(t *testing.T) {
			s, path := newRelayRow(t, "off", StateWorking)
			shape := schemaShape(t, s.db)
			meta := queryStrings(t, s.db, `SELECT key || '=' || value FROM store_meta ORDER BY key`)
			version := queryStrings(t, s.db, `PRAGMA user_version`)
			if !slices.Equal(version, []string{"21"}) {
				t.Fatalf("mixed-version base = %v; want frozen v21", version)
			}
			if operation == "legacy-after-modern" {
				recordOff(t, s, relayID, "")
				if n, err := s.ProveRelayOffPromptsGone(relayID, agentGate("Stop", ""), turnEndProof()); err != nil || n != 1 {
					t.Fatalf("modern warm-up proof = %d, %v; want 1", n, err)
				}
				wantOffRecords(t, s, relayID)
			}
			if strings.HasPrefix(operation, "legacy") {
				id := relayOffHistoricalCall(t, binary, path, "record", time.Time{})
				records := offRecords(t, s, relayID)
				if len(records) != 1 || string(id) != fmt.Sprint(records[0].id) || len(offTimeIDs(t, s)) != 0 {
					t.Fatalf("old insert = %s, prompts=%+v, times=%v; want one legacy row", id, records, offTimeIDs(t, s))
				}
				for _, offset := range []time.Duration{200 * time.Millisecond, time.Second} {
					want := int64(0)
					if offset == time.Second {
						want = 1
					}
					p := RequestProof{How: ProvenGoneTurnEnd, RecordedBefore: records[0].created.Add(offset)}
					if n, err := s.ProveRelayOffPromptsGone(relayID, agentGate("Stop", ""), p); err != nil || n != want {
						t.Fatalf("new proof of old insert at +%v = %d, %v; want %d", offset, n, err, want)
					}
					if want == 0 {
						wantOffRecords(t, s, relayID, records...)
					} else {
						wantOffRecords(t, s, relayID)
					}
				}
			} else {
				r := recordOff(t, s, relayID, "")
				if ids := offTimeIDs(t, s); !slices.Equal(ids, []string{fmt.Sprint(r.id)}) {
					t.Fatalf("new insert has no exact companion: %v", ids)
				}
				if operation == "proof" {
					if got := relayOffHistoricalCall(t, binary, path, operation, r.created.Add(200*time.Millisecond)); string(got) != "0" {
						t.Fatalf("old same-second proof = %s; want 0", got)
					}
					wantOffRecords(t, s, relayID, r)
				}
				got := relayOffHistoricalCall(t, binary, path, operation, r.created.Add(2*time.Second))
				switch operation {
				case "proof":
					if string(got) != "1" {
						t.Fatalf("old proof deleted %s; want 1", got)
					}
					wantOffRecords(t, s, relayID)
				case "terminal":
					if string(got) != "true" || mustGetSpawn(t, s, relayID).State != StateEnded {
						t.Fatalf("old terminal did not apply: %s", got)
					}
					wantOffRecords(t, s, relayID)
				case "relaunch":
					records := offRecords(t, s, relayID)
					if len(records) != 1 || records[0].id <= r.id || records[0].launch == r.launch || string(got) != fmt.Sprint(records[0].id) {
						t.Fatalf("old relaunch cleanup = %s, %+v; want a new launch's sole record", got, records)
					}
					wantOffRecords(t, s, relayID, records...)
				}
				if ids := offTimeIDs(t, s); len(ids) != 0 {
					t.Errorf("old %s left companion rows: %v", operation, ids)
				}
			}
			after := schemaShape(t, s.db)
			for _, key := range []string{"table relay_off_prompts", "fk relay_off_prompts", "index relay_off_prompts_instance_id", "table relay_off_prompt_times", "fk relay_off_prompt_times"} {
				delete(after, key)
			}
			if !reflect.DeepEqual(shape, after) || !slices.Equal(meta, queryStrings(t, s.db, `SELECT key || '=' || value FROM store_meta ORDER BY key`)) ||
				!slices.Equal(version, queryStrings(t, s.db, `PRAGMA user_version`)) {
				t.Error("old/new pairing changed permanent core schema, metadata or version")
			}
		})
	}
}
