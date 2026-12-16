package config_test

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// TestValidateTemplateName accepts plain names and refuses empty, dot,
// separator and traversal names with ErrTemplateNameUnsafe.
func TestValidateTemplateName(t *testing.T) {
	for _, name := range []string{"dev", "prod-2", "a", "long_name_42"} {
		if err := config.ValidateTemplateName(name); err != nil {
			t.Errorf("ValidateTemplateName(%q) = %v; want nil", name, err)
		}
	}
	for _, name := range []string{"", ".", "..", ".hidden", "foo/bar", `foo\bar`, "foo..bar", "../escape"} {
		if err := config.ValidateTemplateName(name); !errors.Is(err, config.ErrTemplateNameUnsafe) {
			t.Errorf("ValidateTemplateName(%q) = %v; want ErrTemplateNameUnsafe", name, err)
		}
	}
}

// TestTemplatesDir: the templates dir is <HOME>/.config/agent-director/templates,
// whatever XDG_CONFIG_HOME says; no HOME returns an error and no path.
func TestTemplatesDir(t *testing.T) {
	home := t.TempDir()
	cases := []struct {
		name, home, xdg, want string
	}{
		{"HOME set", home, "", filepath.Join(home, ".config", "agent-director", "templates")},
		{"HOME set, XDG_CONFIG_HOME elsewhere", home, filepath.Join(t.TempDir(), "xdg"), filepath.Join(home, ".config", "agent-director", "templates")},
		{"HOME empty", "", "", ""},
		{"HOME empty, XDG_CONFIG_HOME set", "", filepath.Join(t.TempDir(), "xdg"), ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", tc.home)
			t.Setenv("XDG_CONFIG_HOME", tc.xdg)

			if got, err := config.TemplatesDir(); got != tc.want || (err != nil) != (tc.home == "") {
				t.Errorf("TemplatesDir() = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestEnsureTemplatesDirCreatesUnderConfigDir: on a bare HOME, EnsureTemplatesDir
// creates <HOME>/.config/agent-director/templates and nothing else, and never
// the old default directory, even with XDG_CONFIG_HOME set elsewhere.
func TestEnsureTemplatesDirCreatesUnderConfigDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(t.TempDir(), "xdg"))

	got, err := config.EnsureTemplatesDir()

	want := filepath.Join(home, ".config", "agent-director", "templates")
	if err != nil || got != want {
		t.Fatalf("EnsureTemplatesDir = %q, %v; want %q", got, err, want)
	}
	if info, err := os.Stat(want); err != nil || !info.IsDir() {
		t.Errorf("stat %s: %v, %v; want a directory", want, info, err)
	}
	var found []string
	err = filepath.WalkDir(home, func(p string, _ os.DirEntry, werr error) error {
		if rel, rerr := filepath.Rel(home, p); werr == nil && rerr == nil && rel != "." {
			found = append(found, rel)
		}
		return werr
	})
	wantTree := []string{".config", filepath.Join(".config", "agent-director"), filepath.Join(".config", "agent-director", "templates")}
	if err != nil || !slices.Equal(found, wantTree) {
		t.Errorf("HOME holds %v (walk error %v); want only %v", found, err, wantTree)
	}
}

func TestEnsureTemplatesDirIsIdempotent(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	first, err := config.EnsureTemplatesDir()
	if err != nil {
		t.Fatalf("first EnsureTemplatesDir: %v", err)
	}
	if info, err := os.Stat(first); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("stat %s: %v, %v; want mode 0700", first, info, err)
	}
	second, err := config.EnsureTemplatesDir()
	if err != nil || first != second {
		t.Errorf("second EnsureTemplatesDir = %q, %v; want %q", second, err, first)
	}
}

// TestLoadTemplate: a missing file is ErrTemplateNotFound and an unsafe name
// ErrTemplateNameUnsafe; an unknown key, a bad relay_mode, or a per-call key
// (SR-5.1, SR-10.1: named, so a future TemplateFile field cannot silently
// re-enable it) is ErrTemplateMalformed.
func TestLoadTemplate(t *testing.T) {
	cases := []struct {
		name, body string // body "" writes no file
		want       error
		inErr      string
	}{
		{"absent", "", config.ErrTemplateNotFound, ""},
		{"../escape", "", config.ErrTemplateNameUnsafe, ""},
		{"rogue", "cwd = \"/tmp\"\nmystery_field = \"wat\"\n", config.ErrTemplateMalformed, ""},
		{"bad", `relay_mode = "bogus"`, config.ErrTemplateMalformed, ""},
		{"session", "cwd = \"/tmp\"\ntmux_session_name = \"rogue-name\"\n", config.ErrTemplateMalformed, "tmux_session_name"},
		{"reuse", "cwd = \"/tmp\"\nreuse_finished = true\n", config.ErrTemplateMalformed, "reuse_finished"},
		{"reuse-dashed", "cwd = \"/tmp\"\nreuse-finished = true\n", config.ErrTemplateMalformed, "reuse-finished"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := templatesDir(t)
			if tc.body != "" {
				writeTemplate(t, dir, tc.name, tc.body)
			}
			_, err := config.LoadTemplate(tc.name)
			if !errors.Is(err, tc.want) || !strings.Contains(err.Error(), tc.inErr) {
				t.Fatalf("err = %v; want %v naming %q", err, tc.want, tc.inErr)
			}
		})
	}
}

// TestLoadTemplateUnreadable covers b.tnw: read failures have their own identity,
// distinct from a missing Template or invalid TOML, and retain the OS error.
func TestLoadTemplateUnreadable(t *testing.T) {
	for _, kind := range []string{"mode-000", "directory"} {
		t.Run(kind, func(t *testing.T) {
			if kind == "mode-000" && os.Geteuid() == 0 {
				t.Skip("root can read mode-000 Templates; run as an unprivileged user")
			}
			const name = "unreadable"
			dir := templatesDir(t)
			path := filepath.Join(dir, name+".toml")
			if kind == "directory" {
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatal(err)
				}
			} else {
				writeTemplate(t, dir, name, apitest.TemplateBody(apitest.TemplateFields{}))
				if err := os.Chmod(path, 0); err != nil {
					t.Fatal(err)
				}
			}
			_, readErr := os.ReadFile(path)
			if readErr == nil {
				t.Fatal("fixture is readable; want an OS read error")
			}

			_, err := config.LoadTemplate(name)

			if !errors.Is(err, config.ErrTemplateUnreadable) {
				t.Errorf("LoadTemplate = %v; want ErrTemplateUnreadable", err)
			}
			if errors.Is(err, config.ErrTemplateMalformed) || errors.Is(err, config.ErrTemplateNotFound) {
				t.Errorf("LoadTemplate = %v; read failure must not be malformed or missing", err)
			}
			if err == nil || !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), readErr.Error()) {
				t.Errorf("LoadTemplate = %v; want Template %q and OS error %q", err, name, readErr)
			}
		})
	}
}

