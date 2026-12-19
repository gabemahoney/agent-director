package realtmux_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/launchenv"
	"github.com/gabemahoney/agent-director/internal/spawn"
	"github.com/gabemahoney/agent-director/internal/testsupport/codexfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/execfix"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/errnames"
)

// b.xdb: public Resume must apply goal RPC outcomes even when a real TUI
// classifies its real stand-in TUI. Helper PIDs must be stopped on return.
// Disabled cases prove AD projection/orchestration, not native Codex precedence.
func TestCodexResumeGoalRPCRealTmux(t *testing.T) {
	if testing.Short() {
		t.Skip("real tmux goal RPC and bounded process cleanup")
	}
	for _, tc := range []struct {
		name, status, mode, reason string
		args                       []string
	}{
		{name: "paused", status: "paused", reason: "resume_goal"},
		{name: "active", status: "active"},
		{name: "complete", status: "complete"},
		{name: "hang", mode: "hang", reason: "resume_goal"},
		{name: "error", mode: "error", reason: "resume_goal"},
		{name: "malformed", mode: "malformed", reason: "resume_goal"},
		{name: "disabled-argv-no-goal", status: "none", args: []string{"--disable=goals"}},
		{name: "disabled-argv-paused", status: "paused", reason: "resume_goal", args: []string{"--disable=goals"}},
		{name: "disabled-config-no-goal", status: "none", args: []string{"-c", "features.goals=false"}},
		{name: "disabled-config-paused", status: "paused", reason: "resume_goal", args: []string{"-c", "features.goals=false"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newStoppedCodexGoalPane(t, false, tc.args...)
			before := readRow(t, p.DBPath, p.s.ID)
			record := filepath.Join(t.TempDir(), "rpc.jsonl")
			t.Setenv(codexAppServerRecordEnv, record)
			t.Setenv(codexGoalStatusEnv, tc.status)
			mode := tc.mode
			if mode == "" {
				mode = "result"
			}
			t.Setenv("AD_CODEX_GOAL_MODE", mode)
			if len(tc.args) > 0 {
				// Persist a synthetic provider response, never a Codex goal database.
				fixture := map[string]any{"threadId": p.sid, "goal": nil}
				if tc.status == "paused" {
					fixture["goal"] = map[string]string{"threadId": p.sid, "status": "paused", "objective": "fixture goal"}
				}
				data, err := json.Marshal(fixture)
				if err != nil {
					t.Fatal("encode goal fixture failed")
				}
				control := filepath.Join(t.TempDir(), "goal.json")
				if err := os.WriteFile(control, data, 0600); err != nil {
					t.Fatal("write goal fixture failed")
				}
				t.Setenv("AD_CODEX_GOAL_FILE", control)
			}
			started := time.Now()
			if _, err := p.API.Resume(api.ResumeParams{InstanceID: p.s.ID}); err != nil {
				t.Fatalf("resume: %s", describe(err))
			}
			if elapsed := time.Since(started); elapsed > spawn.CodexGoalTimeout+10*time.Second {
				t.Fatalf("resume exceeded RPC plus create allowance: %v", elapsed)
			}
			calls := readCodexGoalCalls(t, record)
			assertCodexGoalCallsStopped(t, calls, p.sid)
			p.rec.waitRecorded(t)
			if len(tc.args) > 0 {
				assertCodexPaneGoalsDisabled(t, p.rec.nulList(t, "argv"), tc.args)
			}
			dir, err := spawn.LaunchDirectory(p.storeID(t), fmt.Sprint(readRow(t, p.DBPath, p.s.ID).LaunchToken))
			if err != nil {
				t.Fatal(err)
			}
			if tc.reason == "" {
				waitFor(t, "resumed TUI marker", func() bool {
					data, _ := os.ReadFile(filepath.Join(dir, "codex-log", "codex-tui.log"))
					return string(data) == "tui startup initial frame scheduled\n"
				}, nil)
			}

			wantState := "waiting"
			if tc.reason != "" {
				wantState = "pending"
			}
			waitFor(t, "goal-classified resume state", func() bool {
				status, err := p.API.Status(p.s.ID)
				if err != nil {
					t.Fatal(err)
				}
				if status.ReadinessUnavailable != tc.reason {
					t.Fatalf("reason=%q; want %q", status.ReadinessUnavailable, tc.reason)
				}
				return status.State == wantState
			}, nil)
			if row := readRow(t, p.DBPath, p.s.ID); row.SessionID != p.sid || row.JSONLPath != p.rollout || row.AgentArgs != before.AgentArgs || row.ExtraEnv != before.ExtraEnv {
				t.Fatal("goal check changed the conversation or saved pane intent")
			}
		})
	}
}

