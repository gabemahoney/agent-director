package runner

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
	"github.com/gabemahoney/agent-director/test/claude-live/internal/bindingfix"
)

// b.e37: FreshStore must freshly verify retained exits before moving the store.
func TestCodexReadinessFreshStoreAndNoRecorder(t *testing.T) {
	kit := lifecycleKit(t)
	k := readJSON[Kit](t, filepath.Join(kit, "kit.json"))
	livePID, liveStart, _ := bindingfix.Child(t)
	exitedPID, exitedStart, stop := bindingfix.Child(t)
	stop()
	evidence := func(pid int, start string) string {
		return fmt.Sprintf(`{"v":"exited","pid":%d,"start":%q,"reason":"private-reason-canary","token":"private-token-canary"}`, pid, start)
	}
	valid := evidence(exitedPID, exitedStart)
	newRunner := func(t *testing.T) *Run {
		t.Helper()
		r := scopedRunner(t, t.TempDir(), kit, "fresh-store")
		r.Manifest.ProviderVersion = "synthetic provider"
		r.Manifest.Candidate = k.BaseCommit + "/" + k.SnapshotTree
		return r
	}
	seed := func(t *testing.T, r *Run, state string, raw any, opts ...apitest.SpawnOption) (string, Owned) {
		t.Helper()
		// Distinct canaries expose accidental use of either row or pane start.
		options := []apitest.SpawnOption{apitest.WithAgent(store.AgentCodex), apitest.WithProcStarttime("row-start-canary"),
			apitest.WithLaunchIdentity(store.LaunchIdentity{Socket: r.Socket, PaneID: "%1", PanePID: livePID, PaneStarttime: "pane-start-canary"})}
		options = append(options, opts...)
		path, o := seedRunner(t, r, state, false, options...)
		editRetainedInstallStore(t, path, "UPDATE spawns SET process_evidence=? WHERE instance_id=?", raw, o.InstanceID)
		return path, o
	}
	noProbe := func(int, string) (bool, error) {
		t.Error("recorded-exit probe ran on an ineligible row")
		return false, errors.New("unexpected recorded-exit probe")
	}

	for _, mode := range []string{"unknown", "live", "uncheckable", "exited", "old-schema-unknown", "old-schema-exited", "live-state"} {
		t.Run(mode, func(t *testing.T) {
			r := newRunner(t)
			state, raw := "ended", valid
			want := "old process exit not proven"
			var opts []apitest.SpawnOption
			switch mode {
			case "unknown", "old-schema-unknown":
				raw = ""
			case "live":
				opts = []apitest.SpawnOption{apitest.WithPID(livePID), apitest.WithProcStarttime(liveStart)}
			case "uncheckable":
				opts = []apitest.SpawnOption{apitest.WithPID(livePID), apitest.WithProcStarttime("")}
			case "exited", "old-schema-exited":
				opts = []apitest.SpawnOption{apitest.WithPID(exitedPID), apitest.WithProcStarttime(exitedStart)}
				raw, want = "malformed evidence must be ignored", ""
			case "live-state":
				state, want = "waiting", "old agent still live; operator must stop it"
			}
			dbPath, o := seed(t, r, state, raw, opts...)
			if mode == "old-schema-unknown" || mode == "old-schema-exited" {
				// Exercise column absence without copying a historical schema.
				editRetainedInstallStore(t, dbPath, "ALTER TABLE spawns DROP COLUMN process_evidence")
				editRetainedInstallStore(t, dbPath, "PRAGMA user_version=18")
			}
			if mode == "unknown" {
				want = "retained row " + o.InstanceID + " has no process exit evidence"
			}
			if mode == "old-schema-unknown" {
				want = "retained row " + o.InstanceID + " has no process exit evidence column"
			}
			err := checkFreshStoreInstall(t, r, dbPath, noProbe, want == "", 0)
			if want != "" && (err == nil || err.Error() != want) {
				t.Fatalf("install error = %v, want %q", err, want)
			}
		})
	}

	for _, tc := range []struct {
		name, state string
		useDefault  bool
	}{
		{"recorded-ended", "ended", false},
		{"recorded-missing", "missing", false},
		{"recorded-default-probe", "missing", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRunner(t)
			dbPath, o := seed(t, r, tc.state, valid)
			calls := 0
			probe := func(pid int, start string) (bool, error) {
				calls++
				if pid != exitedPID || start != exitedStart {
					t.Fatalf("probed (%d, %q), want recorded (%d, %q)", pid, start, exitedPID, exitedStart)
				}
				return ProcessGone(pid, start)
			}
			wantCalls := 1
			if tc.useDefault {
				probe, wantCalls = nil, 0
			}
			checkFreshStoreInstall(t, r, dbPath, probe, true, 1)
			if calls != wantCalls {
				t.Fatalf("probe calls = %d, want %d", calls, wantCalls)
			}
			checkRetainedExitProof(t, r, o.InstanceID, exitedPID, exitedStart)
		})
	}

	for _, tc := range []struct {
		name, want string
		values     []any
	}{
		{"absent", "has no process exit evidence", []any{nil, "", " \n\t", "null"}},
		{"object", "has invalid process exit evidence JSON object", []any{"{", "[]", `"exited"`, "true", "1"}},
		{"verdict", "does not record an exited process", []any{`{}`, `{"v":null}`, `{"v":1}`, `{"v":"running"}`}},
		{"pid", "has no positive integer process exit pid", []any{
			`{"v":"exited"}`, `{"v":"exited","pid":null}`, `{"v":"exited","pid":"1"}`,
			`{"v":"exited","pid":0}`, `{"v":"exited","pid":-1}`, `{"v":"exited","pid":1.5}`,
		}},
		{"start", "has no non-empty process exit start time", []any{
			`{"v":"exited","pid":1}`, `{"v":"exited","pid":1,"start":null}`,
			`{"v":"exited","pid":1,"start":1}`, `{"v":"exited","pid":1,"start":""}`,
		}},
	} {
		for i, raw := range tc.values {
			t.Run(fmt.Sprintf("recorded-%s/%d", tc.name, i), func(t *testing.T) {
				r := newRunner(t)
				dbPath, o := seed(t, r, "missing", raw)
				err := checkFreshStoreInstall(t, r, dbPath, noProbe, false, 0)
				want := "retained row " + o.InstanceID + " " + tc.want
				if err == nil || err.Error() != want {
					t.Fatalf("install error = %v, want %q", err, want)
				}
			})
		}
	}

	for _, mode := range []string{"live", "error", "gone-with-error", "not-gone"} {
		t.Run("recorded-probe/"+mode, func(t *testing.T) {
			r := newRunner(t)
			raw := valid
			calls := 0
			probe := func(pid int, start string) (bool, error) {
				calls++
				if pid != exitedPID || start != exitedStart {
					t.Fatalf("probed (%d, %q), want recorded (%d, %q)", pid, start, exitedPID, exitedStart)
				}
				if mode == "not-gone" {
					return false, nil
				}
				return mode == "gone-with-error", errors.New("probe-error-private-canary")
			}
			wantCalls, suffix := 1, "recorded process exit check failed"
			if mode == "live" {
				raw, probe, wantCalls = evidence(livePID, liveStart), nil, 0
			}
			if mode == "live" || mode == "not-gone" {
				suffix = "recorded process exit not confirmed"
			}
			dbPath, o := seed(t, r, "missing", raw)
			err := checkFreshStoreInstall(t, r, dbPath, probe, false, 0)
			want := "retained row " + o.InstanceID + " " + suffix
			if err == nil || err.Error() != want || calls != wantCalls {
				t.Fatalf("install error = %v, calls = %d; want %q, %d", err, calls, want, wantCalls)
			}
		})
	}

	t.Run("recorded-proof-write-failure", func(t *testing.T) {
		r := newRunner(t)
		dbPath, o := seed(t, r, "ended", valid)
		target := t.TempDir()
		canary := filepath.Join(target, "canary")
		putFixture(t, canary, []byte("unchanged"))
		if err := os.Symlink(target, filepath.Join(r.Evidence.Root, "raw")); err != nil {
			t.Fatal(err)
		}
		err := checkFreshStoreInstall(t, r, dbPath, nil, false, 0)
		want := "retained row " + o.InstanceID + " exit proof evidence could not be recorded: symlink in evidence reference"
		if err == nil || err.Error() != want {
			t.Fatalf("install error = %v, want %q", err, want)
		}
		if string(readFixture(t, canary)) != "unchanged" {
			t.Fatal("failed proof write changed symlink target")
		}
	})

	t.Run("recorded-partial-proof", func(t *testing.T) {
		r := newRunner(t)
		otherPID, otherStart, stopOther := bindingfix.Child(t)
		stopOther()
		dbPath, first := seed(t, r, "ended", valid)
		_, second := seed(t, r, "missing", evidence(otherPID, otherStart))
		owners := map[int]string{exitedPID: first.InstanceID, otherPID: second.InstanceID}
		starts := map[int]string{exitedPID: exitedStart, otherPID: otherStart}
		var calls []int
		var proofBefore []byte
		proofPath := filepath.Join(r.Evidence.Root, "raw/retained-exit-001.json")
		// Refuse the second probe regardless of SQLite's unspecified row order.
		probe := func(pid int, start string) (bool, error) {
			if owners[pid] == "" || starts[pid] != start {
				t.Fatalf("unexpected retained identity (%d, %q)", pid, start)
			}
			calls = append(calls, pid)
			if len(calls) == 1 {
				return ProcessGone(pid, start)
			}
			checkRetainedExitProof(t, r, owners[calls[0]], calls[0], starts[calls[0]])
			proofBefore = readFixture(t, proofPath)
			return false, nil
		}
		err := checkFreshStoreInstall(t, r, dbPath, probe, false, 1)
		if len(calls) != 2 || calls[0] == calls[1] {
			t.Fatalf("probe identities = %v, want both retained processes once", calls)
		}
		want := "retained row " + owners[calls[1]] + " recorded process exit not confirmed"
		if err == nil || err.Error() != want {
			t.Fatalf("install error = %v, want %q", err, want)
		}
		if !bytes.Equal(proofBefore, readFixture(t, proofPath)) {
			t.Fatal("later refusal changed the first accepted proof")
		}
	})
}

