package codexreadiness

import (
	"bytes"
	"context"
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
	"time"

	"github.com/gabemahoney/agent-director/internal/spawn"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
	"github.com/gabemahoney/agent-director/test/claude-live/runner"
	"golang.org/x/sys/unix"
)

func TestCodexReadinessEnvelopeAndPrerequisites(t *testing.T) {
	for _, mode := range []string{"wrong-version", "missing-login", "ambiguous-login", "unknown-schema", "profile", "profile-hash", "profile-current-with-retained-inputs", "profile-retained-with-current-inputs", "product", "unsafe-ref", "bad-hash", "capture-identity", "missing-login-and-runtime", "additive"} {
		t.Run(mode, func(t *testing.T) {
			f := specimenFor(t, "fresh-ordinary")
			version := f.command(t, "codex-version").Stdout
			login := f.command(t, "codex-login-status-redacted").Stdout
			want := "not_completed"
			switch mode {
			case "wrong-version":
				f.Put(version, []byte("codex-cli 0.170.0\n"))
			case "missing-login":
				if err := os.Remove(filepath.Join(f.Root, login)); err != nil {
					t.Fatal(err)
				}
			case "ambiguous-login":
				f.Put(login, []byte("{\"redacted\":true,\"accepted\":false}\n"))
			case "unknown-schema":
				f.b.Schema++
			case "profile":
				f.b.Campaign.Contract.ID = "unsupported"
				want = "fail"
			case "profile-hash":
				f.b.Campaign.Contract.Inputs["docs/caller-contract.md"] = strings.Repeat("0", 64)
				want = "fail"
			case "profile-current-with-retained-inputs":
				f.b.Campaign.Contract.ID = currentProfileID
				want = "fail"
			case "profile-retained-with-current-inputs":
				f.b.Campaign.Contract.Inputs["docs/caller-contract.md"] = contractInputs["docs/caller-contract.md"]
				want = "fail"
			case "product":
				f.b.Product.Product = strings.Repeat("0", 64)
				want = "fail"
			case "unsafe-ref":
				f.b.Cases[0].After.LogRef = "../outside"
				want = "fail"
			case "bad-hash", "capture-identity":
				want = "fail"
			case "missing-login-and-runtime":
				if err := os.Remove(filepath.Join(f.Root, login)); err != nil {
					t.Fatal(err)
				}
				f.Put(f.command(t, "verify-agent-director").Stdout, []byte("{\"version\":\"wrong\",\"commit\":\"wrong\"}\n"))
				want = "fail"
			case "additive":
				want = "pass"
			}
			f.save()
			if mode == "bad-hash" {
				f.Put(version, []byte("corrupt\n"))
			}
			if mode == "capture-identity" {
				ref := f.b.Cases[0].After.IdentityRef
				var snapshot runner.Snapshot
				if err := json.Unmarshal(f.Read(ref), &snapshot); err != nil {
					t.Fatal(err)
				}
				// The projection uses Snapshot.InstanceID; keep its raw row coherent.
				snapshot.InstanceID = "another-instance"
				snapshot.Tables["spawns"][0]["instance_id"] = snapshot.InstanceID
				f.JSON(ref, snapshot)
				f.Reindex()
			}
			if mode == "additive" {
				var b map[string]any
				if err := json.Unmarshal(f.Read("raw/readiness.json"), &b); err != nil {
					t.Fatal(err)
				}
				b["unrelated_additive_field"] = true
				f.JSON("raw/readiness.json", b)
				f.Reindex()
			}
			r := Analyze([]string{f.Root}, false)
			requireStatus(t, r, want)
			if mode == "profile" || strings.HasPrefix(mode, "profile-") {
				reason := "unqualified contract provenance"
				if mode == "profile" {
					reason = "unknown send-result profile"
				}
				if row := result(t, r, "load/"+f.Root, "fail"); row.Reason != reason {
					t.Fatalf("profile failed for another reason: %+v", row)
				}
			}
			if mode == "capture-identity" {
				row := result(t, r, "load/"+f.Root, "fail")
				if !strings.Contains(row.Reason, "capture identity differs from raw snapshot") {
					t.Fatal(row.Reason)
				}
			}
			if mode == "missing-login-and-runtime" {
				row := result(t, r, "load/"+f.Root, "fail")
				if !strings.Contains(row.Reason, "installed component version differs from kit") {
					t.Fatal(row.Reason)
				}
			}
		})
	}
}