// b.erq/b.xdb: a selected client value must not be resolved against a guessed
// cwd, even when the server's default home and getter would permit watching.
func TestCodexGoalSelectedClientRelativeHome(t *testing.T) {
	if testing.Short() {
		t.Skip("real tmux selected provider home")
	}
	p := newStoppedCodexGoalPane(t, true)
	const relative = "selected-relative-codex-home"
	record := filepath.Join(t.TempDir(), "rpc.jsonl")
	p.s.rt.must(t, "set-option", "-g", "update-environment", "CODEX_HOME")
	p.s.rt.must(t, "set-environment", "-g", "CODEX_HOME", t.TempDir())
	p.s.rt.must(t, "set-environment", "-g", codexAppServerRecordEnv, record)
	p.s.rt.must(t, "set-environment", "-g", codexGoalStatusEnv, "none")
	t.Setenv("CODEX_HOME", relative)
	before := readRow(t, p.DBPath, p.s.ID)
	if _, err := p.API.Resume(api.ResumeParams{InstanceID: p.s.ID}); err != nil {
		t.Fatalf("relative-home resume: %s", describe(err))
	}
	p.rec.waitRecorded(t)
	if _, err := os.Stat(record); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("relative home reached app-server: %v", err)
	}
	if !slices.Contains(p.rec.nulList(t, "env"), "CODEX_HOME="+relative) {
		t.Fatal("pane did not retain selected client home")
	}
	status, err := p.API.Status(p.s.ID)
	if err != nil || status.State != "pending" || status.ReadinessUnavailable != "resume_goal" {
		t.Fatalf("relative-home readiness = %+v, %v; want pending/resume_goal", status, err)
	}
	if row := readRow(t, p.DBPath, p.s.ID); row.SessionID != p.sid || row.JSONLPath != p.rollout || row.AgentArgs != before.AgentArgs || row.ExtraEnv != before.ExtraEnv {
		t.Fatal("relative-home refusal changed the saved conversation or intent")
	}
}

