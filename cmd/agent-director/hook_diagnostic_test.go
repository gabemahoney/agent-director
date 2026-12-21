package main

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/store"
)

// b.6pa TR1: exercise the hook's actual store-construction function, including
// fresh schema timing, with its logger and event set before the store opens.
func TestHookStoreConstructionDiagnostic(t *testing.T) {
	var output bytes.Buffer
	var ticks atomic.Int64
	ctx := store.WithWriteTimingClockForTest(context.Background(), func() time.Time { return time.Unix(100, 0).Add(time.Duration(ticks.Add(1)) * 300 * time.Millisecond) })
	s, err := openHookStore(ctx, filepath.Join(t.TempDir(), "state.db"), 10000, true, log.New(&output, "", 0), "SessionStart")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	want := fmt.Sprintf("store: slow write transaction pid=%d role=hook verb=SessionStart operation=createSchema wait_ms=300 body_ms=300 commit_ms=300 rollback_ms=300 close_ms=300 held_ms=600 durable=true outcome=committed\n", os.Getpid())
	if output.String() != want {
		t.Fatalf("hook construction diagnostic=%q; want %q", output.String(), want)
	}
}