func TestCodexReadinessReviewedProfiles(t *testing.T) {
	profiles := []Profile{
		{ID: "codex-0166-fallback-20s-v1", Inputs: retainedContractInputs, PendingSeconds: 20},
		{ID: "codex-0166-fallback-20s-v2", Inputs: retainedV2ContractInputs, PendingSeconds: 20},
		{ID: "codex-0166-fallback-20s-v3", Inputs: contractInputs, PendingSeconds: 20},
	}
	for _, original := range profiles {
		t.Run(original.ID, func(t *testing.T) {
			if err := original.Validate(); err != nil {
				t.Fatal(err)
			}
			for _, other := range profiles {
				if other.ID == original.ID {
					continue
				}
				wrongID := original
				wrongID.ID = other.ID
				if wrongID.Validate() == nil {
					t.Fatalf("%s accepted %s inputs", other.ID, original.ID)
				}
				mixed := original
				mixed.Inputs = map[string]string{}
				for name, hash := range original.Inputs {
					mixed.Inputs[name] = hash
				}
				mixed.Inputs["docs/caller-contract.md"] = other.Inputs["docs/caller-contract.md"]
				if mixed.Validate() == nil {
					t.Fatalf("%s accepted a mixed profile with %s documentation", original.ID, other.ID)
				}
			}
			unknown := original
			unknown.ID = "codex-0166-fallback-20s-v4"
			if unknown.Validate() == nil {
				t.Fatal("unknown profile was accepted")
			}
		})
	}
}

func putTestFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

// Real temporary SQLite and E1 launch files; no provider/store simulator.
func collectorFixture(t *testing.T) (*runner.Run, Campaign, Identity, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(home, ".config/agent-director/state.db")
	if _, err := apitest.InitStore(path); err != nil {
		t.Fatal(err)
	}
	id := "offline-collector"
	if _, err := apitest.SeedSpawn(path, id, "waiting", home, "off", "", false,
		apitest.WithAgent("codex"), apitest.WithNoPID(),
		apitest.WithExtraEnv(map[string]string{"SECRET_CANARY": "interim-secret-canary"}),
		apitest.WithLaunchIdentity(store.LaunchIdentity{Token: "collector-launch", Socket: "/tmp/offline.sock"})); err != nil {
		t.Fatal(err)
	}
	storeID, schema, err := storeIdentity(context.Background(), home)
	if err != nil {
		t.Fatal(err)
	}
	c := Campaign{Home: home, Store: storeID, StoreSchema: schema, CWD: home, CodexHome: filepath.Join(home, ".codex")}
	i, _, err := ReadIdentity(context.Background(), c, id)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := spawn.LaunchDirectory(storeID, i.Launch)
	if err != nil {
		t.Fatal(err)
	}
	putTestFile(t, filepath.Join(dir, "codex-readiness.json"), []byte("{\"watched\":true,\"reason\":\"\"}"))
	putTestFile(t, filepath.Join(dir, "codex-log/codex-tui.log"), []byte("2026-01-01T00:00:00Z INFO tui startup initial frame scheduled\n"))
	putTestFile(t, filepath.Join(home, ".config/agent-director/ad-trail.jsonl"), nil)
	e, err := runner.NewEvidence(filepath.Join(t.TempDir(), "evidence"))
	if err != nil {
		t.Fatal(err)
	}
	clock := tmuxfix.NewClock(time.Date(2026, 1, 1, 0, 0, 1, 0, time.UTC))
	r := &runner.Run{Home: home, Evidence: e, Now: clock.Now}
	return r, c, i, dir
}