// apitest seeds the row; raw edits supply malformed evidence and column absence
// that its options cannot express. Close before snapshotting the retained bytes.
func editRetainedInstallStore(t *testing.T, path, query string, args ...any) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, execErr := db.Exec(query, args...)
	if err := errors.Join(execErr, db.Close()); err != nil {
		t.Fatal(err)
	}
}

// Keep the existing real backup path, stopping only at the installer boundary.
func checkFreshStoreInstall(t *testing.T, r *Run, dbPath string, probe func(int, string) (bool, error), wantInstall bool, wantProofs int) error {
	t.Helper()
	initial := readFixture(t, dbPath)
	settings := filepath.Join(r.Home, ".claude/settings.json")
	putFixture(t, settings, []byte("{\"synthetic\":true}\n"))
	backup := filepath.Join(r.scopeRoot(), "backup")
	var commands []string
	entered := false
	stopInstall := errors.New("stop at installer boundary")
	r.Commands.Execute = func(ctx context.Context, argv, env []string, out, errout io.Writer) (int, error) {
		commands = append(commands, argv[0])
		if !wantInstall {
			t.Error("refused setup attempted command: " + argv[0])
			return -1, errors.New("unexpected setup operation")
		}
		if argv[0] == "bash" {
			entered = true
			if _, err := os.Stat(dbPath); !os.IsNotExist(err) {
				t.Error("fresh-store installer still sees retained store")
			}
			if !bytes.Equal(initial, readFixture(t, filepath.Join(backup, "original-store/state.db"))) {
				t.Error("retained store changed while moving it")
			}
			return 1, stopInstall
		}
		if argv[0] != "cp" && argv[0] != "sqlite3" {
			return -1, errors.New("unexpected setup operation")
		}
		return Exec(ctx, argv, env, out, errout)
	}
	err := r.InstallWithOptions(context.Background(), backup, InstallOptions{Maintenance: true, FreshStore: true, NoRecorder: true, recordedExitProbe: probe})
	if wantInstall {
		if !entered || !errors.Is(err, stopInstall) {
			t.Fatalf("verified exit did not reach installer: %v; commands = %v", err, commands)
		}
	} else {
		if err == nil || len(commands) != 0 {
			t.Fatalf("refused setup: error = %v, commands = %v", err, commands)
		}
		if !bytes.Equal(initial, readFixture(t, dbPath)) {
			t.Fatal("refused install changed store")
		}
		for _, path := range []string{backup, filepath.Join(r.Evidence.Root, "raw/backup.json")} {
			if _, err := os.Lstat(path); !os.IsNotExist(err) {
				t.Fatalf("refused setup created %s: %v", path, err)
			}
		}
	}
	if r.Settings != nil || r.Manifest.RecordingHook.Installed {
		t.Error("NoRecorder installed a Claude hook")
	}
	if string(readFixture(t, settings)) != "{\"synthetic\":true}\n" {
		t.Fatal("NoRecorder changed unrelated settings")
	}
	proofs, globErr := filepath.Glob(filepath.Join(r.Evidence.Root, "raw/retained-exit-*.json"))
	if globErr != nil || len(proofs) != wantProofs {
		t.Fatalf("retained proofs = %v, error = %v; want %d", proofs, globErr, wantProofs)
	}
	return err
}

func checkRetainedExitProof(t *testing.T, r *Run, id string, pid int, start string) {
	t.Helper()
	got := readJSON[map[string]any](t, filepath.Join(r.Evidence.Root, "raw/retained-exit-001.json"))
	want := map[string]any{"instance_id": id, "pid": float64(pid), "start": start, "gone": true}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("retained proof = %#v, want exactly the four fields %#v", got, want)
	}
}