func TestLoadTemplateValidFileDecodes(t *testing.T) {
	dir := templatesDir(t)
	writeTemplate(t, dir, "valid", apitest.TemplateBody(apitest.TemplateFields{
		CWD:         "/tmp",
		RelayMode:   "off",
		Agent:       "claude",
		AgentArgs:   []string{"--model", "opus"},
		Labels:      map[string]string{"project": "foo"},
		Permissions: &config.TemplatePermissions{Allow: []string{"Bash(jq)"}},
	}))

	tf, err := config.LoadTemplate("valid")

	if err != nil {
		t.Fatalf("LoadTemplate: %v", err)
	}
	if tf.CWD != "/tmp" || tf.RelayMode != "off" || tf.Agent != "claude" {
		t.Errorf("scalars: %+v", tf)
	}
	if !slices.Equal(tf.AgentArgs, []string{"--model", "opus"}) {
		t.Errorf("AgentArgs: %v", tf.AgentArgs)
	}
	if tf.AgentDirectorLabels["project"] != "foo" {
		t.Errorf("Labels: %v", tf.AgentDirectorLabels)
	}
	if tf.Permissions == nil || tf.Permissions.Allow[0] != "Bash(jq)" {
		t.Errorf("Permissions: %+v", tf.Permissions)
	}
}

