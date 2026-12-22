package manifest_test

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/pkg/api/errnames"
	"github.com/gabemahoney/agent-director/pkg/api/manifest"
)

// surfaceDoc is the committed surface.json, in generate.go's output shape;
// surfaceVerb, surfaceParam and surfaceField are its per-verb, per-param and
// per-result-field entries.
type surfaceDoc struct {
	Version int           `json:"version"`
	Verbs   []surfaceVerb `json:"verbs"`
}

type surfaceVerb struct {
	Name         string         `json:"name"`
	Description  string         `json:"description"`
	Callable     bool           `json:"callable"`
	HandleFree   bool           `json:"handle_free"`
	Params       []surfaceParam `json:"params"`
	ResultFields []surfaceField `json:"result_fields"`
	ErrorNames   []string       `json:"error_names"`
}

type surfaceParam struct {
	Name          string   `json:"name"`
	Type          string   `json:"type"`
	Description   string   `json:"description"`
	Required      bool     `json:"required"`
	Nullable      bool     `json:"nullable"`
	AllowEmpty    bool     `json:"allow_empty"`
	AllowedValues []string `json:"allowed_values"`
}

type surfaceField struct {
	Name          string   `json:"name"`
	Type          string   `json:"type"`
	Description   string   `json:"description"`
	Nullable      bool     `json:"nullable"`
	AllowEmpty    bool     `json:"allow_empty"`
	AllowedValues []string `json:"allowed_values"`
}

