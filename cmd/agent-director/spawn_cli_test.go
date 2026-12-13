package main_test

// spawn's flags through the built CLI and test/fake-tmux. Validation, the
// label scan, pre-trust and reuse themselves are pkg/api's spawn_*_test.go,
// as is the order of the agent checks; here only how the CLI maps --agent.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/faketmuxfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// spawnResult mirrors api.SpawnResult for the CLI tests.
type spawnResult struct {
	InstanceID string `json:"instance_id"`
}

const cliNotesMarker = "PRIVATE-NOTES-cli-oxn-54b"

// checkCLISpawnNotes uses the existing binary runner and public read projections.
// globals lets routing cases read the same explicit home/store they launched in.
// Future CLI spawn Notes tests must reuse this checker.
func checkCLISpawnNotes(t *testing.T, home, fakeDir, id, want string, globals ...string) {
	t.Helper()
	read := func(args ...string) []byte {
		out, stderr, code := runSpawnCLI(t, home, fakeDir, append(slices.Clone(globals), args...)...)
		if code != 0 || stderr != "" {
			t.Fatalf("Notes read: exit=%d stderr=%q", code, stderr)
		}
		return []byte(out)
	}
	apitest.CheckNotesRead(t, read("get", "--instance-id", id), id, want)
	var many struct {
		Spawns   []json.RawMessage `json:"spawns"`
		NotFound []string          `json:"not_found"`
	}
	if err := json.Unmarshal(read("get-many", id), &many); err != nil || len(many.Spawns) != 1 || len(many.NotFound) != 0 {
		t.Fatalf("Notes get-many = %+v, %v", many, err)
	}
	apitest.CheckNotesRead(t, many.Spawns[0], id, want)
}

// b.oxn: caller identity does not authorize or normalize a Notes change.
func TestSetNotesCLIRoundTrip(t *testing.T) {
	fakeDir := buildFakeTmux(t)
	prefix := cliNotesMarker + "\n雪�"
	boundary := prefix + strings.Repeat("é", (1024-len(prefix))/2) + strings.Repeat(" ", (1024-len(prefix))%2)
	for _, caller := range []string{"other", "self", "absent"} {
		t.Run(caller, func(t *testing.T) {
			home, id, _ := seedRowOnSocket(t, store.StateEnded, apitest.WithNotes("previous"))
			identity := map[string]string{}
			if caller != "absent" {
				identity["AGENT_DIRECTOR_INSTANCE_ID"] = "another-caller"
				if caller == "self" {
					identity["AGENT_DIRECTOR_INSTANCE_ID"] = id
				}
			}
			for _, tc := range []struct {
				name, notes string
				flags       []string
			}{
				{"replace separate", cliNotesMarker, []string{"--notes", cliNotesMarker}},
				{"clear equals", "", []string{"--notes="}},
				{"1024 bytes equals", boundary, []string{"--notes=" + boundary}},
				{"clear separate", "", []string{"--notes", ""}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					args := append([]string{"set-notes", "--instance-id", id}, tc.flags...)
					out, stderr, code := runSpawnCLIEnv(t, home, fakeDir, identity, args...)
					if want := fmt.Sprintf("{\"instance_id\":%q}\n", id); code != 0 || out != want || stderr != "" {
						t.Fatalf("set-notes: exit=%d stdout=%q stderr=%q; want %q", code, out, stderr, want)
					}
					checkCLISpawnNotes(t, home, fakeDir, id, tc.notes)
				})
			}
			assertInvocationKinds(t, home)
		})
	}
}

