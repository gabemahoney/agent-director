package spawn

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/store"
)

// Exec-form hooks (SR-22.9, SR-20.6) and the launch argv of at least two
// elements (SR-3.8): the hook's parent is the Claude process itself.

// execFormEvents is the twelve events every spawn registers (PostToolUseFailure
// carries a ran tool's tool_use_id, b.146 rule 13; SubagentStart and
// SubagentStop are the subagent lifecycle, SR-2.1); relay events carry matcher
// "*" and the inner relay timeout, and PermissionRequest's args pass that
// timeout as --timeout (b.146 rule 4). SessionStart's agent-director hook
// carries the inner sessionStartHookTimeoutSeconds; the other eight non-relay
// events and the help entry carry no timeout.
var execFormEvents = map[string]bool{
	"SessionStart": false, "UserPromptSubmit": false, "PreToolUse": true, "PostToolUse": false,
	"PostToolUseFailure": false, "Stop": false, "StopFailure": false, "Notification": false, "SessionEnd": false,
	"PermissionRequest": true, "SubagentStart": false, "SubagentStop": false,
}

// assertExecFormSettings checks settingsJSON: each event has exactly one
// exec-form state-tracking hook for exe; covered SessionStart also carries
// its startup|resume asyncRewake entry. SessionStart carries the
// shell-form help entry wantHelp (exactly {type, command}, no timeout) when
// it is non-empty. A covered Claude Launch (covered; SR-3.4) also has exactly
// busy send's owned wake, one delivering FileChanged entry in exec form with
// asyncRewake, no matcher or timeout, then its watch-only entry, and one PostToolBatch entry,
// exec form with no asyncRewake, matcher or timeout. An uncovered launch
// gets PostToolBatch only with relay on; typed relay-off keeps the base hooks.
// b.syg: covered launches also register synchronous PreCompact/PostCompact,
// with exactly the exec-form command and no async, re-wake or output settings.
func assertExecFormSettings(t *testing.T, settingsJSON, exe, wantHelp string, cfg config.Config, covered bool, relayMode string) {
	t.Helper()
	if strings.Contains(settingsJSON, ` hook"`) {
		t.Errorf("settings contain a shell-form %q suffix: %s", " hook", settingsJSON)
	}
	var top struct {
		Hooks map[string][]map[string]any `json:"hooks"`
	}
	if err := json.Unmarshal([]byte(settingsJSON), &top); err != nil {
		t.Fatalf("Unmarshal settings: %v\n%s", err, settingsJSON)
	}
	var gotEvents []string
	for evt := range top.Hooks {
		gotEvents = append(gotEvents, evt)
	}
	sort.Strings(gotEvents)
	var wantEvents []string
	for evt := range execFormEvents {
		wantEvents = append(wantEvents, evt)
	}
	if covered {
		wantEvents = append(wantEvents, "FileChanged", "PreCompact", "PostCompact")
		want := []map[string]any{{"hooks": []any{map[string]any{"type": "command", "command": exe, "args": []any{"hook"}, "asyncRewake": true}}}}
		got := top.Hooks["FileChanged"]
		// Covered fixtures now carry a valid identity. G5 fallback is tested
		// separately; every normal fixture requires its watch-only second entry.
		if len(got) != 2 {
			t.Errorf("FileChanged entries = %d; want issuer and watch-only entry", len(got))
		}
		if len(got) == 2 {
			watch, ok := got[1]["hooks"].([]any)
			matcher, valid := got[1]["matcher"].(string)
			if !valid || !filepath.IsAbs(matcher) {
				t.Errorf("watch-only matcher = %#v; want absolute path", got[1]["matcher"])
			}
			if !ok || len(watch) != 0 || len(got[1]) != 2 {
				t.Errorf("watch-only FileChanged entry = %#v", got[1])
			}
			got = got[:1]
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("FileChanged = %v; want only the owned wake %v", got, want)
		}
	}
	for _, event := range []string{"PreCompact", "PostCompact"} {
		var want []map[string]any
		if covered {
			want = []map[string]any{{"hooks": []any{map[string]any{"type": "command", "command": exe, "args": []any{"hook"}}}}}
		}
		if got := top.Hooks[event]; !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %#v; want only the synchronous exec-form compaction hook %#v", event, got, want)
		}
	}
	var wantBatch []map[string]any
	if covered || relayMode == "on" {
		wantEvents = append(wantEvents, "PostToolBatch")
		wantBatch = []map[string]any{{"hooks": []any{map[string]any{"type": "command", "command": exe, "args": []any{"hook"}}}}}
	}
	if got := top.Hooks["PostToolBatch"]; !reflect.DeepEqual(got, wantBatch) {
		t.Errorf("PostToolBatch = %v; want only the owned steer %v", got, wantBatch)
	}
	sort.Strings(wantEvents)
	if !slices.Equal(gotEvents, wantEvents) {
		t.Errorf("hook events = %v; want %v", gotEvents, wantEvents)
	}

	timeout := float64(cfg.Relay.EffectiveTimeoutSeconds())
	for evt, relay := range execFormEvents {
		var wantMatcher any
		if relay {
			wantMatcher = "*"
		}
		var ours, help []map[string]any
		var startup []map[string]any
		for _, entry := range top.Hooks[evt] {
			for k := range entry {
				if k != "matcher" && k != "hooks" {
					t.Errorf("%s: outer entry carries %q; want only matcher and hooks (timeout is inner only)", evt, k)
				}
			}
			inner, _ := entry["hooks"].([]any)
			if len(inner) != 1 {
				t.Errorf("%s: entry %v has %d inner commands; want 1", evt, entry, len(inner))
				continue
			}
			cmd, _ := inner[0].(map[string]any)
			if evt == "SessionStart" && entry["matcher"] == "startup|resume" && cmd["command"] == exe {
				startup = append(startup, cmd)
				continue
			}
			if cmd["command"] == exe {
				ours = append(ours, cmd)
				if entry["matcher"] != wantMatcher {
					t.Errorf("%s: matcher = %v; want %v", evt, entry["matcher"], wantMatcher)
				}
			} else {
				help = append(help, cmd)
			}
		}
		var wantStartup []map[string]any
		if evt == "SessionStart" && covered {
			wantStartup = []map[string]any{{"type": "command", "command": exe, "args": []any{"hook", "--claude-startup-rewake"}, "asyncRewake": true}}
		}
		if !reflect.DeepEqual(startup, wantStartup) {
			t.Errorf("%s: startup re-wake = %v; want %v", evt, startup, wantStartup)
		}
		if len(ours) != 1 {
			t.Errorf("%s: %d agent-director hooks with command %q; want exactly 1 (entries %v)", evt, len(ours), exe, top.Hooks[evt])
			continue
		}
		want := map[string]any{"type": "command", "command": exe, "args": []any{"hook"}}
		if evt == "StopFailure" {
			// b.zcv: only the failure hook escapes Claude's synchronous-hook cleanup.
			want["async"] = true
		}
		if relay {
			want["timeout"] = timeout
		}
		if evt == "PermissionRequest" {
			// b.146 rule 4: the relay hook is told its own timeout, the inner one.
			want["args"] = []any{"hook", "--timeout", strconv.Itoa(cfg.Relay.EffectiveTimeoutSeconds())}
		}
		if evt == "SessionStart" {
			want["timeout"] = float64(sessionStartHookTimeoutSeconds)
		}
		if !reflect.DeepEqual(ours[0], want) {
			t.Errorf("%s: hook = %v; want exec form %v", evt, ours[0], want)
		}

		var wantOthers []map[string]any
		if evt == "SessionStart" && wantHelp != "" {
			wantOthers = []map[string]any{{"type": "command", "command": wantHelp}}
		}
		if !reflect.DeepEqual(help, wantOthers) {
			t.Errorf("%s: other hooks = %v; want %v (help entry stays shell form)", evt, help, wantOthers)
		}
	}
}

