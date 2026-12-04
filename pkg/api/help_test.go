package api_test

import (
	"reflect"
	"testing"

	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/manifest"
)

// b.bza: detailed help preserves manifest metadata, including parameter order.
func TestHelpVerb(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		known bool
	}{
		{"read-pane", true},
		{"spawn", true},
		{"sweep", true},
		{"unknown-verb", false},
		{"", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := api.HelpVerb(tc.name)
			if ok != tc.known {
				t.Fatalf("HelpVerb(%q) found = %v, want %v", tc.name, ok, tc.known)
			}
			if !tc.known {
				return
			}
			verb, ok := manifest.Lookup(tc.name)
			if !ok {
				t.Fatalf("manifest missing %q", tc.name)
			}
			if got.Name != verb.Name || got.Description != verb.Description {
				t.Errorf("name/description = %q/%q, want %q/%q", got.Name, got.Description, verb.Name, verb.Description)
			}
			if got.Params == nil || len(got.Params) != len(verb.Params) {
				t.Fatalf("params = %#v, want non-nil slice of length %d", got.Params, len(verb.Params))
			}
			for i, p := range verb.Params {
				want := api.VerbHelpParam{Name: p.Name, Type: p.Type, Required: p.Required, Description: p.Description}
				if got.Params[i] != want {
					t.Errorf("param[%d] = %#v, want %#v", i, got.Params[i], want)
				}
			}
		})
	}
}

// b.bza: callers may edit returned help without changing subsequent lookups.
func TestHelpVerbParamsAreCopied(t *testing.T) {
	t.Parallel()
	first, ok := api.HelpVerb("read-pane")
	if !ok || len(first.Params) == 0 {
		t.Fatal("read-pane help must have parameters")
	}
	want := append([]api.VerbHelpParam(nil), first.Params...)
	first.Params[0] = api.VerbHelpParam{Name: "changed", Type: "changed", Required: !first.Params[0].Required, Description: "changed"}
	second, ok := api.HelpVerb("read-pane")
	if !ok || !reflect.DeepEqual(second.Params, want) {
		t.Fatalf("second lookup params = %#v (found %v), want %#v", second.Params, ok, want)
	}
}