// b.oxn: refusals keep existing Notes and never echo Notes-bearing argv.
func TestSetNotesCLIRefusals(t *testing.T) {
	fakeDir := buildFakeTmux(t)
	for _, tc := range []struct {
		name, errName, description, rule string
		flags                            []string
	}{
		{"missing id", "ErrInvalidFlags", "--instance-id is required", "", []string{"--notes=" + cliNotesMarker}},
		{"empty id", "ErrInvalidFlags", "--instance-id is required", "", []string{"--instance-id=", "--notes=" + cliNotesMarker}},
		{"missing notes", "ErrInvalidFlags", "set-notes: notes is required", "", []string{"--instance-id", "<id>"}},
		{"bare notes", "ErrInvalidFlags", "flag needs an argument: -notes", "", []string{"--instance-id", "<id>", "--notes"}},
		{"invalid UTF-8", "ErrInvalidNotes", "rule invalid_utf8 (limit 1024 bytes)", "invalid_utf8", []string{"--instance-id", "<id>", "--notes", cliNotesMarker + "\xff"}},
		{"1025 bytes", "ErrInvalidNotes", "rule too_long (limit 1024 bytes)", "too_long", []string{"--instance-id", "<id>", "--notes=" + cliNotesMarker + strings.Repeat("x", 1025-len(cliNotesMarker))}},
		{"positional notes", "ErrInvalidFlags", "unexpected arguments", "", []string{"--instance-id", "<id>", cliNotesMarker, "--notes=ignored"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, id, _ := seedRowOnSocket(t, store.StateEnded, apitest.WithNotes("previous"))
			args := []string{"set-notes"}
			for _, arg := range tc.flags {
				if arg == "<id>" {
					arg = id
				}
				args = append(args, arg)
			}
			out, stderr, code := runSpawnCLI(t, home, fakeDir, args...)
			env := assertOnlyEnvelope(t, out, stderr, code, tc.errName)
			if env.ErrDescription != tc.description || strings.Contains(out+stderr, cliNotesMarker) {
				t.Errorf("Notes refusal description = %q; want safe %q", env.ErrDescription, tc.description)
			}
			var envelope map[string]json.RawMessage
			if err := json.Unmarshal([]byte(stderr), &envelope); err != nil {
				t.Fatal(err)
			}
			if tc.rule != "" {
				var details map[string]any
				if json.Unmarshal(envelope["err_details"], &details) != nil || jsonOf(t, details) != fmt.Sprintf(`{"limit_bytes":1024,"rule":%q}`, tc.rule) {
					t.Errorf("Notes details = %s", envelope["err_details"])
				}
			}
			checkCLISpawnNotes(t, home, fakeDir, id, "previous")
			assertInvocationKinds(t, home)
		})
	}
}

// b.oxn: the CLI carries exact bytes and keeps operational diagnostics private.
func TestSpawnCLINotesRoundTrip(t *testing.T) {
	fakeDir := buildFakeTmux(t)
	prefix := cliNotesMarker + "\n雪�"
	boundary := prefix + strings.Repeat("é", (1024-len(prefix))/2) + strings.Repeat(" ", (1024-len(prefix))%2)
	for _, tc := range []struct {
		name, notes string
		args        []string
	}{
		{"supplied", cliNotesMarker, []string{"--notes", cliNotesMarker}},
		{"omitted", "", nil},
		{"empty", "", []string{"--notes="}},
		{"1024 bytes", boundary, []string{"--notes=" + boundary}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			args := append(withAgent("claude", "spawn", "--cwd", t.TempDir()), tc.args...)
			out, stderr, code := runSpawnCLI(t, home, fakeDir, args...)
			var result spawnResult
			if code != 0 || json.Unmarshal([]byte(out), &result) != nil || result.InstanceID == "" {
				t.Fatalf("spawn: exit=%d stdout=%q stderr=%q", code, out, stderr)
			}
			// A missing trust file produces an observed, nonempty diagnostic.
			if !strings.Contains(stderr, "pre-trust failed") || strings.Contains(stderr, cliNotesMarker) {
				t.Errorf("unsafe or missing pre-trust diagnostic: %q", stderr)
			}
			checkCLISpawnNotes(t, home, fakeDir, result.InstanceID, tc.notes)
		})
	}
}

// b.oxn/CR-1: malformed argv must not echo a Notes-bearing unparsed tail.
func TestSpawnCLINotesRefusals(t *testing.T) {
	fakeDir := buildFakeTmux(t)
	for _, tc := range []struct {
		name, errName, description, rule string
		tail                             []string
	}{
		{"invalid UTF-8", "ErrInvalidNotes", "rule invalid_utf8 (limit 1024 bytes)", "invalid_utf8", []string{"--notes", cliNotesMarker + "\xff"}},
		{"too long", "ErrInvalidNotes", "rule too_long (limit 1024 bytes)", "too_long", []string{"--notes=" + cliNotesMarker + strings.Repeat("x", 1025-len(cliNotesMarker))}},
		{"missing value", "ErrInvalidFlags", "flag needs an argument: -notes", "", []string{"--notes"}},
		{"unexpected before equals", "ErrInvalidFlags", "unexpected arguments", "", []string{"unexpected", "--notes=" + cliNotesMarker}},
		{"unexpected before separate", "ErrInvalidFlags", "unexpected arguments", "", []string{"unexpected", "--notes", cliNotesMarker}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			args := append(withAgent("claude", "spawn", "--cwd", t.TempDir()), tc.tail...)
			out, stderr, code := runSpawnCLI(t, home, fakeDir, args...)
			env := assertOnlyEnvelope(t, out, stderr, code, tc.errName)
			if env.ErrDescription != tc.description || strings.Contains(out+stderr, cliNotesMarker) {
				t.Errorf("Notes refusal description = %q; want safe %q", env.ErrDescription, tc.description)
			}
			var envelope map[string]json.RawMessage
			if err := json.Unmarshal([]byte(stderr), &envelope); err != nil {
				t.Fatal(err)
			}
			if tc.rule != "" {
				var details map[string]any
				if json.Unmarshal(envelope["err_details"], &details) != nil || jsonOf(t, details) != fmt.Sprintf(`{"limit_bytes":1024,"rule":%q}`, tc.rule) {
					t.Errorf("Notes details = %s", envelope["err_details"])
				}
			}
			assertInvocationKinds(t, home)
			if ids := listIDs(t, home, fakeDir); len(ids) != 0 {
				t.Errorf("refusal left rows: %v", ids)
			}
		})
	}
}