// b.xdb Q2/2b: public Resume keeps an exact selected environment across late
// globals, with values absent from tmux/pane/adapter argv and a PID-preserving exec.
// The disabled-pane stand-in is transport evidence, not native Goals proof.
func TestCodexGoalEnvironmentRealCreate(t *testing.T) {
	if testing.Short() {
		t.Skip("real tmux provider snapshot/create boundary")
	}
	const lateName = "B_XDB_LATE_PROVIDER_SELECTOR"
	const secret = "b-xdb-synthetic-secret-selected-key"
	const lateValue = "b-xdb-synthetic-secret-late-global"
	const invalidMemory = "b-xdb-synthetic-secret-invalid-memory-limit"
	const startupAdded = "b-xdb-synthetic-secret-startup-key"
	const changedKey = "b-xdb-synthetic-secret-changed-key"
	const equalArgument = "=b-xdb-model"
	keys := []string{"HOME", "CODEX_HOME", "CODEX_SQLITE_HOME", "OPENAI_API_KEY", "CODEX_API_KEY", codexRecordDirEnv, "PATH", "SHELL", "PWD", "GOMEMLIMIT", "GOMAXPROCS", "B_XDB_EMPTY_SELECTOR", lateName}
	for _, tc := range []struct {
		name                string
		warm, startupConfig bool
	}{
		{name: "warm=false"},
		{name: "warm=true", warm: true},
		{name: "cold-startup-config", startupConfig: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// warm=false/true retain '=' in the real program path; the model
			// operand also begins with '=' and must remain opaque provider argv.
			p := newStoppedCodexGoalPane(t, tc.warm, "--model", equalArgument, "--disable=goals")
			root := t.TempDir()
			providerBin := filepath.Join(root, "provider-bin")
			if err := os.Mkdir(providerBin, 0700); err != nil {
				t.Fatal("create selected PATH directory")
			}
			selectedShell := filepath.Join(providerBin, "selected-shell")
			if err := os.Symlink("/bin/bash", selectedShell); err != nil {
				t.Fatal("create selected SHELL")
			}
			// A valid logical cwd keeps bash from repairing PWD before capture.
			selectedPWD := filepath.Join(root, "selected-pwd")
			if err := os.Symlink(p.CWD, selectedPWD); err != nil {
				t.Fatal("create selected PWD")
			}
			want := map[string]string{
				"HOME": filepath.Join(root, "selected-home"), "CODEX_HOME": filepath.Join(root, "codex home"),
				"CODEX_SQLITE_HOME": filepath.Join(root, "sqlite home"), "OPENAI_API_KEY": secret,
				codexRecordDirEnv: p.root, "PATH": providerBin + ":" + os.Getenv("PATH"),
				"SHELL": selectedShell, "PWD": selectedPWD, "GOMEMLIMIT": "64MiB", "GOMAXPROCS": "3", "B_XDB_EMPTY_SELECTOR": "",
			}
			for _, key := range keys[:3] {
				if err := os.MkdirAll(want[key], 0700); err != nil {
					t.Fatalf("create selected directory for %s", key)
				}
			}
			record := filepath.Join(root, "rpc.jsonl")
			controls := map[string]string{codexAppServerRecordEnv: record, "AD_CODEX_APP_SERVER_RECORD_ENV_KEYS": strings.Join(keys, ","), codexGoalStatusEnv: "none"}
			tmuxOwn := map[string]string{"PATH": os.Getenv("PATH"), "SHELL": "/bin/sh", "PWD": p.CWD}
			lateGlobals := maps.Clone(tmuxOwn)
			lateGlobals[lateName], lateGlobals["GOMEMLIMIT"] = lateValue, invalidMemory
			startupConflict := filepath.Join(root, "startup-conflict")
			if tc.startupConfig {
				lateGlobals["CODEX_HOME"], lateGlobals["CODEX_API_KEY"] = startupConflict, startupAdded
			}
			// This runner returns errors without ever printing argv or stderr values.
			raw := func(args ...string) string {
				t.Helper()
				res, err := p.s.rt.Command(context.Background(), args...)
				if err != nil || res.Exit != 0 || res.Stderr != "" {
					t.Fatalf("owned tmux setup/query failed: exit=%d", res.Exit)
				}
				return res.Stdout
			}
			if tc.warm {
				raw("set-option", "-gw", "remain-on-exit", "on")
				raw("set-option", "-g", "update-environment", "")
				for key, value := range want {
					raw("set-environment", "-g", key, value)
				}
				for _, key := range []string{"CODEX_API_KEY", lateName} {
					raw("set-environment", "-gu", key)
				}
				for key, value := range controls {
					raw("set-environment", "-g", key, value)
				}
			}
			// Observe actual tmux client argv, never stdin (which owns private values).
			// Cold startup is still deferred until Resume's real create invocation.
			quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'" }
			argvRecord := filepath.Join(root, "tmux-argv")
			wrapperBody := "#!/bin/sh\nprintf '%s\\0' \"$@\" >>" + quote(argvRecord) + "\nexec " + quote(tmuxPath)
			if !tc.warm {
				startup := "set-option -gw remain-on-exit on\n"
				for key, value := range lateGlobals {
					startup += fmt.Sprintf("set-environment -g %s %q\n", key, value)
				}
				if tc.startupConfig {
					startup += "set-environment -gu CODEX_SQLITE_HOME\n"
				}
				configPath := filepath.Join(root, ".tmux.conf")
				if err := os.WriteFile(configPath, []byte(startup), 0600); err != nil {
					t.Fatal("write owned startup config")
				}
				wrapperBody += " -f " + quote(configPath)
			}
			wrapper := program(t, "tmux-observer", wrapperBody+" \"$@\"\n")
			client, err := api.New(api.Options{StorePath: p.DBPath, ConfigPath: filepath.Join(p.home, ".config", "agent-director", "config.toml"), TmuxCommand: wrapper})
			if err != nil {
				t.Fatal("open observed real tmux client")
			}
			t.Cleanup(func() { _ = client.Close() })
			p.API = client
			if !tc.warm {
				for key, value := range want {
					t.Setenv(key, value)
				}
				unsetEnv(t, "CODEX_API_KEY", lateName)
				for key, value := range controls {
					t.Setenv(key, value)
				}
			}
			// Redact all selected/late synthetic values, including escaped spellings.
			var selectedValues []string
			for _, source := range []map[string]string{want, lateGlobals, controls} {
				for _, value := range source {
					if value != "" {
						selectedValues = append(selectedValues, value)
					}
				}
			}
			selectedValues = append(selectedValues, changedKey)
			for _, key := range keys[:3] {
				selectedValues = append(selectedValues, filepath.Join(root, "changed-"+key))
			}
			slices.SortFunc(selectedValues, func(a, b string) int { return len(b) - len(a) })
			scrub := func(text string) string {
				for _, value := range selectedValues {
					text = strings.ReplaceAll(text, value, "<selected>")
					text = strings.ReplaceAll(text, strings.ReplaceAll(value, " ", `\ `), "<selected>")
				}
				return redact(text)
			}
			diagnostics := func() string {
				row := readRow(t, p.DBPath, p.s.ID)
				pane, ok := row.PaneID.(string)
				if !ok {
					return fmt.Sprintf("missing pane identity: pane_pid=%v state=%v", row.PanePID, row.State)
				}
				meta, metaErr := p.s.rt.Command(context.Background(), "display-message", "-p", "-t", pane, "#{pane_dead}\t#{pane_dead_status}\t#{pane_start_command}")
				fields := strings.SplitN(strings.TrimSuffix(meta.Stdout, "\n"), "\t", 3)
				for len(fields) < 3 {
					fields = append(fields, "")
				}
				capture, captureErr := p.s.rt.Command(context.Background(), "capture-pane", "-p", "-S", "-", "-t", pane)
				return fmt.Sprintf("pane_pid=%v state=%v pane_dead=%q pane_dead_status=%q pane_start_command=%q metadata_failed=%v capture=%q capture_failed=%v", row.PanePID, row.State, fields[0], fields[1], scrub(fields[2]), metaErr != nil || meta.Exit != 0, scrub(capture.Stdout), captureErr != nil || capture.Exit != 0)
			}
			t.Cleanup(func() {
				if t.Failed() {
					t.Log(diagnostics())
				}
			})
			before := readRow(t, p.DBPath, p.s.ID)
			if tc.warm {
				fifo := filepath.Join(root, "goal-release")
				if err := syscall.Mkfifo(fifo, 0600); err != nil {
					t.Fatal("create goal barrier")
				}
				raw("set-environment", "-g", "AD_CODEX_GOAL_RELEASE_FIFO", fifo)
				finished := make(chan error, 1)
				joined := false
				defer func() {
					if joined {
						return
					}
					if release, err := os.OpenFile(fifo, os.O_RDWR, 0600); err == nil {
						_, _ = release.Write([]byte("1"))
						_ = release.Close()
					}
					select {
					case <-finished:
					case <-time.After(spawn.CodexGoalTimeout + clientTimeouts.Create + clientTimeouts.Query):
						t.Error("failed barrier did not join Resume")
					}
				}()
				go func() { _, err := p.API.Resume(api.ResumeParams{InstanceID: p.s.ID}); finished <- err }()
				waitFor(t, "getter reached snapshot barrier", func() bool {
					data, _ := os.ReadFile(record)
					return bytes.Contains(data, []byte(`"method": "thread/goal/get"`))
				}, nil)
				for _, key := range keys[:3] {
					raw("set-environment", "-g", key, filepath.Join(root, "changed-"+key))
				}
				raw("set-environment", "-g", "CODEX_API_KEY", changedKey)
				raw("set-environment", "-gu", "OPENAI_API_KEY")
				for key, value := range lateGlobals {
					raw("set-environment", "-g", key, value)
				}
				release, err := os.OpenFile(fifo, os.O_RDWR, 0600)
				if err != nil {
					t.Fatal("open goal barrier release")
				}
				_, err = release.Write([]byte("1"))
				closeErr := release.Close()
				if err != nil || closeErr != nil {
					t.Fatal("release goal barrier")
				}
				select {
				case err := <-finished:
					joined = true
					if err != nil {
						t.Fatal("resume after goal barrier failed")
					}
				case <-time.After(spawn.CodexGoalTimeout + 30*time.Second):
					t.Fatal("resume did not join after release")
				}
			} else if _, err := p.API.Resume(api.ResumeParams{InstanceID: p.s.ID}); err != nil {
				t.Fatal("cold resume failed")
			}
			calls := readCodexGoalCalls(t, record)
			assertCodexGoalCallsStopped(t, calls, p.sid)
			for _, call := range calls {
				if !maps.Equal(call.Environment, want) {
					t.Error("helper selected names/values/absence differ (values withheld)")
				}
			}
			globals := strings.Split(strings.TrimSpace(raw("show-environment", "-g")), "\n")
			for key, value := range lateGlobals {
				if got, present := envValue(globals, key); !present || got != value {
					t.Errorf("late global %s was not installed (values withheld)", key)
				}
			}
			if tc.startupConfig {
				if _, present := envValue(globals, "CODEX_SQLITE_HOME"); present {
					t.Error("startup config did not remove global CODEX_SQLITE_HOME")
				}
			}
			row := readRow(t, p.DBPath, p.s.ID)
			pane, ok := row.PaneID.(string)
			if !ok {
				t.Fatal("resume did not record a pane")
			}
			start := raw("display-message", "-p", "-t", pane, "#{pane_start_command}")
			// pane_start_command is tmux's retained original exec argv, so this
			// also proves the adapter's argv without racing its syscall.Exec.
			if !strings.Contains(start, launchenv.Marker) || !strings.Contains(start, launchenv.AliasPrefix) || !strings.Contains(start, p.bin) {
				t.Error("pane start command does not name the built private adapter")
			}
			clientArgv, err := os.ReadFile(argvRecord)
			if err != nil || !bytes.Contains(clientArgv, []byte("source-file")) {
				t.Fatal("tmux observer did not see the private create")
			}
			for _, value := range []string{secret, lateValue, invalidMemory, startupAdded, changedKey} {
				if strings.Contains(start, value) {
					t.Error("synthetic secret leaked into pane/adapter argv (value withheld)")
				}
				if bytes.Contains(clientArgv, []byte(value)) {
					t.Error("synthetic secret leaked into tmux client argv (value withheld)")
				}
			}
			waitFor(t, "snapshot-selected stand-in capture", func() bool { return p.rec.has("pid") }, diagnostics)
			for _, key := range keys {
				got, present := p.rec.env(t, key)
				value, wantPresent := want[key]
				if got != value || present != wantPresent {
					t.Errorf("provider %s differs: present=%v want_present=%v bytes=%d want_bytes=%d", key, present, wantPresent, len(got), len(value))
				}
			}
			for _, entry := range p.rec.nulList(t, "env") {
				name, _, _ := strings.Cut(entry, "=")
				if strings.HasPrefix(name, launchenv.AliasPrefix) {
					t.Errorf("transport alias reached provider envp: %s", name)
				}
			}
			if p.rec.pid(t) != p.s.rt.formatInt(t, pane, "#{pane_pid}") {
				t.Error("adapter did not preserve the pane PID at provider exec")
			}
			if !slices.Contains(p.rec.nulList(t, "argv"), equalArgument) {
				t.Error("provider changed the '=' operand")
			}
			assertCodexPaneGoalsDisabled(t, p.rec.nulList(t, "argv"), []string{"--disable=goals"})
			if after := readRow(t, p.DBPath, p.s.ID); after.ExtraEnv != before.ExtraEnv || after.SessionID != p.sid {
				t.Fatal("selected environment was persisted or thread changed")
			}
			waitFor(t, "snapshot resume waiting", func() bool {
				status, err := p.API.Status(p.s.ID)
				if err != nil {
					t.Fatal("resume status failed")
				}
				if status.ReadinessUnavailable != "" {
					t.Fatalf("excluded snapshot: reason=%s", status.ReadinessUnavailable)
				}
				return status.State == "waiting"
			}, diagnostics)
		})
	}
}