func TestCodexReadinessCollectorsPreserveBoundaries(t *testing.T) {
	r, c, i, dir := collectorFixture(t)
	dbPath := filepath.Join(c.Home, ".config/agent-director/state.db")
	before, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	cap := Collect(context.Background(), r, c, i, "before", time.Time{})
	if len(cap.Errors) != 0 || !cap.RolloutAbsent || cap.RolloutRef != "" || !cap.Ready || cap.Record == nil || !cap.Record.Watched {
		t.Fatalf("fresh absence became collection failure: %+v", cap)
	}
	retained, err := runner.Read(r.Evidence.Root, cap.LogRef)
	if err != nil {
		t.Fatal(err)
	}
	putTestFile(t, filepath.Join(dir, "codex-log/codex-tui.log"), []byte("changed after boundary"))
	got, err := runner.Read(r.Evidence.Root, cap.LogRef)
	if err != nil || !bytes.Equal(got, retained) {
		t.Fatal("mutable launch overwrote retained evidence")
	}
	stale := i
	stale.Launch = "old-launch"
	if got := Collect(context.Background(), r, c, stale, "stale", time.Time{}); len(got.Errors) != 1 || got.Errors[0] != "Start changed before capture" {
		t.Fatalf("stale Start collected: %+v", got)
	}
	if err := os.Remove(filepath.Join(c.Home, ".config/agent-director/ad-trail.jsonl")); err != nil {
		t.Fatal(err)
	}
	if got := Collect(context.Background(), r, c, i, "gap", time.Time{}); len(got.Errors) == 0 {
		t.Fatal("missing trail became empty proof")
	}
	after, err := os.ReadFile(dbPath)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("read-only collector changed database/schema")
	}
	index, err := r.Evidence.Index()
	if err != nil {
		t.Fatal(err)
	}
	for name := range index {
		b, err := runner.Read(r.Evidence.Root, name)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(b, []byte("interim-secret-canary")) {
			t.Fatalf("secret canary leaked into %s", name)
		}
	}
}

func TestCodexReadinessMetadataInventory(t *testing.T) {
	for _, mode := range []string{"complete", "empty", "absent", "missing-record", "unwatched", "symlink-entry", "directory-entry", "symlink-folder", "unsafe-mode", "entry-bound", "changed-start", "stat-error", "foreign-owner", "replaced", "deadline"} {
		t.Run(mode, func(t *testing.T) {
			r, c, i, dir := collectorFixture(t)
			folder := filepath.Join(dir, "codex-log")
			if err := os.Remove(filepath.Join(folder, "codex-tui.log")); err != nil {
				t.Fatal(err)
			}
			want := "complete"
			deps := inventoryDeps{}
			var observed []FileSize
			switch mode {
			case "complete":
				putTestFile(t, filepath.Join(folder, "state.db"), []byte("1234567"))
				putTestFile(t, filepath.Join(folder, "state.db-wal"), []byte("123"))
				// A regular unreadable payload must still contribute its stat size.
				if err := os.Chmod(filepath.Join(folder, "state.db"), 0000); err != nil {
					t.Fatal(err)
				}
			case "absent":
				if err := os.Remove(folder); err != nil {
					t.Fatal(err)
				}
				want = "absent"
			case "missing-record":
				if err := os.Remove(filepath.Join(dir, "codex-readiness.json")); err != nil {
					t.Fatal(err)
				}
				want = "unwatched_or_unsafe"
			case "unwatched":
				putTestFile(t, filepath.Join(dir, "codex-readiness.json"), []byte("{\"watched\":false,\"reason\":\"interim exclusion\"}"))
				want = "unwatched_or_unsafe"
			case "symlink-entry":
				if err := os.Symlink(filepath.Join(t.TempDir(), "missing"), filepath.Join(folder, "link")); err != nil {
					t.Fatal(err)
				}
				want = "partial"
			case "directory-entry":
				putTestFile(t, filepath.Join(folder, "nested/secret"), []byte("do not recurse"))
				want = "partial"
			case "symlink-folder":
				if err := os.Remove(folder); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(t.TempDir(), folder); err != nil {
					t.Fatal(err)
				}
				want = "unsafe"
			case "unsafe-mode":
				if err := os.Chmod(folder, 0755); err != nil {
					t.Fatal(err)
				}
				want = "unsafe"
			case "entry-bound":
				for n := 0; n < 257; n++ {
					putTestFile(t, filepath.Join(folder, fmt.Sprintf("f-%03d", n)), nil)
				}
				want = "truncated"
			case "changed-start":
				i.Life++
				want = "identity_changed"
			case "stat-error", "foreign-owner", "replaced", "deadline":
				putTestFile(t, filepath.Join(folder, "good"), []byte("12345"))
				putTestFile(t, filepath.Join(folder, "other"), []byte("123"))
				want = "partial"
				deps.statAt = func(fd int, name string, st *unix.Stat_t, flags int) error {
					if err := unix.Fstatat(fd, name, st, flags); err != nil {
						return err
					}
					if name == "other" && mode == "stat-error" {
						return unix.EIO
					}
					if name == "other" && mode == "foreign-owner" {
						st.Uid++
						return nil
					}
					observed = append(observed, FileSize{name, st.Size})
					return nil
				}
				if mode == "replaced" {
					want = "replaced"
					replacement := t.TempDir()
					deps.reopen = func(string) (*os.File, error) { return openDirectory(replacement) }
				}
				if mode == "deadline" {
					want = "timeout"
					deps.contextErr = func(ctx context.Context) error {
						if len(observed) == 1 {
							return context.DeadlineExceeded
						}
						return ctx.Err()
					}
				}
			}
			v := inventoryLogFolder(context.Background(), c, i, "fresh-ordinary", "counted-turn", r.Now, deps)
			if v.Status != want || v.Complete != (want == "complete") || (v.Total != nil) != (want == "complete") {
				t.Fatalf("inventory %s: %+v", mode, v)
			}
			if mode == "complete" && (*v.Total != 10 || !reflect.DeepEqual(v.Files, []FileSize{{"state.db", 7}, {"state.db-wal", 3}}) || !reflect.DeepEqual(v.Sidecars, []string{"state.db-wal"})) {
				t.Fatal(v)
			}
			if mode == "empty" && (*v.Total != 0 || len(v.Files) != 0) {
				t.Fatal(v)
			}
			if (mode == "symlink-entry" || mode == "directory-entry") && (len(v.Excluded) != 1 || v.Excluded[0].Reason != "non_regular" || len(v.Files) != 0) {
				t.Fatal(v)
			}
			if mode == "stat-error" || mode == "foreign-owner" {
				reason := "stat_error"
				if mode == "foreign-owner" {
					reason = "foreign_owner"
				}
				if !reflect.DeepEqual(v.Excluded, []ExcludedEntry{{"other", reason}}) || !reflect.DeepEqual(v.Files, []FileSize{{"good", 5}}) {
					t.Fatalf("failed metadata became a regular file: %+v", v)
				}
			}
			if mode == "deadline" && (len(observed) != 1 || !reflect.DeepEqual(v.Files, observed) || len(v.Excluded) != 0) {
				t.Fatalf("deadline lost or invented partial observations: %+v", v)
			}
			if mode == "replaced" {
				files := map[string]int64{}
				for _, file := range v.Files {
					files[file.Name] = file.Bytes
				}
				if !reflect.DeepEqual(files, map[string]int64{"good": 5, "other": 3}) || len(v.Excluded) != 0 {
					t.Fatalf("replacement lost traversal observations: %+v", v)
				}
			}
		})
	}
}

