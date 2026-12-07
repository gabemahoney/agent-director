// Package readinessfix supplies the reusable file-only readiness specimen
// copier that all readiness capture consumers must reuse, including callable
// and CLI tests. Register a relative capture in specimens.json;
// retain original hashes and the allowlist policy in the version's provenance.json.
// Copies rebind only the public HOME alias; observations and product pins stay put.
package readinessfix

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/test/claude-live/runner"
)

type Fixture struct {
	t    testing.TB
	Root string
}

// FinalRecords retains the final campaign ledger, closeout and attempt receipts.
// Future final-campaign tests must reuse this helper.
func FinalRecords(t testing.TB) []byte {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	b, err := os.ReadFile(filepath.Join(filepath.Dir(file), "../../codexreadiness/testdata/codex/0.166.0/records/cr-e37i.json"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Campaign copies all retained attempts, including the two authorized lifecycle
// repairs, the superseded refusal and both cleanup outcomes. It adds no capture
// for an unexercised zero-turn phase; the real immediate sends supply E3-1.
func Campaign(t testing.TB) []*Fixture {
	t.Helper()
	var out []*Fixture
	for _, name := range []string{
		"setup-1", "waiting-1", "fresh-ordinary-1", "fresh-separate-enter-1", "fresh-immediate-1",
		"reuse-codex-ordinary-1", "reuse-codex-separate-enter-1", "reuse-codex-immediate-1",
		"reuse-claude-ordinary-1", "reuse-claude-separate-enter-1", "reuse-claude-immediate-1",
		"lifecycle-fresh-1", "lifecycle-resume-1", "lifecycle-reuse-claude-1", "lifecycle-reuse-codex-1",
		"lifecycle-resume-r1", "lifecycle-fresh-r1", "cleanup-1", "cleanup-2",
	} {
		out = append(out, New(t, name))
	}
	return out
}

// FinalCampaign copies all 28 cr-e37i attempts, retaining the non-PASS history.
// Future final-campaign tests must reuse this helper.
func FinalCampaign(t testing.TB) []*Fixture {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	base := filepath.Join(filepath.Dir(file), "../../codexreadiness/testdata/codex/0.166.0")
	b, err := os.ReadFile(filepath.Join(base, "specimens.json"))
	if err != nil {
		t.Fatal(err)
	}
	var catalog map[string]json.RawMessage
	if err := json.Unmarshal(b, &catalog); err != nil {
		t.Fatal(err)
	}
	var names []string
	for name := range catalog {
		if strings.HasPrefix(name, "cr-e37i-") {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	if len(names) != 28 {
		t.Fatalf("final campaign has %d retained attempts, want 28", len(names))
	}
	var out []*Fixture
	for _, name := range names {
		out = append(out, New(t, name))
	}
	return out
}

// New copies one registered scrubbed capture into a private temporary directory.
// Semantic alterations belong in the consumer after this shared copy step.
func New(t testing.TB, phase string) *Fixture {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	base := filepath.Join(filepath.Dir(file), "../../codexreadiness/testdata/codex/0.166.0")
	var catalog map[string]struct {
		Capture string `json:"capture"`
	}
	b, err := os.ReadFile(filepath.Join(base, "specimens.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &catalog); err != nil {
		t.Fatal(err)
	}
	entry, ok := catalog[phase]
	if !ok {
		t.Fatalf("no readiness specimen %q", phase)
	}
	f := &Fixture{t: t, Root: t.TempDir()}
	if entry.Capture == "" {
		t.Fatalf("readiness specimen %q has no real capture", phase)
	}
	source, err := runner.Confined(base, entry.Capture)
	if err != nil {
		t.Fatal(err)
	}
	m, err := runner.ReadManifest(source)
	if err != nil {
		t.Fatal(err)
	}
	public, canonical := []byte("/home/tests"), []byte(strings.TrimSuffix(runner.TestHome, "/ad-test/home"))
	if len(public) != len(canonical) {
		t.Fatal("HOME alias must preserve recorded byte boundaries")
	}
	// HOME projection also changes the bytes guarded by pane/wrapper hashes.
	// Rebind those derived guards consistently, without changing product pins.
	guards := map[string]string{}
	for name := range m.Artifacts {
		raw, err := runner.Read(source, name)
		if err != nil {
			t.Fatal(err)
		}
		var view struct {
			Pane   string `json:"pane"`
			Digest string `json:"pane_sha256"`
		}
		if json.Unmarshal(raw, &view) == nil && view.Digest != "" {
			original := runner.Digest([]byte(view.Pane))
			if view.Digest != original {
				t.Fatalf("retained pane digest differs from original bytes: %s", name)
			}
			guards[original] = runner.Digest(bytes.ReplaceAll([]byte(view.Pane), public, canonical))
		}
		if name == "raw/version-wrapper.sh" {
			guards[runner.Digest(raw)] = runner.Digest(bytes.ReplaceAll(raw, public, canonical))
		}
	}
	rebind := func(b []byte) []byte {
		b = bytes.ReplaceAll(b, public, canonical)
		for before, after := range guards {
			b = bytes.ReplaceAll(b, []byte(before), []byte(after))
		}
		return b
	}
	for name := range m.Artifacts {
		b, err := runner.Read(source, name)
		if err != nil {
			t.Fatal(err)
		}
		f.Put(name, rebind(b))
	}
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	f.Put("manifest.json", rebind(data))
	f.Reindex()
	return f
}

func (f *Fixture) Read(name string) []byte {
	f.t.Helper()
	b, err := runner.Read(f.Root, name)
	if err != nil {
		f.t.Fatal(err)
	}
	return b
}

func Decode[T any](f *Fixture, name string) T {
	f.t.Helper()
	var v T
	if err := json.Unmarshal(f.Read(name), &v); err != nil {
		f.t.Fatal(err)
	}
	return v
}

func (f *Fixture) Put(name string, data []byte) {
	f.t.Helper()
	path, err := runner.Confined(f.Root, name)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *Fixture) JSON(name string, value any) {
	f.t.Helper()
	b, err := json.Marshal(value)
	if err != nil {
		f.t.Fatal(err)
	}
	f.Put(name, append(b, '\n'))
}

// Reindex preserves semantic mutations while restoring mechanical integrity.
// Integrity tests intentionally omit this step after corrupting an artifact.
func (f *Fixture) Reindex() {
	f.t.Helper()
	m := Decode[runner.Manifest](f, "manifest.json")
	e := runner.Evidence{Root: f.Root}
	index, err := e.Index()
	if err != nil {
		f.t.Fatal(err)
	}
	m.Artifacts = index
	f.JSON("manifest.json", m)
}

// ModeledObservations supplies synthetic rollout observations in a private
// specimen copy. Callable and CLI controls must reuse it; it earns no live credit.
// JSON preserves fields owned by codexreadiness without an import cycle.
func (f *Fixture) ModeledObservations() {
	f.t.Helper()
	decode := func(raw []byte, value any) {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		if err := decoder.Decode(value); err != nil {
			f.t.Fatal(err)
		}
	}
	object := func(value any) map[string]any {
		m, _ := value.(map[string]any)
		return m
	}
	text := func(m map[string]any, key string) string {
		s, _ := m[key].(string)
		return s
	}
	stamp := func(m map[string]any, key string) time.Time {
		at, err := time.Parse(time.RFC3339Nano, text(m, key))
		if err != nil {
			f.t.Fatal(err)
		}
		return at
	}
	var bundle map[string]any
	decode(f.Read("raw/readiness.json"), &bundle)
	campaign := object(bundle["campaign"])
	cases, _ := bundle["cases"].([]any)
	visit := func(value any) {
		cap := object(value)
		if cap == nil || text(cap, "identity_ref") == "" {
			return
		}
		identity := object(cap["identity"])
		var owner map[string]any
		for _, item := range cases {
			c := object(item)
			after := object(object(c["after"])["identity"])
			same := text(after, "store") != "" && text(after, "launch") != ""
			for _, key := range []string{"store", "instance", "life", "launch", "socket"} {
				same = same && after[key] == identity[key]
			}
			if same {
				owner = c
				break
			}
		}
		if owner == nil {
			return // A deliberately missing or contradictory binding stays so.
		}
		home, cwd := text(campaign, "codex_home"), text(campaign, "cwd")
		if startup := object(owner["startup"]); startup != nil {
			home, cwd = text(startup, "codex_home"), text(startup, "cwd")
		}
		file := func(mode int) map[string]any {
			return map[string]any{"owner": os.Geteuid(), "mode": mode, "device": 1, "inode": 1, "bytes": 0, "modified_ns": 0, "changed_ns": 0}
		}
		snapshot := func(from, at time.Time) map[string]any {
			var dates []string
			var roots []map[string]any
			for _, path := range []string{".", "sessions", "archived_sessions"} {
				roots = append(roots, map[string]any{"path": path, "file": file(0040700)})
			}
			for day := from.UTC().Add(-12 * time.Hour).Truncate(24 * time.Hour); !day.After(at.UTC().Add(14 * time.Hour)); day = day.Add(24 * time.Hour) {
				date := day.Format("2006/01/02")
				dates = append(dates, date)
				roots = append(roots, map[string]any{"path": "sessions/" + date, "file": file(0040700)})
			}
			return map[string]any{"started": at, "ended": at, "from": from, "until": at, "dates": dates, "local_offsets": []int{-43200, 50400}, "roots": roots, "entries": 0, "header_bytes": 0, "excluded": 0, "complete": true}
		}
		start := object(owner["start"])
		before := stamp(start, "started").Add(-time.Nanosecond)
		prior := snapshot(before, before)
		current := snapshot(before, stamp(cap, "started"))
		baseline := map[string]any{"version": 1, "store": identity["store"], "instance": identity["instance"], "socket": identity["socket"], "cwd": cwd, "home": home, "selector": "CODEX_HOME", "owner": os.Geteuid(), "snapshot": prior}
		candidate := func(c map[string]any, resume bool) map[string]any {
			i := object(c["identity"])
			path, err := filepath.Rel(home, text(i, "transcript"))
			if err != nil {
				f.t.Fatal(err)
			}
			created := stamp(start, "started")
			if resume {
				created = before.Add(-time.Hour)
			}
			return map[string]any{"path": path, "file": file(0100600), "session": i["session"], "cwd": cwd, "version": "0.166.0", "created": created, "resume": resume}
		}
		saved := object(owner["baseline"])
		if saved != nil && text(saved, "rollout_ref") != "" {
			copy := make(map[string]any, len(saved))
			for key, value := range saved {
				if key != "rollout_observation" && key != "rollout_observation_ref" {
					copy[key] = value
				}
			}
			baseline["resume"], baseline["resume_prefix_sha256"] = copy, runner.Digest(f.Read(text(saved, "rollout_ref")))
			prior["candidates"] = []any{candidate(saved, true)}
		}
		if text(cap, "rollout_ref") != "" && text(identity, "transcript") != "" {
			current["candidates"] = []any{candidate(cap, saved != nil)}
		}
		ref := text(cap, "identity_ref") + ".modeled-rollouts.json"
		baseRef := text(cap, "identity_ref") + ".modeled-baseline.json"
		observation := map[string]any{"version": 1, "identity": identity, "start": start, "baseline_ref": baseRef, "baseline": baseline, "snapshot": current}
		f.JSON(baseRef, baseline)
		f.JSON(ref, observation)
		cap["rollout_observation"], cap["rollout_observation_ref"] = observation, ref
		row := Decode[runner.Snapshot](f, text(cap, "identity_ref"))
		row.Tables["spawns"][0]["cwd"] = cwd
		f.JSON(text(cap, "identity_ref"), row)
	}
	for _, item := range cases {
		c := object(item)
		for _, key := range []string{"before", "after_text", "before_agent", "after", "ended", "baseline"} {
			visit(c[key])
		}
		startup := object(c["startup"])
		for _, key := range []string{"person_steps", "person_reobserves"} {
			people, _ := startup[key].([]any)
			for _, value := range people {
				person := object(value)
				visit(person["before"])
				// Keep published request/answer copies aligned with the boundary.
				republish, _ := person["republish"].(json.Number)
				if text(person, "draw_ref") == "" && (republish == "" || republish == "0") {
					continue
				}
				base := "raw/person-" + text(person, "attempt") + "-" + string(person["step"].(json.Number))
				if republish != "" && republish != "0" {
					base += "-r" + string(republish)
				}
				var published map[string]any
				raw, err := json.Marshal(person)
				if err != nil {
					f.t.Fatal(err)
				}
				decode(raw, &published)
				published["send"] = runner.Command{}
				f.JSON(base+"-answer.json", published)
				published["action"], published["text"], published["action_at"] = "", "", time.Time{}
				f.JSON(base+"-request.json", published)
			}
		}
	}
	if goal := object(bundle["goal"]); goal != nil {
		rpc := object(goal["rpc"])
		visit(rpc["before"])
		visit(rpc["after"])
		if ref := text(rpc, "ref"); ref != "" {
			f.JSON(ref, rpc)
		}
	}
	f.JSON("raw/readiness.json", bundle)
	f.Reindex()
}