// spawnOK runs a Claude spawn under home with args, requires exit 0 and returns the
// new row's id.
func spawnOK(t *testing.T, home, fakeDir string, args ...string) string {
	t.Helper()
	return spawnOKForAgent(t, home, fakeDir, "claude", args...)
}

// spawnOKForAgent selects the agent once, without a second --agent in args.
func spawnOKForAgent(t *testing.T, home, fakeDir, agent string, args ...string) string {
	t.Helper()
	stdout, stderr, code := runSpawnCLI(t, home, fakeDir, withAgent(agent, "spawn", args...)...)
	var res spawnResult
	if code != 0 || json.Unmarshal([]byte(stdout), &res) != nil || res.InstanceID == "" {
		t.Fatalf("spawn %q: exit = %d, stdout = %q; want 0 and an id (stderr=%s)", args, code, stdout, stderr)
	}
	return res.InstanceID
}

// getRow runs `get` for id and returns its JSON object.
func getRow(t *testing.T, home, fakeDir, id string) map[string]any {
	t.Helper()
	stdout, stderr, code := runSpawnCLI(t, home, fakeDir, "get", "--instance-id", id)
	var row map[string]any
	if code != 0 || json.Unmarshal([]byte(stdout), &row) != nil {
		t.Fatalf("get %s: exit = %d, stdout = %q (stderr=%q)", id, code, stdout, stderr)
	}
	return row
}

// TestSpawnCLIHappyPath: --cwd, --label, --extra-env, --tmux-session-name and
// the claude args after -- reach the row and the one create, which runs on
// the socket under the test's TMUX_TMPDIR with the launch's chained labels
// (SR-2.1, SR-3.5); the row is pending with the config's relay mode.
func TestSpawnCLIHappyPath(t *testing.T) {
	fakeDir := buildFakeTmux(t)
	home := t.TempDir()
	const name = "bot-claude-status"
	id := spawnOK(t, home, fakeDir, "--cwd", t.TempDir(), "--label", "role=worker", "--extra-env", "AD_CLI_EXTRA=set",
		"--tmux-session-name", name, "--", "--model", "opus")

	row := getRow(t, home, fakeDir, id)
	labels, _ := row["labels"].(map[string]any)
	if row["state"] != "pending" || row["agent"] != "claude" || row["relay_mode"] != "off" || row["tmux_session_name"] != name ||
		labels["role"] != "worker" || jsonOf(t, row["agent_args"]) != `["--model","opus"]` {
		t.Errorf("get = %v; want pending, agent claude, relay off, %s, label role=worker, agent_args [--model opus]", row, name)
	}

	socket := spawnSocket(t, home)
	token, rowSocket, storeID := launchIdentity(t, home, id)
	if len(token) != 16 || rowSocket != socket {
		t.Errorf("row token = %q, socket = %q; want a 16-hex token on %q", token, rowSocket, socket)
	}
	argv := assertInvocationKinds(t, home, "new-session")[0]
	if !slices.Equal(argv[:4], []string{"-u", "-S", socket, "new-session"}) {
		t.Errorf("create argv head = %q; want [-u -S %s new-session]", argv[:4], socket)
	}
	target := "=" + name + ":"
	chain := []string{
		";", "set-option", "-F", "-t", target, "@ad_owner", tmuxfix.ChainLabelValue(token, id, storeID),
		";", "set-option", "-p", "-F", "-t", target, "@ad_pane", tmuxfix.ChainPaneLabelValue(token),
	}
	if len(argv) < len(chain) || !slices.Equal(argv[len(argv)-len(chain):], chain) {
		t.Errorf("create argv = %q; want it to end with the chain %q", argv, chain)
	}
	for _, want := range []string{name, "--settings", "--model", "AGENT_DIRECTOR_INSTANCE_ID=" + id,
		"AGENT_DIRECTOR_LABEL_ROLE=worker", "AD_CLI_EXTRA=set"} {
		if !slices.ContainsFunc(argv, func(a string) bool { return strings.Contains(a, want) }) {
			t.Errorf("create argv lacks %q: %q", want, argv)
		}
	}
	sessions := faketmuxfix.Tables{}.Read(t, socket).Sessions
	if len(sessions) != 1 || sessions[0].Label != tmuxfix.LabelValue(token, sessions[0].ID, id, storeID) {
		t.Errorf("fake sessions = %+v; want one session with this launch's label", sessions)
	}
}

