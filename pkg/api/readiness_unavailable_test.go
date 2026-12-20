package api_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/spawn"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

func TestReadinessUnavailableSurfaces(t *testing.T) {
	t.Parallel()
	db := filepath.Join(t.TempDir(), "state.db")
	cases, err := apitest.SeedReadinessSurface(db, os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := apitest.RemoveReadinessSurfaceFiles(db, cases); err != nil {
			t.Error(err)
		}
	})
	c, err := api.New(api.Options{StorePath: db, ConfigPath: filepath.Join(t.TempDir(), "absent")})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	now := time.Now()
	api.SetClockForTest(c, func() time.Time { return now })
	var ids []string
	for _, tc := range cases {
		ids = append([]string{tc.ID}, ids...)
		status, err := c.Status(tc.ID)
		if err != nil {
			t.Fatal(err)
		}
		get, err := c.Get(tc.ID)
		if err != nil {
			t.Fatal(err)
		}
		assertUnavailable(t, status, tc.State, tc.Reason)
		assertUnavailable(t, get, tc.State, tc.Reason)
	}
	batch, err := c.GetMany(append(ids, "missing-readiness"))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(batch.NotFound, []string{"missing-readiness"}) || len(batch.Spawns) != len(ids) {
		t.Fatalf("batch membership differs (spawns=%d missing=%d)", len(batch.Spawns), len(batch.NotFound))
	}
	for i, id := range ids {
		get, err := c.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		if batch.Spawns[i].InstanceID != id || !reflect.DeepEqual(batch.Spawns[i], get) {
			t.Fatalf("get-many differs from get at %d", i)
		}
	}
	list, err := c.List(api.ListParams{})
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Spawns) != len(cases) {
		t.Fatalf("list count = %d", len(list.Spawns))
	}
	for _, row := range list.Spawns {
		for _, tc := range cases {
			if row.InstanceID == tc.ID {
				// List keeps its state check; diagnostics come from the Full Row.
				assertUnavailable(t, row, tc.State, "")
				full, err := c.Get(row.InstanceID)
				if err != nil {
					t.Fatal(err)
				}
				assertUnavailable(t, full, tc.State, tc.Reason)
			}
		}
	}
}

func assertUnavailable(t *testing.T, value any, state, reason string) {
	t.Helper()
	var obj map[string]json.RawMessage
	if err := json.Unmarshal([]byte(jsonOf(t, value)), &obj); err != nil {
		t.Fatal(err)
	}
	want := ""
	if reason != "" {
		want = `"` + reason + `"`
	}
	if string(obj["readiness_unavailable"]) != want || string(obj["state"]) != `"`+state+`"` {
		t.Fatal("readiness/state projection differs (values withheld)")
	}
}

// b.xdb/TR1-1: witness a nonempty reason before applying each exclusion.
func TestReadinessUnavailableOmissions(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"mismatch", "failed", "unavailable", "resume-goal", "watched", "resume-watched", "waiting", "working", "ask_user", "check_permission", "ended", "missing", "claude", "cursor", "droid", "no-token", "legacy-resume", "old-token", "other-store", "malformed", "settling"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newKillEnv(t)
			opts := []apitest.SpawnOption{}
			state := "pending"
			switch name {
			case "waiting", "working", "ask_user", "check_permission", "ended", "missing":
				state = name
			case "settling":
				state = "waiting"
			}
			resumed := name == "resume-goal" || name == "resume-watched" || name == "legacy-resume" || name == "old-token" || name == "waiting" || name == "settling"
			if resumed {
				opts = append(opts, apitest.WithSessionHistory(apitest.SessionHistorySeed{SessionID: "prior"}))
			}
			spec := readinessSpec(e, opts...)
			spec.CWD = t.TempDir()
			if resumed {
				spec.SessionID = "resumed-session"
			}
			if name == "no-token" {
				spec.NoSession = true
			}
			r := e.seedRow(t, spec)
			dir := ""
			if name != "legacy-resume" {
				var err error
				mode := "unavailable"
				if name == "mismatch" || name == "failed" || name == "unavailable" || name == "watched" || name == "resume-watched" {
					mode = name
				} else if name == "resume-goal" || name == "waiting" || name == "settling" {
					mode = "resume-goal"
				}
				dir, err = apitest.PrepareCodexReadiness(e.dbPath, r.ID, mode)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.RemoveAll(dir) })
			}
			if dir != "" {
				record, found, err := spawn.ReadCodexReadinessRecord(r.StoreID, r.Token)
				watched := name == "mismatch" || name == "failed" || name == "watched" || name == "resume-watched"
				if err != nil || !found || record.Watched != watched || (record.Reason == "") != watched {
					t.Fatalf("readiness precondition differs (watched=%t error type %T)", watched, err)
				}
				if !watched {
					// This real public read precedes state/agent/token/path changes.
					baseline, err := api.Get(e.reads(), api.RelayView{Procs: e.pc, Now: e.clock.Now}, r.ID)
					if err != nil {
						t.Fatalf("read readiness witness (%T)", err)
					}
					assertUnavailable(t, baseline, "pending", record.Reason)
				}
			}
			if err := apitest.ExcludeReadinessRow(e.dbPath, r.ID, name, e.clock.Now().UnixMilli()); err != nil {
				t.Fatalf("apply readiness exclusion (%T)", err)
			}
			switch name {
			case "old-token", "other-store":
				newDir, err := spawn.LaunchDirectory(r.StoreID, r.Token+"old")
				if name == "other-store" {
					newDir, err = spawn.LaunchDirectory(r.StoreID+"other", r.Token)
				}
				if err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(filepath.Dir(newDir), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(dir, newDir); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.RemoveAll(newDir) })
			case "malformed":
				if err := os.WriteFile(filepath.Join(dir, "codex-readiness.json"), []byte("{"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			c, _ := e.client(t)
			if name == "settling" {
				c, _ = e.configClient(t, apitest.SettleOnConfig)
			}
			before := readinessRow(t, e, r.ID)
			for _, v := range readinessVerbs() {
				_, got := v.read(t, c, r.ID)
				reported := state
				if name == "settling" {
					reported = "pending"
				}
				reason := ""
				// b.xdb: these resolved executables are watched without a reason.
				if name == "resume-goal" {
					reason = "resume_goal"
				} else if name == "unavailable" {
					reason = "executable_unavailable"
				}
				assertUnavailable(t, got, reported, reason)
			}
			after := readinessRow(t, e, r.ID)
			if after.State != before.State || after.RowVersion != before.RowVersion || after.Identity != before.Identity {
				t.Fatal("projection changed state, version or launch identity")
			}
			assertReadinessNoInput(t, e)
		})
	}
}

func TestReadinessUnavailableNarrowStatus(t *testing.T) {
	t.Parallel()
	got, err := api.Status(stateOnlyStore{state: "pending"}, api.RelayView{}, "narrow")
	if err != nil {
		t.Fatal(err)
	}
	assertUnavailable(t, got, "pending", "")
}
