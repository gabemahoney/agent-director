package hook_test

// SR-9.2: two relayed PermissionRequests of one spawn, concurrently on a real
// store (real SQLite write-lock interleaving) and the process poll clock, key
// distinct rows by request_token: one's decision or timeout never reaches the
// other.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gabemahoney/agent-director/internal/hook"
	"github.com/gabemahoney/agent-director/internal/store"
)

// relayPair is two concurrent relayed hooks: A asks for Bash, B for Read.
type relayPair struct {
	tokenA, tokenB string
	outA, outB     bytes.Buffer
	doneA, doneB   chan struct{}
}

// startRelayPair runs A and B from instanceID's own agent (SR-22.9) on the
// process clock (bubble time under synctest) with relay timeouts (--timeout)
// timeoutA and timeoutB. An optional store replaces only A's hook store.
func startRelayPair(t *testing.T, st *store.Store, instanceID string, timeoutA, timeoutB time.Duration, storeA ...hook.HookStore) *relayPair {
	t.Helper()
	p := &relayPair{doneA: make(chan struct{}), doneB: make(chan struct{})}
	agent := agentParent(t, st, instanceID)
	var stopping atomic.Bool
	// Join both hooks even when row discovery or an assertion aborts the test.
	// Registered after seedAgentRow's cleanup, this runs before the store closes.
	t.Cleanup(func() {
		stopping.Store(true)
		<-p.doneA
		<-p.doneB
	})
	a := hook.HookStore(st)
	if len(storeA) != 0 {
		a = storeA[0]
	}
	run := func(tool string, timeout time.Duration, out *bytes.Buffer, done chan struct{}, hs hook.HookStore) {
		defer close(done)
		hc := hookConfig(envWith(instanceID), agent)
		hc.RelayTimeout, hc.Clock = timeout, hook.DefaultPollClock()
		// b.zgv: keep trail emits synchronous inside the bubble; its outside
		// worker cannot reply on bubble-owned channels. Cleanup cuts polling instead.
		hc.Now = func() time.Time {
			now := time.Now()
			if stopping.Load() {
				return now.Add(timeout)
			}
			return now
		}
		if err := hook.Handle(context.Background(), strings.NewReader(`{"hook_event_name":"PermissionRequest","tool_name":"`+tool+`","tool_input":{}}`),
			out, hs, hc, nil); err != nil {
			t.Errorf("hook %s: %v", tool, err)
		}
	}
	go run("Bash", timeoutA, &p.outA, p.doneA, a)
	go run("Read", timeoutB, &p.outB, p.doneB, st)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && (p.tokenA == "" || p.tokenB == "") {
		// Decided rows too: a short timeout may decide a row before it is ever seen open.
		rows, _ := st.PermissionRequestsForSpawn(instanceID)
		for _, r := range rows { // by tool: concurrent inserts may tie on created_at
			switch r.ToolName {
			case "Bash":
				p.tokenA = r.RequestToken
			case "Read":
				p.tokenB = r.RequestToken
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if p.tokenA == "" || p.tokenB == "" || p.tokenA == p.tokenB {
		t.Fatalf("rows: Bash token %q, Read token %q; want two distinct within 5s", p.tokenA, p.tokenB)
	}
	return p
}

// waitDone fails the test unless done closes within 4s.
func waitDone(t *testing.T, done chan struct{}, what string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(4 * time.Second):
		t.Fatalf("%s did not return within 4s", what)
	}
}

// decided reads id's request token's decision and reason.
func decided(t *testing.T, st *store.Store, id, token string) (string, string) {
	t.Helper()
	row, err := st.GetPermissionRequest(id, token)
	if err != nil {
		t.Fatalf("GetPermissionRequest(%s): %v", token, err)
	}
	return row.Decision, row.DecisionReason
}

// TestParallelHookOrdering: the spawn is check_permission while both rows are
// open; deciding A (allow) leaves B undecided; each hook prints its own verdict.
func TestParallelHookOrdering(t *testing.T) {
	const id = "parallel-hook-ord"
	st, _ := seedAgentRow(t, id, store.StateWorking)
	p := startRelayPair(t, st, id, 30*time.Second, 30*time.Second)

	if state, err := st.GetSpawnState(id); err != nil || state != store.StateCheckPermission {
		t.Errorf("state = %q (%v) before any row is decided; want check_permission", state, err)
	}
	if _, err := st.DecidePermissionRequest(id, p.tokenA, "allow", "", store.WriterProcessDecide); err != nil {
		t.Fatalf("decide A: %v", err)
	}
	waitDone(t, p.doneA, "hook A")
	if d, _ := decided(t, st, id, p.tokenB); d != "" {
		t.Errorf("row B decided %q after deciding A only", d)
	}
	if _, err := st.DecidePermissionRequest(id, p.tokenB, "deny", "not allowed", store.WriterProcessDecide); err != nil {
		t.Fatalf("decide B: %v", err)
	}
	waitDone(t, p.doneB, "hook B")

	wantA := hook.EncodeDecision(hook.EventNamePermissionRequest, "allow", "") + "\n"
	wantB := hook.EncodeDecision(hook.EventNamePermissionRequest, "deny", "not allowed") + "\n"
	if a, b := p.outA.String(), p.outB.String(); a != wantA || b != wantB {
		t.Errorf("A printed %q, B printed %q; want %q, %q (each its own verdict)", a, b, wantA, wantB)
	}
}

// timeoutIsolationStore injects b.zgv's two silent outcomes through the real
// timeout transaction. Use only inside a synctest bubble; B never receives it.
type timeoutIsolationStore struct {
	*store.Store
	t      *testing.T
	mode   string
	tokens []string
}

func (s *timeoutIsolationStore) DenyRelayTimeout(id, token string, at time.Time, maxWait time.Duration, check func() error) (bool, error) {
	s.tokens = append(s.tokens, token)
	ackBy := time.Now().Add(maxWait)
	if maxWait <= 0 {
		err := fmt.Errorf("b.zgv: timeout budget = %v; want positive", maxWait)
		s.t.Error(err)
		return false, err
	}
	if s.mode == "late commit" {
		denied, err := s.Store.DenyRelayTimeout(id, token, at, maxWait, check)
		if err != nil || !denied {
			s.t.Errorf("real timeout deny = %v, %v; want true, nil", denied, err)
			return denied, err
		}
		row, err := s.Store.GetPermissionRequest(id, token)
		if err != nil || row.Decision != "deny" || row.DecisionReason != store.DecisionReasonTimeout || row.DeliveredAt.IsZero() || row.ResponseState != store.ResponseRelayClaimed {
			s.t.Errorf("committed timeout row = %+v, %v; want deny/timeout, acked and claimed", row, err)
		}
		// The real commit lands first; only its return crosses A's ackBy.
		time.Sleep(time.Until(ackBy) + time.Nanosecond)
		return denied, nil
	}
	cut := fmt.Errorf("b.zgv: cut before commit: %w", context.DeadlineExceeded)
	checked := false
	denied, err := s.Store.DenyRelayTimeout(id, token, at, maxWait, func() error {
		checked = true
		if check != nil {
			if err := check(); err != nil {
				return err
			}
		}
		return cut // after BEGIN, before UPDATE; the real transaction rolls back
	})
	if !checked || denied || !errors.Is(err, cut) || !errors.Is(err, context.DeadlineExceeded) {
		s.t.Errorf("cut timeout deny = %v, %v (precondition reached %v); want false, injected deadline error", denied, err, checked)
	}
	row, readErr := s.Store.GetPermissionRequest(id, token)
	if readErr != nil || row.Decision != "" || row.DecisionReason != "" || row.DecisionOrigin != "" || !row.DecidedAt.IsZero() || !row.DeliveredAt.IsZero() || row.ResponseState != "" {
		s.t.Errorf("rolled-back timeout row = %+v, %v; want undecided and unacked", row, readErr)
	}
	return denied, err
}

// TestPerRowTimeoutIsolation: b.zgv keeps B open for each documented outcome
// (docs/configuration.md:140; docs/architecture.md:5437): none prints an acked
// timeout deny, late commit is silent after the ack, and cut before commit is
// silent with an undecided row.
func TestPerRowTimeoutIsolation(t *testing.T) {
	for _, mode := range []string{"none", "late commit", "cut before commit"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const id = "per-row-timeout-iso"
				st, _ := seedAgentRow(t, id, store.StateWorking)
				a := hook.HookStore(st)
				var injected *timeoutIsolationStore
				if mode != "none" {
					injected = &timeoutIsolationStore{Store: st, t: t, mode: mode}
					a = injected
				}
				p := startRelayPair(t, st, id, 4*time.Second, 60*time.Second, a)

				waitDone(t, p.doneA, "hook A (4s timeout)")
				if injected != nil && (len(injected.tokens) != 1 || injected.tokens[0] != p.tokenA) {
					t.Errorf("timeout wrapper tokens = %q; want A's token %q exactly once", injected.tokens, p.tokenA)
				}
				rowA, err := st.GetPermissionRequest(id, p.tokenA)
				if err != nil {
					t.Fatalf("GetPermissionRequest(A): %v", err)
				}
				if mode == "cut before commit" {
					if rowA.Decision != "" || rowA.DecisionReason != "" || rowA.DecisionOrigin != "" ||
						!rowA.DecidedAt.IsZero() || !rowA.DeliveredAt.IsZero() || rowA.ResponseState != "" {
						t.Errorf("row A = %+v; want undecided and unacked after the cut", rowA)
					}
				} else if rowA.Decision != "deny" || rowA.DecisionReason != store.DecisionReasonTimeout ||
					rowA.DecisionOrigin != store.DecisionOriginTimeout || rowA.DecidedAt.IsZero() ||
					rowA.DeliveredAt.IsZero() || rowA.ResponseState != store.ResponseRelayClaimed {
					t.Errorf("row A = %+v; want deny/timeout with its committed relay claim", rowA)
				}
				if d, _ := decided(t, st, id, p.tokenB); d != "" {
					t.Errorf("row B decided %q after A's timeout; want open", d)
				}
				if row, err := st.GetPermissionRequest(id, p.tokenB); err != nil || row.DecisionReason != "" || row.DecisionOrigin != "" || !row.DecidedAt.IsZero() || !row.DeliveredAt.IsZero() || row.ResponseState != "" || row.Closed() || row.ProvenGone() {
					t.Errorf("row B after A's timeout = %+v, %v; want undecided, unacked and open", row, err)
				}
				select {
				case <-p.doneB:
					t.Error("hook B returned before its own decision")
				default:
				}
				if _, err := st.DecidePermissionRequest(id, p.tokenB, "allow", "", store.WriterProcessDecide); err != nil {
					t.Fatalf("decide B: %v", err)
				}
				waitDone(t, p.doneB, "hook B")
				if d, r := decided(t, st, id, p.tokenB); d != "allow" || r != "" {
					t.Errorf("row B = %q/%q; want allow with no reason", d, r)
				}
				if want := hook.EncodeDecision(hook.EventNamePermissionRequest, "allow", "") + "\n"; p.outB.String() != want {
					t.Errorf("hook B printed %q; want %q", p.outB.String(), want)
				}
				wantA := ""
				if mode == "none" {
					wantA = hook.EncodeDecision(hook.EventNamePermissionRequest, "deny", "") + "\n"
				}
				if p.outA.String() != wantA {
					t.Errorf("hook A printed %q; want exactly %q for %s", p.outA.String(), wantA, mode)
				}
			})
		})
	}
}