// TestSpawnCLITmuxSessionNameSupplied: an omitted --tmux-session-name gives
// the <basename(cwd)>-<id[:8]> default, while --tmux-session-name= (supplied,
// empty) is ErrTmuxSessionNameEmpty naming the CLI flag (b.ro3) with no row
// and no create: the CLI tells the two apart (TmuxSessionNameSupplied).
func TestSpawnCLITmuxSessionNameSupplied(t *testing.T) {
	fakeDir := buildFakeTmux(t)
	home := t.TempDir()
	id := spawnOK(t, home, fakeDir, "--cwd", t.TempDir(), "--no-pre-trust")
	if name, _ := getRow(t, home, fakeDir, id)["tmux_session_name"].(string); !regexp.MustCompile(`^[A-Za-z0-9_-]+-[0-9a-f]{8}$`).MatchString(name) {
		t.Errorf("tmux_session_name = %q; want the <basename>-<id[:8]> default", name)
	}

	home = t.TempDir()
	stdout, stderr, code := runSpawnCLI(t, home, fakeDir, withAgent("claude", "spawn", "--cwd", t.TempDir(), "--tmux-session-name=")...)
	env := assertOnlyEnvelope(t, stdout, lastJSONLine(stderr), code, "ErrTmuxSessionNameEmpty")
	const desc = "tmux_session_name (--tmux-session-name on the CLI) was supplied with an empty value"
	if !strings.Contains(env.ErrDescription, desc) {
		t.Errorf("err_description = %q; want it to carry %q", env.ErrDescription, desc)
	}
	assertInvocationKinds(t, home)
	if ids := listIDs(t, home, fakeDir); len(ids) != 0 {
		t.Errorf("rows = %v; want none", ids)
	}
}

// TestSpawnCLITemplateAgentArgs: with --template and no args after --, the
// template's agent_args reach the create (b.qjk: they were wiped); args after
// -- replace them wholesale.
func TestSpawnCLITemplateAgentArgs(t *testing.T) {
	fakeDir := buildFakeTmux(t)
	for _, tc := range []struct {
		name               string
		extra              []string
		want, gone         string
		agent, templateArg string
	}{
		{"template args when none follow --", nil, "--foo", "", "claude", "--foo"},
		{"args after -- replace the template's", []string{"--", "--bar"}, "--bar", "--foo", "claude", "--foo"},
		{"Cursor omission inherits", nil, "--plan", "", "cursor", "--plan"},
		{"Cursor bare delimiter inherits", []string{"--"}, "--plan", "", "cursor", "--plan"},
		{"Cursor nonempty replaces", []string{"--", "--mode=ask"}, "--mode=ask", "--plan", "cursor", "--plan"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			apitest.SeedErrPermissionRulesRefused(t, directorDir(home))
			seedTemplate(t, home, "tpl", apitest.TemplateFields{Agent: tc.agent, AgentArgs: []string{tc.templateArg}})
			id := spawnOKForAgent(t, home, fakeDir, tc.agent, append([]string{"--cwd", t.TempDir(), "--template", "tpl", "--no-pre-trust"}, tc.extra...)...)

			argv := assertInvocationKinds(t, home, "new-session")[0]
			if tc.agent == "cursor" {
				mode := strings.TrimPrefix(tc.want, "--mode=")
				if mode == "--plan" {
					mode = "plan"
				}
				at := slices.Index(argv, "--requested-mode")
				if at < 0 || at+1 >= len(argv) || argv[at+1] != mode {
					t.Fatalf("private mode forwarding=%q; want %s", argv, mode)
				}
			} else if !slices.Contains(argv, tc.want) || (tc.gone != "" && slices.Contains(argv, tc.gone)) {
				t.Errorf("create argv = %q; want %s and not %q", argv, tc.want, tc.gone)
			}
			row := getRow(t, home, fakeDir, id)
			if row["agent"] != tc.agent {
				t.Errorf("get.agent = %v; want %s", row["agent"], tc.agent)
			}
			if got := jsonOf(t, row["agent_args"]); got != `["`+tc.want+`"]` {
				t.Errorf("get.agent_args = %s; want [%s]", got, tc.want)
			}
		})
	}
}

