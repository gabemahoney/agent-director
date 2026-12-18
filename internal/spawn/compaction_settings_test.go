package spawn

import (
	"slices"
	"testing"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/codexfix"
)

// b.syg: compaction tracking belongs only to covered Claude. Typed Claude
// keeps its exact base/relay events; Codex and Cursor keep their own settings.
func TestCompactionSettingsProviderScope(t *testing.T) {
	const exe = "/opt/captured image/agent-director"
	withStubExe(t, exe)
	for _, tc := range []struct {
		name, agent, delivery, relay string
		covered                      bool
	}{
		{"covered_Claude", store.AgentClaude, config.DeliveryBusySend, "off", true},
		{"typed_Claude", store.AgentClaude, config.DeliveryTyped, "off", false},
		{"typed_relay_Claude", store.AgentClaude, config.DeliveryTyped, "on", false},
		{"Codex", store.AgentCodex, "", "off", false},
		{"Cursor", store.AgentCursor, "", "off", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			var gateway string
			if tc.agent == store.AgentCursor {
				gateway = installCompositionGateway(t)
			}
			cfg := config.Default()
			cfg.Defaults.InjectHelpHook, cfg.Defaults.DisableContextFullness = false, true
			r := Resolved{SpawnParams: SpawnParams{InstanceID: "compaction-settings", Agent: tc.agent,
				CWD: t.TempDir(), RelayMode: tc.relay, NoPreTrust: true}, LaunchStoreID: "store", LaunchToken: "token"}
			if tc.delivery != "" {
				r.Delivery = &tc.delivery
			}
			if tc.agent == store.AgentCursor {
				r.AgentArgs = []string{"--model", "model-x"}
			}
			c, err := ComposeLaunch(r, cfg)
			if err != nil {
				t.Fatalf("ComposeLaunch: %v", err)
			}
			argv := c.Create.Command
			switch tc.agent {
			case store.AgentClaude:
				i := slices.Index(argv, "--settings")
				if i < 0 || i+1 >= len(argv) {
					t.Fatalf("Claude argv %q has no settings", argv)
				}
				assertExecFormSettings(t, argv[i+1], exe, "", cfg, tc.covered, tc.relay)
			case store.AgentCodex:
				assertCodexSettings(t, codexfix.Split(t, argv), codexWant{exe: exe,
					relay: cfg.Relay.EffectiveTimeoutSeconds(), questionOff: cfg.Defaults.DisableAskUser,
					preTrust: PreTrustSkipped, cwd: r.CWD})
			case store.AgentCursor:
				// Cursor receives no provider hook settings: its owned gateway
				// translates runtime events. Keep its entire invocation unchanged.
				want := []string{gateway, "cursor-host", "--runtime", "agent", "--runtime-args", `["--model","model-x"]`, "--initial-prompt", ""}
				if !slices.Equal(argv, want) {
					t.Errorf("Cursor argv = %q; want %q", argv, want)
				}
			}
		})
	}
}
