package clisetup

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// b.6pa TR1/CR4: inject only diagnostic phase time at the real private CLI
// constructor, retaining its actual logger and invocation labels.
func TestCLIConstructorDiagnosticAttribution(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".config", "agent-director")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "state.db")
	if _, err := apitest.SeedSpawn(path, "cli-diagnostic", store.StateWaiting, "/tmp", "off", "", true); err != nil {
		t.Fatal(err)
	}
	var ticks atomic.Int64
	ctx := store.WithWriteTimingClockForTest(context.Background(), func() time.Time { return time.Unix(100, 0).Add(time.Duration(ticks.Add(1)) * 300 * time.Millisecond) })
	c, _, err := openForInvocation(ctx, Overrides{}, "set-notes")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	notes := "private notes"
	if _, err := c.SetNotes(api.SetNotesParams{InstanceID: "cli-diagnostic", Notes: &notes}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "errors.log"))
	if err != nil {
		t.Fatal(err)
	}
	got := regexp.MustCompile(`(?m)^agent-director \d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2} `).ReplaceAllString(string(raw), "agent-director TIMESTAMP ")
	want := fmt.Sprintf("agent-director TIMESTAMP store: slow write transaction pid=%d role=cli verb=set-notes operation=(*Store).SetNotes wait_ms=300 body_ms=300 commit_ms=300 rollback_ms=0 close_ms=300 held_ms=600 durable=false outcome=committed\n", os.Getpid())
	if got != want {
		t.Fatalf("CLI diagnostic=%q; want %q", got, want)
	}
}
