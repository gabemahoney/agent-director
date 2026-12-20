package mcp_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/mcp"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// b.6pa TR1: park a real expire call after its invocation view is created,
// complete set-notes concurrently, then observe both labels and the owner.
func TestMCPConcurrentDiagnosticAttribution(t *testing.T) {
	e := newEnv(t)
	e.seed(t, "diagnostic-live", store.StateWaiting)
	e.seed(t, "diagnostic-expired", store.StateEnded, apitest.WithEndedAt(time.Now().Add(-time.Hour)))
	dir := t.TempDir()
	cfg, logPath := filepath.Join(dir, "config.toml"), filepath.Join(dir, "errors.log")
	if err := os.WriteFile(cfg, []byte(fmt.Sprintf("[log]\nerror_log_path = %q\n", logPath)), 0600); err != nil {
		t.Fatal(err)
	}
	phaseContext := func(parent context.Context) context.Context {
		var ticks atomic.Int64
		return store.WithWriteTimingClockForTest(parent, func() time.Time { return time.Unix(100, 0).Add(time.Duration(ticks.Add(1)) * 300 * time.Millisecond) })
	}
	owner, err := api.NewWithOperationalContext(phaseContext(context.Background()), api.Options{StorePath: e.storePath, ConfigPath: cfg, TmuxClient: e.rec}, "api", "owner")
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	d := mcp.NewLiveDispatcher(owner)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	e.rec.AfterCall(tmux.CallLookup, func(tmuxfix.SocketCall, error) {
		close(entered)
		select {
		case <-release:
		case <-ctx.Done():
		}
	})
	type result struct {
		value any
		err   error
	}
	expired := make(chan result, 1)
	go func() {
		defer close(expired)
		v, err := d.Call(phaseContext(ctx), "expire", []byte(`{"older_than":"0s"}`))
		expired <- result{v, err}
	}()
	defer func() {
		unblock()
		select {
		case <-expired:
		case <-ctx.Done():
		}
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("expire never entered its real tmux check")
	}
	if _, err := d.Call(phaseContext(ctx), "set_notes", []byte(`{"instance_id":"diagnostic-live","notes":"private Notes"}`)); err != nil {
		t.Fatal(err)
	}
	unblock()
	select {
	case got := <-expired:
		if got.err != nil {
			t.Fatal(got.err)
		}
		if got.value.(api.ExpireResult).Count != 1 {
			t.Fatalf("expire result=%+v", got.value)
		}
	case <-ctx.Done():
		t.Fatal("expire did not finish")
	}
	notes := "owner Notes"
	if _, err := owner.SetNotes(api.SetNotesParams{InstanceID: "diagnostic-live", Notes: &notes}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	got := regexp.MustCompile(`(?m)^agent-director \d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2} `).ReplaceAllString(string(raw), "agent-director TIMESTAMP ")
	line := func(role, verb, operation string) string {
		return fmt.Sprintf("agent-director TIMESTAMP store: slow write transaction pid=%d role=%s verb=%s operation=(*Store).%s wait_ms=300 body_ms=300 commit_ms=300 rollback_ms=0 close_ms=300 held_ms=600 durable=false outcome=committed\n", os.Getpid(), role, verb, operation)
	}
	want := line("mcp", "set-notes", "SetNotes") + line("mcp", "expire", "execBusySendDelete") + line("api", "owner", "SetNotes")
	if got != want {
		t.Fatalf("MCP attribution=%q; want %q", got, want)
	}
}