// TestHookExecFormSettings: every agent-director hook is exec form with the
// path verbatim (never quoted); the help entry, only with inject_help_hook,
// stays shell form and quotes a path with a space. A covered Claude Launch
// adds the owned wake, steer and synchronous compaction hooks (b.syg).
func TestHookExecFormSettings(t *testing.T) {
	cases := []struct {
		name, exe, helpBin, wantHelp string
		injectHelp, covered          bool
	}{
		{name: "plain path, no help entry unless injected", exe: "/opt/ad/bin/agent-director", helpBin: "/opt/help/agent-director"},
		{name: "path with a space is verbatim", exe: "/opt/with space/agent-director"},
		{name: "help entry shell form", exe: "/opt/ad/bin/agent-director", injectHelp: true,
			helpBin: "/home/op/.config/agent-director/bin/agent-director", wantHelp: "/home/op/.config/agent-director/bin/agent-director help"},
		{name: "help entry quoted, hooks verbatim", exe: "/opt/with space/agent-director", injectHelp: true,
			helpBin: "/opt/help dir/agent-director", wantHelp: `'/opt/help dir/agent-director' help`},
		{name: "covered Launch adds wake, steer and compaction", exe: "/opt/with space/agent-director", injectHelp: true, covered: true,
			helpBin: "/opt/help/agent-director", wantHelp: "/opt/help/agent-director help"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			withStubExe(t, tc.exe)
			withStubHelpBin(t, tc.helpBin)
			cfg := config.Default()
			cfg.Defaults.InjectHelpHook = tc.injectHelp
			got, err := synthesizeSettings(Resolved{SpawnParams: SpawnParams{InstanceID: "id-exec"}, BusySendCovered: tc.covered, LaunchStoreID: "store", LaunchToken: "token"}, cfg)
			if err != nil {
				t.Fatalf("synthesizeSettings: %v", err)
			}
			assertExecFormSettings(t, got, tc.exe, tc.wantHelp, cfg, tc.covered, "off")
		})
	}
}

