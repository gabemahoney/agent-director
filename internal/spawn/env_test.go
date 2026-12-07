package spawn

import (
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
)

// TestComposeEnv: the base keys, one AGENT_DIRECTOR_LABEL_<normalised key>
// per label and ExtraEnv verbatim, the same map on every composition.
func TestComposeEnv(t *testing.T) {
	r := Resolved{SpawnParams: SpawnParams{
		InstanceID:          "id-abc",
		RelayMode:           "on",
		AgentDirectorLabels: map[string]string{"my-key": "v1", "another.k": "v2", "alreadyOK": "v3", "123numeric": "v4"},
		ExtraEnv:            map[string]string{"ANTHROPIC_API_KEY": "sk-ant-test", "FOO": "bar"},
	}}
	want := map[string]string{
		"AGENT_DIRECTOR_INSTANCE_ID":      "id-abc",
		"AGENT_DIRECTOR_RELAY_MODE":       "on",
		"AGENT_DIRECTOR_LABEL_MY_KEY":     "v1",
		"AGENT_DIRECTOR_LABEL_ANOTHER_K":  "v2",
		"AGENT_DIRECTOR_LABEL_ALREADYOK":  "v3",
		"AGENT_DIRECTOR_LABEL_123NUMERIC": "v4",
		"ANTHROPIC_API_KEY":               "sk-ant-test",
		"FOO":                             "bar",
	}
	for i := 0; i < 2; i++ {
		if got := composeEnv(r); !reflect.DeepEqual(got, want) {
			t.Fatalf("composeEnv #%d = %v; want %v", i+1, got, want)
		}
	}
}

// TestComposeEnvByAgent: a Codex launch's environment adds the agent marker and
// an empty BASH_ENV (SR-10.1), a caller's BASH_ENV and CODEX_HOME win or pass
// through verbatim; a Claude launch's environment is exactly the base keys and
// ExtraEnv, whether the agent is named or left unset.
func TestComposeEnvByAgent(t *testing.T) {
	base := map[string]string{"AGENT_DIRECTOR_INSTANCE_ID": "id-abc", "AGENT_DIRECTOR_RELAY_MODE": "on", "AGENT_DIRECTOR_LABEL_ROLE": "w"}
	with := func(extra ...string) map[string]string {
		out := map[string]string{}
		for k, v := range base {
			out[k] = v
		}
		for i := 0; i < len(extra); i += 2 {
			out[extra[i]] = extra[i+1]
		}
		return out
	}
	cases := []struct {
		name     string
		agent    string
		extraEnv map[string]string
		want     map[string]string
	}{
		{"codex", store.AgentCodex, nil, with("AGENT_DIRECTOR_AGENT", "codex", "BASH_ENV", "")},
		{"codex caller BASH_ENV wins", store.AgentCodex, map[string]string{"BASH_ENV": "/etc/be"}, with("AGENT_DIRECTOR_AGENT", "codex", "BASH_ENV", "/etc/be")},
		{"codex CODEX_HOME passes through", store.AgentCodex, map[string]string{"CODEX_HOME": "/c/h"}, with("AGENT_DIRECTOR_AGENT", "codex", "BASH_ENV", "", "CODEX_HOME", "/c/h")},
		{"claude named", store.AgentClaude, map[string]string{"FOO": "bar"}, with("FOO", "bar")},
		{"claude unset", "", map[string]string{"BASH_ENV": "/etc/be"}, with("BASH_ENV", "/etc/be")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := Resolved{SpawnParams: SpawnParams{Agent: tc.agent, InstanceID: "id-abc", RelayMode: "on",
				AgentDirectorLabels: map[string]string{"role": "w"}, ExtraEnv: tc.extraEnv}}
			if got := composeEnv(r); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("composeEnv = %v; want %v", got, tc.want)
			}
		})
	}
}