// TestSpawnCLITemplateUnreadable covers b.tnw: the CLI reports a named read
// refusal on stderr, exits nonzero, and creates neither a row nor a session.
func TestSpawnCLITemplateUnreadable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read mode-000 Templates; run as an unprivileged user")
	}
	fakeDir := buildFakeTmux(t)
	home := t.TempDir()
	delivery := "typed"
	seedTemplate(t, home, "UNREADABLE", apitest.TemplateFields{Agent: "claude", Delivery: &delivery})
	if err := os.Chmod(filepath.Join(directorDir(home), "templates", "UNREADABLE.toml"), 0); err != nil {
		t.Fatal(err)
	}

	stdout, stderr, code := runSpawnCLI(t, home, fakeDir,
		"spawn", "--template", "UNREADABLE", "--agent", "claude", "--delivery", "typed", "--cwd", t.TempDir())

	env := assertOnlyEnvelope(t, stdout, lastJSONLine(stderr), code, "ErrTemplateUnreadable")
	if !strings.Contains(env.ErrDescription, "UNREADABLE") {
		t.Errorf("err_description = %q; want the Template name", env.ErrDescription)
	}
	assertInvocationKinds(t, home)
	if ids := listIDs(t, home, fakeDir); len(ids) != 0 {
		t.Errorf("rows = %v; want none", ids)
	}
}

// seedTemplate writes a template under home from fields.
func seedTemplate(t *testing.T, home, name string, fields apitest.TemplateFields) {
	t.Helper()
	if _, err := apitest.SeedTemplate(filepath.Join(directorDir(home), "templates"), name, apitest.TemplateBody(fields)); err != nil {
		t.Fatalf("SeedTemplate: %v", err)
	}
}

// TestSpawnCLIAgentArgsMismatch: a template for another agent gives
// ErrAgentArgsMismatch when the spawn passes nothing after -- (a bare -- counts
// as none on the CLI), with no row and no tmux call; args after -- replace the
// template's and the row records the spawn's agent.
func TestSpawnCLIAgentArgsMismatch(t *testing.T) {
	fakeDir := buildFakeTmux(t)
	for _, tc := range []struct {
		name  string
		extra []string
		want  string // the err_name, "" for a launch
	}{
		{"nothing after --", nil, "ErrAgentArgsMismatch"},
		{"a bare --", []string{"--"}, "ErrAgentArgsMismatch"},
		{"args after --", []string{"--", "--bar"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			seedTemplate(t, home, "tpl", apitest.TemplateFields{Agent: "codex", AgentArgs: []string{"--foo"}})
			args := append(withAgent("claude", "spawn", "--cwd", t.TempDir(), "--template", "tpl", "--no-pre-trust"), tc.extra...)

			stdout, stderr, code := runSpawnCLI(t, home, fakeDir, args...)

			if tc.want != "" {
				env := assertOnlyEnvelope(t, stdout, lastJSONLine(stderr), code, tc.want)
				if !strings.Contains(env.ErrDescription, `template "tpl"'s agent_args are for agent codex and this spawn's agent is claude`) {
					t.Errorf("err_description = %q; want it to name the template and both agents", env.ErrDescription)
				}
				assertInvocationKinds(t, home)
				if ids := listIDs(t, home, fakeDir); len(ids) != 0 {
					t.Errorf("rows = %v; want none", ids)
				}
				return
			}
			var res spawnResult
			if code != 0 || json.Unmarshal([]byte(stdout), &res) != nil {
				t.Fatalf("exit = %d, stdout = %q; want 0 and an id (stderr=%s)", code, stdout, stderr)
			}
			row := getRow(t, home, fakeDir, res.InstanceID)
			if row["agent"] != "claude" || jsonOf(t, row["agent_args"]) != `["--bar"]` {
				t.Errorf("get = %v; want agent claude and agent_args [--bar]", row)
			}
		})
	}
}

// TestSpawnCLIAgentRefusals: --agent's invalid, empty and codex-with-permissions
// refusals reach the CLI as their envelopes, with no row and no tmux call.
func TestSpawnCLIAgentRefusals(t *testing.T) {
	fakeDir := buildFakeTmux(t)
	const noPerms = "a codex agent takes no allow, deny or ask entries"
	for _, tc := range []struct {
		name, errName, desc string
		flags               []string
	}{
		{"wrong case", "ErrAgentInvalid", `agent "Claude" (want claude, codex or cursor); for a Claude launch, also state delivery as busy_send or typed in the template or on the call`, []string{"--agent", "Claude"}},
		{"empty counts as not given", "ErrAgentMissing", "--agent on the CLI", []string{"--agent="}},
		{"codex allow", "ErrPermissionsUnsupported", noPerms, []string{"--agent", "codex", "--allow", "Bash"}},
		{"codex deny", "ErrPermissionsUnsupported", noPerms, []string{"--agent", "codex", "--deny", "Bash"}},
		{"codex ask", "ErrPermissionsUnsupported", noPerms, []string{"--agent", "codex", "--ask", "Bash"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()

			stdout, stderr, code := runSpawnCLI(t, home, fakeDir, append([]string{"spawn", "--cwd", t.TempDir(), "--no-pre-trust"}, tc.flags...)...)

			env := assertOnlyEnvelope(t, stdout, lastJSONLine(stderr), code, tc.errName)
			if !strings.Contains(env.ErrDescription, tc.desc) {
				t.Errorf("err_description = %q; want it to carry %q", env.ErrDescription, tc.desc)
			}
			assertInvocationKinds(t, home)
			if ids := listIDs(t, home, fakeDir); len(ids) != 0 {
				t.Errorf("rows = %v; want none", ids)
			}
		})
	}
}

