package manifest_test

import (
	"slices"
	"testing"

	"github.com/gabemahoney/agent-director/pkg/api/manifest"
)

// b.hb2: callers must be told the new proof value; prose is tested elsewhere.
func TestBatchProofManifestValue(t *testing.T) {
	for _, name := range []string{"get-permission", "decide"} {
		t.Run(name, func(t *testing.T) {
			verb, ok := manifest.Lookup(name)
			if !ok {
				t.Fatalf("missing verb %s", name)
			}
			for _, field := range verb.ResultFields {
				if field.Name == "proven_gone_how" {
					if !slices.Contains(field.AllowedValues, "tool_batch_end") {
						t.Errorf("proven_gone_how allowed_values = %v; want tool_batch_end listed", field.AllowedValues)
					}
					return
				}
			}
			t.Fatal("missing proven_gone_how field")
		})
	}
}