// Delivery is validated after send_mode and agent, before any merge can hide it.
func TestLoadTemplateDelivery(t *testing.T) {
	busy, typed, empty, bad := "busy_send", "typed", "", "later"
	for _, tc := range []struct {
		name   string
		fields apitest.TemplateFields
		want   error
		phrase string
	}{
		{"omitted", apitest.TemplateFields{Agent: "codex"}, nil, ""},
		{"claude-busy", apitest.TemplateFields{Agent: "claude", Delivery: &busy}, nil, ""},
		{"claude-typed", apitest.TemplateFields{Agent: "claude", Delivery: &typed}, nil, ""},
		{"agentless", apitest.TemplateFields{Delivery: &busy}, nil, ""},
		{"empty", apitest.TemplateFields{Delivery: &empty}, config.ErrTemplateMalformed, `delivery=""`},
		{"unknown", apitest.TemplateFields{Delivery: &bad}, config.ErrTemplateMalformed, `delivery="later"`},
		{"codex", apitest.TemplateFields{Agent: "codex", Delivery: &busy}, config.ErrTemplateMalformed, "requires agent claude or no agent"},
		{"cursor", apitest.TemplateFields{Agent: "cursor", Delivery: &typed}, config.ErrTemplateMalformed, "requires agent claude or no agent"},
		{"droid", apitest.TemplateFields{Agent: "droid", Delivery: &busy}, config.ErrTemplateMalformed, "requires agent claude or no agent"},
		{"opencode", apitest.TemplateFields{Agent: "opencode", Delivery: &typed}, config.ErrTemplateMalformed, "requires agent claude or no agent"},
		{"send-mode-first", apitest.TemplateFields{SendMode: &bad, Agent: "unknown", Delivery: &empty}, config.ErrTemplateMalformed, `send_mode="later"`},
		{"agent-first", apitest.TemplateFields{Agent: "unknown", Delivery: &empty}, config.ErrTemplateMalformed, `agent="unknown"`},
		{"args-owner-first", apitest.TemplateFields{AgentArgs: []string{"--model", "x"}, Delivery: &empty}, config.ErrTemplateAgentMissing, "agent_args"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := apitest.TemplateBody(tc.fields)
			path, err := apitest.SeedTemplate(templatesDir(t), tc.name, body)
			if err != nil {
				t.Fatal(err)
			}
			got, err := config.LoadTemplate(tc.name)
			if !errors.Is(err, tc.want) {
				t.Fatalf("LoadTemplate = %+v, %v; want %v", got, err, tc.want)
			}
			if tc.want != nil {
				if !strings.Contains(err.Error(), tc.phrase) {
					t.Errorf("error %q; want %q", err, tc.phrase)
				}
			} else if !reflect.DeepEqual(got.Delivery, tc.fields.Delivery) || got.Agent != tc.fields.Agent {
				t.Errorf("loaded agent/delivery = %q/%v; want %q/%v", got.Agent, got.Delivery, tc.fields.Agent, tc.fields.Delivery)
			}
			if after, err := os.ReadFile(path); err != nil || string(after) != body {
				t.Errorf("load changed Template: %q, %v", after, err)
			}
		})
	}
}

// oldTemplateKeyText is LoadTemplate's refusal of the old claude_args key
// (SR-4.3) for template name: it names the key that replaced it.
func oldTemplateKeyText(name string) string {
	return config.ErrTemplateMalformed.Error() + ": " + name + ": claude_args is no longer accepted; use agent_args"
}

