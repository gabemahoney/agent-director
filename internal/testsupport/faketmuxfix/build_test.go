package faketmuxfix_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/internal/testsupport/faketmuxfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/sandboxguard"
)

func TestMain(m *testing.M) {
	sandboxguard.Require()
	os.Exit(m.Run())
}

const buildTestMode = "FAKE_TMUX_BUILD_TEST_MODE"

// b.k37: re-exec guarantees first use, regardless of test order or -count.
// Serial: the child changes TMPDIR and PATH with t.Setenv.
func TestBinaryOutlivesFirstTestTempDir(t *testing.T) {
	if os.Getenv(buildTestMode) != "lifetime" {
		runBuildTest(t, "lifetime", faketmuxfix.EnvBinary+"=")
		return
	}
	var binary string
	t.Run("first", func(t *testing.T) {
		t.Setenv("TMPDIR", t.TempDir())
		binary = faketmuxfix.Binary(t)
	})
	t.Run("later", func(t *testing.T) {
		if _, err := os.Stat(binary); err != nil {
			t.Fatalf("shared fake deleted with first test's TMPDIR: %v", err)
		}
		t.Setenv("PATH", faketmuxfix.Dir(t)+string(os.PathListSeparator)+os.Getenv("PATH"))
		got, err := exec.LookPath("tmux")
		if err != nil || got != binary {
			t.Fatalf("LookPath(tmux) = %q, %v; want shared fake %q", got, err, binary)
		}
	})
}

// b.k37: a re-exec must inherit the built fake, without another go build.
// Serial: the child removes Go from PATH with t.Setenv.
func TestBinarySubprocessReuse(t *testing.T) {
	switch os.Getenv(buildTestMode) {
	case "reuse-parent":
		binary := faketmuxfix.Binary(t)
		runBuildTest(t, "reuse-child", "FAKE_TMUX_EXPECT_BINARY="+binary)
	case "reuse-child":
		t.Setenv("PATH", t.TempDir())
		got := faketmuxfix.Binary(t)
		if want := os.Getenv("FAKE_TMUX_EXPECT_BINARY"); got != want {
			t.Fatalf("Binary() = %q; want inherited path %q", got, want)
		}
	default:
		runBuildTest(t, "reuse-parent", faketmuxfix.EnvBinary+"=")
	}
}

// b.k37: an ambient executable cannot select another build or real tmux.
// Serial: Binary publishes its path before any subprocesses start.
func TestBinaryRejectsForeignBuild(t *testing.T) {
	if os.Getenv(buildTestMode) == "reject-child" {
		inherited := os.Getenv(faketmuxfix.EnvBinary)
		binary := faketmuxfix.Binary(t)
		if binary == inherited || !filepath.IsAbs(binary) {
			t.Fatalf("Binary() = %q; want a new absolute build instead of %q", binary, inherited)
		}
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		record, err := os.ReadFile(filepath.Join(filepath.Dir(binary), "built-by"))
		if err != nil || string(record) != exe {
			t.Fatalf("new build record = %q, %v; want %q", record, err, exe)
		}
		return
	}
	data, err := os.ReadFile(faketmuxfix.Binary(t))
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"no record", "different executable", "relative path"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "tmux")
			if err := os.WriteFile(path, data, 0700); err != nil {
				t.Fatal(err)
			}
			if name != "no record" {
				creator := exe
				if name == "different executable" {
					creator += ".another-test-binary"
				}
				if err := os.WriteFile(filepath.Join(dir, "built-by"), []byte(creator), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if name == "relative path" {
				cwd, err := os.Getwd()
				if err != nil {
					t.Fatal(err)
				}
				path, err = filepath.Rel(cwd, path)
				if err != nil {
					t.Fatal(err)
				}
			}
			runBuildTest(t, "reject-child", faketmuxfix.EnvBinary+"="+path)
		})
	}
}

func runBuildTest(t *testing.T, mode string, extraEnv ...string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	name, _, _ := strings.Cut(t.Name(), "/")
	cmd := exec.Command(exe, "-test.run=^"+name+"$", "-test.v")
	cmd.Env = append(os.Environ(), buildTestMode+"="+mode)
	cmd.Env = append(cmd.Env, extraEnv...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s subprocess: %v\n%s", mode, err, out)
	}
}
