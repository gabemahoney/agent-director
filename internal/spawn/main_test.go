package spawn

import (
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"testing"

	"github.com/gabemahoney/agent-director/internal/testsupport/sandboxguard"
)

// envExePathChild flips this test binary into child mode for
// TestExecutablePathResolvesSymlink: TestMain prints the real
// executablePath() and exits before any test runs.
const envExePathChild = "AD_SPAWN_TEST_EXE_PATH_CHILD"

// TestMain stubs claudeJSONPath to a per-process temp file so existing
// Launch tests (which create real tmpdir cwds) don't leak project
// entries into the operator's actual ~/.claude.json. Tests that exercise
// pre-trust behavior call withStubClaudeJSON(t) to re-stub to their own
// per-test temp file; that override nests cleanly because the helper
// saves and restores the var via t.Cleanup. b.uc7 also isolates launch-file HOME
// writes and fails here if a test creates AD state in the passwd home.
func TestMain(m *testing.M) {
	sandboxguard.Require()
	if os.Getenv(envExePathChild) != "" {
		p, err := executablePath()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Print(p)
		os.Exit(0)
	}
	account, err := user.Current()
	if err != nil {
		panic("TestMain: passwd home: " + err.Error())
	}
	passwdState := filepath.Join(account.HomeDir, ".config", "agent-director")
	_, err = os.Lstat(passwdState)
	existed := err == nil
	if err != nil && !os.IsNotExist(err) {
		panic("TestMain: stat passwd state: " + err.Error())
	}
	dir, err := os.MkdirTemp("", "agent-director-spawn-tests-*")
	if err != nil {
		panic("setup: mkdtemp: " + err.Error())
	}
	if err := os.Setenv("HOME", dir); err != nil {
		panic("TestMain: Setenv HOME: " + err.Error())
	}

	stubPath := filepath.Join(dir, ".claude.json")
	claudeJSONPath = func() (string, error) { return stubPath, nil }
	// A Claude ComposeLaunch records this process's CLAUDE_CONFIG_DIR (b.uzn);
	// tests that want one set it with t.Setenv.
	_ = os.Unsetenv("CLAUDE_CONFIG_DIR")

	code := m.Run()
	if !existed {
		if _, err := os.Lstat(passwdState); !os.IsNotExist(err) {
			fmt.Fprintf(os.Stderr, "TestMain: tests created or could not verify agent-director state in passwd home %q (Lstat: %v)\n", passwdState, err)
			code = 1
		}
	}
	if err := os.RemoveAll(dir); err != nil {
		fmt.Fprintf(os.Stderr, "TestMain: remove isolated HOME: %v\n", err)
		code = 1
	}
	os.Exit(code)
}