// TestLoadTemplateRefusesOldKeys is the SR-4.3 template refusal: claude_args,
// in any letter case and beside any other keys, is ErrTemplateMalformed
// naming agent_args, and is never read as the new key. The refusal comes at
// the unknown-key check, before the relay_mode check.
func TestLoadTemplateRefusesOldKeys(t *testing.T) {
	args := []string{"--model", "opus"}
	cases := []struct {
		name   string
		fields apitest.TemplateFields
	}{
		{"lower", apitest.TemplateFields{RawKeys: []string{`claude_args = ["--model", "opus"]`}}},
		{"empty_list", apitest.TemplateFields{RawKeys: []string{`claude_args = []`}}},
		{"upper", apitest.TemplateFields{RawKeys: []string{`CLAUDE_ARGS = ["--model", "opus"]`}}},
		{"mixed", apitest.TemplateFields{RawKeys: []string{`Claude_Args = ["--model", "opus"]`}}},
		{"capitalised", apitest.TemplateFields{RawKeys: []string{`Claude_args = ["--model", "opus"]`}}},
		{"beside_valid_fields", apitest.TemplateFields{CWD: "/tmp", RelayMode: "on", Labels: map[string]string{"team": "x"},
			RawKeys: []string{`claude_args = ["--model", "opus"]`}}},
		{"both_old_and_new", apitest.TemplateFields{AgentArgs: args, RawKeys: []string{`claude_args = ["--model", "opus"]`}}},
		{"both_new_then_old", apitest.TemplateFields{RawKeys: []string{`agent_args = ["--model", "opus"]`, `claude_args = ["--model", "opus"]`}}},
		{"both_old_then_new", apitest.TemplateFields{RawKeys: []string{`claude_args = ["--model", "opus"]`, `agent_args = ["--model", "opus"]`}}},
		{"both_upper_old_and_new", apitest.TemplateFields{AgentArgs: args, RawKeys: []string{`CLAUDE_ARGS = ["--model", "opus"]`}}},
		{"old_key_in_two_spellings", apitest.TemplateFields{RawKeys: []string{`claude_args = ["--a"]`, `CLAUDE_ARGS = ["--b"]`}}},
		{"beside_bad_relay_mode", apitest.TemplateFields{RelayMode: "bogus", RawKeys: []string{`claude_args = ["--model", "opus"]`}}},
		{"beside_another_unknown_key", apitest.TemplateFields{RawKeys: []string{`mystery_field = "wat"`, `claude_args = ["--model", "opus"]`}}},
		{"another_unknown_key_after", apitest.TemplateFields{RawKeys: []string{`claude_args = ["--model", "opus"]`, `mystery_field = "wat"`}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			writeTemplate(t, templatesDir(t), tc.name, apitest.TemplateBody(tc.fields))

			_, err := config.LoadTemplate(tc.name)

			if !errors.Is(err, config.ErrTemplateMalformed) || err.Error() != oldTemplateKeyText(tc.name) {
				t.Fatalf("err = %v\nwant  %s", err, oldTemplateKeyText(tc.name))
			}
		})
	}
}

// TestLoadTemplateLoadsAgent: agent loads as claude, codex, cursor or droid, in any letter
// case of the key, with or without agent_args (SR-1.1, SR-1.3 step 2); a
// template naming no agent supplies none, an empty agent_args needing no
// agent. agent_args load as the template's agent arguments, alone or beside
// the other fields.
func TestLoadTemplateLoadsAgent(t *testing.T) {
	args := []string{"--model", "opus", "--verbose"}
	cases := []struct {
		name   string
		fields apitest.TemplateFields
		want   config.TemplateFile
	}{
		{"claude", apitest.TemplateFields{Agent: "claude"}, config.TemplateFile{Agent: "claude"}},
		{"codex", apitest.TemplateFields{Agent: "codex"}, config.TemplateFile{Agent: "codex"}},
		{"droid", apitest.TemplateFields{Agent: "droid"}, config.TemplateFile{Agent: "droid"}},
		{"opencode", apitest.TemplateFields{Agent: "opencode"}, config.TemplateFile{Agent: "opencode"}},
		{"cursor", apitest.TemplateFields{Agent: "cursor"}, config.TemplateFile{Agent: "cursor"}},
		{"cursor_with_args", apitest.TemplateFields{Agent: "cursor", AgentArgs: []string{"--model", "x"}}, config.TemplateFile{Agent: "cursor", AgentArgs: []string{"--model", "x"}}},
		{"upper_case_key", apitest.TemplateFields{RawKeys: []string{`AGENT = "codex"`}}, config.TemplateFile{Agent: "codex"}},
		{"no_agent_supplies_none", apitest.TemplateFields{CWD: "/tmp"}, config.TemplateFile{CWD: "/tmp"}},
		{"empty_agent_is_none", apitest.TemplateFields{RawKeys: []string{`agent = ""`}}, config.TemplateFile{}},
		{"empty_agent_args_without_agent", apitest.TemplateFields{RawKeys: []string{`agent_args = []`}},
			config.TemplateFile{AgentArgs: []string{}}},
		{"agent_args_with_claude", apitest.TemplateFields{Agent: "claude", AgentArgs: args},
			config.TemplateFile{Agent: "claude", AgentArgs: args}},
		{"agent_args_with_codex", apitest.TemplateFields{Agent: "codex", AgentArgs: []string{"--x"}},
			config.TemplateFile{Agent: "codex", AgentArgs: []string{"--x"}}},
		{"agent_args_upper_case_key", apitest.TemplateFields{Agent: "claude", RawKeys: []string{`AGENT_ARGS = ["--model", "opus", "--verbose"]`}},
			config.TemplateFile{Agent: "claude", AgentArgs: args}},
		{"beside_other_fields", apitest.TemplateFields{Agent: "claude", AgentArgs: args, CWD: "/tmp", RelayMode: "on"},
			config.TemplateFile{Agent: "claude", AgentArgs: args, CWD: "/tmp", RelayMode: "on"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			writeTemplate(t, templatesDir(t), tc.name, apitest.TemplateBody(tc.fields))

			tf, err := config.LoadTemplate(tc.name)

			if err != nil || !reflect.DeepEqual(tf, tc.want) {
				t.Fatalf("LoadTemplate = %+v, %v; want %+v", tf, err, tc.want)
			}
		})
	}
}

