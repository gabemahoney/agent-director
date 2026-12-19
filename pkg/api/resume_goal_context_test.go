package api_test

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/launchenv"
	"github.com/gabemahoney/agent-director/internal/spawn"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/clibuild"
	"github.com/gabemahoney/agent-director/internal/testsupport/codexfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
	"github.com/google/uuid"
)

// b.xdb/CR1: even a successful provisional getter cannot authorize a launch
// when cleanup is unproved. The fixed error must not retain private causes.
func TestResumeCodexGoalFatalCleanup(t *testing.T) {
	// Serial: owns HOME and uses the trail-wide unchanged-store fixture.
	home, provider := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	e := newKillEnv(t)
	p := codexfix.NewGoalProgram(t, "result", "none")
	r := e.seedResumable(t, time.Hour, agentGone, codexRowOpts(apitest.WithExtraEnv(map[string]string{"CODEX_HOME": provider}))...)
	before := e.snapshotResume(t, r)
	files := snapshotTrees(t, []string{home, provider})
	cfg := config.Default()
	cfg.Launch.CodexPath = p.Path
	w := &hookedResumeStore{st: e.st}
	calls := 0
	var result api.ResumeResult
	var resultErr error
	stderr := captureStderr(t, func() {
		result, resultErr = api.ResumeWithCodexGoal(w, e.rec, e.pc, cfg, e.storeID, e.clock.Now, nil, api.ResumeParams{InstanceID: r.ID}, func(spawn.CodexGoalEnvironment, spawn.CodexGoalInput) spawn.CodexGoalResult {
			calls++
			return spawn.CodexGoalResult{Cause: "synthetic-private-cause", Fatal: errors.New("synthetic-private-path/account")}
		})
	})
	if resultErr == nil || resultErr.Error() != "Codex goal helper cleanup could not be verified; nothing was launched" || strings.Contains(resultErr.Error()+stderr, "synthetic-private") || result != (api.ResumeResult{}) || stderr != "" || calls != 1 {
		t.Fatalf("fatal cleanup boundary differs (error type %T, stderr bytes=%d, calls=%d)", resultErr, len(stderr), calls)
	}
	assertLaunchPreparationRefusal(t, resultErr, "goal_helper_cleanup_unverified")
	e.assertResumeWroteNothing(t, before)
	if w.moveToken != "" || !slices.Equal(callKinds(e.rec), []tmux.Call{tmux.CallLookup}) {
		t.Fatal("fatal cleanup reached pending/create")
	}
	if diff := files.diff(snapshotTrees(t, []string{home, provider})); len(diff) != 0 {
		t.Fatalf("fatal cleanup changed %d file entries", len(diff))
	}
}

// Context reads use the real goal getter; only external tmux selection/create
// is recorded. Private transport itself is exercised in internal/tmux tests.
type selectedResumeTmux struct {
	*tmuxfix.Recorder
	selected                         map[string]string
	reads, privateCreates            int
	checkedAdapters, createdAdapters []string
	afterPreflight                   func()
	preflightErr, createErr          error
	createCalls                      int
}

func (c *selectedResumeTmux) LaunchEnvironment(_ string, _ []string, extra map[string]string, names []string) (map[string]string, error) {
	if names != nil {
		panic("incomplete provider selection")
	}
	c.reads++
	out := maps.Clone(c.selected)
	maps.Copy(out, extra)
	return out, nil
}
func (c *selectedResumeTmux) NewSessionWithPinnedEnvironment(socket, name, cwd string, env map[string]string, command []string, adapter, token, id, storeID string, exclude, unset, forward []string) (tmux.CreateReply, error) {
	c.privateCreates++
	c.createdAdapters = append(c.createdAdapters, adapter)
	// Causal warm-server mutation after the getter, before creating the pane.
	c.selected["SELECTED_ACCOUNT"] = "changed-after-getter"
	c.selected["REMOVED_SELECTOR"] = "added-after-getter"
	return c.NewSessionWithEnvPolicy(socket, name, cwd, env, command, token, id, storeID, exclude, unset, forward)
}

// All ordinary and pinned creates share the same per-call failure seam.
func (c *selectedResumeTmux) NewSessionWithEnvPolicy(socket, name, cwd string, env map[string]string, command []string, token, id, storeID string, exclude, unset, forward []string) (tmux.CreateReply, error) {
	c.createCalls++
	if c.createErr != nil {
		return tmux.CreateReply{}, c.createErr
	}
	return c.Recorder.NewSessionWithEnvPolicy(socket, name, cwd, env, command, token, id, storeID, exclude, unset, forward)
}
func (c *selectedResumeTmux) NewSession(socket, name, cwd string, env map[string]string, command []string, token, id, storeID string) (tmux.CreateReply, error) {
	return c.NewSessionWithEnvPolicy(socket, name, cwd, env, command, token, id, storeID, nil, nil, nil)
}
func (c *selectedResumeTmux) NewSessionWithEnvExclusions(socket, name, cwd string, env map[string]string, command []string, token, id, storeID string, exclude []string) (tmux.CreateReply, error) {
	return c.NewSessionWithEnvPolicy(socket, name, cwd, env, command, token, id, storeID, exclude, exclude, nil)
}

