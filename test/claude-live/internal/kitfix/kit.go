// Package kitfix supplies the shared native, stamped scheduler-test kit.
// Runner and readiness setup tests must reuse it; its provenance is synthetic.
// It builds executables but never starts a provider or qualifies a live release.
package kitfix

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// These wire fields keep this fixture below runner in the import graph.
type artifact struct {
	SHA256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
}

type kit struct {
	Schema       int                 `json:"schema"`
	BaseCommit   string              `json:"base_commit"`
	SnapshotTree string              `json:"snapshot_tree"`
	SourceSHA256 string              `json:"source_sha256"`
	DiffSHA256   string              `json:"diff_sha256"`
	Version      string              `json:"version"`
	CommitStamp  string              `json:"commit_stamp"`
	Platform     string              `json:"platform"`
	Files        map[string]artifact `json:"files"`
}

// New adds caller-owned semantic assets before indexing and archiving the kit.
func New(t testing.TB, extra map[string][]byte) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "kit")
	_, file, _, _ := runtime.Caller(0)
	source := filepath.Clean(filepath.Join(filepath.Dir(file), "../../../.."))
	const module = "github.com/gabemahoney/agent-director/"
	k := kit{Schema: 1, BaseCommit: strings.Repeat("1", 40), SnapshotTree: strings.Repeat("2", 40),
		SourceSHA256: digest([]byte("synthetic source")), DiffSHA256: digest(nil), Version: "0.0.0-runner-fixture",
		Platform: runtime.GOOS + "/" + runtime.GOARCH, Files: map[string]artifact{}}
	k.CommitStamp = k.BaseCommit
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	for _, component := range []string{"agent-director", "agent-director-admin", "claude-live"} {
		name, pkg := "payload/"+component+"-linux-"+runtime.GOARCH, "cmd/"+component
		if component == "claude-live" {
			name, pkg = "bin/claude-live", "test/claude-live/cmd/claude-live"
		}
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		flags := "-s -w -X " + module + "internal/version.Version=" + k.Version + " -X " + module + "internal/version.Commit=" + k.CommitStamp
		cmd := exec.CommandContext(ctx, "go", "build", "-ldflags="+flags, "-o", path, module+pkg)
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build lifecycle candidate: %v\n%s", err, out)
		}
	}
	for _, name := range []string{"install.sh", "schedule/agent-director.cron", "schedule/agent-director-find-missing.service", "schedule/agent-director-find-missing.timer", "schedule/agent-director-expire.service", "schedule/agent-director-expire.timer"} {
		rel := filepath.Join("skills/install-agent-director", name)
		put(t, filepath.Join(root, rel), read(t, filepath.Join(source, rel)))
	}
	for name, data := range extra {
		put(t, filepath.Join(root, name), data)
	}
	if err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		name, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		b := read(t, path)
		k.Files[name] = artifact{SHA256: digest(b), Bytes: int64(len(b))}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(k)
	if err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(root, "kit.json"), b)
	cmd := exec.CommandContext(ctx, "tar", "-C", root, "-czf", filepath.Join(filepath.Dir(root), "claude-live-kit.tar.gz"), ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("archive lifecycle candidate: %v\n%s", err, out)
	}
	return root
}

func digest(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func put(t testing.TB, path string, b []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
}

func read(t testing.TB, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
