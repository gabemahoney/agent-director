package api_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/inputdelivery"
	"github.com/gabemahoney/agent-director/internal/inputjournal"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
)

// b.xdb/TR1-2: journal authority failures cannot select a native log or fall
// back to the competing ordinary marker. Only valid/absent authority promotes.
func TestCodexReadinessNativeAuthority(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                              string
		absent, readError, invalid, ready bool
		change                            func(*inputdelivery.Launch)
	}{
		{name: "valid native", ready: true},
		{name: "absent native", absent: true, ready: true},
		{name: "blocked", change: func(l *inputdelivery.Launch) { l.Blocker = "b-xdb-synthetic-blocker" }},
		{name: "identity/other life", change: func(l *inputdelivery.Launch) { l.Identity.LifeNumber++ }},
		{name: "identity/other pane", change: func(l *inputdelivery.Launch) { l.Identity.PaneID = "%900001" }},
		{name: "identity/other pane process", change: func(l *inputdelivery.Launch) { l.Identity.PID++ }},
		{name: "identity/other pane start", change: func(l *inputdelivery.Launch) { l.Identity.Starttime += "0" }},
		{name: "invalid record", invalid: true, change: func(l *inputdelivery.Launch) { l.Capability.Created = time.Time{} }},
		{name: "read error", readError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newKillEnv(t)
			spec := readinessSpec(e)
			spec.CWD = t.TempDir()
			spec.NoPane = !tc.absent
			r := e.seedRow(t, spec)
			ordinary := prepareReadiness(t, r)
			var returned *inputdelivery.Launch
			if !tc.absent {
				prepared := prepareReadinessNative(t, e, &r)
				if inputjournal.ValidateLaunch(*prepared) != nil {
					t.Fatal("native control is not structurally valid")
				}
				writeReadinessMarker(t, filepath.Join(prepared.EvidenceDir, "codex-tui.log"))
				copy := *prepared
				if tc.change != nil {
					tc.change(&copy)
				}
				if invalid := inputjournal.ValidateLaunch(copy) != nil; invalid != tc.invalid {
					t.Fatal("native authority variant has an unintended structural precondition")
				}
				returned = &copy
			}
			// Valid-native has ONLY its native marker; absence needs the ordinary
			// fallback. Every refusal also has that competing fallback marker.
			if tc.absent || !tc.ready {
				writeReadinessMarker(t, ordinary)
			}
			before := readinessRow(t, e, r.ID)
			reads := 0
			// Alter only the returned prepared record: lower-level store validation
			// must not reject the variant before the API authority guard sees it.
			s := &readinessWriteStore{Store: e.reads(), nativeRead: func(ctx context.Context, token string) (*inputdelivery.Launch, error) {
				reads++
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				if token != r.Token {
					return nil, errors.New("unexpected native token")
				}
				if tc.readError {
					return nil, errors.New("b-xdb-synthetic-read-error")
				}
				return returned, nil
			}}
			got, err := api.Get(s, api.RelayView{Procs: e.pc, Now: e.clock.Now}, r.ID)
			if err != nil || reads == 0 {
				t.Fatalf("native readiness boundary not exercised (%T)", err)
			}
			after := readinessRow(t, e, r.ID)
			want := store.StatePending
			if tc.ready {
				want = store.StateWaiting
			}
			if got.State != want || after.State != want || (tc.ready && s.calls != 1) || (!tc.ready && s.calls != 0) {
				t.Fatalf("native authority result differs (ready=%t promotion attempts=%d)", tc.ready, s.calls)
			}
			if after.Identity != before.Identity || after.SessionID != before.SessionID || after.JSONLPath != before.JSONLPath {
				t.Fatal("readiness changed launch/session identity")
			}
			assertReadinessNoInput(t, e)
			if len(e.rec.SocketCallsOf(tmux.CallCapture)) != 0 {
				t.Fatal("native readiness sampled a pane")
			}
		})
	}
}
