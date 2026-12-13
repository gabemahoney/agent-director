package installsh_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// b.oxn SR-11.11: the latest released pre-Notes store is made by that
// release's own SeedSpawn, never by editing the candidate schema/version.
func TestNotesUpgradePreservesReleasedRows(t *testing.T) {
	const tag = "v0.18.8"
	const commit = "f2c9ce525e3c37e41e4884818354ffe8e793c8fb"
	r, err := releaseBuildOf(tag)
	if err != nil {
		t.Fatalf("required pre-Notes baseline %s is unavailable: %v", tag, err)
	}
	if r.Commit != commit {
		t.Fatalf("%s commit=%s; want %s", tag, r.Commit, commit)
	}
	t.Logf("pre-Notes baseline %s %s", tag, commit)
	h := newMoveHome(t)
	old := h.InstallRelease(r)
	db := filepath.Join(h.New, "state.db")
	// Reuse the genuine-release extraction and shared binary builder. This
	// tiny driver calls its canonical seeder and has no Notes code or DDL.
	seedSource := filepath.Join(t.TempDir(), "seed.go")
	source := `package main
import("os"; "github.com/gabemahoney/agent-director/pkg/api/apitest")
func main(){for _,agent:=range []string{"claude","codex","cursor","droid","opencode"}{
_,err:=apitest.SeedSpawn(os.Args[1],"released-"+agent,"ended",os.Args[2],"off","",false,
apitest.WithAgent(agent),apitest.WithRawLabels("{\"upgrade\":\"notes\",\"kept\":\"雪\"}"))
if err!=nil{panic(err)}
}}
`
	if err := os.WriteFile(seedSource, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	helper, err := moveBuildBinary(filepath.Dir(filepath.Dir(r.Pair.Main)), filepath.Join(t.TempDir(), "release-seed"), "", seedSource)
	if err != nil {
		t.Fatal(err)
	}
	if got := h.Run(helper, db, h.Cwd); got.Code != 0 {
		t.Fatalf("baseline seeding: %+v", got)
	}
	if got := h.Sqlite(db, "SELECT count(*) FROM sqlite_master WHERE name='notes';", "-readonly"); got != "0\n" {
		t.Fatal("baseline unexpectedly has Notes")
	}
	read := func(bin string, args ...string) []byte {
		got := h.Run(bin, args...)
		if got.Code != 0 || got.Stderr != "" {
			t.Fatalf("%v: %+v", args, got)
		}
		return []byte(got.Stdout)
	}
	agents := []string{"claude", "codex", "cursor", "droid", "opencode"}
	ids := []string{}
	before := map[string]map[string]json.RawMessage{}
	for _, agent := range agents {
		id := "released-" + agent
		ids = append(ids, id)
		var row map[string]json.RawMessage
		if err := json.Unmarshal(read(old, "get", "--instance-id", id), &row); err != nil {
			t.Fatal(err)
		}
		if _, ok := row["notes"]; ok {
			t.Fatal("baseline already exposes Notes")
		}
		before[id] = row
	}
	h.authorizeJournalMigration()
	moveMustInstall(t, h)
	candidate := filepath.Join(h.New, "bin", "agent-director")
	// The installer owns all required migration authorization and opens.
	var many struct {
		Spawns   []map[string]json.RawMessage `json:"spawns"`
		NotFound []string                     `json:"not_found"`
	}
	if err := json.Unmarshal(read(candidate, append([]string{"get-many"}, ids...)...), &many); err != nil {
		t.Fatal(err)
	}
	if len(many.Spawns) != len(ids) || many.NotFound == nil || len(many.NotFound) != 0 {
		t.Fatalf("migrated batch=%+v", many)
	}
	for i, id := range ids {
		var one map[string]json.RawMessage
		if err := json.Unmarshal(read(candidate, "get", "--instance-id", id), &one); err != nil {
			t.Fatal(err)
		}
		for _, row := range []map[string]json.RawMessage{one, many.Spawns[i]} {
			if string(row["notes"]) != "\"\"" {
				t.Fatalf("%s migrated Notes=%s; want empty string", id, row["notes"])
			}
			// Probe confirmations/liveness can be refreshed by a read. These are the
			// retained identity, lifecycle, launch, session and label values.
			for _, key := range []string{"instance_id", "parent_id", "state", "family_state", "cwd", "agent", "tmux_session_name", "agent_args",
				"relay_mode", "jsonl_path", "session_id", "labels", "started_at", "last_seen_at", "ended_at"} {
				if !reflect.DeepEqual(row[key], before[id][key]) {
					t.Errorf("%s %s changed: %s -> %s", id, key, before[id][key], row[key])
				}
			}
		}
	}
	var listed struct {
		Spawns []struct {
			ID string `json:"instance_id"`
		} `json:"spawns"`
	}
	if err := json.Unmarshal(read(candidate, "list", "--label", "upgrade=notes"), &listed); err != nil {
		t.Fatal(err)
	}
	selected := []string{}
	for _, row := range listed.Spawns {
		selected = append(selected, row.ID)
	}
	slices.Sort(selected)
	slices.Sort(ids)
	if !slices.Equal(selected, ids) {
		t.Fatalf("migrated label selection=%v; want %v", selected, ids)
	}
	// E2 changes the actual released rows, not new rows in a migrated schema.
	c, err := api.New(api.Options{StorePath: db, ConfigPath: filepath.Join(h.New, "config.toml")})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for _, id := range ids {
		for _, text := range []string{"changed migrated Notes\n雪", ""} {
			got, err := c.SetNotes(api.SetNotesParams{InstanceID: id, Notes: &text})
			if err != nil || got != (api.SetNotesResult{InstanceID: id}) {
				t.Fatalf("migrated SetNotes(%s) = %+v, %v", id, got, err)
			}
			one, err := c.Get(id)
			if err != nil || one.Notes == nil || *one.Notes != text {
				t.Fatalf("migrated Get(%s) did not show changed Notes: %v", id, err)
			}
			batch, err := c.GetMany([]string{id})
			if err != nil || len(batch.Spawns) != 1 || len(batch.NotFound) != 0 || batch.Spawns[0].Notes == nil || *batch.Spawns[0].Notes != text {
				t.Fatalf("migrated GetMany(%s) did not show changed Notes: %v", id, err)
			}
		}
	}
	// The migrated store accepts production Notes input on every retained kind;
	// no public spawn Notes parameter or raw Notes seeding is involved.
	for _, agent := range agents {
		id := "candidate-" + agent
		if _, err := apitest.SeedSpawn(db, id, "missing", h.Cwd, "off", "", false, apitest.WithAgent(agent), apitest.WithNotes("post-upgrade\n雪")); err != nil {
			t.Fatal(err)
		}
		apitest.CheckNotesRead(t, read(candidate, "get", "--instance-id", id), id, "post-upgrade\n雪")
		var batch struct {
			Spawns []json.RawMessage `json:"spawns"`
		}
		if err := json.Unmarshal(read(candidate, "get-many", id), &batch); err != nil || len(batch.Spawns) != 1 {
			t.Fatalf("post-upgrade batch: %+v / %v", batch, err)
		}
		apitest.CheckNotesRead(t, batch.Spawns[0], id, "post-upgrade\n雪")
	}
}