func (c *selectedResumeTmux) CheckPinnedNewSessionSize(socket, name, cwd string, env map[string]string, command []string, adapter, token, id, storeID string, exclude, unset, forward []string, budget uint64) error {
	c.checkedAdapters = append(c.checkedAdapters, adapter)
	if c.preflightErr != nil {
		return c.preflightErr
	}
	if c.afterPreflight != nil {
		c.afterPreflight()
		c.afterPreflight = nil
	}
	return new(tmux.Client).CheckPinnedNewSessionSize(socket, name, cwd, env, command, adapter, token, id, storeID, exclude, unset, forward, budget)
}

// b.xdb/Q2: one private provider snapshot reaches helper and create; later
// server changes and absent selectors do not become saved caller intent.
func TestResumeCodexGoalSelectedEnvironment(t *testing.T) {
	// Serial: owns HOME and the process-wide adapter override for this resume.
	t.Setenv("HOME", t.TempDir())
	adapter := filepath.Join(t.TempDir(), "agent-director")
	if err := clibuild.Build(adapter); err != nil {
		t.Fatalf("build adapter failed (%T)", err)
	}
	t.Cleanup(launchenv.SetAdapterExecutableForTest(adapter))
	e := newResumeEnv(t)
	p := codexfix.NewGoalProgram(t, "result", "none")
	provider := t.TempDir()
	saved := map[string]string{"AD_CODEX_VERSION": "codex-cli 0.179.0"}
	r := e.seedRow(t, resumableSpec{State: store.StateEnded, SessionID: uuid.NewString(), Opts: codexRowOpts(apitest.WithNoPreTrust(), apitest.WithExtraEnv(saved))})
	e.cfg.Launch.CodexPath = p.Path
	selected := map[string]string{"HOME": provider, "CODEX_HOME": provider, "CODEX_SQLITE_HOME": filepath.Join(provider, "custom"), "SELECTED_ACCOUNT": "b-xdb-synthetic-secret-21", "EMPTY_SELECTOR": "", "PATH": "/usr/bin:/bin"}
	want := maps.Clone(selected)
	carrier := &selectedResumeTmux{Recorder: e.rec, selected: selected}
	carrier.afterPreflight = func() {
		t.Cleanup(launchenv.SetAdapterExecutableForTest(filepath.Join(t.TempDir(), "missing-after-capture")))
	}
	result, err := api.Resume(e.store, carrier, e.pc, e.cfg, e.storeID, e.clock.Now, e.lg, api.ResumeParams{InstanceID: r.ID})
	if err != nil || result.InstanceID != r.ID {
		t.Fatalf("selected resume failed or returned another identity (%T)", err)
	}
	if carrier.reads != 1 || carrier.privateCreates != 1 {
		t.Fatalf("environment reads=%d private creates=%d", carrier.reads, carrier.privateCreates)
	}
	if len(carrier.checkedAdapters) == 0 || len(carrier.createdAdapters) == 0 {
		t.Fatal("adapter did not reach preflight and create")
	}
	for _, captured := range append(slices.Clone(carrier.checkedAdapters), carrier.createdAdapters...) {
		if captured != adapter {
			t.Fatal("captured adapter changed between composition, preflight and create")
		}
	}
	observations := p.Observations(t)
	if len(observations) != 4 {
		t.Fatalf("helper observations=%d", len(observations))
	}
	helper := observations[0].Environment
	create := rstOneCreate(t, e)
	for _, key := range []string{"HOME", "CODEX_HOME", "CODEX_SQLITE_HOME", "SELECTED_ACCOUNT", "EMPTY_SELECTOR"} {
		if helper[key] != want[key] || create.Envs[key] != want[key] {
			t.Fatalf("provider context changed for %s", key)
		}
	}
	if _, present := create.Envs["EMPTY_SELECTOR"]; !present {
		t.Fatal("explicit empty selection became absence")
	}
	if _, present := create.Envs["REMOVED_SELECTOR"]; present {
		t.Fatal("late server addition entered selected create")
	}
	if _, present := helper["REMOVED_SELECTOR"]; present {
		t.Fatal("absent selector reached getter")
	}
	if selected["SELECTED_ACCOUNT"] == want["SELECTED_ACCOUNT"] {
		t.Fatal("warm-server mutation barrier did not run")
	}
	row, err := e.st.GetSpawn(r.ID)
	if err != nil || !maps.Equal(row.ExtraEnv, saved) || strings.Contains(e.logs.String(), want["SELECTED_ACCOUNT"]) {
		t.Fatal("selected private values became durable intent or logs")
	}
	for _, path := range []string{e.dbPath, e.dbPath + "-wal"} {
		if data, err := os.ReadFile(path); err == nil {
			if strings.Contains(string(data), want["SELECTED_ACCOUNT"]) {
				t.Fatal("selected value entered durable SQLite bytes")
			}
		} else if !os.IsNotExist(err) {
			t.Fatal("cannot inspect owned SQLite bytes")
		}
	}
	if err := filepath.WalkDir(os.Getenv("HOME"), func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Contains(string(data), want["SELECTED_ACCOUNT"]) {
			return errors.New("selected value persisted")
		}
		return nil
	}); err != nil {
		t.Fatal("selected value persisted in launch resources or resources could not be inspected")
	}
	if entries, err := os.ReadDir(provider); err != nil || len(entries) != 0 {
		t.Fatal("provider query touched configuration/database files")
	}
}

