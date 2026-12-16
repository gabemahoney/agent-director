//go:build linux

package hook_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/hook"
	"github.com/gabemahoney/agent-director/internal/store"
)

// leaseIssueObserver adds an entry observation to the existing route-store
// wrapper, retaining its real commit delegation and success/error recording.
type leaseIssueObserver struct {
	*failRouteFacts
	before func(context.Context, store.BusySendIssueRequest)
}

func (s *leaseIssueObserver) CommitBusySendIssue(ctx context.Context, req store.BusySendIssueRequest) (store.BusySendIssue, error) {
	s.before(ctx, req)
	return s.failRouteFacts.CommitBusySendIssue(ctx, req)
}

// b.tdz TR2: the production hook must hold the exact issuing helper's lease
// before entering the store's issue commit, without test-side acquisition.
func TestClaudeWakeHelperLeaseBeforeIssue(t *testing.T) {
	// Serial: replaces the process-wide lease directory; cleanup restores it.
	dir := filepath.Join(t.TempDir(), "leases")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.SetBusySendLeaseDirectoryForTest(dir))
	e := newWakeEnv(t, store.StateWaiting)
	e.admit(t, "m1", "lease protected message")
	launch, err := e.st.GetBusySendPublishedLaunch(e.id)
	if err != nil {
		t.Fatal(err)
	}
	self := wakeHelper()
	wantIssuer := store.BusySendIssuer{Role: store.BusySendProcessHelper, PID: self.PID,
		StartTime: self.Starttime, PIDNamespace: self.PIDNamespace}
	process := store.BusySendLaunchProcess{Role: wantIssuer.Role, PID: wantIssuer.PID,
		StartTime: wantIssuer.StartTime, PIDNamespace: wantIssuer.PIDNamespace}
	if got := e.st.ProbeBusySendHelperLease(launch.LaunchID, process); got != store.BusySendLeaseAbsent {
		t.Fatalf("lease before the hook = %q; want absent", got)
	}
	entries := 0
	seam := &leaseIssueObserver{failRouteFacts: &failRouteFacts{Store: e.st}}
	seam.before = func(ctx context.Context, req store.BusySendIssueRequest) {
		entries++
		if req.Issuer == nil || *req.Issuer != wantIssuer {
			t.Errorf("issue helper = %+v; want exact hook identity %+v", req.Issuer, wantIssuer)
			return
		}
		// Resolve the Launch from this exact request's hand-over, rather
		// than assuming that the published Launch is the one being issued.
		h, err := e.st.ReadBusySendHandover(ctx, req.Ref.HandoverID)
		if err != nil {
			t.Errorf("read issue hand-over: %v", err)
			return
		}
		if h.InstanceID != e.id || h.Destination.LaunchID != launch.LaunchID || h.Destination.LaunchToken != launch.LaunchToken {
			t.Errorf("issue hand-over = %+v; want this row's captured Launch %+v", h, launch)
		}
		issuer := req.Issuer
		exact := store.BusySendLaunchProcess{Role: issuer.Role, PID: issuer.PID,
			StartTime: issuer.StartTime, PIDNamespace: issuer.PIDNamespace}
		if got := e.st.ProbeBusySendHelperLease(h.Destination.LaunchID, exact); got != store.BusySendLeaseHeld {
			t.Errorf("exact helper lease at issue entry = %q; want held before commit", got)
		}
	}
	e.seam = seam
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stderr := &wakeStderr{keep: -1}
	stdout, err := e.handle(ctx, e.parent, e.fileChanged(t, nil), stderr)
	if !errors.Is(err, hook.ErrRewake) || stdout != "" {
		t.Errorf("FileChanged = stdout %q, %v; want empty stdout and ErrRewake", stdout, err)
	}
	if got, want := stderr.String(), "[agent-director: message 1 of 1]\nlease protected message"; got != want {
		t.Errorf("wake output = %q; want %q", got, want)
	}
	if entries != 1 || len(seam.commits) != 1 || seam.commits[0] != nil || len(seam.issued) != 1 {
		t.Fatalf("issue entries=%d, commits=%v, issued=%v; want one successful real issue", entries, seam.commits, seam.issued)
	}
	if r := e.result(t, "m1"); r.Final || r.Class != store.BusySendClassSentUnconfirmed {
		t.Errorf("issued Result = %+v; want non-Final sent_unconfirmed", r)
	}
	if o := e.observe(t); o.AwaitingTurnStart != 1 || o.HeldCount != 0 {
		t.Errorf("after issue: awaiting=%d, Held=%d; want 1 and 0", o.AwaitingTurnStart, o.HeldCount)
	}
}
