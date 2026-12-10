package faketmuxfix

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
)

// The fake is built once per test binary.
var (
	// Capture the root before tests can move TMPDIR into a t.TempDir.
	buildRoot = os.TempDir()
	buildOnce sync.Once
	buildPath string
	buildErr  error
)

// Binary reuses EnvBinary or compiles test/fake-tmux once per test binary.
// It returns a file named "tmux", whose directory can go first on PATH (see
// Dir). Pass the path to tmux.New or api.Options.TmuxCommand. The build
// runs `go build`, so call it only in the sandbox, as every test runs.
// cmd/agent-director's buildFakeTmux wraps Dir; test/envelope-diff's own
// builder stays. New tests use this one.
// The first call publishes EnvBinary with os.Setenv and must run in serial
// test setup, before parallel subtests start. Later calls may run in parallel.
func Binary(t TB) string {
	t.Helper()
	buildOnce.Do(func() {
		buildPath, buildErr = build()
		if buildErr == nil {
			// Publish once from serial setup and never unset the shared path.
			// Same-binary children inherit it and avoid their own build.
			buildErr = os.Setenv(EnvBinary, buildPath)
		}
	})
	if buildErr != nil {
		t.Fatalf("faketmuxfix: build test/fake-tmux: %v", buildErr)
	}
	return buildPath
}

// Dir returns the directory holding Binary's "tmux", for a PATH prepend.
func Dir(t TB) string {
	t.Helper()
	return filepath.Dir(Binary(t))
}

// build reuses an inherited binary or compiles ./test/fake-tmux from the
// repository root into a fresh temporary directory, left for the OS to clean:
// the binary must outlive any one test.
func build() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if path := os.Getenv(EnvBinary); filepath.IsAbs(path) && filepath.Base(path) == "tmux" {
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0111 != 0 {
			if record, err := os.ReadFile(filepath.Join(filepath.Dir(path), "built-by")); err == nil && string(record) == exe {
				return path, nil
			}
		}
	}
	root, err := repoRoot()
	if err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(buildRoot, "fake-tmux-")
	if err != nil {
		return "", err
	}
	out := filepath.Join(tmp, "tmux")
	cmd := exec.Command("go", "build", "-o", out, "./test/fake-tmux")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if msg, err := cmd.CombinedOutput(); err != nil {
		return "", errors.New(err.Error() + ": " + string(msg))
	}
	if err := os.WriteFile(filepath.Join(tmp, "built-by"), []byte(exe), 0600); err != nil {
		return "", err
	}
	return out, nil
}

// repoRoot finds the module root: from this source file's location when the
// build kept it, else by walking up from the working directory to go.mod.
func repoRoot() (string, error) {
	if _, file, _, ok := runtime.Caller(0); ok && filepath.IsAbs(file) {
		root := filepath.Join(filepath.Dir(file), "..", "..", "..")
		if _, err := os.Stat(filepath.Join(root, "go.mod")); err == nil {
			return root, nil
		}
	}
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("no go.mod above the working directory")
		}
		dir = parent
	}
}