// TestLaunchEnvClaudeConfigDir pins b.uzn: composition and the saved row retain
// the selected CLAUDE_CONFIG_DIR, including the empty marker. Final creation
// translates that marker to an unset (b.otu). Fresh Claude launches inherit only
// when the key is absent; relaunches use the row. Other agents never inherit it,
// and composition never writes the caller's map.
func TestLaunchEnvClaudeConfigDir(t *testing.T) {
	composers := []struct {
		name    string
		fresh   bool // a spawn: it inherits agent-director's value and carries a row whose extra env is checked
		compose func(t *testing.T, agent string, extra map[string]string) (env, row map[string]string)
	}{
		{"ComposeLaunch", true, func(t *testing.T, agent string, extra map[string]string) (map[string]string, map[string]string) {
			e := newLaunchEnv(t)
			if agent == store.AgentCursor {
				installCompositionGateway(t)
			}
			e.r.Agent, e.r.ExtraEnv = agent, extra
			if agent != store.AgentClaude {
				e.r.Delivery = nil
			}
			c, err := ComposeLaunch(e.r, e.cfg)
			if err != nil {
				t.Fatalf("ComposeLaunch: %v", err)
			}
			return c.Create.Env, c.Row.ExtraEnv
		}},
		{"ComposeRelaunch", false, func(t *testing.T, agent string, extra map[string]string) (map[string]string, map[string]string) {
			e := newRelaunchEnv(t)
			if agent == store.AgentCursor {
				installCompositionGateway(t)
				e.row.JSONLPath = "/synthetic/s1.jsonl"
			}
			e.row.Agent, e.row.ExtraEnv, e.row.SessionID = agent, extra, "s1"
			c, err := ComposeRelaunch(RelaunchInput{Row: e.row, SessionID: "s1", Socket: e.socket, Token: relaunchToken, StoreID: relaunchStoreID}, e.cfg)
			if err != nil {
				t.Fatalf("ComposeRelaunch: %v", err)
			}
			return c.Create.Env, nil
		}},
	}
	cases := []struct {
		name, agent, inherited string
		extra                  map[string]string
		want                   string
		set                    bool // a fresh launch's env has CLAUDE_CONFIG_DIR, valued want
	}{
		{"claude inherited only", store.AgentClaude, "/inherited/cfg", nil, "/inherited/cfg", true},
		{"claude inherited, other extra_env keys", store.AgentClaude, "/inherited/cfg", map[string]string{"KEEP": "1"}, "/inherited/cfg", true},
		{"claude relative inherited kept", store.AgentClaude, "rel", nil, "rel", true},
		{"claude extra_env wins", store.AgentClaude, "/inherited/cfg", map[string]string{"CLAUDE_CONFIG_DIR": "/extra/cfg"}, "/extra/cfg", true},
		{"claude empty extra_env value kept", store.AgentClaude, "/inherited/cfg", map[string]string{"CLAUDE_CONFIG_DIR": ""}, "", true},
		{"claude neither", store.AgentClaude, "", nil, "", false},
		{"codex", store.AgentCodex, "/inherited/cfg", nil, "", false},
		{"cursor", store.AgentCursor, "/inherited/cfg", nil, "", false},
	}
	for _, c := range composers {
		for _, tc := range cases {
			t.Run(c.name+"/"+tc.name, func(t *testing.T) {
				t.Setenv("CLAUDE_CONFIG_DIR", tc.inherited)
				extra := maps.Clone(tc.extra)
				env, row := c.compose(t, tc.agent, extra)
				want, wantSet := tc.want, tc.set
				if _, ok := tc.extra["CLAUDE_CONFIG_DIR"]; !c.fresh && !ok {
					want, wantSet = "", false
				}
				if got, set := env["CLAUDE_CONFIG_DIR"]; set != wantSet || got != want {
					t.Errorf("env CLAUDE_CONFIG_DIR = %q (set %v); want %q (set %v)", got, set, want, wantSet)
				}
				if got, set := row["CLAUDE_CONFIG_DIR"]; c.fresh && (set != tc.set || got != tc.want) {
					t.Errorf("row extra env CLAUDE_CONFIG_DIR = %q (set %v); want %q (set %v)", got, set, tc.want, tc.set)
				}
				if !maps.Equal(extra, tc.extra) {
					t.Errorf("caller's extra env = %v after the composition; want unchanged %v", extra, tc.extra)
				}
			})
		}
	}
}