func TestDroidRulesUnknownCLIFlags(t *testing.T) {
	fakeDir := buildFakeTmux(t)
	for _, verb := range []string{"spawn", "make-template"} {
		t.Run(verb, func(t *testing.T) {
			home := t.TempDir()
			apitest.SeedErrPermissionRulesRefused(t, directorDir(home))
			out, stderr, code := runSpawnCLI(t, home, fakeDir, verb, "--agent", "droid", "--droid-rules-path", "/caller/rules.json")
			env := assertOnlyEnvelope(t, out, stderr, code, "ErrInvalidFlags")
			if env.ErrDescription != "flag provided but not defined: -droid-rules-path" {
				t.Fatalf("unknown rule flag: %+v", env)
			}
			assertInvocationKinds(t, home)
			if ids := listIDs(t, home, fakeDir); len(ids) != 0 {
				t.Fatalf("unknown flag created rows: %v", ids)
			}
			if _, err := os.Stat(filepath.Join(directorDir(home), "templates")); !os.IsNotExist(err) {
				t.Fatalf("unknown flag created templates: %v", err)
			}
		})
	}
}

// TestMakeTemplateCLIAgent: make-template --agent writes the template's agent
// beside --agent-args, and a spawn from it with no --agent takes that agent
// and its args; --agent-args with no --agent writes no template.
func TestMakeTemplateCLIAgent(t *testing.T) {
	fakeDir := buildFakeTmux(t)
	home := t.TempDir()
	path := filepath.Join(directorDir(home), "templates", "tpl.toml")

	stdout, stderr, code := runSpawnCLI(t, home, fakeDir, "make-template", "--name", "tpl", "--agent-args", "--foo")
	assertOnlyEnvelope(t, stdout, lastJSONLine(stderr), code, "ErrTemplateAgentMissing")
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("template after the refusal: %v; want none written", err)
	}

	if _, stderr, code = runSpawnCLI(t, home, fakeDir, withAgent("claude", "make-template", "--name", "tpl", "--agent-args", "--foo")...); code != 0 {
		t.Fatalf("make-template --agent claude: exit = %d; stderr=%s", code, stderr)
	}
	if body, err := os.ReadFile(path); err != nil || !strings.Contains(string(body), `agent = "claude"`) || !strings.Contains(string(body), "--foo") {
		t.Fatalf("template = %q (err %v); want agent = \"claude\" and agent_args with --foo", body, err)
	}

	stdout, stderr, code = runSpawnCLI(t, home, fakeDir, "spawn", "--cwd", t.TempDir(), "--template", "tpl", "--no-pre-trust")
	var res spawnResult
	if code != 0 || json.Unmarshal([]byte(stdout), &res) != nil {
		t.Fatalf("spawn --template: exit = %d, stdout = %q; want 0 and an id (stderr=%s)", code, stdout, stderr)
	}
	if row := getRow(t, home, fakeDir, res.InstanceID); row["agent"] != "claude" || jsonOf(t, row["agent_args"]) != `["--foo"]` {
		t.Errorf("get = %v; want agent claude and agent_args [--foo]", row)
	}
}