type codexGoalCall struct {
	Method string
	Params struct {
		ThreadID     string `json:"threadId"`
		Capabilities json.RawMessage
	}
	PID         int
	Argv        []string
	Environment map[string]string
}

func readCodexGoalCalls(t *testing.T, path string) []codexGoalCall {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal("read recorded goal calls failed (values withheld)")
	}
	var calls []codexGoalCall
	for _, line := range bytes.Split(bytes.TrimSpace(data), []byte("\n")) {
		var call codexGoalCall
		if err := json.Unmarshal(line, &call); err != nil {
			t.Fatal("decode recorded goal call failed (values withheld)")
		}
		calls = append(calls, call)
	}
	return calls
}

func assertCodexGoalCallsStopped(t *testing.T, calls []codexGoalCall, thread string) {
	t.Helper()
	var methods []string
	for _, call := range calls {
		methods = append(methods, call.Method)
		if call.PID <= 0 || !pidGone(call.PID) {
			t.Fatalf("app-server PID %d outlived Resume", call.PID)
		}
		if !slices.Contains(call.Argv, "--strict-config") {
			t.Fatal("goal helper omitted strict configuration")
		}
		// b.xdb R2-2(a): only the getter enables Goals; a disabled pane stays so.
		enables := 0
		for _, option := range spawn.ReadCodexArgs(call.Argv).Options {
			if !slices.Contains(option.Values, "goals") {
				continue
			}
			if option.Canonical == "--disable" {
				t.Fatal("goal helper retained a pane Goals disable")
			}
			if option.Canonical == "--enable" {
				enables++
			}
		}
		if enables != 1 {
			t.Fatal("goal helper must enable Goals exactly once")
		}
		if len(call.Params.Capabilities) != 0 {
			t.Fatal("goal helper supplied capabilities")
		}
		if call.Method == "thread/goal/get" && call.Params.ThreadID != thread {
			t.Fatal("goal helper changed thread")
		}
	}
	if strings.Join(methods, ",") != "initialize,initialized,thread/goal/get" {
		t.Fatalf("unexpected RPC exchange: %v", methods)
	}
}

