// Package buildtags_test covers Bug b.fgp: toolchain build tags must pass
// preflight.invariant-no-custom-build-tags, while custom tags still fail.
package buildtags_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildTags_BFGP(t *testing.T) {
	// Regression b.fgp: accept defined toolchain tags and reject invented members.
	gate, err := filepath.Abs("../../../gates/preflight/invariant-no-custom-build-tags.sh")
	if err != nil {
		t.Fatal(err)
	}
	// Isolate every Git invocation, following the worktree-pollution fixture.
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") && !strings.HasPrefix(kv, "HOME=") && !strings.HasPrefix(kv, "XDG_CONFIG_HOME=") {
			env = append(env, kv)
		}
	}
	home := t.TempDir()
	env = append(env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "HOME="+home, "XDG_CONFIG_HOME="+home)

	for _, tc := range []struct {
		name string
		tags string
		bad  string
	}{
		{"toolchain", "race && !race && msan && asan && gc && gccgo && cgo && unix && ignore && go1.27 && go1.27.3 && goexperiment.regabiwrappers && amd64.v2 && arm64.v8.1 && 386.sse2 && zos && amd64p32 && armbe && arm64be && mips64p32 && mips64p32le && ppc && riscv && s390 && sparc && boringcrypto", ""},
		{"custom", "linux && !integration", "integration"},
		{"custom-feature", "integration.v2", "integration.v2"},
		{"custom-amd64-feature", "amd64.integration", "amd64.integration"},
		{"custom-arm64-feature", "arm64.v8.integration", "arm64.v8.integration"},
		{"custom-experiment", "goexperiment.integration", "goexperiment.integration"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := t.TempDir()
			run := func(name string, args ...string) (string, error) {
				t.Helper()
				cmd := exec.Command(name, args...)
				cmd.Dir, cmd.Env = repo, env
				out, err := cmd.CombinedOutput()
				return string(out), err
			}
			if out, err := run("git", "init", "-q"); err != nil {
				t.Fatalf("git init: %v\n%s", err, out)
			}
			if err := os.WriteFile(filepath.Join(repo, "fixture.go"), []byte("//go:build "+tc.tags+"\n\npackage fixture\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if out, err := run("git", "add", "fixture.go"); err != nil {
				t.Fatalf("git add: %v\n%s", err, out)
			}
			out, err := run("bash", gate)
			if tc.bad == "" {
				if err != nil || out != "" {
					t.Fatalf("toolchain tags: want silent success, got %v\n%s", err, out)
				}
				return
			}
			if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 1 {
				t.Fatalf("custom tag: want exit 1, got %v\n%s", err, out)
			}
			var diag struct {
				Gate        string `json:"gate"`
				Location    string `json:"offending_file_or_artifact"`
				Description string `json:"description"`
				Action      string `json:"corrective_action"`
			}
			if err := json.Unmarshal([]byte(out), &diag); err != nil {
				t.Fatalf("want one JSON diagnostic: %v\n%s", err, out)
			}
			if diag.Gate != "preflight.invariant-no-custom-build-tags" || diag.Location != "fixture.go:1" || diag.Description != fmt.Sprintf("unrecognized build-tag identifier '%s' in fixture.go:1", tc.bad) || !strings.HasPrefix(diag.Action, "Remove or replace '"+tc.bad+"'. ") {
				t.Fatalf("unexpected diagnostic: %+v", diag)
			}
			// Follow the corrective action literally: replace the rejected tag
			// with race, a toolchain constraint named by the advice, and retry.
			if !strings.Contains(diag.Action, "race/msan/asan") {
				t.Fatalf("corrective action must offer race as a replacement: %q", diag.Action)
			}
			if err := os.WriteFile(filepath.Join(repo, "fixture.go"), []byte("//go:build "+strings.ReplaceAll(tc.tags, tc.bad, "race")+"\n\npackage fixture\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if out, err := run("bash", gate); err != nil || out != "" {
				t.Fatalf("follow corrective action: want silent success, got %v\n%s", err, out)
			}
		})
	}
}