// TestLoadTemplateRefusesAgent: an agent other than exactly claude, codex, cursor or droid is
// ErrTemplateMalformed, and agent_args with no agent is ErrTemplateAgentMissing
// (never ErrTemplateMalformed), each with its exact text (SR-1.3 step 2). The
// checks run in load order, relay_mode then agent then agent_args without an
// agent, so each row beside an earlier failure reports the earlier one.
func TestLoadTemplateRefusesAgent(t *testing.T) {
	const deliveryAdvice = "; for a Claude launch, also state delivery as busy_send or typed in the template or on the call"
	const missingText = "agent_args are set but the template names no agent; " +
		`add agent = "claude", "codex" or "cursor", or remove agent_args` + deliveryAdvice
	args := []string{"--model", "opus"}
	cases := []struct {
		name   string
		fields apitest.TemplateFields
		want   error
		text   string // what follows "<name>: "
	}{
		{"droid_wrong_case", apitest.TemplateFields{Agent: "Droid"}, config.ErrTemplateMalformed, `agent="Droid" (want claude, codex or cursor)` + deliveryAdvice},
		{"opencode_wrong_case", apitest.TemplateFields{Agent: "OpenCode"}, config.ErrTemplateMalformed, `agent="OpenCode" (want claude, codex or cursor)` + deliveryAdvice},
		{"opencode_padded", apitest.TemplateFields{Agent: " opencode"}, config.ErrTemplateMalformed, `agent=" opencode" (want claude, codex or cursor)` + deliveryAdvice},
		{"cursor_wrong_case", apitest.TemplateFields{Agent: "Cursor"}, config.ErrTemplateMalformed, `agent="Cursor" (want claude, codex or cursor)` + deliveryAdvice},
		{"wrong_case", apitest.TemplateFields{Agent: "Claude"}, config.ErrTemplateMalformed, `agent="Claude" (want claude, codex or cursor)` + deliveryAdvice},
		{"upper_case_value", apitest.TemplateFields{Agent: "CODEX"}, config.ErrTemplateMalformed, `agent="CODEX" (want claude, codex or cursor)` + deliveryAdvice},
		{"padded_before", apitest.TemplateFields{Agent: " claude"}, config.ErrTemplateMalformed, `agent=" claude" (want claude, codex or cursor)` + deliveryAdvice},
		{"padded_after", apitest.TemplateFields{Agent: "codex "}, config.ErrTemplateMalformed, `agent="codex " (want claude, codex or cursor)` + deliveryAdvice},
		{"unknown", apitest.TemplateFields{Agent: "gpt"}, config.ErrTemplateMalformed, `agent="gpt" (want claude, codex or cursor)` + deliveryAdvice},
		{"unknown_with_agent_args", apitest.TemplateFields{Agent: "gpt", AgentArgs: args}, config.ErrTemplateMalformed,
			`agent="gpt" (want claude, codex or cursor)` + deliveryAdvice},
		{"agent_args_without_agent", apitest.TemplateFields{AgentArgs: args}, config.ErrTemplateAgentMissing, missingText},
		{"agent_args_beside_empty_agent", apitest.TemplateFields{AgentArgs: args, RawKeys: []string{`agent = ""`}},
			config.ErrTemplateAgentMissing, missingText},
		{"agent_args_without_agent_beside_other_fields", apitest.TemplateFields{AgentArgs: args, CWD: "/tmp", RelayMode: "on"},
			config.ErrTemplateAgentMissing, missingText},
		// Adjacent pairs of the load order: relay_mode, agent, agent_args without agent.
		{"bad_relay_mode_and_bad_agent", apitest.TemplateFields{RelayMode: "bogus", Agent: "gpt"}, config.ErrTemplateMalformed,
			`relay_mode="bogus" (want on/off)`},
		{"bad_relay_mode_and_agent_args_without_agent", apitest.TemplateFields{RelayMode: "bogus", AgentArgs: args}, config.ErrTemplateMalformed,
			`relay_mode="bogus" (want on/off)`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			writeTemplate(t, templatesDir(t), tc.name, apitest.TemplateBody(tc.fields))

			_, err := config.LoadTemplate(tc.name)

			want := tc.want.Error() + ": " + tc.name + ": " + tc.text
			if !errors.Is(err, tc.want) || err.Error() != want {
				t.Fatalf("err = %v\nwant  %s", err, want)
			}
			if tc.want == config.ErrTemplateAgentMissing && errors.Is(err, config.ErrTemplateMalformed) {
				t.Errorf("err = %v is also ErrTemplateMalformed", err)
			}
		})
	}
}