func assertCodexPaneGoalsDisabled(t *testing.T, argv, intent []string) {
	t.Helper()
	for _, arg := range intent {
		if !slices.Contains(argv, arg) {
			t.Error("pane lost its saved Goals-disabled intent (values withheld)")
		}
	}
	for _, option := range spawn.ReadCodexArgs(argv).Options {
		if option.Canonical == "--enable" && slices.Contains(option.Values, "goals") {
			t.Error("helper-only Goals enable leaked into pane intent")
		}
	}
}

// b.xdb R3-2: a real PT_INTERP image must be refused before launch effects.
// Removing the ELF guard makes Resume succeed and the effects checks fail.
func TestCodexDynamicAdapterRefusedBeforeLaunch(t *testing.T) {
	if testing.Short() || runtime.GOOS != "linux" {
		t.Skip("Linux ELF refusal through real tmux; no Darwin simulation")
	}
	p := newStoppedCodexGoalPane(t, false)
	// Copy a refusal-only dynamically linked ELF; it must be rejected before execution.
	// Never use a test binary as adapter.
	if !adapterHasInterpreter(t, "/bin/true") {
		t.Fatal("dynamic fixture must contain PT_INTERP")
	}
	image, err := os.ReadFile("/bin/true")
	if err != nil {
		t.Fatal("read dynamic fixture failed")
	}
	dynamic := filepath.Join(t.TempDir(), "b-xdb-synthetic-secret-adapter")
	if err := execfix.WriteFile(dynamic, image, 0700); err != nil {
		t.Fatal("write dynamic fixture failed")
	}
	if !adapterHasInterpreter(t, dynamic) {
		t.Fatal("copied dynamic fixture lost PT_INTERP")
	}
	t.Cleanup(launchenv.SetAdapterExecutableForTest(dynamic))
	t.Setenv("OPENAI_API_KEY", "b-xdb-synthetic-secret-refusal")
	t.Setenv(codexGoalStatusEnv, "none")
	record := filepath.Join(t.TempDir(), "rpc.jsonl")
	t.Setenv(codexAppServerRecordEnv, record)
	observed, calls := newRecordingClient(t)
	client, err := api.New(api.Options{StorePath: p.DBPath, ConfigPath: filepath.Join(p.home, ".config", "agent-director", "config.toml"), TmuxClient: observed})
	if err != nil {
		t.Fatal("open observed resume client failed")
	}
	t.Cleanup(func() { _ = client.Close() })
	before := readRow(t, p.DBPath, p.s.ID)
	oldLaunch, err := spawn.LaunchDirectory(p.storeID(t), fmt.Sprint(before.LaunchToken))
	if err != nil {
		t.Fatal("resolve existing launch failed")
	}
	launchRoot := filepath.Dir(oldLaunch)
	artifacts := homeTree(t, launchRoot)
	_, err = client.Resume(api.ResumeParams{InstanceID: p.s.ID})
	var unavailable *launchenv.UnavailableError
	name, _ := errnames.Classify(err)
	if !errors.As(err, &unavailable) || name != "ErrInternal" || api.ErrDetails(err) != (api.LaunchPreparationDetails{Cause: "launch_adapter_unavailable"}) || err.Error() != "private launch environment adapter unavailable" {
		t.Errorf("dynamic adapter did not give the fixed typed refusal (error type %T)", err)
	}
	assertCodexGoalCallsStopped(t, readCodexGoalCalls(t, record), p.sid)
	p.reuseRows(t).assertRowUnchanged(t, p.s.ID, before)
	if !slices.Equal(homeTree(t, launchRoot), artifacts) {
		t.Error("dynamic refusal created launch/readiness artifacts (paths withheld)")
	}
	for _, call := range calls.calls(t) {
		for _, arg := range call.Args {
			if arg == "new-session" || arg == "start-server" || arg == "source-file" || strings.Contains(arg, launchenv.AliasPrefix) {
				t.Error("dynamic refusal reached create or alias transport (argv withheld)")
			}
		}
	}
	if p.rec.has("pid") {
		t.Error("dynamic refusal started the provider")
	}
	if res := p.s.rt.run(t, "list-sessions"); res.Exit == 0 {
		t.Error("dynamic refusal created a tmux server or pane")
	}
}

