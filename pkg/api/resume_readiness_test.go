package api_test

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/spawn"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/codexfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/droidfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/procfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// b.e37: resume observes the executable before its goal check and prepares
// the new token before moving. Saved prompts never disqualify a resume.
// b.xdb: version mismatch/failure must not skip the goal check or readiness.
func TestResumeReadinessClassification(t *testing.T) {
	// Serial: it owns HOME, PATH and the stand-in's process environment.
	for _, tc := range []struct {
		name, version, status, reason string
		goal                          spawn.CodexGoalResult
		path, timeout, claude         bool
	}{
		{name: "watched", version: "codex-cli 0.166.0"},
		{name: "launch PATH", version: " \tcodex-cli 0.166.0\n", path: true},
		{name: "current version", version: "codex-cli 0.179.0"},
		{name: "future version", version: "codex-cli 9.999.0"},
		{name: "failed matching output", version: "codex-cli 0.166.0", status: "1"},
		{name: "timeout", timeout: true},
		{name: "native pin", version: "codex-cli 0.159.2"},
		{name: "goal excludes", version: "codex-cli 0.166.0", goal: spawn.CodexGoalResult{Reason: "resume_goal", Cause: "goal_paused"}, reason: "resume_goal"},
		{name: "unknown goal cause", version: "codex-cli 0.166.0", goal: spawn.CodexGoalResult{Reason: "internal-only", Cause: "private diagnostic"}, reason: "resume_goal"},
		{name: "Claude bypass", claude: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			e := newResumeEnv(t)
			program, count := codexReadinessCountingWrapper(t)
			env := map[string]string{"CODEX_HOME": t.TempDir(), "PROBE_COUNT": count, "AD_CODEX_VERSION": tc.version, "AD_CODEX_VERSION_EXIT": "0"}
			if tc.status != "" {
				env["AD_CODEX_VERSION_EXIT"] = tc.status
			}
			var fault *droidfix.Program
			if tc.timeout {
				fault = droidfix.New(t, droidfix.Hang)
				program = fault.Path
			}
			t.Setenv("PATH", filepath.Dir(codexReadinessStandIn(t))+":/usr/bin:/bin")
			e.cfg.Launch.CodexPath = program
			if tc.path {
				e.cfg.Launch.CodexPath = ""
				env["PATH"] = filepath.Dir(program) + ":/usr/bin:/bin"
			}
			saved := []string{"--model", "resume", "resume", "OLD", "saved prompt", "--", "--last"}
			encoded, err := json.Marshal(saved)
			if err != nil {
				t.Fatal(err)
			}
			opts := codexRowOpts(apitest.WithExtraEnv(env), apitest.WithRawAgentArgs(string(encoded)))
			if tc.claude {
				opts = []apitest.SpawnOption{apitest.WithNoPreTrust()}
			}
			r := e.seedResumable(t, store.StateEnded, opts...)
			e.rec.AfterCall(tmux.CallCreate, func(c tmuxfix.SocketCall, err error) {
				if err == nil {
					session := rplSessionNamed(t, e.rec, c.Socket, c.Target)
					e.pc.Set(session.Panes[0].PID, procfix.Alive(apitest.LinuxProcStarttime))
				}
			})
			goalCalls := 0
			e.goal = func(_ spawn.CodexGoalEnvironment, in spawn.CodexGoalInput) spawn.CodexGoalResult {
				goalCalls++
				if fault == nil {
					if data, err := os.ReadFile(count); err != nil || string(data) != "probe\n" {
						t.Fatalf("goal check did not follow exactly one version probe: %q, %v", data, err)
					}
				}
				if !maps.Equal(in.ExtraEnv, env) || !slices.Equal(in.Args, []string{"--model", "resume"}) ||
					in.CWD != r.CWD || in.SessionID != r.SessionID || in.TranscriptPath != r.JSONLPath ||
					in.Socket != e.socket || !slices.Equal(in.ClientEnv, os.Environ()) {
					t.Fatal("goal check received different saved intent, replay options, socket or create-client environment")
				}
				rstAssertRow(t, e, r.ID, r.Before)
				if e.store.moveToken != "" || !slices.Equal(callKinds(e.rec), []tmux.Call{tmux.CallLookup}) {
					t.Fatal("goal check ran after the move/create")
				}
				return tc.goal
			}
			var movedToken string
			e.store.afterMove(func() {
				movedToken = e.store.moveToken
				got, found, err := spawn.ReadCodexReadinessRecord(e.storeID, movedToken)
				want := spawn.CodexReadinessRecord{Watched: tc.reason == "" && !tc.claude, Reason: tc.reason}
				if err != nil || found == tc.claude || got != want {
					t.Fatalf("preparation at move = %+v,%v,%v; want %+v", got, found, err, want)
				}
				if len(e.rec.SocketCallsOf(tmux.CallCreate)) != 0 {
					t.Fatal("create preceded move")
				}
			})
			started := time.Now()
			res, err := e.resume(r.ID)
			if err != nil || res.InstanceID != r.ID {
				t.Fatalf("resume = %+v, %v", res, err)
			}
			if tc.timeout && time.Since(started) > 4*time.Second {
				t.Fatal("version probe exceeded its deadline")
			}
			wantCalls := 0
			if !tc.claude {
				wantCalls = 1
			}
			if goalCalls != wantCalls {
				t.Fatalf("goal calls = %d; want %d", goalCalls, wantCalls)
			}
			create := rstOneCreate(t, e)
			if movedToken == "" || create.Token != movedToken || create.Token == r.Identity.Token {
				t.Fatal("create did not use the prepared new token")
			}
			if tc.claude {
				assertReadiness(t, e.storeID, create.Token, "absent")
				if create.Command[0] != "claude" || !slices.Equal(apitest.ResumeSelectors(create.Command), []string{r.SessionID}) {
					t.Fatalf("Claude command changed: %q", create.Command)
				}
				assertLaneOverlay(t, count, false)
				return
			}
			wantOptions := []string{"--model", "resume"}
			if tc.reason == "" {
				dir, err := spawn.LaunchDirectory(e.storeID, create.Token)
				if err != nil {
					t.Fatal(err)
				}
				wantOptions = append(wantOptions, "-c", "log_dir="+strconv.Quote(filepath.Join(dir, "codex-log")))
			}
			if !slices.Equal(create.Command[:3], []string{program, "resume", r.SessionID}) ||
				!slices.Equal(codexfix.Split(t, create.Command).PassThrough(), wantOptions) {
				t.Fatalf("resolved program/replayed intent changed: %q", create.Command)
			}
			if fault != nil {
				if calls := fault.Calls(t); len(calls) != 1 || !slices.Equal(calls[0].Args, []string{"--version"}) {
					t.Fatalf("timed-out observation was repeated: %+v", calls)
				}
			} else if data, err := os.ReadFile(count); err != nil || string(data) != "probe\n" {
				t.Fatalf("version observation count: %q, %v", data, err)
			}
			if tc.reason == "resume_goal" {
				dir, err := spawn.LaunchDirectory(e.storeID, create.Token)
				if err != nil {
					t.Fatal(err)
				}
				assertLaneOverlay(t, filepath.Join(dir, "codex-log"), false)
			} else {
				want := "watched"
				if tc.reason != "" {
					want = "unwatched"
				}
				assertReadiness(t, e.storeID, create.Token, want)
			}
			row, err := e.st.GetSpawn(r.ID)
			if err != nil || !maps.Equal(row.ExtraEnv, env) || !slices.Equal(row.AgentArgs, saved) || e.logs.Len() != 0 {
				t.Fatal("resume changed saved intent or leaked a goal diagnostic")
			}
			if tc.reason == "" {
				dir := assertReadiness(t, e.storeID, create.Token, "watched")
				assertCodexReadinessTransition(t, e.st, e.pc, e.clock.Now, r.ID, dir)
			}
		})
	}
}

