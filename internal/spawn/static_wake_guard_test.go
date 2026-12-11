package spawn

import "testing"

// b.uc7/G5: test the shared path guard directly for edge whitespace, which
// cannot occur at the edges of a path produced by BusySendWakePath itself.
// This new guard is deliberately undefined on the old baseline (compile red).
func TestClaudeStaticWakePathGuard(t *testing.T) {
	for _, path := range []string{"/tmp/pipe|wake", "/tmp/new\nline", "/tmp/cr\rwake", " /tmp/wake", "/tmp/wake ", "\t/tmp/wake", "/tmp/vertical\vwake", "/tmp/form\fwake", "/tmp/line\u2028wake", "/tmp/paragraph\u2029wake"} {
		t.Run(path, func(t *testing.T) {
			if claudeStaticWakePathSafe(path) {
				t.Errorf("unsafe matcher path %q accepted", path)
			}
		})
	}
	if !claudeStaticWakePathSafe("/tmp/internal space/wake") {
		t.Error("ordinary absolute path with an internal space refused")
	}
}