func newStoppedCodexGoalPane(t *testing.T, warm bool, args ...string) *standInPane {
	t.Helper()
	p := newStandInPane(t, args...)
	p.rollout = codexfix.RolloutPath(t, t.TempDir(), p.sid, true)
	p.fireOwn(t, "SessionStart", codexSessionStartFixture)
	if warm {
		control := p.s.rt.mustCreate(t, createSpec{Client: newClient()})
		waitExeced(t, control.Reply.PanePID, stubCommand()[0])
	}
	p.fireOwn(t, "SessionEnd", codexSessionEndFixture)
	server := p.s.rt.formatInt(t, p.s.SessionID, "#{pid}")
	p.s.rt.must(t, "kill-session", "-t", p.s.SessionID)
	waitPidGone(t, p.panePID)
	if !warm {
		waitPidGone(t, server)
	}
	status, err := p.API.Status(p.s.ID)
	if err != nil || status.State != "ended" {
		t.Fatalf("stopped row: %+v %v", status, err)
	}
	if err := os.Rename(p.rec.dir, p.rec.dir+".previous"); err != nil {
		t.Fatal(err)
	}
	return p
}

// b.xdb / b.9zc, Reproduction 5b: the bot is alone on its launch socket.
// Each final-session shutdown must permit a no-database, no-goal resume and
// an ordinary First Input on the same thread, including the second restart.
func TestCodexGoalEnvironmentNoServer(t *testing.T) {
	if testing.Short() {
		t.Skip("real tmux shutdown/resume and ordinary input confirmation")
	}
	p := newStandInPane(t)
	home := t.TempDir()
	p.rollout = codexfix.RolloutPath(t, home, p.sid, true)
	p.fireOwn(t, "SessionStart", codexSessionStartFixture)
	t.Setenv("CODEX_HOME", home)
	t.Setenv(codexGoalStatusEnv, "none")
	rpcRecord := filepath.Join(t.TempDir(), "rpc.jsonl")
	t.Setenv(codexAppServerRecordEnv, rpcRecord)
	for restart := 1; restart <= 2; restart++ {
		p.fireOwn(t, "SessionEnd", codexSessionEndFixture)
		serverPID := p.s.rt.formatInt(t, p.s.SessionID, "#{pid}")
		if sessions := p.s.rt.must(t, "list-sessions", "-F", "#{session_id}"); sessions != p.s.SessionID+"\n" {
			t.Fatalf("restart %d: expected one lone session, got %q", restart, sessions)
		}
		p.s.rt.must(t, "kill-session", "-t", p.s.SessionID)
		waitPidGone(t, p.panePID)
		waitPidGone(t, serverPID)
		if res := p.s.rt.run(t, "list-sessions"); res.Exit == 0 || res.Stdout != "" {
			t.Fatalf("restart %d: server survived final session shutdown: %+v", restart, res)
		}
		status, err := p.API.Status(p.s.ID)
		if err != nil || status.State != "ended" {
			t.Fatalf("restart %d: stopped row = %+v, %v; want ended", restart, status, err)
		}
		if _, err := os.Lstat(filepath.Join(home, "goals_1.sqlite")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("restart %d: no goal database is permitted: %v", restart, err)
		}
		before := readRow(t, p.DBPath, p.s.ID)
		if err := os.Rename(p.rec.dir, fmt.Sprintf("%s.previous-%d", p.rec.dir, restart)); err != nil {
			t.Fatal(err)
		}
		if _, err := p.API.Resume(api.ResumeParams{InstanceID: p.s.ID}); err != nil {
			t.Fatalf("restart %d: resume without a tmux server: %s", restart, describe(err))
		}
		p.s = p.launched(t, p.s.ID) // resume itself must create the session
		p.rec.waitRecorded(t)
		p.panePID = p.rec.pid(t)
		p.fired = 0
		if p.s.Row.LaunchToken == before.LaunchToken || p.s.Row.SessionID != p.sid || p.s.Row.JSONLPath != p.rollout {
			t.Fatalf("restart %d: resume changed thread/transcript or retained launch token", restart)
		}
		if args := p.rec.nulList(t, "argv"); !strings.Contains(strings.Join(args, "\n"), "resume\n"+p.sid+"\n") {
			t.Fatalf("restart %d: launch did not resume saved thread: %q", restart, args)
		}
		assertCodexReadyFirstMessage(t, p.codexFix, p.s.ID, p.rec, p.sid, fmt.Sprintf("restart %d message λ雪", restart))
		if _, err := os.Lstat(filepath.Join(home, "goals_1.sqlite")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("restart %d: resume created a goal database: %v", restart, err)
		}
		data, err := os.ReadFile(rpcRecord)
		if err != nil {
			t.Fatalf("restart %d: no app-server goal query: %v", restart, err)
		}
		var methods []string
		for _, line := range bytes.Split(bytes.TrimSpace(data), []byte("\n")) {
			var call struct {
				Method string
				Params struct {
					ThreadID string `json:"threadId"`
				}
			}
			if err := json.Unmarshal(line, &call); err != nil {
				t.Fatal(err)
			}
			methods = append(methods, call.Method)
			if call.Method == "thread/goal/get" && call.Params.ThreadID != p.sid {
				t.Fatalf("getter selected a different thread: %q", call.Params.ThreadID)
			}
		}
		if got, want := strings.Join(methods, ","), strings.TrimSuffix(strings.Repeat("initialize,initialized,thread/goal/get,", restart), ","); got != want {
			t.Fatalf("restart %d: RPC methods %q; want %q (no thread/resume)", restart, got, want)
		}
	}
}