// Reuse the setup gate's synthetic command seam for phases with real receipts.
// The store, installed files, campaign and private runtime are real temp resources.
type readinessSetupFixture struct {
	o            Options
	phase        bool
	caseCommands int
	keeperCalls  int
	newRun       func(string) *runner.Run
}

func setupReadinessFixture(t *testing.T, kit, mode string) *readinessSetupFixture {
	t.Helper()
	k, err := runner.VerifyKit(kit)
	if err != nil {
		t.Fatal(err)
	}
	scope := t.TempDir()
	home := filepath.Join(scope, "home")
	if err := os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	bin := filepath.Join(scope, "prerequisites")
	for _, name := range []string{"claude", "tmux", "sqlite3", "bash", "cp", "jq"} {
		path := filepath.Join(bin, name)
		putTestFile(t, path, []byte("#!/bin/sh\nexit 99\n"))
		if err := os.Chmod(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	payload, err := os.ReadFile(filepath.Join(kit, "payload/agent-director-linux-"+runtime.GOARCH))
	if err != nil {
		t.Fatal(err)
	}
	o := Options{testRoot: scope, Root: filepath.Join(scope, "campaign"), Backup: filepath.Join(scope, "backup"), CodexSource: filepath.Join(scope, "native"), Maintenance: true, Attempt: "setup"}
	if mode == "setup-native" {
		payload = []byte("#!/bin/sh\nexit 0\n")
	}
	putTestFile(t, o.CodexSource, payload)
	o.CodexSHA256 = runner.Digest(payload)
	if mode == "setup-hash" {
		o.CodexSHA256 = strings.Repeat("0", 64)
	}
	if mode == "setup-profile" {
		name := "readiness/docs/caller-contract.md"
		original, err := runner.Read(kit, name)
		if err != nil {
			t.Fatal(err)
		}
		manifest, err := runner.Read(kit, "kit.json")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			putTestFile(t, filepath.Join(kit, name), original)
			putTestFile(t, filepath.Join(kit, "kit.json"), manifest)
		})
		changed := append(append([]byte{}, original...), []byte("\nunsupported contract edit\n")...)
		putTestFile(t, filepath.Join(kit, name), changed)
		var altered runner.Kit
		if err := json.Unmarshal(manifest, &altered); err != nil {
			t.Fatal(err)
		}
		altered.Files[name] = runner.Artifact{SHA256: runner.Digest(changed), Bytes: int64(len(changed))}
		putTestJSON(t, filepath.Join(kit, "kit.json"), altered)
	}
	f := &readinessSetupFixture{o: o}
	gatePassed := errors.New("controlled stop after campaign gate")
	execute := func(_ context.Context, argv, _ []string, out, _ io.Writer) (int, error) {
		verb := argv[1]
		text := "{}"
		switch {
		case argv[0] == "claude" && verb == "auth":
			text = `{"loggedIn":true,"subscriptionType":"synthetic","account":"setup-secret-canary"}`
		case argv[0] == "claude" && verb == "--version":
			text = "synthetic-claude-version"
		case argv[0] == "tmux":
			f.keeperCalls++
			return 1, gatePassed
		case argv[0] == "bash":
			for _, component := range []string{"agent-director", "agent-director-admin"} {
				b, err := os.ReadFile(filepath.Join(kit, "payload", component+"-linux-"+runtime.GOARCH))
				if err != nil {
					return 1, err
				}
				dir := "bin"
				if component == "agent-director-admin" {
					dir = "admin"
				}
				putTestFile(t, filepath.Join(home, ".config/agent-director", dir, component), b)
			}
			putTestFile(t, filepath.Join(home, ".config/agent-director/config.toml"), []byte("[launch]\n"))
		case verb == "version":
			text = fmt.Sprintf(`{"version":%q,"commit":%q}`, k.Version, k.CommitStamp)
		case verb == "--version":
			text = CodexVersion
			if mode == "setup-version" || f.phase && mode == "phase-version" {
				text = "codex-cli 0.166.1"
			}
		case verb == "login":
			text = "Logged in using ChatGPT"
			if mode == "setup-subscription" || f.phase && mode == "phase-subscription" {
				text = "Not logged in: setup-secret-canary"
			}
		case verb == "list":
			if _, err := apitest.InitStore(filepath.Join(home, ".config/agent-director/state.db")); err != nil {
				return 1, err
			}
		case verb == "make-template":
			agent, delivery := argValue(argv, "--agent"), argValue(argv, "--delivery")
			fields := apitest.TemplateFields{Agent: agent, CWD: argValue(argv, "--cwd")}
			if agent == "claude" {
				if delivery != "busy_send" {
					return 1, errors.New("Claude seed template must state busy_send delivery")
				}
				fields.Delivery = &delivery
			} else if delivery != "" {
				return 1, errors.New("Codex template must omit delivery")
			}
			body := apitest.TemplateBody(fields)
			if _, err := apitest.SeedTemplate(filepath.Join(home, ".config/agent-director/templates"), argValue(argv, "--name"), body); err != nil {
				return 1, err
			}
		case verb == "spawn" || verb == "resume" || verb == "send-keys":
			f.caseCommands++
			return 1, errors.New("prerequisite refusal reached a case")
		default:
			return 1, fmt.Errorf("unexpected setup command %v", argv)
		}
		_, err := io.WriteString(out, text)
		return 0, err
	}
	f.newRun = func(label string) *runner.Run {
		r, err := runner.NewRunForTest(scope, home, kit, filepath.Join(scope, label+"-evidence"), "codex-readiness-"+label, 0)
		if err != nil {
			t.Fatal(err)
		}
		r.Commands.Execute = execute
		return r
	}
	return f
}