// readSurfaceJSON loads the committed surface.json beside this file (located
// via runtime.Caller, so the read is CWD-independent) and returns its raw
// bytes, for byte scans, and the parsed surfaceDoc. The decode is strict: a
// key the surfaceDoc structs do not model, or anything after the top-level
// object, fails the test.
func readSurfaceJSON(t *testing.T) ([]byte, surfaceDoc) {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller(0) failed")
	}
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(thisFile), "surface.json"))
	if err != nil {
		t.Fatalf("read surface.json: %v", err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var doc surfaceDoc
	if err := dec.Decode(&doc); err != nil {
		t.Fatalf("decode surface.json: %v", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		t.Fatalf("surface.json has data after its top-level object (next token error %v)", err)
	}
	return raw, doc
}

// verbOf returns the manifest's verb name, failing the test when it is absent.
func verbOf(t *testing.T, name string) manifest.VerbDef {
	t.Helper()
	v, ok := manifest.Lookup(name)
	if !ok {
		t.Fatalf("%s not in manifest", name)
	}
	return v
}

// b.ivj D2: get/status declare the nullable diagnostic without changing list's result shape.
func TestManifestFailureReason(t *testing.T) {
	for _, name := range []string{"get", "status", "list"} {
		found := false
		for _, field := range verbOf(t, name).ResultFields {
			if field.Name != "failure_reason" {
				continue
			}
			found = true
			if field.Type != "string?" || !field.Nullable || field.AllowEmpty || len(field.AllowedValues) != 0 {
				t.Errorf("%s failure_reason contract: %+v", name, field)
			}
		}
		if found != (name != "list") {
			t.Errorf("%s failure_reason present=%v", name, found)
		}
	}
}

// siteText returns verb's description or, when param or field is set, that
// param's or result field's description, failing the test when it is absent.
func siteText(t *testing.T, verb, param, field string) string {
	t.Helper()
	v := verbOf(t, verb)
	switch {
	case param != "":
		for _, p := range v.Params {
			if p.Name == param {
				return p.Description
			}
		}
	case field != "":
		for _, f := range v.ResultFields {
			if f.Name == field {
				return f.Description
			}
		}
	default:
		return v.Description
	}
	t.Fatalf("%s has no param %q / result field %q", verb, param, field)
	return ""
}

// b.acg: an expired positive bound must not inherit explicit zero's allowance.
func TestDecideMaxWaitDescription(t *testing.T) {
	text := siteText(t, "decide", "max_wait_ms", "")
	for _, phrase := range []string{
		"An expired positive bound starts no new SQL, even if the store is free",
		"already-entered SQL may continue",
		"Zero: one-second allowance for immediately available work, store free at once, no lock retries",
	} {
		if !strings.Contains(text, phrase) {
			t.Errorf("decide.max_wait_ms lacks %q", phrase)
		}
	}
	if strings.Contains(text, "With no time left, recording proceeds") {
		t.Error("decide.max_wait_ms permits recording after a positive bound expires")
	}
}

// TestSurfaceJSONMirrorsManifest: the committed surface.json carries every
// manifest verb, in order, with its description, markers, params, result
// fields and error names (an absent enum as null, no error names as []), and
// no key beyond those (readSurfaceJSON decodes strictly), so every manifest
// text and marker check in this package holds for surface.json too;
// TestSurfaceJSONUpToDate keeps it regenerated.
func TestSurfaceJSONMirrorsManifest(t *testing.T) {
	_, surface := readSurfaceJSON(t)
	if surface.Version != 1 || len(surface.Verbs) != len(manifest.Verbs) {
		t.Fatalf("surface.json version %d with %d verbs; want version 1 with the manifest's %d", surface.Version, len(surface.Verbs), len(manifest.Verbs))
	}
	for i, v := range manifest.Verbs {
		want := surfaceVerb{Name: v.Name, Description: v.Description, Callable: v.Callable, HandleFree: v.HandleFree,
			Params: []surfaceParam{}, ResultFields: []surfaceField{}, ErrorNames: append([]string{}, v.ErrorNames...)}
		for _, p := range v.Params {
			want.Params = append(want.Params, surfaceParam{p.Name, p.Type, p.Description, p.Required, p.Nullable, p.AllowEmpty, p.AllowedValues})
		}
		for _, f := range v.ResultFields {
			want.ResultFields = append(want.ResultFields, surfaceField{f.Name, f.Type, f.Description, f.Nullable, f.AllowEmpty, f.AllowedValues})
		}
		if !reflect.DeepEqual(surface.Verbs[i], want) {
			t.Errorf("surface.json verb %d:\n got %+v\nwant %+v", i, surface.Verbs[i], want)
		}
	}
}

// TestNoMigrationTriggerVerb is the SR-1.6 public-surface guard for the
// CLI/manifest surface: no verb may expose an agent-reachable schema-migration
// trigger. The store migrates only under an out-of-band administrator sentinel
// (see internal/store/migrate_auth.go); there is deliberately NO migrate verb.
//
// The assertion runs against manifest.Verbs — the Go source of truth from which
// surface.json is generated — so it is NOT satisfiable by regenerating the
// golden: adding a migrate verb to manifest.go would flip this test red before
// any `make surface-json` could paper over it. TestNoMigrationTriggerInSurfaceJSON
// covers the committed golden independently.
func TestNoMigrationTriggerVerb(t *testing.T) {
	for _, v := range manifest.Verbs {
		if strings.Contains(strings.ToLower(v.Name), "migrate") {
			t.Errorf("manifest.Verbs contains verb %q whose name implies a migration trigger; "+
				"SR-1.6 forbids any agent-reachable migration verb (migration is admin-sentinel-gated only)", v.Name)
		}
	}
}

// TestNoMigrationTriggerInSurfaceJSON is the golden-side twin of
// TestNoMigrationTriggerVerb: it scans the COMMITTED surface.json bytes for any
// "migrate" verb name. Regenerating the golden from a (hypothetical) migrate
// verb would write "migrate" into these bytes and trip this check, so the
// SR-1.6 invariant survives golden regeneration on the manifest surface.
func TestNoMigrationTriggerInSurfaceJSON(t *testing.T) {
	raw, _ := readSurfaceJSON(t)
	// A verb named "migrate"/"migrate-schema"/etc. serializes as a
	// `"name": "...migrate..."` field. Match the verb-name JSON shape rather
	// than the whole file so the word appearing in a description does not
	// false-positive.
	needles := []string{`"name": "migrate`, `"name":"migrate`}
	body := string(raw)
	for _, n := range needles {
		if strings.Contains(body, n) {
			t.Errorf("surface.json declares a verb name containing %q; SR-1.6 forbids exposing a migration trigger verb", "migrate")
		}
	}
}

// TestVerbsContainsExpectedSurface pins the canonical verb order. Each
// Epic that adds a verb appends to this slice; the test catches a missing
// manifest entry on the source-of-truth side (the doc-drift gate catches
// it on the reference-doc side). Order matters: the generator walks Verbs
// in slice order, so a reorder produces a diff in docs/cli-reference.md.
func TestVerbsContainsExpectedSurface(t *testing.T) {
	want := []string{"help", "spawn", "status", "get", "get-many", "send-keys", "force-delivery", "get-force", "get-delivery", "read-pane", "kill", "decide", "get-permission", "record-pane-answer", "set-notes", "resume", "sweep", "find-missing", "expire", "make-template", "list", "list-subagents", "pause", "serve", "version", "trail-emit", "cursor-host", "tool-guard", "hook"}
	if got := len(manifest.Verbs); got != len(want) {
		t.Fatalf("len(manifest.Verbs) = %d, want %d (names %v)", got, len(want), want)
	}
	for i, name := range want {
		if manifest.Verbs[i].Name != name {
			t.Errorf("manifest.Verbs[%d].Name = %q, want %q", i, manifest.Verbs[i].Name, name)
		}
	}
}

// TestLookup: Lookup finds a registered verb (help: described, with result
// fields, and a non-nil empty ErrorNames so it marshals as [], not null) and
// returns the zero VerbDef for an unknown one.
func TestLookup(t *testing.T) {
	v, ok := manifest.Lookup("help")
	if !ok || v.Name != "help" || v.Description == "" || len(v.ResultFields) == 0 {
		t.Errorf("Lookup(help) = %+v, %t; want a described help with result fields", v, ok)
	}
	if v.ErrorNames == nil || len(v.ErrorNames) != 0 {
		t.Errorf("help.ErrorNames = %#v; want an empty non-nil slice", v.ErrorNames)
	}
	if v, ok := manifest.Lookup("nonexistent"); ok || !reflect.DeepEqual(v, manifest.VerbDef{}) {
		t.Errorf("Lookup(nonexistent) = %+v, %t; want the zero VerbDef, false", v, ok)
	}
}

// ── Callable and HandleFree ─────────────────────────────────────────────────

// TestCallableVerbsExcludesNonCallable keeps informational and internal CLI
// entry points out of the callable set.
func TestCallableVerbsExcludesNonCallable(t *testing.T) {
	excluded := []string{"help", "serve", "hook", "trail-emit", "cursor-host", "tool-guard"}
	for _, cv := range manifest.CallableVerbs() {
		for _, name := range excluded {
			if cv.Name == name {
				t.Errorf("CallableVerbs() contains %q; it should be Callable: false", name)
			}
		}
	}
}

// TestCallableVerbsOrder asserts the callable subset preserves Verbs-defined
// order (the callable verbs in the order they appear in Verbs).
func TestCallableVerbsOrder(t *testing.T) {
	want := []string{
		"spawn", "status", "get", "get-many", "send-keys", "force-delivery", "get-force", "get-delivery", "read-pane", "kill",
		"decide", "get-permission", "record-pane-answer", "set-notes", "resume", "sweep", "find-missing", "expire",
		"make-template", "list", "list-subagents", "pause", "version",
	}
	got := manifest.CallableVerbs()
	if len(got) != len(want) {
		t.Fatalf("len(CallableVerbs()) = %d, want %d", len(got), len(want))
	}
	for i, v := range got {
		if v.Name != want[i] {
			t.Errorf("CallableVerbs()[%d].Name = %q, want %q", i, v.Name, want[i])
		}
	}
}

// TestVerbSubsetsAreNewSlices: CallableVerbs and HandleFreeVerbs return
// fresh slices, so changing one never changes Verbs.
func TestVerbSubsetsAreNewSlices(t *testing.T) {
	for name, subset := range map[string]func() []manifest.VerbDef{
		"CallableVerbs": manifest.CallableVerbs, "HandleFreeVerbs": manifest.HandleFreeVerbs,
	} {
		got := subset()
		if len(got) == 0 {
			t.Fatalf("%s() is empty; cannot test slice identity", name)
		}
		orig := got[0].Name
		got[0].Name = "mutated"
		if v, ok := manifest.Lookup(orig); !ok || v.Name != orig {
			t.Errorf("mutating %s()[0].Name changed manifest.Verbs; slices are aliased", name)
		}
	}
}

// TestHandleFreeVerbsIsVersionOnly asserts HandleFreeVerbs() returns exactly
// [version] — the only verb that needs no Client handle.
func TestHandleFreeVerbsIsVersionOnly(t *testing.T) {
	got := manifest.HandleFreeVerbs()
	if len(got) != 1 {
		names := make([]string, len(got))
		for i, v := range got {
			names[i] = v.Name
		}
		t.Fatalf("len(HandleFreeVerbs()) = %d, want 1 (got %v)", len(got), names)
	}
	if got[0].Name != "version" {
		t.Errorf("HandleFreeVerbs()[0].Name = %q, want \"version\"", got[0].Name)
	}
}

// ── Field markers ────────────────────────────────────────────────────────────

// TestAllowedValuesHaveAtLeastTwoEntries asserts that any field with a non-nil
// AllowedValues slice has at least 2 entries, except the optional lane marker.
func TestAllowedValuesHaveAtLeastTwoEntries(t *testing.T) {
	markers := 0
	for _, verb := range manifest.Verbs {
		for _, p := range verb.Params {
			if p.AllowedValues != nil && len(p.AllowedValues) < 2 {
				t.Errorf("Verb %q param %q: AllowedValues has %d entry (want ≥2 or nil)",
					verb.Name, p.Name, len(p.AllowedValues))
			}
		}
		for _, f := range verb.ResultFields {
			if f.Name == "integration_mode" {
				markers++
				if (verb.Name != "get" && verb.Name != "status") || f.Type != "string?" || !f.Nullable || f.AllowEmpty || !reflect.DeepEqual(f.AllowedValues, []string{"pane_only"}) {
					t.Errorf("%s integration_mode = %+v; want optional pane_only literal", verb.Name, f)
				}
				continue
			}
			if f.AllowedValues != nil && len(f.AllowedValues) < 2 {
				t.Errorf("Verb %q result field %q: AllowedValues has %d entry (want ≥2 or nil)",
					verb.Name, f.Name, len(f.AllowedValues))
			}
		}
	}
	if markers != 2 {
		t.Errorf("integration_mode fields = %d; want get and status", markers)
	}
}

// pinnedStateEnum is the seven lifecycle states in their original order:
// state is the real settled lifecycle state, and the report-only Displayed
// States are displayed_state's values, never state's (b.zpv). TypeScript state
// remains a plain string.
var pinnedStateEnum = []string{
	"pending", "waiting", "working", "ask_user", "check_permission", "ended", "missing",
}

// TestStateEnumByteIdentity pins the public manifest and generated JSON together.
func TestStateEnumByteIdentity(t *testing.T) {
	// Manifest source of truth: every result field named "state" that carries
	// an enum must equal the pinned list exactly. status and get both do.
	for _, verbName := range []string{"status", "get"} {
		v, ok := manifest.Lookup(verbName)
		if !ok {
			t.Fatalf("%s not in manifest", verbName)
		}
		var found bool
		for _, f := range v.ResultFields {
			if f.Name != "state" {
				continue
			}
			found = true
			if !reflect.DeepEqual(f.AllowedValues, pinnedStateEnum) {
				t.Errorf("%s.state.AllowedValues = %v; want byte-identical pin %v (lifecycle states only, b.zpv)",
					verbName, f.AllowedValues, pinnedStateEnum)
			}
		}
		if !found {
			t.Errorf("%s has no result field named \"state\"; the state enum pin cannot be verified", verbName)
		}
	}

	// Committed surface.json: parse the generated bytes and assert every
	// "state" result field's allowed_values equals the pin. Guards against a
	// regenerated golden silently carrying a mutated enum.
	_, surface := readSurfaceJSON(t)
	stateFieldsSeen := 0
	for _, v := range surface.Verbs {
		for _, f := range v.ResultFields {
			if f.Name != "state" || f.AllowedValues == nil {
				continue
			}
			stateFieldsSeen++
			if !reflect.DeepEqual(f.AllowedValues, pinnedStateEnum) {
				t.Errorf("surface.json verb %q state.allowed_values = %v; want byte-identical pin %v",
					v.Name, f.AllowedValues, pinnedStateEnum)
			}
		}
	}
	if stateFieldsSeen == 0 {
		t.Error("surface.json has no enum-bearing \"state\" result field; the state enum pin cannot be verified")
	}
}

// TestExtraEnvIsInputOnlyNotOutput is the SR-9.3/SR-10.3 named negative on the
// manifest source of truth: extra_env legitimately exists as an INPUT param
// (spawn + make-template), but MUST NOT appear as a ResultField on ANY verb's
// OUTPUT. The test asserts BOTH poles so it can't be satisfied by simply
// deleting the input param:
//
//   - PRESENT as an input param on spawn and make-template (guards against a
//     regression that would delete the legitimate env-injection surface).
//   - ABSENT from every verb's ResultFields (the output-negative), walked over
//     all verbs, get and list (the row projections most at risk) among them.
func TestExtraEnvIsInputOnlyNotOutput(t *testing.T) {
	// Input-param pole: the env-injection param must exist where it legitimately
	// belongs, under its one manifest name on both verbs (b.c4u; the CLI flag
	// stays --extra-env).
	hasEnvParam := func(verb string) bool {
		v, ok := manifest.Lookup(verb)
		if !ok {
			t.Fatalf("%s not in manifest", verb)
		}
		for _, p := range v.Params {
			if p.Name == "extra_env" {
				return true
			}
		}
		return false
	}
	for _, verb := range []string{"spawn", "make-template"} {
		if !hasEnvParam(verb) {
			t.Errorf("%s is missing the extra_env INPUT param; env-injection surface regressed", verb)
		}
	}

	// Output-negative pole: no verb's ResultFields may carry extra_env (either
	// spelling).
	for _, v := range manifest.Verbs {
		for _, f := range v.ResultFields {
			if f.Name == "extra_env" || f.Name == "extra-env" {
				t.Errorf("verb %q has an %s OUTPUT ResultField; extra_env is INPUT-only and must never surface on a result row", v.Name, f.Name)
			}
		}
	}
}

// TestExtraEnvAbsentFromOutputSurfaceJSON is the committed-golden twin: extra_env
// must NOT appear in any verb's result_fields in surface.json (the OUTPUT shape),
// while it MUST remain present as a spawn/make-template param (the INPUT shape).
// A regenerated golden that leaked extra_env onto an output row trips this named
// check rather than passing silently as a self-consistent regeneration.
func TestExtraEnvAbsentFromOutputSurfaceJSON(t *testing.T) {
	_, surface := readSurfaceJSON(t)

	inputParamVerbs := map[string]bool{}
	for _, v := range surface.Verbs {
		for _, p := range v.Params {
			if p.Name == "extra_env" {
				inputParamVerbs[v.Name] = true
			}
		}
		for _, f := range v.ResultFields {
			if f.Name == "extra_env" || f.Name == "extra-env" {
				t.Errorf("surface.json verb %q has an %s result_field; OUTPUT shapes must never carry the input-only env map", v.Name, f.Name)
			}
		}
	}
	// The INPUT param must still be present on spawn + make-template, under its
	// one manifest name (b.c4u).
	for _, verb := range []string{"spawn", "make-template"} {
		if !inputParamVerbs[verb] {
			t.Errorf("surface.json %s is missing the extra_env INPUT param; env-injection surface regressed in the golden", verb)
		}
	}
}

// sorted returns a sorted copy of s, nil for nil.
func sorted(s []string) []string {
	out := slices.Clone(s)
	sort.Strings(out)
	return out
}

// shape is a param's or result field's type and markers; enum is compared sorted.
type shape struct {
	typ                  string
	nullable, allowEmpty bool
	enum                 []string
}

// TestFieldShapes pins the type and markers of the params and result fields
// whose shape a requirement names: decide's decision enum; the params whose
// empty value means something (spawn's instance_id mints a fresh id,
// send-keys' text presses Enter only, b.9o4); spawn's one optional bool
// reuse_finished (SR-10.1, AC-REUSE-13); get's nullable ended_at, additive
// liveness fields (SR-8.3) and tmux_socket (SR-3.3, SR-16.1, AC-LKP-22);
// launch_started_at (SR-22.2); pre_trust's value set (SR-22.6, AC-SPN-08,
// AC-CAT-04); version's config_dir (SR-11.7); kill's kill_sent (SR-6.6) and expire's counts and ids (SR-12.4),
// the only result fields of their verbs. expire's ErrInvalidFlags covers parameter
// validation and the CLI leftover-word refusal (b.hb2). Each is described.
// status and list carry no tmux_socket (list's spawns text does not
// name it), and make-template takes no reuse param.
func TestFieldShapes(t *testing.T) {
	preTrust := []string{"failed", "ok", "skipped"}
	cases := []struct {
		verb, param, field string
		want               shape
	}{
		{"decide", "decision", "", shape{"string", false, false, []string{"allow", "deny"}}},
		{"spawn", "instance_id", "", shape{"string", false, true, nil}},
		{"send-keys", "text", "", shape{"string", false, true, nil}},
		{"spawn", "reuse_finished", "", shape{"bool", false, false, nil}},
		{"spawn", "delivery", "", shape{"string", false, false, []string{"busy_send", "typed"}}},
		{"resume", "delivery", "", shape{"string", false, false, []string{"busy_send", "typed"}}},
		{"make-template", "delivery", "", shape{"string", false, false, []string{"busy_send", "typed"}}},
		{"spawn", "", "instance_id", shape{"string", false, false, nil}},
		{"list", "", "spawns", shape{"[]Spawn", false, true, nil}},
		{"list-subagents", "instance_id", "", shape{"string", false, false, nil}},
		{"list-subagents", "", "tracked", shape{"bool", false, true, nil}},
		{"list-subagents", "", "subagents", shape{"[]object", false, true, nil}},
		{"get-many", "instance_ids", "", shape{"[]string", false, false, nil}},
		{"get-many", "", "spawns", shape{"[]object", false, true, nil}},
		{"get-many", "", "not_found", shape{"[]string", false, true, nil}},
		{"get", "", "ended_at", shape{"timestamp?", true, false, nil}},
		{"get", "", "liveness_unverified_since", shape{"timestamp?", true, false, nil}},
		{"get", "", "liveness_note", shape{"string?", true, false, nil}},
		{"get", "", "tmux_socket", shape{"string?", true, false, nil}},
		{"get", "", "outstanding_prompts", shape{"[]object", true, true, nil}},
		{"get", "", "family_outstanding_prompts", shape{"[]object", true, true, nil}},
		{"status", "", "launch_started_at", shape{"timestamp?", true, false, nil}},
		{"status", "", "displayed_state", shape{"string?", true, false, []string{"idle_screen", "needs_intelligence"}}},
		{"get", "", "displayed_state", shape{"string?", true, false, []string{"idle_screen", "needs_intelligence"}}},
		{"get", "", "launch_started_at", shape{"timestamp?", true, false, nil}},
		{"spawn", "", "pre_trust", shape{"string", false, false, preTrust}},
		{"resume", "", "pre_trust", shape{"string", false, false, preTrust}},
		{"version", "", "config_dir", shape{"string", false, false, nil}},
		{"kill", "", "kill_sent", shape{"bool", false, false, nil}},
		{"expire", "", "count", shape{"int", false, true, nil}},
		{"expire", "", "ids", shape{"[]string", false, true, nil}},
		{"expire", "", "kept", shape{"int", false, true, nil}},
		{"expire", "", "kept_ids", shape{"[]string", false, true, nil}},
	}
	for _, tc := range cases {
		v := verbOf(t, tc.verb)
		var got []shape
		var descs []string
		for _, p := range v.Params {
			if p.Name == tc.param {
				got = append(got, shape{p.Type, p.Nullable, p.AllowEmpty, p.AllowedValues})
				descs = append(descs, p.Description)
				if p.Required && (p.Name == "reuse_finished" || p.Name == "delivery") {
					t.Errorf("%s param %s is required; want optional", tc.verb, p.Name)
				}
			}
		}
		for _, f := range v.ResultFields {
			if f.Name == tc.field {
				got = append(got, shape{f.Type, f.Nullable, f.AllowEmpty, f.AllowedValues})
				descs = append(descs, f.Description)
			}
		}
		if len(got) != 1 || descs[0] == "" {
			t.Errorf("%s %s%s: %d found (descriptions %q); want exactly one, described", tc.verb, tc.param, tc.field, len(got), descs)
			continue
		}
		got[0].enum = sorted(got[0].enum)
		if !reflect.DeepEqual(got[0], tc.want) {
			t.Errorf("%s %s%s shape %+v; want %+v", tc.verb, tc.param, tc.field, got[0], tc.want)
		}
	}
	names := func(verb string) []string {
		var out []string
		for _, f := range verbOf(t, verb).ResultFields {
			out = append(out, f.Name)
		}
		return out
	}
	if got := names("kill"); !reflect.DeepEqual(got, []string{"kill_sent"}) {
		t.Errorf("kill result fields = %v; want only kill_sent", got)
	}
	if got := names("expire"); !reflect.DeepEqual(got, []string{"count", "ids", "kept", "kept_ids"}) {
		t.Errorf("expire result fields = %v; want count, ids, kept, kept_ids", got)
	}
	if got := verbOf(t, "expire").ErrorNames; !reflect.DeepEqual(got, []string{"ErrInvalidFlags"}) {
		t.Errorf("expire error names = %v; want only ErrInvalidFlags", got)
	}
	// list-subagents takes the one required instance_id and returns exactly
	// tracked and subagents, in that order.
	listSubagents := verbOf(t, "list-subagents")
	if len(listSubagents.Params) != 1 || !listSubagents.Params[0].Required {
		t.Errorf("list-subagents params = %+v; want only a required instance_id", listSubagents.Params)
	}
	if got := names("list-subagents"); !reflect.DeepEqual(got, []string{"tracked", "subagents"}) {
		t.Errorf("list-subagents result fields = %v; want tracked, subagents", got)
	}
	if !listSubagents.Callable || listSubagents.HandleFree {
		t.Errorf("list-subagents Callable %t HandleFree %t; want callable and not handle-free", listSubagents.Callable, listSubagents.HandleFree)
	}
	for _, verb := range []string{"status", "list"} {
		if slices.Contains(names(verb), "tmux_socket") {
			t.Errorf("%s has a tmux_socket result field; want none", verb)
		}
	}
	if text := siteText(t, "list", "", "spawns"); strings.Contains(text, "tmux_socket") {
		t.Errorf("list spawns text names tmux_socket: %q", text)
	}
	for _, p := range verbOf(t, "make-template").Params {
		if p.Name == "reuse-finished" || p.Name == "reuse_finished" {
			t.Errorf("make-template has param %q; want no reuse param", p.Name)
		}
	}
}

// assertErrorNames checks verb's manifest ErrorNames: exactly want when exact,
// else a superset of it; and, method set, that method's Go doc "Errors:"
// list names the same set (ErrInternal is TestNoVerbListsErrInternal's).
func assertErrorNames(t *testing.T, verb, method string, exact bool, want ...string) {
	t.Helper()
	got := sorted(verbOf(t, verb).ErrorNames)
	if exact && !reflect.DeepEqual(got, sorted(want)) {
		t.Errorf("%s.ErrorNames = %v, want exactly %v", verb, got, want)
	}
	for _, n := range want {
		if !slices.Contains(got, n) {
			t.Errorf("%s.ErrorNames missing %q", verb, n)
		}
	}
	if method != "" {
		assertGoDocErrorsMatchManifest(t, method, verb)
	}
}

// TestSpawnHasAllSRDErrorNames: spawn lists every SRD §13.1 validation and
// launch name, among them ErrInvalidFlags (control-character instance id,
// SR-1.7, SR-9.1), ErrTmuxSessionNameInvalid (SR-9.2), ErrTmuxUnresponsive
// (bounded create) and ErrTmuxSessionConflict (label scan, SR-9.3; held name,
// SR-9.4), as Client.Spawn's "Errors:" list does; that bullet names the
// held-name case, and each tmux name reuse returns states its reuse opt-in
// cases (SR-1.4, SR-10); and the five agent names, ErrTemplateAgentMissing
// among them as spawn raises it from template load (SR-1.6); and ErrCantSend,
// an Agent Default for an agent busy send does not cover (SR-9.2), and
// ErrStoreOpen for a required HOME path (b.maz).
func TestSpawnHasAllSRDErrorNames(t *testing.T) {
	assertErrorNames(t, "spawn", "Spawn", false, "ErrStoreOpen", "ErrCwdMissing", "ErrCwdNotAPath", "ErrCwdNotFound", "ErrCwdNotADirectory",
		"ErrRelayModeInvalid", "ErrSpawnDeniedFlag", "ErrReservedEnvKey", "ErrInvalidFlags", "ErrInstanceIdCollision",
		"ErrTmuxSessionNameInvalid", "ErrTmuxNotAvailable", "ErrTmuxSessionCreate", "ErrTmuxUnresponsive", "ErrTmuxSessionConflict",
		"ErrAgentMissing", "ErrAgentInvalid", "ErrAgentArgsMismatch", "ErrPermissionsUnsupported", "ErrTemplateAgentMissing", "ErrTemplateUnreadable",
		"ErrExperimentalAgentDisabled", "ErrModelMissing", "ErrAgentSettingRefused", "ErrAgentCapabilityUnsupported", "ErrHostCredentialMissing", "ErrCantSend", "ErrPermissionRulesRefused", "ErrLaunchGuardRefused", "ErrDeliveryUnsupported", "ErrDeliveryMissing")
	conflict := goDocErrorBulletText(t, "Spawn", "ErrTmuxSessionConflict")
	for _, phrase := range []string{`after "duplicate session"`, "the new row is ended"} {
		if !strings.Contains(conflict, phrase) {
			t.Errorf("(*Client).Spawn ErrTmuxSessionConflict bullet lacks %q: %q", phrase, conflict)
		}
	}
	for _, name := range []string{"ErrTmuxSessionConflict", "ErrTmuxUnresponsive", "ErrTmuxNotAvailable", "ErrTmuxSessionCreate"} {
		if text := goDocErrorBulletText(t, "Spawn", name); !strings.Contains(text, "reuse opt-in") {
			t.Errorf("(*Client).Spawn %s bullet does not state its reuse opt-in cases: %q", name, text)
		}
	}
}

func TestGetManyHasSRDErrorNames(t *testing.T) {
	assertErrorNames(t, "get-many", "GetMany", true, "ErrInvalidFlags", "ErrTooManyIds", "ErrSpawnNotFound", "ErrStoreBusy")
}

func TestGetManyDescription(t *testing.T) {
	v := verbOf(t, "get-many")
	want := "Return get's full row for each given id, in order; ids with no row are listed in not_found. Notes: Plain text any caller and the agent can read: never store secrets. See docs/caller-contract.md \"Notes\"."
	if v.Description != want {
		t.Fatalf("get-many description = %q; want %q", v.Description, want)
	}
	if len(v.Params) != 1 || v.Params[0].Name != "instance_ids" || !v.Params[0].Required {
		t.Fatalf("get-many params = %+v; want one required instance_ids", v.Params)
	}
}

// TestListHasSRDErrorNames pins list's, and Client.List's "Errors:" list, to
// exactly its label k=v parse rejection (SRD §13.1), ErrInvalidFlags, the
// shared layer's refusal of a negative limit (b.c4n), and ErrStoreBusy, a
// zero-wait selection or projection read that did not finish within its bound.
func TestListHasSRDErrorNames(t *testing.T) {
	assertErrorNames(t, "list", "List", true, "ErrInvalidFlags", "ErrListInvalidLabel", "ErrStoreBusy")
}

// TestListSubagentsHasSRDErrorNames pins list-subagents', and
// Client.ListSubagents' "Errors:" list: empty IDs are invalid (b.2ix), and
// unknown IDs have no row; the verb changes nothing.
func TestListSubagentsHasSRDErrorNames(t *testing.T) {
	assertErrorNames(t, "list-subagents", "ListSubagents", true, "ErrInvalidFlags", "ErrSpawnNotFound")
}

// TestKillHasSRDErrorNames pins kill's ErrorNames, and Client.Kill's "Errors:"
// list, to SR-1.7's names, empty-ID ErrInvalidFlags (b.2ix) and the
// conditional row refusal ErrRowChanged (b.rho).
func TestKillHasSRDErrorNames(t *testing.T) {
	assertErrorNames(t, "kill", "Kill", true, "ErrInvalidFlags", "ErrSpawnNotFound", "ErrRowChanged", "ErrStoreBusy", "ErrTmuxKillFailed", "ErrTmuxNotAvailable",
		"ErrTmuxSessionConflict", "ErrTmuxUnresponsive")
}

// TestPauseHasSRDErrorNames pins pause's to exactly SR-1.7's seven names and
// the three relay refusals of the plain send-keys it is held as (b.zdz), plus
// ErrSubmissionUnconfirmed for uncertain input delivery and ErrInvalidFlags
// for an empty instance_id (b.2ix).
func TestPauseHasSRDErrorNames(t *testing.T) {
	assertErrorNames(t, "pause", "Pause", true, "ErrInvalidFlags", "ErrAgentCapabilityUnsupported", "ErrPauseTimeout", "ErrSpawnNotFound", "ErrSpawnNotPausable",
		"ErrTmuxNotAvailable", "ErrTmuxSendKeys", "ErrTmuxSessionConflict", "ErrTmuxUnresponsive",
		"ErrSendKeysWhileRelayed", "ErrRelayFallenBack", "ErrDialogMaybeOpen", "ErrSubmissionUnconfirmed")
}

// TestReadPaneHasInteractErrorNames pins read-pane's to exactly SR-1.7's five
// names and ErrInvalidFlags, the shared layer's refusal of a negative n_lines (b.c4n).
func TestReadPaneHasInteractErrorNames(t *testing.T) {
	assertErrorNames(t, "read-pane", "ReadPane", true, "ErrInvalidFlags", "ErrSpawnNotFound", "ErrTmuxCaptureFailed",
		"ErrTmuxNotAvailable", "ErrTmuxSessionConflict", "ErrTmuxUnresponsive")
}

// TestResumeHasSRDErrorNames pins resume's to exactly SR-1.7's nine names and
// ErrReservedEnvKey (a row whose stored extra env has HOME, b.nas, or a
// malformed key, b.vpb), ErrCwdNotFound and ErrCwdNotADirectory (a row whose
// saved cwd is gone or not a directory, b.vit), and busy send's: a malformed
// send_mode (ErrInvalidFlags) and an Agent Default for a Launch busy send
// would not cover (ErrCantSend, SR-9.2), plus non-empty per-call permissions
// for Codex/Cursor (ErrPermissionsUnsupported, b.8gf), delivery on a
// non-Claude row (ErrDeliveryUnsupported, b.7ff), and the load errors of a
// Claude row's Template on record, as a spawn naming it gets them
// (ErrTemplateMalformed, ErrTemplateUnreadable, ErrTemplateAgentMissing, ErrTemplateNameUnsafe;
// b.7ff SR-3.4). No setting, no recorded Template or a deleted Template is
// ErrDeliveryMissing, not ErrTemplateNotFound. A required HOME path returns
// ErrStoreOpen (b.maz). A session recorded by another live row returns
// ErrSessionInUse (b.rdy). Incompatible Resume From launch contexts return
// ErrResumeFromMismatch.
func TestResumeHasSRDErrorNames(t *testing.T) {
	assertErrorNames(t, "resume", "Resume", true, "ErrAgentCapabilityUnsupported", "ErrCwdNotADirectory", "ErrCwdNotFound", "ErrJsonlMissing", "ErrJsonlNeverWritten", "ErrNoSessionId",
		"ErrReservedEnvKey", "ErrSpawnNotFound", "ErrSpawnNotResumable", "ErrResumeFromMismatch", "ErrSessionInUse", "ErrStoreOpen", "ErrTmuxNotAvailable", "ErrTmuxSessionConflict",
		"ErrTmuxSessionCreate", "ErrTmuxUnresponsive", "ErrInvalidFlags", "ErrCantSend", "ErrPermissionsUnsupported", "ErrDeliveryUnsupported", "ErrDeliveryMissing",
		"ErrTemplateMalformed", "ErrTemplateUnreadable", "ErrTemplateAgentMissing", "ErrTemplateNameUnsafe")
}

// TestMakeTemplateHasErrorNames pins make-template's to exactly its three
// template names, ErrReservedEnvKey, spawn's one name for every refused
// extra_env key, reserved or malformed (b.66q), the two agent refusals
// ErrTemplateAgentMissing and ErrPermissionsUnsupported (SR-1.6), and
// ErrCantSend for an Agent Default of an agent busy send does not cover (SR-9.2),
// and ErrDeliveryUnsupported for delivery on a non-Claude Template, or
// ErrDeliveryMissing for a named Claude Template without it (b.7ff), and
// ErrStoreOpen when the templates directory needs unusable HOME (b.maz), and
// ErrAgentSettingRefused for an unknown Template setting value (b.bhh).
func TestMakeTemplateHasErrorNames(t *testing.T) {
	assertErrorNames(t, "make-template", "MakeTemplate", true, "ErrStoreOpen", "ErrExperimentalAgentDisabled", "ErrAgentCapabilityUnsupported", "ErrTemplateNameUnsafe", "ErrTemplateExists",
		"ErrTemplateMalformed", "ErrReservedEnvKey", "ErrTemplateAgentMissing", "ErrPermissionsUnsupported", "ErrSpawnDeniedFlag", "ErrAgentSettingRefused", "ErrCantSend", "ErrDeliveryUnsupported", "ErrDeliveryMissing")
}

// TestSendKeysHasInteractErrorNames pins send-keys' to exactly SR-1.7's seven
// names and b.146 rules 7 and 8's: the params' shape, the relay refusals, a
// pane answer's request not open or still being answered, the pane's hash and
// a pane answer's write lock; step 2c's hold of a plain call while a request
// is not proven gone; and ErrCantSend, a busy-send option for an agent busy
// send does not cover (SR-9.2), and the conditional row refusal ErrRowChanged
// (b.rho).
func TestSendKeysHasInteractErrorNames(t *testing.T) {
	assertErrorNames(t, "send-keys", "SendKeys", true, "ErrAgentCapabilityUnsupported", "ErrSendKeysWhileRelayed", "ErrSpawnNotFound",
		"ErrSpawnNotInteractive", "ErrSubmissionUnconfirmed", "ErrTmuxNotAvailable", "ErrTmuxSendKeys", "ErrTmuxSessionConflict", "ErrTmuxUnresponsive",
		"ErrInvalidFlags", "ErrRelayFallenBack", "ErrDialogMaybeOpen", "ErrCodexTurnErrored", "ErrNoOpenPermissionRequest", "ErrAlreadyDecided",
		"ErrPaneAnswerInProgress", "ErrPaneChanged", "ErrStoreBusy", "ErrCantSend", "ErrSendAcceptedForceFailed", "ErrRowChanged")
}

// TestForceAndLookupVerbsHaveErrorNames pins force-delivery's, get-force's and
// get-delivery's to exactly their Go doc "Errors:" lists (SR-4.1, SR-5.4): a
// refused standalone force is a success, not an error, and a lookup's unknown
// or retention_expired is an answer; a store that stays busy past its wait is
// ErrStoreBusy, and any other store failure stays unnamed.
func TestForceAndLookupVerbsHaveErrorNames(t *testing.T) {
	assertErrorNames(t, "force-delivery", "ForceDelivery", true, "ErrInvalidFlags", "ErrSpawnNotFound", "ErrStoreBusy")
	assertErrorNames(t, "get-force", "GetForce", true, "ErrInvalidFlags", "ErrStoreBusy")
	assertErrorNames(t, "get-delivery", "GetDelivery", true, "ErrInvalidFlags", "ErrStoreBusy")
}

// TestRecordPaneAnswerHasErrorNames pins record-pane-answer's (b.146 rule 13)
// to exactly its thirteen names, as Client.RecordPaneAnswer's "Errors:" list.
func TestRecordPaneAnswerHasErrorNames(t *testing.T) {
	assertErrorNames(t, "record-pane-answer", "RecordPaneAnswer", true, "ErrAgentCapabilityUnsupported", "ErrInvalidFlags", "ErrPermissionRequestNotFound",
		"ErrSpawnNotFound", "ErrNoOpenPermissionRequest", "ErrAlreadyDecided", "ErrClaimTooSoon", "ErrPaneAnswerInProgress",
		"ErrPaneChanged", "ErrStoreBusy", "ErrTmuxNotAvailable", "ErrTmuxCaptureFailed", "ErrTmuxUnresponsive",
		"ErrTmuxSessionConflict")
}

// b.oxn: set-notes keeps its required/present/clear shape and existing errors.
func TestSetNotesSurface(t *testing.T) {
	v := verbOf(t, "set-notes")
	if !v.Callable || v.HandleFree {
		t.Errorf("set-notes callable=%t handle-free=%t; want a store-backed callable", v.Callable, v.HandleFree)
	}
	params := append([]manifest.ParamDef(nil), v.Params...)
	for i := range params {
		params[i].Description = ""
	}
	wantParams := []manifest.ParamDef{
		{Name: "instance_id", Type: "string", Required: true},
		{Name: "notes", Type: "string", Required: true, AllowEmpty: true},
	}
	if !reflect.DeepEqual(params, wantParams) {
		t.Errorf("set-notes params = %+v; want %+v", params, wantParams)
	}
	fields := append([]manifest.FieldDef(nil), v.ResultFields...)
	for i := range fields {
		fields[i].Description = ""
	}
	if want := []manifest.FieldDef{{Name: "instance_id", Type: "string"}}; !reflect.DeepEqual(fields, want) {
		t.Errorf("set-notes result = %+v; want %+v", fields, want)
	}
	for _, phrase := range []string{
		"Plain text any caller and the agent can read: never store secrets.",
		"[Notes](https://github.com/gabemahoney/agent-director/blob/main/docs/caller-contract.md#notes)",
	} {
		if text := siteText(t, "set-notes", "notes", ""); !strings.Contains(text, phrase) {
			t.Errorf("set-notes notes description %q lacks %q", text, phrase)
		}
	}
	assertErrorNames(t, "set-notes", "SetNotes", true, "ErrInvalidFlags", "ErrInvalidNotes", "ErrSpawnNotFound", "ErrStoreBusy")
}

// TestNoVerbListsErrInternal pins SR-1.7 / AC-CAT-03 for every verb, callable
// or not: ErrInternal is never a listed error name.
func TestNoVerbListsErrInternal(t *testing.T) {
	for _, v := range manifest.Verbs {
		if slices.Contains(v.ErrorNames, "ErrInternal") {
			t.Errorf("%s.ErrorNames lists ErrInternal; SR-1.7 keeps it off every verb's error list", v.Name)
		}
	}
}

// TestVersionReportsConfigDir pins SR-11.7's capability field: version's result
// fields are version, commit and config_dir, in that order, and both the verb's
// description and config_dir's name the field and the directory it reports.
func TestVersionReportsConfigDir(t *testing.T) {
	v := verbOf(t, "version")
	var got []string
	for _, f := range v.ResultFields {
		got = append(got, f.Name)
	}
	if want := []string{"version", "commit", "config_dir"}; !reflect.DeepEqual(got, want) {
		t.Errorf("version result fields = %v; want %v", got, want)
	}
	if !strings.Contains(v.Description, "config_dir") {
		t.Errorf("version description %q does not name config_dir", v.Description)
	}
	if text := siteText(t, "version", "", "config_dir"); !strings.Contains(text, "~/.config/agent-director") {
		t.Errorf("version config_dir description %q does not name ~/.config/agent-director", text)
	}
}

// TestNoVerbListsErrOldLayout: ErrOldLayout is named by the store open, like
// the schema refusals, before any verb runs, so no verb's error names list it
// (SR-1.6, P-88). TestSurfaceJSONMirrorsManifest carries that to surface.json.
func TestNoVerbListsErrOldLayout(t *testing.T) {
	for _, v := range manifest.Verbs {
		if slices.Contains(v.ErrorNames, "ErrOldLayout") {
			t.Errorf("%s.ErrorNames lists ErrOldLayout; the open names it, no verb does", v.Name)
		}
	}
}

// TestHookVerbListsAgentParam pins the agent and internal hook callback
// parameters (b.ar9: startup re-wake is an optional bool).
// TestSurfaceJSONMirrorsManifest carries them to surface.json.
func TestHookVerbListsAgentParam(t *testing.T) {
	for _, tc := range []struct {
		name, kind string
		allowEmpty bool
		values     []string
	}{
		{"agent", "string", false, []string{"claude", "codex", "cursor"}},
		{"context_source", "string", true, []string{"statusLine", "subagentStatusLine"}},
		{"context_forward", "string", true, nil},
		{"claude_startup_rewake", "bool", false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, p := range verbOf(t, "hook").Params {
				if p.Name != tc.name {
					continue
				}
				if p.Type != tc.kind || p.Required || p.Nullable || p.AllowEmpty != tc.allowEmpty || !reflect.DeepEqual(p.AllowedValues, tc.values) {
					t.Errorf("hook %s param = %+v; want optional non-null %s, allow_empty=%t, values=%v", tc.name, p, tc.kind, tc.allowEmpty, tc.values)
				}
				if tc.name != "agent" && !strings.HasPrefix(p.Description, "Internal ") {
					t.Errorf("hook %s description = %q; want Internal marker", tc.name, p.Description)
				}
				return
			}
			t.Errorf("hook has no %s param", tc.name)
		})
	}
}

func TestSpawnDroppedArgsContract(t *testing.T) {
	for _, field := range verbOf(t, "spawn").ResultFields {
		if field.Name != "dropped_args" {
			continue
		}
		if field.Type != "[]string" || field.Nullable || !field.AllowEmpty || field.AllowedValues != nil {
			t.Errorf("field=%+v", field)
		}
		for _, phrase := range []string{"Original resume arguments", "in argv order", "Omitted when empty", "starts fresh and resumes nothing"} {
			if !strings.Contains(field.Description, phrase) {
				t.Errorf("description=%q lacks %q", field.Description, phrase)
			}
		}
		return
	}
	t.Fatal("spawn missing dropped_args")
}

func TestExperimentalContextContract(t *testing.T) {
	for _, verb := range []string{"status", "get"} {
		var found bool
		for _, f := range verbOf(t, verb).ResultFields {
			if f.Name != "context" {
				continue
			}
			found = true
			if f.Type != "object" || f.Nullable || f.AllowEmpty {
				t.Errorf("%s context shape = %+v", verb, f)
			}
			for _, phrase := range []string{
				"Experimental", "used_tokens", "window_tokens", "fraction", "source", "as_of", "null",
				"measurement time", "never read time", "wall-clock",
				"Claude 2.1.280 first-party", "automatically composed capacity callbacks",
				"on-demand transcript usage for the same resolved model, response and current live writer",
				"without provider, endpoint or window overrides",
				"Codex 0.159.2 OpenAI requires admitted fresh-startup provenance and a current live writer",
				"existing, resumed or unproven sessions return unknown",
				"Cursor versions have successful native interactive captures",
				"Managed ACP lacks the ordinary usage-bearing afterAgentResponse/stop path",
				"exposes only stopReason", "exposes no manual /summarize command",
				"native shared-resource preCompact executor path", "automatic managed delivery remains unqualified",
				"Cursor context is unknown in this build; numeric support is deferred until upstream ACP supplies usage.",
			} {
				if !strings.Contains(f.Description, phrase) {
					t.Errorf("%s context description lacks %q", verb, phrase)
				}
			}
		}
		if !found {
			t.Errorf("%s lacks context", verb)
		}
	}
	text := siteText(t, "list-subagents", "", "subagents")
	for _, phrase := range []string{
		"context (object)", "A visible Claude child can qualify with its own capacity metadata and transcript path for the same response",
		"otherwise child context is unknown", "Parent usage or capacity is never substituted",
	} {
		if !strings.Contains(text, phrase) {
			t.Errorf("subagent context description lacks %q", phrase)
		}
	}
}

// Both public spellings share fields and flags; the short legacy description
// points to the canonical safety contract rather than duplicating help text.
func TestSweepAliasManifest(t *testing.T) {
	canonical, ok := manifest.Lookup("sweep")
	if !ok {
		t.Fatal("missing sweep")
	}
	alias, ok := manifest.Lookup("find-missing")
	if !ok {
		t.Fatal("missing find-missing")
	}
	if alias.Description != "Sweep alias; same checks/counters/guards/errors. See sweep: liveness, pending grace, same-user/tmux safety." {
		t.Errorf("alias description = %q", alias.Description)
	}
	if len(canonical.Params) != 0 || len(alias.Params) != 0 {
		t.Error("recovery gained verb-specific parameters")
	}
	if !reflect.DeepEqual(canonical.ResultFields, alias.ResultFields) || !reflect.DeepEqual(canonical.ErrorNames, alias.ErrorNames) {
		t.Error("alias contract differs from sweep")
	}
}

func TestExperimentalAgentsAbsentFromStaticText(t *testing.T) {
	for surface, value := range map[string]any{"manifest": manifest.Verbs, "error catalog": errnames.Catalog} {
		body, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		// Only list's conditional presence rule may name pane-only agents;
		// every other manifest location and the error catalog stay guarded.
		if surface == "manifest" {
			body = []byte(strings.Replace(string(body), "integration_mode (string: pane_only) is present only on Droid and OpenCode rows.", "", 1))
		}
		for _, name := range []string{"droid", "opencode"} {
			if strings.Contains(strings.ToLower(string(body)), name) {
				t.Errorf("static %s advertises %s", surface, name)
			}
		}
	}
}