// assertCodexReadyFirstMessage observes the public state, then sends exactly
// once with no pending override or pane read. This stand-in records input but
// emits no turn hook, so the existing b.jf1 uncertainty contract still applies.
func assertCodexReadyFirstMessage(t *testing.T, f *codexFix, id string, rec codexRecord, thread, text string) {
	t.Helper()
	var status api.StatusResult
	var err error
	waitFor(t, "Codex waiting on its own marker", func() bool {
		status, err = f.API.Status(id)
		if err != nil {
			t.Fatalf("status: %v", err)
		}
		if status.ReadinessUnavailable != "" {
			t.Fatalf("readiness_unavailable = %q; want no exclusion and waiting on the current launch marker", status.ReadinessUnavailable)
		}
		return status.State == "waiting"
	}, func() string { return fmt.Sprintf("status=%+v err=%v", status, err) })
	before := readRow(t, f.DBPath, id)
	if fmt.Sprint(before.SessionID) != thread && !(before.SessionID == nil && thread == "") {
		t.Fatalf("readiness changed session: %v; want %q", before.SessionID, thread)
	}
	if rec.has("input") {
		t.Fatal("input arrived before the first message")
	}
	_, err = f.API.SendKeys(api.SendKeysParams{InstanceID: id, Text: text})
	want := api.SubmissionUnconfirmedDetails{KeysSent: true, RowState: "waiting"}
	if !errors.Is(err, api.ErrSubmissionUnconfirmed) || api.ErrDetails(err) != want {
		t.Fatalf("ordinary send = %s, details=%+v; want sent without turn proof: %+v", describe(err), api.ErrDetails(err), want)
	}
	waitFor(t, "stand-in consumes First Input", func() bool { return rec.has("input") }, nil)
	if data, err := os.ReadFile(rec.path("input")); err != nil || string(data) != text+"\n" {
		t.Fatalf("First Input = %q, %v; want exactly one %q", data, err, text+"\n")
	}
	after := readRow(t, f.DBPath, id)
	if after.SessionID != before.SessionID || after.JSONLPath != before.JSONLPath || after.LaunchToken != before.LaunchToken {
		t.Fatal("ordinary First Input changed thread/transcript or launch")
	}
}