// templateCaseVariantText is LoadTemplate's refusal of template name setting
// keys under names that differ only in letter case (b.2u1), each of groups
// listing one key's names.
func templateCaseVariantText(name string, groups ...string) string {
	return config.ErrTemplateMalformed.Error() + ": " + name + ": " +
		caseVariantTextExcept("[extra_env] and [labels]", groups...)
}

// TestLoadTemplateRefusesCaseVariantKeys is the b.2u1 regression: a key set
// under names differing only in letter case is ErrTemplateMalformed naming
// them in file order, with one text on each of 100 loads (once random).
func TestLoadTemplateRefusesCaseVariantKeys(t *testing.T) {
	cases := []struct{ name, body, want string }{
		{"two_key_spellings", "RELAY_MODE = \"on\"\nrelay_mode = \"off\"\n",
			templateCaseVariantText("two_key_spellings", "RELAY_MODE and relay_mode")},
		// The relay_mode check would have checked whichever value the decoder kept.
		{"refused_value_under_one_name", "RELAY_MODE = \"on\"\nrelay_mode = \"bogus\"\n",
			templateCaseVariantText("refused_value_under_one_name", "RELAY_MODE and relay_mode")},
		{"agent_two_spellings", "AGENT = \"claude\"\nagent = \"codex\"\n",
			templateCaseVariantText("agent_two_spellings", "AGENT and agent")},
		// The agent check would have checked whichever value the decoder kept.
		{"agent_refused_value_under_one_name", "AGENT = \"gpt\"\nagent = \"claude\"\n",
			templateCaseVariantText("agent_refused_value_under_one_name", "AGENT and agent")},
		{"three_key_spellings", "cwd = \"/a\"\nCWD = \"/b\"\nCwd = \"/c\"\n",
			templateCaseVariantText("three_key_spellings", "cwd, CWD and Cwd")},
		{"two_table_spellings", "[permissions]\nallow = [\"a\"]\n\n[Permissions]\nallow = [\"b\"]\n",
			templateCaseVariantText("two_table_spellings", "[permissions] allow and [Permissions] allow")},
		{"two_nested_key_spellings", "[permissions]\nallow = [\"a\"]\nALLOW = [\"b\"]\n",
			templateCaseVariantText("two_nested_key_spellings", "[permissions] allow and [permissions] ALLOW")},
		{"map_table_two_spellings", "[extra_env]\nFOO = \"a\"\n\n[EXTRA_ENV]\nFOO = \"b\"\n",
			templateCaseVariantText("map_table_two_spellings", "[extra_env] FOO and [EXTRA_ENV] FOO")},
		{"map_table_dotted", "labels.team = \"a\"\n\n[LABELS]\nteam = \"b\"\n",
			templateCaseVariantText("map_table_dotted", "[labels] team and [LABELS] team")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			writeTemplate(t, templatesDir(t), tc.name, tc.body)
			for i := range 100 {
				_, err := config.LoadTemplate(tc.name)
				if !errors.Is(err, config.ErrTemplateMalformed) || err.Error() != tc.want {
					t.Fatalf("load %d: err = %v\nwant       %s", i+1, err, tc.want)
				}
			}
		})
	}
}

