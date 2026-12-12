package main_test

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/internal/hook"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// b.fm1: runHook's real-stdin pre-read must preserve image-sized Codex reports.
func TestHookCLIImagePayloadFm1(t *testing.T) {
	// Serial: it uses the shared fake-tmux builder and process-pane fixture.
	fakeDir := buildFakeTmux(t)
	for _, imageBytes := range []int{64 << 10, 3 << 19} {
		t.Run(strconv.Itoa(imageBytes), func(t *testing.T) {
			h := gateHome{home: t.TempDir(), fakeDir: fakeDir}
			const id = "fm1-cli-image"
			h.seedAgentRow(t, id, store.AgentCodex, hook.RelayModeOff)
			prior := h.row(t, id)
			image := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("a", imageBytes)))
			var obj map[string]any
			if err := json.Unmarshal([]byte(codexPayload(t, "post-tool-use-bash.json")), &obj); err != nil {
				t.Fatal(err)
			}
			obj["tool_name"] = "view_image"
			obj["tool_input"] = map[string]any{"path": "/work/fm1-private.png"}
			obj["tool_response"] = []any{map[string]any{
				"type": "input_image", "image_url": "data:image/png;base64," + image,
			}}
			payload, err := json.Marshal(obj)
			if err != nil {
				t.Fatal(err)
			}

			if out := h.hookArgs(t, id, hook.RelayModeOff, string(payload), "--agent", "codex"); out != "" {
				t.Errorf("stdout bytes = %d; want empty", len(out))
			}

			row := h.row(t, id)
			if row.State != store.StateWorking || row.RowVersion != prior.RowVersion+1 {
				t.Errorf("%d-byte PostToolUse: row = %s/%d; want working/%d",
					len(payload), row.State, row.RowVersion, prior.RowVersion+1)
			}
			fired := assertOneHookFired(t, h.home)
			for key, want := range map[string]string{
				"instance_id": id, "event_name": "PostToolUse", "tool_name": "view_image", "upsert_outcome": "updated",
			} {
				if fired[key] != want {
					t.Errorf("ad.hook.fired %s = %v; want %s", key, fired[key], want)
				}
			}
		})
	}
}

// b.fm1/b.45p: even complete JSON over the cap cannot authorize an early deny.
func TestHookCLIOversizedPermissionStaysUnknownFm1(t *testing.T) {
	// Serial: it uses the CLI fixture; cap-sized payloads are built sequentially.
	for _, tc := range []struct{ name, config, agent string }{
		{"malformed_config", "malformed", store.AgentCodex},
		{"valid_config", "valid", store.AgentCodex},
		{"unopenable_store", "unopenable", store.AgentCodex},
		{"default_claude_agent", "valid", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			if err := os.MkdirAll(directorDir(home), 0o700); err != nil {
				t.Fatal(err)
			}
			config := ""
			switch tc.config {
			case "malformed":
				config = "broken = ["
			case "unopenable":
				blocked := filepath.Join(home, "not-a-database")
				if err := os.Mkdir(blocked, 0o700); err != nil {
					t.Fatal(err)
				}
				config = "[store]\ndb_path = " + strconv.Quote(blocked) + "\n"
			}
			if err := os.WriteFile(filepath.Join(directorDir(home), "config.toml"), []byte(config), 0o600); err != nil {
				t.Fatal(err)
			}
			base := codexPayload(t, "permission-request-bash.json")
			payload := base + strings.Repeat(" ", int(hook.MaxPayloadBytes)+1-len(base))
			const id = "fm1-over-cap-cli"
			args := []string{"hook"}
			wantAgent := tc.agent
			if tc.agent != "" {
				args = append(args, "--agent", tc.agent)
			} else {
				wantAgent = store.AgentClaude
			}

			stdout, stderr, code := mustRun(t, cliOpts{env: homeEnv(home, map[string]string{
				"AGENT_DIRECTOR_INSTANCE_ID": id, hook.EnvRelayMode: hook.RelayModeOn,
			}), stdin: payload, deadline: surfaceDeadline}, args...)

			if code != 0 || stdout != "" {
				t.Errorf("exit/stdout = %d/%q; want 0/empty for an unknown event", code, stdout)
			}
			fileLog, err := os.ReadFile(filepath.Join(directorDir(home), "errors.log"))
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			logs := stderr + string(fileLog)
			for _, want := range []string{id, "agent=" + strconv.Quote(wantAgent), "exceeds 32 MiB"} {
				if !strings.Contains(logs, want) {
					t.Errorf("log = %q; want %q", logs, want)
				}
			}
			fired := assertOneHookFired(t, home)
			if fired["instance_id"] != id {
				t.Errorf("fired instance_id = %v; want %s", fired["instance_id"], id)
			}
			for _, key := range []string{"event_name", "tool_name", "upsert_outcome", "request_token"} {
				if v, ok := fired[key]; !ok || v != nil {
					t.Errorf("fired %s = %v; want null", key, v)
				}
			}
			if _, err := os.Stat(stateDB(home)); !os.IsNotExist(err) {
				t.Errorf("state DB exists or stat failed: %v; want no DB", err)
			}
		})
	}
}

