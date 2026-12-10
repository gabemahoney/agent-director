package layout_test

import (
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"testing"

	"github.com/gabemahoney/agent-director/internal/layout"
)

// b.n81: a composed environment may inherit only an absent key, and all
// refusals retain the shared cause through ordinary contextual wrapping.
func TestN81HomeDirSources(t *testing.T) {
	ambient := t.TempDir()
	t.Setenv("HOME", ambient)
	selected := filepath.Join(t.TempDir(), "selected", "..", "spelling") + "/./tail"
	for _, tc := range []struct {
		name    string
		env     map[string]string
		inherit bool
		want    string
	}{
		{"absent, inherit", nil, true, ambient},
		{"absent, isolated", nil, false, ""},
		{"empty overrides ambient", map[string]string{"HOME": ""}, true, ""},
		{"relative overrides ambient", map[string]string{"HOME": "rel"}, true, ""},
		{"absolute overrides ambient", map[string]string{"HOME": selected}, true, selected},
		{"isolated absolute", map[string]string{"HOME": selected}, false, selected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := maps.Clone(tc.env)
			got, err := layout.HomeDirFrom(tc.env, tc.inherit)
			if got != tc.want || (err != nil) != (tc.want == "") {
				t.Fatalf("HomeDirFrom = %q, %v; want %q", got, err, tc.want)
			}
			if err != nil && !errors.Is(fmt.Errorf("caller: %w", err), layout.ErrNoHome) {
				t.Errorf("refusal lost ErrNoHome: %v", err)
			}
			if !maps.Equal(tc.env, before) {
				t.Error("resolver changed supplied environment")
			}
		})
	}
}
