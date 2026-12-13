package api_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
)

const notesPrivacyMarker = "PRIVATE-NOTES-oxn-7ac39"

// notesBoundaryText is exactly 1024 UTF-8 bytes, including whitespace, a
// newline, multibyte text and a literal replacement character.
// Future Notes byte-boundary tests must reuse this text.
func notesBoundaryText() string {
	prefix := " \t" + notesPrivacyMarker + "\n雪\ufffd"
	return prefix + strings.Repeat("é", (1024-len(prefix))/2) + strings.Repeat(" ", (1024-len(prefix))%2)
}

// assertSpawnNotes reads only the public projection, on the fixture's idle store.
// Future spawn Notes read tests on idle stores must reuse this checker.
func assertSpawnNotes(t *testing.T, c *api.Client, id, want string) api.SpawnRow {
	t.Helper()
	row, err := c.Get(id)
	if err != nil {
		t.Fatalf("Get Notes: %v", err)
	}
	if row.Notes == nil || *row.Notes != want {
		t.Errorf("Get(%s) Notes = %v; want exact %q", id, row.Notes, want)
	}
	return row
}

// assertNotesPrivate shares launch/privacy observations across fresh, reuse,
// failure and switching-resume tests. Callers prove their operation's outcome;
// this helper requires a real create observation and scans every new event.
// Future launch Notes privacy tests must reuse these observations.
func assertNotesPrivate(t *testing.T, rec *tmuxfix.Recorder, roots []string, mark int, diagnostics ...string) {
	t.Helper()
	creates := rec.SocketCallsOf(tmux.CallCreate)
	if len(creates) == 0 || len(creates[len(creates)-1].Command) == 0 || len(creates[len(creates)-1].Envs) == 0 {
		t.Fatal("privacy check has no structured launch command/environment")
	}
	check := func(edge, text string) {
		t.Helper()
		if strings.Contains(text, notesPrivacyMarker) {
			t.Errorf("Notes leaked through %s", edge)
		}
	}
	// Includes complete argv (inline settings/hooks too), session environment,
	// environment policy and every pane-input call, not just the agent args.
	check("tmux socket calls", fmt.Sprintf("%+v", rec.SocketCalls()))
	check("tmux name calls", fmt.Sprintf("%+v", rec.Calls()))
	for path, entry := range snapshotTrees(t, roots) {
		check("launch/settings/hook file "+path, string(entry.bytes))
	}
	for _, line := range readAPITrailLines(t)[mark:] {
		check("trail event", fmt.Sprint(line))
	}
	for _, diagnostic := range diagnostics {
		check("diagnostic", diagnostic)
	}
}