func TestResumeReadinessEnvironmentAndReclaim(t *testing.T) {
	// Serial: it owns HOME and inherited RUST_LOG for repeated resumes.
	for _, kind := range []string{"absent", "empty", "nonempty", "cleanup warning", "old process uncheckable"} {
		t.Run(kind, func(t *testing.T) {
			home := filepath.Join(t.TempDir(), "home with \"quotes\" and \\backslash")
			if err := os.Mkdir(home, 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			t.Setenv("RUST_LOG", "ambient=trace")
			e := newResumeEnv(t)
			e.cfg.Launch.CodexPath = codexReadinessStandIn(t)
			e.goal = func(spawn.CodexGoalEnvironment, spawn.CodexGoalInput) spawn.CodexGoalResult {
				return spawn.CodexGoalResult{}
			}
			env := map[string]string{"CODEX_HOME": t.TempDir()}
			if kind != "absent" {
				env["RUST_LOG"] = ""
			}
			if kind == "nonempty" {
				env["RUST_LOG"] = "warn,caller=debug"
			}
			before := maps.Clone(env)
			saved := []string{"-c", `log_dir="caller"`, "resume", "OLD", "saved prompt"}
			encoded, err := json.Marshal(saved)
			if err != nil {
				t.Fatal(err)
			}
			r := e.seedResumable(t, store.StateEnded, codexRowOpts(apitest.WithExtraEnv(env), apitest.WithRawAgentArgs(string(encoded)))...)
			prior := r.Identity.Token
			attempts := 2
			if kind == "old process uncheckable" {
				attempts = 1
				e.pc.Set(r.Identity.PanePID, procfix.Unreadable())
			}
			for attempt := 0; attempt < attempts; attempt++ {
				old := seedResumeReadinessResources(t, e.storeID, prior)
				if kind == "cleanup warning" {
					if err := os.Chmod(filepath.Join(filepath.Dir(old), "codex-log"), 0750); err != nil {
						t.Fatal(err)
					}
				}
				e.store.afterMove(func() {
					assertResumeReadinessResources(t, old, true)
					assertReadiness(t, e.storeID, e.store.moveToken, "watched")
				})
				observed := false
				e.rec.AfterCall(tmux.CallCreate, func(tmuxfix.SocketCall, error) {
					if !observed {
						observed = true
						assertResumeReadinessResources(t, old, true)
					}
				})
				if _, err := e.resume(r.ID); err != nil {
					t.Fatal(err)
				}
				creates := e.rec.SocketCallsOf(tmux.CallCreate)
				create := creates[len(creates)-1]
				dir := assertReadiness(t, e.storeID, create.Token, "watched")
				logDir := ""
				for _, item := range codexfix.Split(t, create.Command).Items {
					if o := item.Override; o != nil && o.PathIs("log_dir") {
						if o.ParseErr != nil {
							t.Fatal(o.ParseErr)
						}
						logDir, _ = o.Value.(string)
					}
				}
				if logDir != filepath.Join(dir, "codex-log") {
					t.Fatalf("final log_dir = %q", logDir)
				}
				want, explicit := before["RUST_LOG"]
				if explicit {
					if want != "" {
						want += ","
					}
					want += "codex_tui::app::startup=info"
				}
				if got, exists := create.Envs["RUST_LOG"]; got != want || exists != explicit {
					t.Fatalf("RUST_LOG = %q,%v; want %q,%v", got, exists, want, explicit)
				}
				row, err := e.st.GetSpawn(r.ID)
				if err != nil || !maps.Equal(row.ExtraEnv, before) || !maps.Equal(env, before) || !slices.Equal(row.AgentArgs, saved) {
					t.Fatal("repeated resume accumulated generated settings")
				}
				if kind == "cleanup warning" {
					assertLaneOverlay(t, old, false)
					assertLaneOverlay(t, filepath.Join(filepath.Dir(old), "codex-log", "codex-tui.log"), true)
					if !strings.Contains(e.logs.String(), "WARN: launch file reclaim:") {
						t.Fatal("cleanup failure was not reported")
					}
				} else if kind == "old process uncheckable" {
					assertResumeReadinessResources(t, old, true)
				} else {
					assertResumeReadinessResources(t, old, false)
					if e.logs.Len() != 0 {
						t.Fatal(e.logs.String())
					}
				}
				if attempt+1 < attempts {
					// Explicitly finish the stand-in launch and clear only its fake
					// session before resuming the same saved conversation again.
					s := rplSessionNamed(t, e.rec, e.socket, r.Name)
					if err := e.rec.KillSessionID(e.socket, s.ID); err != nil {
						t.Fatal(err)
					}
					if _, applied, err := readStoreForTest(e.st).MarkMissingIfSameLife(r.ID, row.Snapshot); err != nil || applied != store.CondApplied {
						t.Fatalf("finish launch = %v,%v", applied, err)
					}
					prior = create.Token
				}
			}
		})
	}
}

func TestResumeReadinessPreparationRefusal(t *testing.T) {
	// Serial: it owns HOME, changes directory modes and captures pre-trust stderr.
	t.Setenv("HOME", t.TempDir())
	e := newResumeEnv(t)
	e.cfg.Launch.CodexPath = codexReadinessStandIn(t)
	e.goal = func(spawn.CodexGoalEnvironment, spawn.CodexGoalInput) spawn.CodexGoalResult {
		return spawn.CodexGoalResult{}
	}
	r := e.seedResumable(t, store.StateEnded, codexRowOpts(apitest.WithExtraEnv(map[string]string{"CODEX_HOME": "relative-refused"}))...)
	old := seedResumeReadinessResources(t, e.storeID, r.Identity.Token)
	parent := filepath.Dir(filepath.Dir(old))
	if err := os.Chmod(parent, 0750); err != nil {
		t.Fatal(err)
	}
	before := snapshotTrees(t, []string{parent})
	history, err := apitest.ReadSessionHistoryAllLives(e.dbPath, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	var resumeErr error
	stderr := captureStderr(t, func() { _, resumeErr = e.resume(r.ID) })
	if !errors.Is(resumeErr, api.ErrTmuxSessionCreate) || stderr != "" || e.store.moveToken != "" {
		t.Fatalf("preparation refusal = %v, stderr=%q, moved=%q", resumeErr, stderr, e.store.moveToken)
	}
	if !slices.Equal(callKinds(e.rec), []tmux.Call{tmux.CallLookup}) || len(rstTrail(t, r.ID)) != 0 {
		t.Fatal("preparation failure reached create or a resume write")
	}
	rstAssertRow(t, e, r.ID, r.Before)
	if got, err := apitest.ReadSessionHistoryAllLives(e.dbPath, r.ID); err != nil || !reflect.DeepEqual(got, history) {
		t.Fatal("history changed")
	}
	if diff := before.diff(snapshotTrees(t, []string{parent})); len(diff) != 0 {
		t.Fatalf("preparation changed files: %v", diff)
	}
}

func TestResumeReadinessPrelaunchRefusal(t *testing.T) {
	// Serial: it owns HOME and uses the shared trail-wide refusal snapshot.
	for _, holder := range []holderKind{holderCurrent, holderOtherStore} {
		t.Run(map[holderKind]string{holderCurrent: "old session found", holderOtherStore: "held name"}[holder], func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			e := newKillEnv(t)
			program, count := codexReadinessCountingWrapper(t)
			r := e.seedResumable(t, time.Hour, agentGone, codexRowOpts(apitest.WithNoPreTrust(), apitest.WithExtraEnv(map[string]string{"PROBE_COUNT": count}))...)
			old := seedLaneResources(t, "codex", e.storeID, r.Token)
			e.seedHolder(t, r.killRow, holder)
			before := e.snapshotResume(t, r)
			files := snapshotTrees(t, []string{filepath.Dir(filepath.Dir(old))})
			cfg := config.Default()
			cfg.Launch.CodexPath = program
			_, err := api.ResumeWithCodexGoal(&hookedResumeStore{st: e.st}, e.rec, e.pc, cfg, e.storeID, e.clock.Now, nil, api.ResumeParams{InstanceID: r.ID},
				func(spawn.CodexGoalEnvironment, spawn.CodexGoalInput) spawn.CodexGoalResult {
					t.Fatal("prelaunch refusal reached goal check")
					return spawn.CodexGoalResult{}
				})
			if err == nil {
				t.Fatal("held session was resumed")
			}
			e.assertResumeWroteNothing(t, before)
			assertLaneOverlay(t, count, false)
			if diff := files.diff(snapshotTrees(t, []string{filepath.Dir(filepath.Dir(old))})); len(diff) != 0 {
				t.Fatalf("refusal changed resources: %v", diff)
			}
		})
	}
}
