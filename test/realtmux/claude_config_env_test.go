package realtmux_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// Only the actual launch writes the receipt; the version probe exits first.
// The global-file rule models Claude's documented resolution, not a live login.
const claudeConfigReceiptScript = `#!/usr/bin/env python3
import json, os, pathlib, sys
if '--version' in sys.argv:
    print(VERSION)
    sys.exit(0)
receipt = pathlib.Path(RECEIPT)
selected = os.environ.get('CLAUDE_CONFIG_DIR', '')
home = os.environ['HOME']
data = {'present': 'CLAUDE_CONFIG_DIR' in os.environ, 'value': selected,
        'home': home, 'global_file': str(pathlib.Path(selected or home) / '.claude.json')}
tmp = receipt.with_suffix('.tmp')
tmp.write_text(json.dumps(data))
tmp.replace(receipt)
os.execlp('sleep', 'sleep', '3600')
`

// b.otu: empty selections must be truly absent in the pane; ordinary default
// launches must read the same global file pre-trust wrote, even on a warm server.
func TestClaudeConfigSelectionRealTmux(t *testing.T) {
	for _, tc := range []struct {
		name                          string
		empty, warm, resume, ordinary bool
	}{
		{name: "c1_empty", empty: true},
		{name: "c3_empty_warm", empty: true, warm: true},
		{name: "resume_empty", empty: true, resume: true},
		{name: "resume_empty_warm", empty: true, warm: true, resume: true},
		{name: "c2_no_key_warm", warm: true},
		{name: "c4_empty_ordinary", empty: true, ordinary: true},
		{name: "c5_no_key_ordinary", ordinary: true},
		{name: "c4_empty_ordinary_warm", empty: true, warm: true, ordinary: true},
		{name: "c5_no_key_ordinary_warm", warm: true, ordinary: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			receiptPath := filepath.Join(t.TempDir(), "receipt.json")
			version := "2.1.311 (synthetic config fixture)"
			if tc.ordinary {
				version = "2.1.280 (Claude Code)"
			}
			script := strings.NewReplacer("VERSION", strconv.Quote(version), "RECEIPT", strconv.Quote(receiptPath)).Replace(claudeConfigReceiptScript)
			stub := program(t, "claude", script)
			f := newSpawnFix(t, "[launch]\nclaude_path = "+strconv.Quote(stub))
			home := os.Getenv("HOME")
			trustPath := filepath.Join(home, ".claude.json")
			if tc.ordinary {
				if err := os.WriteFile(trustPath, []byte(`{}`), 0600); err != nil {
					t.Fatal(err)
				}
			}
			var control rawSession
			var globalBefore, controlBefore string
			sentinel := t.TempDir()
			if tc.warm {
				// Custom bindings here must not replace the inspected default root.
				if err := os.WriteFile(filepath.Join(sentinel, "keybindings.json"), []byte(`{"bindings":[]}`), 0600); err != nil {
					t.Fatal(err)
				}
				t.Setenv("CLAUDE_CONFIG_DIR", sentinel)
				control = f.startSession(t, "")
				waitExeced(t, control.PanePID, "sleep")
				unsetEnv(t, "CLAUDE_CONFIG_DIR")
				f.must(t, "set-environment", "-t", control.ID, "CLAUDE_CONFIG_DIR", sentinel)
				globalBefore = f.must(t, "show-environment", "-g", "CLAUDE_CONFIG_DIR")
				controlBefore = f.must(t, "show-environment", "-t", control.ID, "CLAUDE_CONFIG_DIR")
				if want := "CLAUDE_CONFIG_DIR=" + sentinel + "\n"; globalBefore != want || controlBefore != want {
					t.Fatalf("warm setup: global=%q control=%q; want %q", globalBefore, controlBefore, want)
				}
			}
			extra := map[string]string{}
			if tc.empty {
				extra["CLAUDE_CONFIG_DIR"] = ""
			}
			id := newInstanceID("claude-config")
			delivery := "busy_send"
			if tc.resume {
				sid := newInstanceID("saved-session")
				if _, err := apitest.SeedSpawn(f.DBPath, id, store.StateEnded, f.CWD, "off", sid, false,
					apitest.WithTmuxSocket(f.Socket), apitest.WithNoPreTrust(),
					apitest.WithJsonlPath(apitest.SeedJsonl(t, f.CWD, sid)), apitest.WithExtraEnv(extra)); err != nil {
					t.Fatal(err)
				}
				// Resume must honor the saved empty selection, not the resumer's.
				t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
				if _, err := f.API.Resume(api.ResumeParams{InstanceID: id, Delivery: &delivery}); err != nil {
					t.Fatalf("resume: %s", describe(err))
				}
			} else {
				// spawnWith forces NoPreTrust; ordinary cases must exercise pre-trust.
				res, err := f.API.Spawn(api.SpawnParams{InstanceID: id, Agent: "claude", CWD: f.CWD,
					AgentArgs: []string{"--model", "synthetic-model"}, Delivery: &delivery,
					ExtraEnv: extra, NoPreTrust: !tc.ordinary})
				if err != nil {
					t.Fatalf("spawn: %s", describe(err))
				}
				if tc.ordinary && res.PreTrust != "ok" {
					t.Errorf("PreTrust=%q; want ok", res.PreTrust)
				}
			}
			launched := f.launched(t, id)
			var receipt struct {
				Present    bool   `json:"present"`
				Value      string `json:"value"`
				Home       string `json:"home"`
				GlobalFile string `json:"global_file"`
			}
			waitFor(t, "Claude config receipt", func() bool {
				data, err := os.ReadFile(receiptPath)
				if os.IsNotExist(err) {
					return false
				}
				if err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(data, &receipt); err != nil {
					t.Fatal(err)
				}
				return true
			}, func() string { return launched.rt.must(t, "capture-pane", "-p", "-t", launched.Row.PaneID.(string)) })
			wantPresent, wantValue := !tc.empty && !tc.ordinary, ""
			if wantPresent {
				wantValue = sentinel // c2: a missing selection keeps tmux inheritance.
			}
			if receipt.Present != wantPresent || receipt.Value != wantValue {
				t.Errorf("pane CLAUDE_CONFIG_DIR: present=%v value=%q; want present=%v value=%q", receipt.Present, receipt.Value, wantPresent, wantValue)
			}
			var saved map[string]string
			if raw, ok := launched.Row.ExtraEnv.(string); ok {
				if err := json.Unmarshal([]byte(raw), &saved); err != nil {
					t.Fatal(err)
				}
			}
			if value, present := saved["CLAUDE_CONFIG_DIR"]; present != tc.empty || value != "" {
				t.Errorf("saved selection: present=%v value=%q; want present=%v value=empty", present, value, tc.empty)
			}
			if tc.ordinary {
				if receipt.Home != home || receipt.GlobalFile != trustPath {
					t.Errorf("pane/pre-trust disagreement: HOME=%q global_file=%q; want HOME=%q global_file=%q", receipt.Home, receipt.GlobalFile, home, trustPath)
				}
				data, err := os.ReadFile(receipt.GlobalFile)
				if err != nil {
					t.Errorf("read pane-selected global file: %v", err)
				} else {
					var global struct {
						Projects map[string]struct {
							Trusted bool `json:"hasTrustDialogAccepted"`
						} `json:"projects"`
					}
					if err := json.Unmarshal(data, &global); err != nil {
						t.Fatal(err)
					}
					if !global.Projects[launched.Row.CWD.(string)].Trusted {
						t.Error("pane-selected global file lacks the cwd trust entry")
					}
				}
			}
			if tc.warm {
				if got := f.must(t, "show-environment", "-g", "CLAUDE_CONFIG_DIR"); got != globalBefore {
					t.Errorf("tmux global changed: got %q; want %q", got, globalBefore)
				}
				if got := f.must(t, "show-environment", "-t", control.ID, "CLAUDE_CONFIG_DIR"); got != controlBefore {
					t.Errorf("control session changed: got %q; want %q", got, controlBefore)
				}
				if got := f.formatInt(t, control.PaneID, "#{pane_pid}"); got != control.PanePID || pidGone(control.PanePID) {
					t.Error("control pane was replaced or stopped")
				}
			}
		})
	}
}
