package runner

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/internal/installversion"
	"github.com/gabemahoney/agent-director/internal/layout"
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
		putFixture(t, filepath.Join(r.Evidence.Root, "raw/.keep"), nil)
		if err := os.Symlink(target, filepath.Join(r.Evidence.Root, "raw/retained-exit-001.json")); err != nil {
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
type freshStoreInstallControl struct {
	preflight bool
	facts     func(context.Context, []string, []string, io.Writer, io.Writer) (int, error)
}

func checkFreshStoreInstall(t *testing.T, r *Run, dbPath string, probe func(int, string) (bool, error), wantInstall bool, wantProofs int, controls ...freshStoreInstallControl) error {
	t.Helper()
	var control freshStoreInstallControl
	if len(controls) > 0 {
		control = controls[0]
	}
	initial := readFixture(t, dbPath)
	settings := filepath.Join(r.Home, ".claude/settings.json")
	putFixture(t, settings, []byte("{\"synthetic\":true}\n"))
	backup := filepath.Join(r.scopeRoot(), "backup")
	var commands []string
	entered := false
	stopInstall := errors.New("stop at installer boundary")
	r.Commands.Execute = func(ctx context.Context, argv, env []string, out, errout io.Writer) (int, error) {
		if reflect.DeepEqual(argv, []string{filepath.Join(r.Kit, "payload/agent-director-linux-"+runtime.GOARCH), installversion.RuntimeFactsArgument}) ||
			reflect.DeepEqual(argv, []string{filepath.Join(r.Kit, "payload/agent-director-admin-linux-"+runtime.GOARCH), "version-facts"}) {
			if control.facts != nil {
				return control.facts(ctx, argv, env, out, errout)
			}
			return Exec(ctx, argv, env, out, errout)
		}
		commands = append(commands, argv[0])
		if !wantInstall && !control.preflight {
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
	} else if !control.preflight {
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
	// The write-failure control deliberately leaves an unaccepted symlink.
	var regularProofs []string
	for _, path := range proofs {
		if st, err := os.Lstat(path); err == nil && st.Mode().IsRegular() {
			regularProofs = append(regularProofs, path)
		}
	}
	proofs = regularProofs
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

// b.e37 F-setup-order: incompatible setup must refuse before SQLite can touch
// the retained recovery set, while compatible cores still reach install.sh.
func TestCodexReadinessInstallAnchorPreflight(t *testing.T) {
	kit := lifecycleKit(t)
	k, err := VerifyKit(kit)
	if err != nil {
		t.Fatal(err)
	}
	var output, stderr bytes.Buffer
	if code, err := Exec(context.Background(), []string{filepath.Join(kit, "payload/agent-director-linux-"+runtime.GOARCH), installversion.RuntimeFactsArgument}, nil, &output, &stderr); code != 0 || err != nil {
		t.Fatalf("kit facts: code=%d error=%v stderr=%s", code, err, &stderr)
	}
	var facts installversion.Facts
	if err := json.Unmarshal(output.Bytes(), &facts); err != nil {
		t.Fatal(err)
	}
	if err := facts.Validate(); err != nil || facts.Version != k.Version || facts.Commit != k.CommitStamp {
		t.Fatalf("invalid stamped kit facts: %+v, %v", facts, err)
	}
	pid, start, stop := bindingfix.Child(t)
	stop()
	for _, tc := range []struct {
		name, anchor, fault, reason string
		malformedDB                 bool
	}{
		{name: "core-version", anchor: "version", reason: "core_mismatch"},
		{name: "core-digest", anchor: "digest", reason: "core_mismatch"},
		{name: "invalid-anchor", anchor: "invalid", reason: "anchor_invalid"},
		{name: "dangling-anchor", anchor: "dangling", reason: "anchor_invalid"},
		{name: "unreadable-anchor", anchor: "unreadable", reason: "anchor_invalid"},
		{name: "matching-independent-build", anchor: "match", reason: "anchor_match"},
		{name: "absent-anchor", anchor: "absent", reason: "anchor_absent"},
		{name: "core-version-before-sqlite", anchor: "version", reason: "core_mismatch", malformedDB: true},
		{name: "invalid-anchor-before-sqlite", anchor: "invalid", reason: "anchor_invalid", malformedDB: true},
		{name: "runtime-json", anchor: "match", fault: "runtime-json", reason: "runtime_facts_invalid"},
		{name: "admin-validation", anchor: "match", fault: "admin-invalid", reason: "admin_facts_invalid"},
		{name: "runtime-validation", anchor: "match", fault: "runtime-invalid", reason: "runtime_facts_invalid"},
		{name: "admin-json", anchor: "match", fault: "admin-json", reason: "admin_facts_invalid"},
		{name: "runtime-stamp", anchor: "match", fault: "runtime-stamp", reason: "runtime_facts_stamp_mismatch"},
		{name: "admin-stamp", anchor: "match", fault: "admin-stamp", reason: "admin_facts_stamp_mismatch"},
		{name: "pair-disagrees", anchor: "match", fault: "admin-pair", reason: "facts_pair_mismatch"},
		{name: "runtime-command", anchor: "match", fault: "runtime-command", reason: "runtime_facts_command_failed"},
		{name: "admin-command", anchor: "match", fault: "admin-command", reason: "admin_facts_command_failed"},
		{name: "required-evidence", anchor: "match", fault: "evidence"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := scopedRunner(t, t.TempDir(), kit, "anchor-preflight")
			r.Manifest.ProviderVersion = "synthetic provider"
			r.Manifest.Candidate = k.BaseCommit + "/" + k.SnapshotTree
			dbPath, _ := seedRunner(t, r, "ended", false, apitest.WithPID(pid), apitest.WithProcStarttime(start))
			cfg := filepath.Dir(dbPath)
			anchorPath := filepath.Join(cfg, layout.InstallContract)
			anchor := installversion.Contract{FormatVersion: installversion.FormatVersion, CoreVersion: facts.CoreVersion, CoreDeclarationsSHA256: facts.CoreDeclarationsSHA256}
			switch tc.anchor {
			case "version":
				anchor.CoreVersion += "-previous"
			case "digest":
				anchor.CoreDeclarationsSHA256 = Digest([]byte("previous core declarations"))
			}
			if tc.anchor != "absent" {
				b, err := json.Marshal(anchor)
				if err != nil {
					t.Fatal(err)
				}
				if tc.anchor == "invalid" {
					b = []byte(`{"format_version":1,"core_version":"invalid-anchor-canary"}`)
				}
				if tc.anchor == "dangling" {
					if err := os.Symlink(filepath.Join(t.TempDir(), "absent-target"), anchorPath); err != nil {
						t.Fatal(err)
					}
				} else {
					putFixture(t, anchorPath, b)
				}
			}
			putFixture(t, filepath.Join(cfg, "config.toml"), []byte("[launch]\n# private-config-canary\n"))
			settings := filepath.Join(r.Home, ".claude/settings.json")
			putFixture(t, settings, []byte("{\"synthetic\":true}\n"))
			pass := tc.reason == "anchor_match" || tc.reason == "anchor_absent"
			if tc.malformedDB {
				putFixture(t, dbPath, []byte("malformed-store-ordering-canary"))
			} else if !pass {
				// Keep a real WAL writer quiescent until byte comparison; closing
				// the last connection would checkpoint and delete WAL/SHM itself.
				db, err := sql.Open("sqlite", dbPath)
				if err != nil {
					t.Fatal(err)
				}
				db.SetMaxOpenConns(1)
				t.Cleanup(func() {
					if err := db.Close(); err != nil {
						t.Error(err)
					}
				})
				for _, query := range []string{"PRAGMA journal_mode=WAL", "PRAGMA wal_autocheckpoint=0", "UPDATE spawns SET state='missing'"} {
					if _, err := db.Exec(query); err != nil {
						t.Fatal(err)
					}
				}
				// A cold rollback journal can coexist with WAL mode; its zero
				// header does not request recovery from an unfinished transaction.
				putFixture(t, dbPath+"-journal", make([]byte, 512))
				for _, suffix := range []string{"-wal", "-shm", "-journal"} {
					readFixture(t, dbPath+suffix)
				}
			}
			backup := filepath.Join(r.scopeRoot(), "backup")
			paths := []string{dbPath, dbPath + "-wal", dbPath + "-shm", dbPath + "-journal", anchorPath, filepath.Join(cfg, "config.toml"), settings,
				backup, filepath.Join(backup, "original-store"), filepath.Join(r.Evidence.Root, "raw/backup.json")}
			before := snapshotInstallPaths(t, paths)
			if tc.anchor == "unreadable" {
				if err := os.Chmod(anchorPath, 0); err != nil {
					t.Fatal(err)
				}
				// The scheduler runs as sandbox. Verify a real permission denial,
				// rather than treating root's ability to read mode 000 as refusal.
				if _, err := os.ReadFile(anchorPath); !os.IsPermission(err) {
					t.Fatalf("unreadable-anchor requires isolated non-root permissions: %v", err)
				}
				t.Cleanup(func() { _ = os.Chmod(anchorPath, 0600) })
			}
			if tc.fault == "evidence" {
				putFixture(t, filepath.Join(r.Evidence.Root, "raw/install-anchor-preflight.json"), []byte("preexisting-evidence-canary"))
			}
			var probes []string
			control := freshStoreInstallControl{preflight: true, facts: func(ctx context.Context, argv, environment []string, out, errout io.Writer) (int, error) {
				label := "runtime"
				if argv[1] == "version-facts" {
					label = "admin"
				}
				probes = append(probes, label)
				if !strings.HasPrefix(tc.fault, label+"-") {
					return Exec(ctx, argv, environment, out, errout)
				}
				changed := facts
				switch strings.TrimPrefix(tc.fault, label+"-") {
				case "command":
					return 1, errors.New("synthetic facts unavailable")
				case "json":
					_, err := io.WriteString(out, "{")
					return 0, err
				case "invalid":
					changed.CoreDeclarationsSHA256 = "invalid"
				case "stamp":
					changed.Commit = "different-build-stamp"
				case "pair":
					changed.CoreVersion += "-different"
				}
				return 0, json.NewEncoder(out).Encode(changed)
			}}
			err := checkFreshStoreInstall(t, r, dbPath, nil, pass, 0, control)
			if tc.anchor == "unreadable" {
				st, statErr := os.Stat(anchorPath)
				if statErr != nil || st.Mode().Perm() != 0 {
					t.Fatalf("anchor permissions changed: %v, %v", st, statErr)
				}
				if err := os.Chmod(anchorPath, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.fault == "evidence" {
				if err == nil || !strings.Contains(err.Error(), "install anchor preflight evidence could not be recorded") {
					t.Fatalf("required preflight evidence refusal = %v", err)
				}
				if string(readFixture(t, filepath.Join(r.Evidence.Root, "raw/install-anchor-preflight.json"))) != "preexisting-evidence-canary" {
					t.Fatal("changed existing evidence")
				}
			} else {
				checkInstallAnchorReceipt(t, r, tc.reason, facts, anchor)
				if !pass && (err == nil || !strings.HasPrefix(err.Error(), "install anchor preflight")) {
					t.Fatalf("preflight refusal = %v, want attributable %s", err, tc.reason)
				}
			}
			wantProbes := []string{"runtime", "admin"}
			if strings.HasPrefix(tc.fault, "runtime-") {
				wantProbes = wantProbes[:1]
			}
			if !reflect.DeepEqual(probes, wantProbes) {
				t.Errorf("fact probes = %v, want %v", probes, wantProbes)
			}
			if !pass {
				for _, c := range r.Commands.rows {
					if c.Name != "install-anchor-runtime-facts" && c.Name != "install-anchor-admin-facts" {
						t.Errorf("preflight refusal attempted non-facts command %s", c.Name)
					}
				}
				after := snapshotInstallPaths(t, paths)
				for _, path := range paths {
					if before[path] != after[path] {
						t.Errorf("preflight refusal changed original path/bytes: %s", path)
					}
				}
			} else {
				// The installer stub never publishes an anchor. Absence must
				// remain absence and a matching contract must remain byte-identical.
				if got := snapshotInstallPaths(t, []string{anchorPath}); !reflect.DeepEqual(got[anchorPath], before[anchorPath]) {
					t.Fatal("preflight published or repaired anchor")
				}
			}
		})
	}
}

type installPathSnapshot struct {
	Exists bool
	Mode   os.FileMode
	Data   string
}

// Lstat and byte reads only: never open SQLite while checking refusal effects.
func snapshotInstallPaths(t *testing.T, paths []string) map[string]installPathSnapshot {
	t.Helper()
	result := map[string]installPathSnapshot{}
	for _, path := range paths {
		st, err := os.Lstat(path)
		if os.IsNotExist(err) {
			result[path] = installPathSnapshot{}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		s := installPathSnapshot{Exists: true, Mode: st.Mode()}
		if st.Mode()&os.ModeSymlink != 0 {
			s.Data, err = os.Readlink(path)
		} else if st.Mode().IsRegular() {
			s.Data = string(readFixture(t, path))
		}
		if err != nil {
			t.Fatal(err)
		}
		result[path] = s
	}
	return result
}

func checkInstallAnchorReceipt(t *testing.T, r *Run, reason string, facts installversion.Facts, anchor installversion.Contract) {
	t.Helper()
	const ref = "raw/install-anchor-preflight.json"
	b, err := os.ReadFile(filepath.Join(r.Evidence.Root, ref))
	if err != nil {
		t.Fatalf("preflight outcome = missing; want reason %s: %v", reason, err)
	}
	var got map[string]any
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"schema": Schema, "outcome": "refused", "reason": reason}
	if reason == "anchor_match" || reason == "anchor_absent" {
		want["outcome"] = "pass"
	}
	if reason != "runtime_facts_invalid" && reason != "runtime_facts_command_failed" {
		want["candidate_core"] = installversion.CoreIdentity{CoreVersion: facts.CoreVersion, CoreDeclarationsSHA256: facts.CoreDeclarationsSHA256}
	}
	if reason == "anchor_match" || reason == "core_mismatch" {
		want["anchored_core"] = installversion.CoreIdentity{CoreVersion: anchor.CoreVersion, CoreDeclarationsSHA256: anchor.CoreDeclarationsSHA256}
	}
	for _, label := range []string{"runtime", "admin"} {
		if label == "admin" && strings.HasPrefix(reason, "runtime_") {
			continue
		}
		var found *Command
		for _, c := range r.Commands.rows {
			if c.Name == "install-anchor-"+label+"-facts" {
				copy := c
				found = &copy
			}
		}
		if found == nil {
			t.Fatalf("missing %s fact command", label)
		}
		component, argument := "agent-director", installversion.RuntimeFactsArgument
		if label == "admin" {
			component, argument = "agent-director-admin", "version-facts"
		}
		if !reflect.DeepEqual(found.Argv, []string{filepath.Join(r.Kit, "payload", component+"-linux-"+runtime.GOARCH), argument}) {
			t.Fatalf("fact probe escaped verified payload: %v", found.Argv)
		}
		want[label+"_command"] = found
	}
	// Generic JSON keeps this behavioral regression runnable on the pre-fix
	// commit without referring to any private production receipt type.
	wantBytes, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	var normalized map[string]any
	if err := json.Unmarshal(wantBytes, &normalized); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, normalized) {
		t.Fatalf("preflight receipt = %s, want %s", b, wantBytes)
	}
	index, err := r.Evidence.Index()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range r.Commands.rows {
		if !strings.HasPrefix(c.Name, "install-anchor-") {
			continue
		}
		for _, output := range []string{c.Stdout, c.Stderr} {
			data := readFixture(t, filepath.Join(r.Evidence.Root, output))
			if index[output] != (Artifact{SHA256: Digest(data), Bytes: int64(len(data))}) {
				t.Fatalf("unindexed command evidence %s", output)
			}
		}
	}
	if index[ref] != (Artifact{SHA256: Digest(b), Bytes: int64(len(b))}) {
		t.Fatal("preflight receipt is not indexed")
	}
}