// TestLoadTemplateRefusesCaseVariantKeysWithWrongTypes: b.4op requires the same
// case-variant refusal on every load even when both spellings have wrong types.
func TestLoadTemplateRefusesCaseVariantKeysWithWrongTypes(t *testing.T) {
	// Serial: templatesDir sets HOME with t.Setenv.
	for _, tc := range []struct{ name, body, group string }{
		{"wrong_types", apitest.TemplateBody(apitest.TemplateFields{RawKeys: []string{"RELAY_MODE = 1", "relay_mode = true"}}), "RELAY_MODE and relay_mode"},
		{"pointer_field", "[Permissions]\nallow = 1\n[permissions]\nALLOW = true\n", "[Permissions] allow and [permissions] ALLOW"},
		{"map_field", "[extra_env]\nFOO = 1\n[EXTRA_ENV]\nFOO = true\n", "[extra_env] FOO and [EXTRA_ENV] FOO"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeTemplate(t, templatesDir(t), tc.name, tc.body)
			want := templateCaseVariantText(tc.name, tc.group)
			for i := range 50 {
				_, err := config.LoadTemplate(tc.name)
				if !errors.Is(err, config.ErrTemplateMalformed) || err.Error() != want {
					t.Fatalf("load %d: err = %v\nwant       %s", i+1, err, want)
				}
			}
		})
	}
}

// b.4op: map entries keep their case, unknown fields do not participate,
// and neither ordinary type errors nor syntax errors become duplicate refusals.
func TestLoadTemplatePreservesDecodeErrors(t *testing.T) {
	for _, body := range []string{
		apitest.TemplateBody(apitest.TemplateFields{RawKeys: []string{"relay_mode = 1"}}),
		apitest.TemplateBody(apitest.TemplateFields{RawKeys: []string{"unknown = 1", "UNKNOWN = true", "relay_mode = 1"}}),
		"relay_mode = 1\n[extra_env]\nFOO = 'a'\nfoo = 'b'\n[labels]\nTeam = 'x'\nteam = 'y'\n",
		"relay_mode = 1\n[[extra_env]]\nFOO = 'a'\n[[extra_env]]\nFOO = 'b'\n",
		apitest.TemplateBody(apitest.TemplateFields{RawKeys: []string{"RELAY_MODE = 1", "relay_mode = true", "key = [unclosed"}}),
		"[[permissions]]\nallow = 1\nALLOW = true\n",
		"permissions = [{ allow = 1, ALLOW = true }]\n",
		"relay_mode = 1\n[[extra_env]]\nFOO = 'a'\n[EXTRA_ENV]\nFOO = 'b'\n",
		"relay_mode = 1\nextra_env = [{ FOO = 'a' }]\nEXTRA_ENV = { FOO = 'b' }\n",
		"relay_mode = 1\nextra_env = 1\nEXTRA_ENV = { FOO = 'b' }\n",
	} {
		const name = "decode_error"
		writeTemplate(t, templatesDir(t), name, body)
		var tf config.TemplateFile
		_, cause := toml.Decode(body, &tf)
		if cause == nil {
			t.Fatal("fixture must fail typed decoding")
		}
		want := config.ErrTemplateMalformed.Error() + ": " + name + ": " + cause.Error()
		if _, err := config.LoadTemplate(name); !errors.Is(err, config.ErrTemplateMalformed) || err.Error() != want {
			t.Fatalf("err = %v; want original decode error %s", err, want)
		}
	}
}