// TestSpawnCLIReuseFinishedFlag: --reuse-finished with an explicit id reuses
// an ended row with no session left (get: pending, a launch start, retained prior
// sessions), while --reuse-finished=false leaves it colliding with
// ErrInstanceIdCollision and no create (SR-10.1, SR-10.2; AC-REUSE-13).
func TestSpawnCLIReuseFinishedFlag(t *testing.T) {
	fakeDir := buildFakeTmux(t)
	for _, tc := range []struct {
		flag  string
		reuse bool
	}{{"--reuse-finished", true}, {"--reuse-finished=false", false}} {
		t.Run(tc.flag, func(t *testing.T) {
			historyID := uuid.NewString()
			home, id, _ := seedRowOnSocket(t, store.StateEnded, apitest.WithLifeNumber(1),
				apitest.WithSessionHistory(apitest.SessionHistorySeed{SessionID: historyID, Life: 1}))
			before := rowColumns(t, home, id)

			stdout, stderr, code := runSpawnCLI(t, home, fakeDir, withAgent("claude", "spawn", "--cwd", t.TempDir(), "--instance-id", id, tc.flag)...)

			if !tc.reuse {
				assertOnlyEnvelope(t, stdout, lastJSONLine(stderr), code, "ErrInstanceIdCollision")
				if after := rowColumns(t, home, id); jsonOf(t, after) != jsonOf(t, before) {
					t.Errorf("row = %+v; want unchanged %+v", after, before)
				}
				assertInvocationKinds(t, home)
				return
			}
			if code != 0 {
				t.Fatalf("exit = %d; stderr=%s", code, stderr)
			}
			row := getRow(t, home, fakeDir, id)
			if prior, _ := row["prior_sessions"].([]any); row["state"] != "pending" || row["launch_started_at"] == nil || len(prior) != 1 || prior[0].(map[string]any)["session_id"] != historyID {
				t.Errorf("get = %v; want pending, a launch start and the retained prior session", row)
			}
			assertInvocationKinds(t, home, "list-sessions", "new-session")
		})
	}
}

// TestSpawnCLIIdleScreenTimeout: --idle-screen-timeout-seconds records its
// whole seconds on the row, the range's top without truncation and 0 as no
// override; a negative, above-range, fractional, non-numeric or overflowing
// value, or the removed old flag (the flag package's unknown-flag error, no
// rename hint), is ErrInvalidFlags with no row and no tmux call.
func TestSpawnCLIIdleScreenTimeout(t *testing.T) {
	fakeDir := buildFakeTmux(t)
	const flag = "--idle-screen-timeout-seconds"
	for _, tc := range []struct {
		value string
		want  any
	}{{"9223372036", int64(9223372036)}, {"1", int64(1)}, {"0", nil}} {
		t.Run(tc.value, func(t *testing.T) {
			home := t.TempDir()
			id := spawnOK(t, home, fakeDir, "--cwd", t.TempDir(), flag, tc.value)
			if got := rowColumns(t, home, id).IdleScreenTimeoutSeconds; got != tc.want {
				t.Errorf("override = %v; want %v", got, tc.want)
			}
		})
	}
	const oldFlag = "--no-screen-change-timeout-seconds"
	for _, args := range [][]string{{flag, "-1"}, {flag, "9223372037"}, {flag, "1.5"}, {flag, "x"}, {flag, "99999999999999999999"}, {oldFlag, "60"}} {
		t.Run(args[0]+"="+args[1], func(t *testing.T) {
			home := t.TempDir()
			stdout, stderr, code := runSpawnCLI(t, home, fakeDir, withAgent("claude", "spawn", append([]string{"--cwd", t.TempDir()}, args...)...)...)
			env := assertOnlyEnvelope(t, stdout, lastJSONLine(stderr), code, "ErrInvalidFlags")
			if want := "flag provided but not defined: " + oldFlag[1:]; args[0] == oldFlag && env.ErrDescription != want {
				t.Errorf("err_description = %q; want %q", env.ErrDescription, want)
			}
			assertInvocationKinds(t, home)
			if ids := listIDs(t, home, fakeDir); len(ids) != 0 {
				t.Errorf("rows = %v; want none", ids)
			}
		})
	}
}

// jsonOf is v encoded as JSON.
func jsonOf(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	return string(b)
}

// TestSpawnCLISwitchResumeOutput pins the CLI notice and fresh-start envelope.
func TestSpawnCLISwitchResumeOutput(t *testing.T) {
	fakeDir := buildFakeTmux(t)
	for _, args := range [][]string{{"--resume", "S1"}, nil} {
		t.Run(jsonOf(t, args), func(t *testing.T) {
			transcript := apitest.SeedJsonlUnder(t, t.TempDir(), t.TempDir(), "S1")
			home, id, _ := seedRowOnSocket(t, store.StateEnded, apitest.WithAgent("codex"), apitest.WithLifeNumber(1),
				apitest.WithSessionHistory(apitest.SessionHistorySeed{SessionID: "S1", JSONLPath: transcript, Life: 0}))
			argv := append([]string{"spawn", "--cwd", t.TempDir(), "--instance-id", id, "--reuse-finished", "--agent", "claude", "--delivery", "busy_send", "--no-pre-trust", "--"}, args...)
			stdout, stderr, code := runSpawnCLI(t, home, fakeDir, argv...)
			var result map[string]json.RawMessage
			if code != 0 || json.Unmarshal([]byte(stdout), &result) != nil {
				t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
			}
			if string(result["instance_id"]) != jsonOf(t, id) || string(result["pre_trust"]) != `"skipped"` {
				t.Fatalf("result=%s", stdout)
			}
			if len(args) > 0 {
				if string(result["dropped_args"]) != jsonOf(t, args) {
					t.Errorf("drops=%s want %s", result["dropped_args"], jsonOf(t, args))
				}
				if stderr != "Dropped original arguments [\"--resume\" \"S1\"]: switching agents starts fresh and resumes nothing.\n" {
					t.Errorf("notice=%q", stderr)
				}
			} else if _, present := result["dropped_args"]; present || stderr != "" {
				t.Errorf("empty result=%s stderr=%q", stdout, stderr)
			}
			row := getRow(t, home, fakeDir, id)
			if row["agent"] != "claude" || row["state"] != "pending" || row["session_id"] != "" || jsonOf(t, row["prior_sessions"]) != "[]" {
				t.Errorf("fresh row=%v", row)
			}
			stored := rowColumns(t, home, id)
			if stored.AgentArgs != "[]" || stored.LifeNumber != int64(2) {
				t.Errorf("stored args=%v", stored.AgentArgs)
			}
			for _, invocation := range assertInvocationKinds(t, home, "list-sessions", "new-session") {
				if slices.Contains(invocation, "--resume") || slices.Contains(invocation, "S1") {
					t.Errorf("launch resumes old session: %q", invocation)
				}
			}
		})
	}
}