// The hook verb's --agent flag through the built CLI (SR-6.1): the argument
// parser and an invalid value are tested only here. What each agent's table
// does with each event is internal/hook's. Rows are working rows whose pane
// process is this test process, so every hook passes the gate; helpers are
// hook_gate_cli_test.go's.

// seedAgentRow seeds a working row of agent whose pane process is this test
// process.
func (h gateHome) seedAgentRow(t *testing.T, id, agent, relayMode string) {
	t.Helper()
	if _, err := apitest.SeedSpawn(stateDB(h.home), id, store.StateWorking, "", relayMode, "", true,
		withTestProcessPane(t), apitest.WithAgent(agent)); err != nil {
		t.Fatalf("SeedSpawn: %v", err)
	}
}

// codexInterrupt and codexSessionEnd are Codex hooks of the verified process;
// claudeInterrupt is the same event Claude's table does not know.
const (
	codexInterrupt  = `{"hook_event_name":"Interrupt","session_id":"codex-session"}`
	codexSessionEnd = `{"hook_event_name":"SessionEnd","session_id":"codex-session","reason":"other"}`
	claudeInterrupt = `{"hook_event_name":"Interrupt"}`
)

// TestHookCLIAgentSelectsItsTable: --agent codex classifies by Codex's table
// (an Interrupt is a turn end, a SessionEnd an end report that keeps the
// state); no flag and --agent claude classify by Claude's (an Interrupt is
// unknown: a soft refresh).
func TestHookCLIAgentSelectsItsTable(t *testing.T) {
	cases := []struct {
		name      string
		agent     string // the row's agent
		args      []string
		payload   string
		wantState string
		wantEnd   bool // the end report is recorded
	}{
		{name: "codex_interrupt_is_a_turn_end", agent: "codex", args: []string{"--agent", "codex"}, payload: codexInterrupt, wantState: store.StateWaiting},
		{name: "codex_session_end_is_an_end_report", agent: "codex", args: []string{"--agent", "codex"}, payload: codexSessionEnd, wantState: store.StateWorking, wantEnd: true},
		{name: "no_flag_is_claude", agent: "claude", payload: claudeInterrupt, wantState: store.StateWorking},
		{name: "claude_flag", agent: "claude", args: []string{"--agent", "claude"}, payload: claudeInterrupt, wantState: store.StateWorking},
	}
	fakeDir := buildFakeTmux(t)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := gateHome{home: t.TempDir(), fakeDir: fakeDir}
			const id = "id-agent-table"
			h.seedAgentRow(t, id, tc.agent, "off")

			if out := h.hookArgs(t, id, "", tc.payload, tc.args...); out != "" {
				t.Errorf("stdout = %q; want empty", out)
			}
			after := h.row(t, id)
			if after.State != tc.wantState || (after.EndReportedAtMillis > 0) != tc.wantEnd {
				t.Errorf("state = %q, end_reported_at = %d; want %q, end report recorded = %v",
					after.State, after.EndReportedAtMillis, tc.wantState, tc.wantEnd)
			}
		})
	}
}

