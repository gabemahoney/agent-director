package spawn

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/store"
)

// b.hb2: typed Claude needs the same synchronous batch barrier as covered Claude.
func TestBatchProofLaunchRegistration(t *testing.T) {
	for _, tc := range []struct{ name, agent, delivery string }{
		{"typed Claude", store.AgentClaude, config.DeliveryTyped},
		{"covered Claude", store.AgentClaude, config.DeliveryBusySend},
		{"Codex", store.AgentCodex, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newLaunchEnv(t)
			e.r.Agent, e.r.AgentArgs = tc.agent, nil
			if tc.agent == store.AgentClaude && tc.delivery == config.DeliveryTyped {
				e.r.RelayMode = "on"
			}
			e.r.Delivery = nil
			if tc.delivery != "" {
				e.r.Delivery = &tc.delivery
			}
			e.mustLaunch()
			argv := e.onlyCreate().Command
			i := slices.Index(argv, "--settings")
			if tc.agent == store.AgentCodex {
				if i >= 0 {
					t.Errorf("Codex argv = %q; want no Claude settings", argv)
				}
				for _, arg := range argv {
					if arg == "PostToolBatch" {
						t.Error("Codex registered PostToolBatch")
					}
				}
				return
			}
			if i < 0 || i+1 >= len(argv) {
				t.Fatalf("Claude argv lacks --settings: %q", argv)
			}
			var settings struct {
				Hooks map[string][]map[string]any `json:"hooks"`
			}
			if err := json.Unmarshal([]byte(argv[i+1]), &settings); err != nil {
				t.Fatal(err)
			}
			want := []map[string]any{{"hooks": []any{map[string]any{"type": "command", "command": "/bin/agent-director", "args": []any{"hook"}}}}}
			if got := settings.Hooks["PostToolBatch"]; !reflect.DeepEqual(got, want) {
				t.Errorf("PostToolBatch = %#v; want exactly one synchronous exec-form hook %#v", got, want)
			}
		})
	}
}