// TestHookExecFormLaunchArgv: a spawn's and a resume relaunch's create argv
// has at least two elements, starts with the Claude binary and carries
// exec-form settings. The owned wake and steer follow the coverage the Launch
// records (SR-3.4): a spawn's or reuse's (one composer, ComposeLaunch)
// follows its Delivery Setting, whatever its caller set (b.7ff SR-4.1):
// typed is uncovered, keeping every ordinary hook, and busy_send or none is
// this binary's covered set; a resume's is RelaunchInput.BusySendCoverage.
func TestHookExecFormLaunchArgv(t *testing.T) {
	binaryCovers := store.BusySendCoverageForAgent(store.AgentClaude) == store.BusySendCovered
	fresh := func(delivery string, covered bool, relayMode string) func(t *testing.T) ([]string, config.Config) {
		return func(t *testing.T) ([]string, config.Config) {
			e := newLaunchEnv(t)
			e.r.AgentArgs, e.r.BusySendCovered = nil, !covered
			e.r.RelayMode = relayMode
			// The empty case deliberately exercises low-level composition without
			// a caller setting; public launches must supply one.
			e.r.Delivery = nil
			if delivery != "" {
				e.r.Delivery = &delivery
			}
			e.mustLaunch()
			return e.onlyCreate().Command, e.cfg
		}
	}
	relaunch := func(coverage store.BusySendCoverage) func(t *testing.T) ([]string, config.Config) {
		return func(t *testing.T) ([]string, config.Config) {
			e := newRelaunchEnv(t)
			e.row.AgentArgs, e.coverage = nil, coverage
			if out := e.relaunch("session-exec-1"); out.Kind != CreateLabelled {
				t.Fatalf("Relaunch kind = %v (cause %v); want CreateLabelled", out.Kind, out.Cause)
			}
			return e.onlyCreate().Command, e.cfg
		}
	}
	cases := []struct {
		name    string
		create  func(t *testing.T) ([]string, config.Config)
		covered bool
	}{
		{name: "spawn", create: fresh("", binaryCovers, "off"), covered: binaryCovers},
		{name: "spawn with delivery busy_send", create: fresh(config.DeliveryBusySend, true, "off"), covered: true},
		// b.hb2: typed relay-off keeps the base hooks, with no PostToolBatch key.
		{name: "spawn with delivery typed", create: fresh(config.DeliveryTyped, false, "off")},
		{name: "resume relaunch", create: relaunch("")},
		{name: "resume relaunch of a covered conversation", create: relaunch(store.BusySendCovered), covered: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			argv, cfg := tc.create(t)
			if len(argv) < 2 || argv[0] != claudeBinary {
				t.Fatalf("create argv = %v; want at least 2 elements starting with %q", argv, claudeBinary)
			}
			i := slices.Index(argv, "--settings")
			if i < 0 || i+1 >= len(argv) {
				t.Fatalf("create argv = %v; want --settings <json>", argv)
			}
			assertExecFormSettings(t, argv[i+1], "/bin/agent-director", "", cfg, tc.covered, "off")
		})
	}
}
