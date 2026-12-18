package api_test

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
)

// b.6pa TR1: the API view must change emitted attribution, while a later
// owner call keeps the constructor's labels and shared Close ownership.
func TestOperationalContextEmitsInvocationDiagnostic(t *testing.T) {
	// Serial: newTestClient sets HOME.
	c, home := newTestClient(t)
	insertRow(t, filepath.Join(home, "state.db"), "diagnostic-notes", "", store.StateWaiting)
	logPath := filepath.Join(home, ".config", "agent-director", "errors.log")
	if err := os.MkdirAll(filepath.Dir(logPath), 0700); err != nil {
		t.Fatal(err)
	}
	var ticks atomic.Int64
	now := func() time.Time { return time.Unix(100, 0).Add(time.Duration(ticks.Add(1)) * 300 * time.Millisecond) }
	restore := api.SetStoreContextForTest(c, store.WithWriteTimingClockForTest(context.Background(), now))
	defer restore()
	view := c.WithOperationalContext(store.WithWriteTimingClockForTest(context.Background(), now), "cli", "set-notes")
	notes := "private diagnostic test Notes"
	for _, client := range []*api.Client{view, c} {
		if _, err := client.SetNotes(api.SetNotesParams{InstanceID: "diagnostic-notes", Notes: &notes}); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	got := regexp.MustCompile(`(?m)^agent-director \d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2} `).ReplaceAllString(string(raw), "agent-director TIMESTAMP ")
	line := func(role, verb string) string {
		return fmt.Sprintf("agent-director TIMESTAMP store: slow write transaction pid=%d role=%s verb=%s operation=(*Store).SetNotes wait_ms=300 body_ms=300 commit_ms=300 rollback_ms=0 close_ms=300 held_ms=600 durable=false outcome=committed\n", os.Getpid(), role, verb)
	}
	want := line("cli", "set-notes") + line("api", "open")
	if got != want {
		t.Fatalf("API attribution=%q; want %q", got, want)
	}
	if err := view.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := c.SetNotes(api.SetNotesParams{InstanceID: "diagnostic-notes", Notes: &notes}); err != api.ErrClientClosed {
		t.Fatalf("view lost owner Close: %v", err)
	}
}

// b.6pa TR1: a fresh database's timed schema write must retain the actual
// invocation label supplied before construction, not a generic open label.
func TestOperationalDiagnosticInitializationLabel(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	logPath := filepath.Join(dir, "errors.log")
	cfg := filepath.Join(dir, "config.toml")
	writeConfig(t, cfg, fmt.Sprintf("[log]\nerror_log_path = %q\n", logPath))
	var ticks atomic.Int64
	ctx := store.WithWriteTimingClockForTest(context.Background(), func() time.Time { return time.Unix(100, 0).Add(time.Duration(ticks.Add(1)) * 300 * time.Millisecond) })
	c, err := api.NewWithOperationalContext(ctx, api.Options{ConfigPath: cfg, StorePath: filepath.Join(dir, "state.db"), CreateIfMissing: true}, "cli", "spawn")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	got := regexp.MustCompile(`(?m)^agent-director \d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2} `).ReplaceAllString(string(raw), "agent-director TIMESTAMP ")
	want := fmt.Sprintf("agent-director TIMESTAMP store: slow write transaction pid=%d role=cli verb=spawn operation=createSchema wait_ms=300 body_ms=300 commit_ms=300 rollback_ms=300 close_ms=300 held_ms=600 durable=true outcome=committed\n", os.Getpid())
	if got != want {
		t.Fatalf("initialization diagnostic=%q; want %q", got, want)
	}
}