// b.xdb/2b/R3-2/TR1: capture/preflight refusals leave the row unchanged;
// defensive private-create refusals restore it after the pending move.
func TestResumeCodexGoalAdapterUnavailable(t *testing.T) {
	// Serial: owns HOME, the adapter override and the trail-wide unchanged check.
	variants := []clibuild.StartupImage{{Kind: "unregistered"}}
	for _, image := range clibuild.StartupImages(t) {
		if image.Kind == "built adapter" {
			variants = append(variants, clibuild.StartupImage{Kind: "pinned preflight", Path: image.Path}, clibuild.StartupImage{Kind: "private create", Path: image.Path})
		} else if runtime.GOOS == "linux" {
			variants = append(variants, image)
		}
	}
	for _, tc := range variants {
		t.Run(tc.Kind, func(t *testing.T) {
			if tc.Kind == "unreadable" && os.Geteuid() == 0 {
				t.Skip("root bypasses the fixture's file read permission")
			}
			home, provider := t.TempDir(), t.TempDir()
			t.Setenv("HOME", home)
			t.Cleanup(launchenv.SetAdapterExecutableForTest(tc.Path))
			e := newKillEnv(t)
			p := codexfix.NewGoalProgram(t, "result", "none")
			spec := e.resumableSpec(time.Hour, agentGone, codexRowOpts(apitest.WithNoPreTrust())...)
			spec.SessionID = uuid.NewString()
			r := e.seedResumableRow(t, spec)
			cfg := config.Default()
			cfg.Launch.CodexPath = p.Path
			w := &hookedResumeStore{st: e.st}
			before := e.snapshotResume(t, r)
			files := snapshotTrees(t, []string{home, provider})
			carrier := &selectedResumeTmux{Recorder: e.rec, selected: map[string]string{"HOME": provider, "PATH": "/usr/bin:/bin"}}
			checks, creates := 0, 0
			switch tc.Kind {
			case "pinned preflight":
				carrier.preflightErr = &launchenv.UnavailableError{}
				checks = 1
			case "private create":
				carrier.createErr = &launchenv.UnavailableError{}
				checks, creates = 1, 1
			}
			result, err := api.Resume(w, carrier, e.pc, cfg, e.storeID, e.clock.Now, nil, api.ResumeParams{InstanceID: r.ID})
			var unavailable *launchenv.UnavailableError
			if !errors.As(err, &unavailable) || !strings.Contains(err.Error(), "private launch environment adapter unavailable") || result != (api.ResumeResult{}) || carrier.privateCreates != creates || len(carrier.checkedAdapters) != checks || len(e.rec.SocketCallsOf(tmux.CallCreate)) != 0 {
				t.Fatalf("adapter refusal boundary differs (%T; values withheld)", err)
			}
			assertLaunchPreparationRefusal(t, err, "launch_adapter_unavailable")
			if creates == 0 {
				if err.Error() != "private launch environment adapter unavailable" {
					t.Fatal("early adapter refusal was reclassified as a size/preflight failure")
				}
				if w.moveToken != "" {
					t.Fatal("early adapter refusal moved the row")
				}
				e.assertResumeWroteNothing(t, before)
				if diff := files.diff(snapshotTrees(t, []string{home, provider})); len(diff) != 0 {
					t.Fatal("early adapter refusal changed launch/provider files")
				}
			} else {
				if w.moveToken == "" || carrier.createCalls != 1 {
					t.Fatal("late refusal did not reach exactly one private create after the pending move")
				}
				want := before.cols
				want.RowVersion = before.cols.RowVersion.(int64) + 2
				if got := e.columns(t, r.ID); !reflect.DeepEqual(got, want) {
					t.Fatal("late adapter refusal did not restore the original row (values withheld)")
				}
				assertResumeEvents(t, before.mark, r.ID, "ad.resume.moved_to_pending", "ad.resume.restored")
			}
		})
	}
}

// b.xdb/B4: these refusals expose only their stable cause, never private errors.
func assertLaunchPreparationRefusal(t *testing.T, err error, cause string) {
	t.Helper()
	assertOneName(t, err, "ErrInternal")
	if api.ErrDetails(err) != (api.LaunchPreparationDetails{Cause: cause}) {
		t.Fatalf("launch preparation details differ (error type %T; values withheld)", err)
	}
}
