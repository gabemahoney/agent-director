package codexreadiness

import (
	"io"
	"os"
	"testing"

	"github.com/gabemahoney/agent-director/internal/testsupport/sandboxguard"
)

func TestMain(m *testing.M) {
	sandboxguard.Require()
	// Harmless pane-root specimen: preserve the actual native-shaped argv and
	// block on our parent's pipe. No provider, hook, tmux or turn is started.
	if os.Getenv("READINESS_GOAL_ARGV_CHILD") == "1" {
		_, _ = io.WriteString(os.Stdout, "ready\n")
		_, _ = io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	}
	os.Exit(m.Run())
}