// TestHookCLIAgentParsedAmongOtherArguments: --agent codex keeps its value
// whatever else the line holds: --timeout before or after it, the --agent=codex
// form, an unknown flag or a stray positional argument on either side.
func TestHookCLIAgentParsedAmongOtherArguments(t *testing.T) {
	cases := map[string][]string{
		"timeout_first":            {"--timeout", "4", "--agent", "codex"},
		"timeout_last":             {"--agent", "codex", "--timeout", "4"},
		"equals_form":              {"--agent=codex"},
		"unknown_flag_before":      {"--bogus", "--agent", "codex"},
		"unknown_flag_with_equals": {"--bogus=1", "--agent", "codex"},
		"unknown_flag_after":       {"--agent", "codex", "--bogus"},
		"positional_before":        {"stray", "--agent", "codex"},
		"positional_between":       {"--timeout", "4", "stray", "--agent", "codex"},
		"positional_after":         {"--agent", "codex", "stray"},
		// Malformed flags (the flag package's "bad flag syntax") fail without
		// consuming the argument: the parser must skip them and still advance.
		"malformed_triple_dash":        {"---x", "--agent", "codex"},
		"malformed_dash_equals":        {"-=x", "--agent", "codex"},
		"malformed_double_dash_equals": {"--=codex", "--agent", "codex"},
		"malformed_bare_triple_dash":   {"---", "--agent", "codex"},
		"malformed_after_agent":        {"--agent", "codex", "---x"},
		"single_dash_form":             {"-agent", "codex"},
		"timeout_unparseable_value":    {"--timeout", "soon", "--agent", "codex"},
	}
	fakeDir := buildFakeTmux(t)
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			h := gateHome{home: t.TempDir(), fakeDir: fakeDir}
			const id = "id-agent-parse"
			h.seedAgentRow(t, id, "codex", "off")

			h.hookArgs(t, id, "", codexInterrupt, args...)
			if got := h.row(t, id).State; got != store.StateWaiting {
				t.Errorf("state = %q; want %q (Codex's Interrupt: --agent codex kept its value)", got, store.StateWaiting)
			}
		})
	}
}

// TestHookCLITimeoutWithoutValueTakesNextArgument: --timeout takes the next
// argument as its value whatever it is (the flag package's rule), and an
// unparseable one leaves the timeout 0 with no parse error. So in
// "--timeout --agent codex" the "--agent" is --timeout's value, and the hook
// exits with the agent absent (claude's table): it is never read as a trailing
// --agent with no value, which would be an invalid agent.
func TestHookCLITimeoutWithoutValueTakesNextArgument(t *testing.T) {
	fakeDir := buildFakeTmux(t)
	h := gateHome{home: t.TempDir(), fakeDir: fakeDir}
	const id = "id-agent-timeout-eats"
	h.seedAgentRow(t, id, "codex", "off")

	// Claude's table does not know Interrupt: a soft refresh, the state kept.
	h.hookArgs(t, id, "", codexInterrupt, "--timeout", "--agent", "codex")
	if got := h.row(t, id).State; got != store.StateWorking {
		t.Errorf("state = %q; want %q (--agent was --timeout's value: the hook ran as claude)", got, store.StateWorking)
	}
}

// TestHookCLIAgentWithTimeoutHonoursEitherOrder: a relayed Codex
// PermissionRequest ends with its timeout deny after the --timeout N the
// line carries, in either order and past an unknown argument. The home's relay
// window is a day, so a hook that lost N would outlive gateHookDeadline.
func TestHookCLIAgentWithTimeoutHonoursEitherOrder(t *testing.T) {
	const payload = `{"hook_event_name":"PermissionRequest","session_id":"codex-session","tool_name":"Bash","tool_input":{"command":"ls"}}`
	timeout := strconv.Itoa(gateRelayTimeoutSeconds)
	cases := map[string][]string{
		"agent_then_timeout":         {"--agent", "codex", "--timeout", timeout},
		"timeout_then_agent":         {"--timeout", timeout, "--agent", "codex"},
		"timeout_after_unknown_flag": {"--agent", "codex", "--bogus", "--timeout", timeout},
		"timeout_after_positional":   {"--agent", "codex", "stray", "--timeout", timeout},
	}
	fakeDir := buildFakeTmux(t)
	deny := hook.EncodeDecision(hook.EventNamePermissionRequest, "deny", "") + "\n"
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			h := gateHome{home: t.TempDir(), fakeDir: fakeDir}
			const id = "id-agent-timeout"
			h.seedAgentRow(t, id, "codex", hook.RelayModeOn)

			if out := h.hookArgs(t, id, hook.RelayModeOn, payload, args...); out != deny {
				t.Errorf("stdout = %q; want %q", out, deny)
			}
			if got := h.row(t, id).State; got != store.StateCheckPermission {
				t.Errorf("state = %q; want %q", got, store.StateCheckPermission)
			}
			assertOneTimeoutDeny(t, h.home, id)
		})
	}
}