// TestLoadTemplateLoadsCaseVariantNames: one non-lowercase spelling loads as
// its field, map keys differing in case are separate entries, and one table
// under two spellings setting different keys merges, on each of 100 loads.
func TestLoadTemplateLoadsCaseVariantNames(t *testing.T) {
	cases := []struct {
		name, body string
		want       config.TemplateFile
	}{
		{"single_spellings", "RELAY_MODE = \"on\"\nCWD = \"/tmp\"\n\n[Permissions]\nALLOW = [\"Bash(jq)\"]\n",
			config.TemplateFile{CWD: "/tmp", RelayMode: "on",
				Permissions: &config.TemplatePermissions{Allow: []string{"Bash(jq)"}}}},
		{"map_keys", "[extra_env]\nFOO = \"a\"\nfoo = \"b\"\n\n[labels]\nTeam = \"x\"\nteam = \"y\"\n",
			config.TemplateFile{ExtraEnv: map[string]string{"FOO": "a", "foo": "b"},
				AgentDirectorLabels: map[string]string{"Team": "x", "team": "y"}}},
		{"tables_different_keys",
			"[extra_env]\nFOO = \"a\"\n\n[EXTRA_ENV]\nBAR = \"b\"\n\n[permissions]\nallow = [\"x\"]\n\n[PERMISSIONS]\ndeny = [\"y\"]\n",
			config.TemplateFile{ExtraEnv: map[string]string{"FOO": "a", "BAR": "b"},
				Permissions: &config.TemplatePermissions{Allow: []string{"x"}, Deny: []string{"y"}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			writeTemplate(t, templatesDir(t), tc.name, tc.body)
			for i := range 100 {
				tf, err := config.LoadTemplate(tc.name)
				if err != nil || !reflect.DeepEqual(tf, tc.want) {
					t.Fatalf("load %d: LoadTemplate = %+v, %v; want %+v", i+1, tf, err, tc.want)
				}
			}
		})
	}
}

// TestTemplateMapTablesMatchTemplateFile: every TemplateFile map field, at any
// depth, loads FOO and foo as two entries, as only a top-level table named in
// templateMapTables does. The refusal texts above pin the list's contents.
func TestTemplateMapTablesMatchTemplateFile(t *testing.T) {
	var walk func(typ reflect.Type, path string, index []int)
	walk = func(typ reflect.Type, path string, index []int) {
		for i := range typ.NumField() {
			f := typ.Field(i)
			name, _, _ := strings.Cut(f.Tag.Get("toml"), ",")
			if path != "" {
				name = path + "." + name
			}
			at := append(slices.Clone(index), i)
			ft := f.Type
			if ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			switch ft.Kind() {
			case reflect.Struct:
				walk(ft, name, at)
			case reflect.Map:
				t.Run(name, func(t *testing.T) {
					writeTemplate(t, templatesDir(t), "map", "["+name+"]\nFOO = \"a\"\nfoo = \"b\"\n")
					tf, err := config.LoadTemplate("map")
					var got any
					if v, ferr := reflect.ValueOf(tf).FieldByIndexErr(at); ferr == nil {
						got = v.Interface()
					}
					if want := map[string]string{"FOO": "a", "foo": "b"}; err != nil || !reflect.DeepEqual(got, want) {
						t.Errorf("[%s] FOO and foo: LoadTemplate = %v, %v; want %v. A map field must be a top-level"+
							" table named in templateMapTables: decoderKey keeps key names as written only there", name, got, err, want)
					}
				})
			}
		}
	}
	walk(reflect.TypeOf(config.TemplateFile{}), "", nil)
}

// templatesDir points HOME at a temp dir and returns its templates dir.
func templatesDir(t *testing.T) string {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	dir, err := config.EnsureTemplatesDir()
	if err != nil {
		t.Fatalf("EnsureTemplatesDir: %v", err)
	}
	return dir
}

// writeTemplate writes body as <dir>/<name>.toml.
func writeTemplate(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name+".toml"), []byte(body), 0o600); err != nil {
		t.Fatalf("seed: %v", err)
	}
}
