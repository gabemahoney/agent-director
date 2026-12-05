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
