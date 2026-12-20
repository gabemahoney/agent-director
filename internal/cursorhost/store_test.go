package cursorhost

import (
	"context"
	"database/sql/driver"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/sqliteobserve"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
)

// b.6pa CR1: the gateway's real store opener attaches diagnostics independently
// of hook subprocesses; its prompt authority transaction logs on rollback too.
func TestGatewayStoreWriteDiagnostic(t *testing.T) {
	seed, path := storefix.OpenTempStore(t)
	if err := seed.Close(); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Log.ErrorLogPath = filepath.Join(t.TempDir(), "errors.log")
	s, err := openGatewayStore(path, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Unix(100, 0)
	s = s.WithContext(store.WithWriteTimingClockForTest(context.Background(), func() time.Time { return now }))
	defer s.Close()
	stop, err := store.ObserveSQLiteForTest(s, func(d driver.Driver) driver.Driver {
		return sqliteobserve.Wrap(d, sqliteobserve.Hooks{AfterExec: func(_ context.Context, q string, _ error) {
			if q == "ROLLBACK" {
				now = now.Add(300 * time.Millisecond)
			}
		}})
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := stop(context.Background()); err != nil {
			t.Error(err)
		}
	}()
	if allowed, err := s.CheckCursorPrompt(store.CursorRuntime{}, time.Now().Add(time.Second), nil); err == nil || allowed {
		t.Fatalf("invalid authority unexpectedly allowed: %v %v", allowed, err)
	}
	line, err := os.ReadFile(cfg.Log.ErrorLogPath)
	if err != nil {
		t.Fatal(err)
	}
	normalized := regexp.MustCompile(`(?m)^agent-director \d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2} `).ReplaceAllString(string(line), "agent-director TIMESTAMP ")
	want := fmt.Sprintf("agent-director TIMESTAMP store: slow write transaction pid=%d role=cursor_gateway verb=runtime operation=(*Store).checkCursorPrompt wait_ms=0 body_ms=0 commit_ms=0 rollback_ms=300 close_ms=0 held_ms=300 durable=false outcome=rollback\n", os.Getpid())
	if normalized != want {
		t.Fatalf("gateway diagnostic=%q; want %q", normalized, want)
	}
}