// TestHookCLIInvalidAgentFailsOpen: an --agent value other than claude,
// codex or cursor (a wrong name, a wrong case, an empty value, no value) exits 0
// with nothing printed and writes nothing, and a relayed PermissionRequest
// gets the deny envelope, with no request recorded.
func TestHookCLIInvalidAgentFailsOpen(t *testing.T) {
	args := map[string][]string{
		"unknown_name":  {"--agent", "gemini"},
		"wrong_case":    {"--agent", "CODEX"},
		"empty_value":   {"--agent", ""},
		"equals_empty":  {"--agent="},
		"missing_value": {"--agent"},
		// A trailing --agent with no value left, past other arguments and in
		// the single-dash form, is the same invalid agent.
		"missing_value_single_dash":   {"-agent"},
		"missing_value_after_timeout": {"--timeout", "4", "--agent"},
		"missing_value_after_unknown": {"--bogus", "--agent"},
		"missing_value_after_stray":   {"stray", "--agent"},
		"missing_value_after_badflag": {"---x", "--agent"},
	}
	events := []struct {
		name      string
		relayMode string
		payload   string
		want      string
	}{
		{name: "stop", payload: `{"hook_event_name":"Stop"}`},
		{
			name:      "relayed_permission_request",
			relayMode: hook.RelayModeOn,
			payload:   `{"hook_event_name":"PermissionRequest","tool_name":"Bash","tool_input":{"command":"ls"}}`,
			want:      hook.EncodeDecision(hook.EventNamePermissionRequest, "deny", "") + "\n",
		},
	}
	fakeDir := buildFakeTmux(t)
	for name, a := range args {
		for _, ev := range events {
			t.Run(name+"/"+ev.name, func(t *testing.T) {
				h := gateHome{home: t.TempDir(), fakeDir: fakeDir}
				const id = "id-agent-invalid"
				h.seedAgentRow(t, id, "claude", ev.relayMode)
				before := h.row(t, id)

				if out := h.hookArgs(t, id, ev.relayMode, ev.payload, a...); out != ev.want {
					t.Errorf("stdout = %q; want %q", out, ev.want)
				}
				after := h.row(t, id)
				if after.State != before.State || after.RowVersion != before.RowVersion || !after.LastSeenAt.Equal(before.LastSeenAt) {
					t.Errorf("row changed by a hook with an invalid agent:\nbefore=%+v\nafter =%+v", before, after)
				}
				st := openDBForRead(t, h.home)
				if reqs, err := st.PermissionRequestsForSpawn(id); err != nil || len(reqs) != 0 {
					t.Errorf("permission requests = %+v, %v; want none recorded", reqs, err)
				}
			})
		}
	}
}