func TestCodexReadinessSetupAndPhaseGates(t *testing.T) {
	kit := readinessKit(t)
	for _, mode := range []string{"valid", "setup-version", "setup-subscription", "setup-profile", "setup-native", "setup-hash", "phase-profile", "phase-version", "phase-subscription", "phase-candidate", "phase-executable", "phase-config", "phase-store"} {
		t.Run(mode, func(t *testing.T) {
			f := setupReadinessFixture(t, kit, mode)
			o := f.o
			r := f.newRun("setup")
			v, err := RunSetup(context.Background(), r, o)
			if err != nil {
				t.Fatal(err)
			}
			want := "pass"
			if strings.HasPrefix(mode, "setup-") {
				want = "not_completed"
			}
			if v.Status != want || f.caseCommands != 0 || f.keeperCalls != 0 {
				t.Fatalf("setup gate: status=%s want=%s cases=%d keeper=%d results=%+v", v.Status, want, f.caseCommands, f.keeperCalls, v.Results)
			}
			if want == "pass" {
				c, err := loadCampaignAt(o.testRoot, o.Root)
				if err != nil {
					t.Fatal(err)
				}
				if c.Contract.ID != "codex-0166-fallback-20s-v3" || c.Contract.PendingSeconds != 20 || !reflect.DeepEqual(c.Contract.Inputs, contractInputs) || c.Contract.Validate() != nil {
					t.Fatalf("new setup did not use the current reviewed profile: %+v", c.Contract)
				}
				switch mode {
				case "phase-profile":
					c.Contract = specimenFor(t, "setup").b.Campaign.Contract
					// Exercise the live gate without relabeling a current kit's
					// finalized evidence as a legacy-profile campaign.
					err := verifyCampaign(context.Background(), r, c, o)
					if err == nil || err.Error() != "retained contract profile is for evidence only; start a new campaign" || f.caseCommands != 0 || f.keeperCalls != 0 {
						t.Fatalf("retained profile reached live execution: %v cases=%d keeper=%d", err, f.caseCommands, f.keeperCalls)
					}
					return
				case "phase-candidate":
					putTestFile(t, filepath.Join(o.expectedHome(), ".config/agent-director/bin/agent-director"), []byte("changed candidate"))
				case "phase-executable":
					putTestFile(t, c.CodexPath, []byte("changed Codex payload"))
				case "phase-config":
					putTestFile(t, filepath.Join(o.expectedHome(), ".config/agent-director/config.toml"), []byte("# changed overlay\n"))
				case "phase-store":
					path := filepath.Join(o.expectedHome(), ".config/agent-director/state.db")
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
					if _, err := apitest.InitStore(path); err != nil {
						t.Fatal(err)
					}
				}
				f.phase = true
				o.Phase, o.Attempt = "fresh-ordinary", "phase"
				r = f.newRun(o.Phase)
				v, err = RunPhase(context.Background(), r, o)
				if err != nil || v.Status != "not_completed" || f.caseCommands != 0 {
					t.Fatalf("pre-dispatch gate: %v %+v cases=%d", err, v, f.caseCommands)
				}
				if (f.keeperCalls > 0) != (mode == "valid") {
					t.Fatalf("gate dispatched keeper on refused prerequisite: %d", f.keeperCalls)
				}
				n, err := LoadCounts(c)
				if err != nil || n.Codex != 0 || n.Claude != 0 || len(n.Charges) != 0 {
					t.Fatalf("gate consumed input: %+v %v", n, err)
				}
			}
			m, err := runner.ReadManifest(r.Evidence.Root)
			if err != nil || len(m.Artifacts) == 0 {
				t.Fatalf("refusal lost indexed evidence: %v", err)
			}
			reason := map[string]string{
				"valid":              "controlled stop after campaign gate",
				"setup-version":      "selected binary is not exactly codex-cli 0.166.0",
				"setup-subscription": "provider subscription status unavailable; stop for intelligence",
				"setup-profile":      "unsupported send contract: docs/caller-contract.md changed",
				"setup-native":       "Codex payload is not a native ELF executable",
				"setup-hash":         "Codex native payload checksum mismatch",
				"phase-version":      "Codex version gate failed",
				"phase-subscription": "provider subscription status unavailable; stop for intelligence",
				"phase-candidate":    "installed candidate hash differs from kit",
				"phase-executable":   "selected Codex executable hash changed",
				"phase-config":       "run configuration changed",
				"phase-store":        "run store changed",
			}[mode]
			found := false
			for _, problem := range m.Problems {
				if problem.SignalID == "phase" && problem.Status == "not_completed" && strings.Contains(problem.Reason, reason) {
					found = true
				}
			}
			if !found {
				t.Fatalf("gate failed for another reason: want %q, got %+v", reason, m.Problems)
			}
			var b Bundle
			if err := readJSON(r.Evidence.Root, "raw/readiness.json", &b); err != nil || len(b.Cases) != 0 || b.Counts.Codex != 0 || b.Counts.Claude != 0 {
				t.Fatalf("gate retained cases/charges: %+v %v", b, err)
			}
			for name := range m.Artifacts {
				data, err := runner.Read(r.Evidence.Root, name)
				if err != nil || bytes.Contains(data, []byte("setup-secret-canary")) {
					t.Fatalf("lost artifact or unredacted status in %s: %v", name, err)
				}
			}
		})
	}
}
