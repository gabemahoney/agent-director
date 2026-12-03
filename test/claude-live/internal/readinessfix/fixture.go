// Package readinessfix supplies the reusable file-only readiness specimen
// copier for callable and CLI tests. Interim specimens are not live evidence.
// Future readiness tests must reuse this loader for retained capture inputs.
package readinessfix

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/test/claude-live/qualification"
	"github.com/gabemahoney/agent-director/test/claude-live/runner"
)

type Fixture struct {
	t    testing.TB
	Root string
}

// New materializes one specimen in a private directory. Phase B replaces the
// interim catalog entry with a relative capture directory; consumers stay put.
func New(t testing.TB, phase string) *Fixture {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	base := filepath.Join(filepath.Dir(file), "../../codexreadiness/testdata/codex/0.166.0")
	var catalog map[string]struct {
		Capture string            `json:"capture"`
		Files   map[string]string `json:"files"`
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
	if entry.Capture != "" {
		source, err := runner.Confined(base, entry.Capture)
		if err != nil {
			t.Fatal(err)
		}
		m, err := runner.ReadManifest(source)
		if err != nil {
			t.Fatal(err)
		}
		for name := range m.Artifacts {
			b, err := runner.Read(source, name)
			if err != nil {
				t.Fatal(err)
			}
			f.Put(name, b)
		}
		f.JSON("manifest.json", m)
		return f
	}
	// The interim envelope has synthetic product pins. Compute their digest,
	// never a verdict; real captured provenance is copied without modification.
	var envelope struct {
		Product qualification.ProductSource `json:"execution_product"`
	}
	if err := json.Unmarshal([]byte(entry.Files["raw/readiness.json"]), &envelope); err != nil {
		t.Fatal(err)
	}
	digest, err := qualification.ProductDigest(envelope.Product)
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range entry.Files {
		f.Put(name, []byte(strings.ReplaceAll(value, "$PRODUCT", digest)))
	}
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