func TestSpawnCLIResumePolicyRefusals(t *testing.T) {
	fakeDir := buildFakeTmux(t)
	for _, tc := range []struct {
		name, agent, bare string
		args              []string
	}{
		{"same agent short", "claude", "-r", []string{"-rS1"}},
		{"switch print cluster", "codex", "-p", []string{"-pc"}},
		{"switch value owned long", "codex", "--resume", []string{"--append-system-prompt", "--resume", "S1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, id, _ := seedRowOnSocket(t, store.StateEnded, apitest.WithAgent(tc.agent))
			before := rowColumns(t, home, id)
			argv := append([]string{"spawn", "--agent", "claude", "--delivery", "busy_send", "--cwd", t.TempDir(), "--instance-id", id, "--reuse-finished", "--no-pre-trust", "--"}, tc.args...)
			stdout, stderr, code := runSpawnCLI(t, home, fakeDir, argv...)
			envelope := assertOnlyEnvelope(t, stdout, lastJSONLine(stderr), code, "ErrSpawnDeniedFlag")
			if envelope.ErrDescription != tc.bare || strings.Contains(envelope.ErrDescription, "-rS1") {
				t.Errorf("description=%q want bare %q", envelope.ErrDescription, tc.bare)
			}
			if jsonOf(t, rowColumns(t, home, id)) != jsonOf(t, before) {
				t.Error("refusal changed row")
			}
			assertInvocationKinds(t, home)
		})
	}
}

// b.8gf: repeatable allow values survive the CLI unchanged and remain call-only.
func TestResumeCLIAllow(t *testing.T) {
	home, fakeDir, cwd := t.TempDir(), buildFakeTmux(t), t.TempDir()
	id := "resume-allow-" + uuid.NewString()
	sid := "session-" + id
	transcript := apitest.SeedJsonlUnder(t, filepath.Join(home, ".claude"), cwd, sid)
	_, err := apitest.SeedSpawn(stateDB(home), id, store.StateEnded, cwd, "off", sid, true,
		apitest.WithTmuxSocket(spawnSocket(t, home)), apitest.WithJsonlPath(transcript), apitest.WithNoPreTrust())
	if err != nil {
		t.Fatal(err)
	}
	allow := []string{"Read(/notes/team space/**)", "", " Read(./雪,*) "}
	out, stderr, code := runSpawnCLI(t, home, fakeDir, "resume", "--instance-id", id, "--delivery", "busy_send",
		"--allow", allow[0], "--allow=", "--allow", allow[2])
	var result struct {
		InstanceID string `json:"instance_id"`
		PreTrust   string `json:"pre_trust"`
	}
	if code != 0 || stderr != "" || json.Unmarshal([]byte(out), &result) != nil || result.InstanceID != id || result.PreTrust != "skipped" {
		t.Fatalf("resume = %s, %s, %d", out, stderr, code)
	}
	invocations := assertInvocationKinds(t, home, "list-sessions", "new-session")
	argv := invocations[1]
	index := slices.Index(argv, "--settings")
	if index < 0 || index+1 >= len(argv) {
		t.Fatalf("missing launch settings: %q", argv)
	}
	var settings struct{ Permissions struct{ Allow []string } }
	if err := json.Unmarshal([]byte(argv[index+1]), &settings); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(settings.Permissions.Allow, allow) {
		t.Fatalf("allow = %q; want %q", settings.Permissions.Allow, allow)
	}
}