// b.fm1: the real-stdin hook keeps PermissionRequest storage bounded at 1 MiB.
func TestHookCLIPermissionPayloadLimitFm1(t *testing.T) {
	// Serial: it uses the shared CLI/fake-tmux fixtures; sizes never fan out.
	if testing.Short() {
		t.Skip("permission controls wait for the real relay timeout")
	}
	const permissionLimit = 1 << 20
	fakeDir := buildFakeTmux(t)
	for _, agent := range []string{store.AgentClaude, store.AgentCodex} {
		for _, relay := range []string{hook.RelayModeOff, hook.RelayModeOn} {
			for _, size := range []int{64 << 10, permissionLimit + 1, 3 << 19} {
				t.Run(agent+"/"+relay+"/"+strconv.Itoa(size), func(t *testing.T) {
					const id, private = "fm1-cli-permission", "fm1-cli-private-input"
					h := gateHome{home: t.TempDir(), fakeDir: fakeDir}
					h.seedAgentRow(t, id, agent, relay)
					prior := h.row(t, id)
					base := codexPayload(t, "permission-request-bash.json")
					if agent == store.AgentClaude {
						b, err := os.ReadFile(filepath.Join("..", "..", "internal", "hook", "testdata", "hook-payloads", "permission-request.json"))
						if err != nil {
							t.Fatal(err)
						}
						base = string(b)
					}
					var obj map[string]any
					if err := json.Unmarshal([]byte(base), &obj); err != nil {
						t.Fatal(err)
					}
					input := map[string]any{"command": private}
					obj["tool_input"] = input
					raw, err := json.Marshal(obj)
					if err != nil {
						t.Fatal(err)
					}
					input["command"] = private + strings.Repeat("x", size-len(raw))
					raw, err = json.Marshal(obj)
					if err != nil || len(raw) != size {
						t.Fatalf("payload bytes/error = %d/%v; want %d/nil", len(raw), err, size)
					}
					wantInput, err := json.Marshal(input)
					if err != nil {
						t.Fatal(err)
					}
					over := size > permissionLimit

					out := h.hookArgs(t, id, relay, string(raw), "--agent", agent, "--timeout", strconv.Itoa(gateRelayTimeoutSeconds))

					wantOut := ""
					if !over && relay == hook.RelayModeOn {
						wantOut = hook.EncodeDecision(hook.EventNamePermissionRequest, "deny", "") + "\n"
					}
					if out != wantOut {
						t.Errorf("stdout = %q; want %q", out, wantOut)
					}
					row := h.row(t, id)
					st := openDBForRead(t, h.home)
					requests, err := st.PermissionRequestsForSpawn(id)
					if err != nil {
						t.Fatal(err)
					}
					family, err := st.ReadFamilyPrompts(id, 0)
					if err != nil {
						t.Fatal(err)
					}
					fired := assertOneHookFired(t, h.home)
					if fired["instance_id"] != id || fired["event_name"] != "PermissionRequest" {
						t.Errorf("fired instance/event = %v/%v; want %s/PermissionRequest", fired["instance_id"], fired["event_name"], id)
					}
					logs, err := os.ReadFile(filepath.Join(directorDir(h.home), "errors.log"))
					if err != nil {
						t.Fatal(err)
					}
					if over {
						if !reflect.DeepEqual(row, prior) {
							t.Error("oversized permission report changed the row")
						}
						if len(requests) != 0 || len(family.RelayOffRecords) != 0 {
							t.Errorf("requests/relay-off prompts = %d/%d; want 0/0", len(requests), len(family.RelayOffRecords))
						}
						for _, key := range []string{"tool_name", "upsert_outcome", "request_token"} {
							if v, ok := fired[key]; !ok || v != nil {
								t.Errorf("fired %s = %v; want null", key, v)
							}
						}
						for _, want := range []string{id, agent, "PermissionRequest", "exceeds 1 MiB"} {
							if !strings.Contains(string(logs), want) {
								t.Errorf("log = %q; want %q", logs, want)
							}
						}
					} else {
						if row.State != store.StateCheckPermission {
							t.Errorf("control state = %q; want check_permission", row.State)
						}
						if relay == hook.RelayModeOn {
							if len(requests) != 1 || requests[0].ToolInput != string(wantInput) || len(family.RelayOffRecords) != 0 {
								t.Error("control relay request was not recorded verbatim")
							}
						} else if len(requests) != 0 || len(family.RelayOffRecords) != 1 || family.RelayOffRecords[0].ToolInput != string(wantInput) {
							t.Error("control relay-off prompt was not recorded verbatim")
						}
					}
					trail, err := os.ReadFile(filepath.Join(directorDir(h.home), "ad-trail.jsonl"))
					if err != nil {
						t.Fatal(err)
					}
					for _, output := range []string{string(logs), string(trail)} {
						if strings.Contains(output, private) || strings.Contains(output, strings.Repeat("x", 80)) {
							t.Error("log/trail contains permission payload content")
						}
					}
				})
			}
		}
	}
}

// b.fm1/b.45p: an early config failure cannot deny a permission report over 1 MiB.
func TestHookCLIPermissionLimitBeforeConfigFm1(t *testing.T) {
	// Serial: it uses the process-wide CLI binary fixture.
	const permissionLimit = 1 << 20
	for _, agent := range []string{store.AgentClaude, store.AgentCodex} {
		for _, relay := range []string{hook.RelayModeOff, hook.RelayModeOn} {
			t.Run(agent+"/"+relay, func(t *testing.T) {
				home := t.TempDir()
				if err := os.MkdirAll(directorDir(home), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(directorDir(home), "config.toml"), []byte("broken = ["), 0o600); err != nil {
					t.Fatal(err)
				}
				base := codexPayload(t, "permission-request-bash.json")
				payload := base + strings.Repeat(" ", permissionLimit+1-len(base))
				const id = "fm1-permission-before-config"

				out, stderr, code := mustRun(t, cliOpts{env: homeEnv(home, map[string]string{
					"AGENT_DIRECTOR_INSTANCE_ID": id, hook.EnvRelayMode: relay,
				}), stdin: payload, deadline: surfaceDeadline}, "hook", "--agent", agent)

				if code != 0 || out != "" {
					t.Errorf("exit/stdout = %d/%q; want 0/empty", code, out)
				}
				for _, want := range []string{id, agent, "PermissionRequest", "exceeds 1 MiB"} {
					if !strings.Contains(stderr, want) {
						t.Errorf("stderr = %q; want %q", stderr, want)
					}
				}
				fired := assertOneHookFired(t, home)
				if fired["instance_id"] != id || fired["event_name"] != "PermissionRequest" {
					t.Errorf("fired instance/event = %v/%v; want %s/PermissionRequest", fired["instance_id"], fired["event_name"], id)
				}
				if _, err := os.Stat(stateDB(home)); !os.IsNotExist(err) {
					t.Errorf("state DB exists or stat failed: %v; want no DB", err)
				}
			})
		}
	}
}