// b.otu: an empty Claude selection becomes an unset only at final creation;
// the caller and saved selection retain the marker for pre-trust and resume.
func TestCreateClaudeConfigDirSelection(t *testing.T) {
	for _, path := range []string{"fresh", "relaunch"} {
		for _, tc := range []struct {
			name, agent string
			selection   map[string]string
			unset       bool
		}{
			{"empty", store.AgentClaude, map[string]string{"CLAUDE_CONFIG_DIR": ""}, true},
			{"missing", store.AgentClaude, nil, false},
			{"selected", store.AgentClaude, map[string]string{"CLAUDE_CONFIG_DIR": "/selected/config"}, false},
			{"codex empty", store.AgentCodex, map[string]string{"CLAUDE_CONFIG_DIR": ""}, false},
		} {
			t.Run(path+"/"+tc.name, func(t *testing.T) {
				t.Setenv("CLAUDE_CONFIG_DIR", "")
				extra := map[string]string{"KEEP": "value", "OTHER_EMPTY": ""}
				maps.Copy(extra, tc.selection)
				before := maps.Clone(extra)
				var create tmuxfix.SocketCall
				var saved map[string]string
				if path == "fresh" {
					e := newLaunchEnv(t)
					e.r.Agent, e.r.ExtraEnv, e.r.NoPreTrust = tc.agent, extra, true
					if tc.agent != store.AgentClaude {
						e.r.Delivery = nil
					}
					setLaunchPath(&e.cfg, tc.agent, unsupportedLaunchProgram(t))
					id := e.mustLaunch()
					create, saved = e.onlyCreate(), e.row(id).ExtraEnv
				} else {
					e := newRelaunchEnv(t)
					e.row.Agent, e.row.ExtraEnv = tc.agent, extra
					if out := e.relaunch("session-config-selection"); out.Kind != CreateLabelled {
						t.Fatalf("Relaunch kind = %v (cause %v)", out.Kind, out.Cause)
					}
					create, saved = e.onlyCreate(), e.row.ExtraEnv
				}
				want, wantSet := tc.selection["CLAUDE_CONFIG_DIR"]
				if tc.unset {
					wantSet = false
				}
				if got, set := create.Envs["CLAUDE_CONFIG_DIR"]; got != want || set != wantSet {
					t.Errorf("final create CLAUDE_CONFIG_DIR = %q (set %v); want %q (set %v)", got, set, want, wantSet)
				}
				if got := slices.Contains(create.UnsetEnv, "CLAUDE_CONFIG_DIR"); got != tc.unset {
					t.Errorf("final create UnsetEnv = %v; want CLAUDE_CONFIG_DIR unset %v", create.UnsetEnv, tc.unset)
				}
				if value, set := create.Envs["OTHER_EMPTY"]; create.Envs["KEEP"] != "value" || !set || value != "" || slices.Contains(create.UnsetEnv, "OTHER_EMPTY") {
					t.Errorf("unrelated environment changed: env=%v unset=%v", create.Envs, create.UnsetEnv)
				}
				if !maps.Equal(extra, before) || !maps.Equal(saved, before) {
					t.Errorf("selection changed: caller=%v saved=%v want=%v", extra, saved, before)
				}
			})
		}
	}
}

// Force the compatibility path so native Prepare cannot replace the marker.
func unsupportedLaunchProgram(t *testing.T) string {
	t.Helper()
	program := filepath.Join(t.TempDir(), "agent")
	if err := os.WriteFile(program, []byte("#!/bin/sh\nprintf '%s\\n' '0.0.0 (unsupported test version)'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	return program
}

func TestNormalizeLabelKey(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"foo", "FOO"},
		{"my-key", "MY_KEY"},
		{"a.b.c", "A_B_C"},
		{"123x", "123X"},
		{"foo  bar", "FOO__BAR"},
		{"", ""},
	}
	for _, tc := range cases {
		if got := normalizeLabelKey(tc.in); got != tc.want {
			t.Errorf("normalizeLabelKey(%q) = %q; want %q", tc.in, got, tc.want)
		}
	}
}
