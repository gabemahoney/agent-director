//go:build linux

package cursorhost

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/cursorfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/sqliteobserve"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// b.j8z: Go-built relay seconds must be bounded before adding Cursor's reserve.
func TestCursorRelayGoConfigDeadlineBounds(t *testing.T) {
	seconds := []int64{config.MaxRelayTimeoutSeconds + 1}
	if strconv.IntSize == 64 {
		seconds = append(seconds, 9223372036, 9223372037)
	}
	for _, value := range seconds {
		t.Run(fmt.Sprint(value), func(t *testing.T) {
			e := newRequestEnv(t, "on", "synthetic-session")
			e.rep.cfg.Relay.TimeoutSeconds = int(value)
			c := e.controller(t, &observedWire{}, io.Discard)
			now := time.Now().Truncate(time.Millisecond)
			c.clock = &requestTestClock{Clock: tmuxfix.NewClock(now)}
			r := e.admit(t, c, `"bounded-relay"`, "session/request_permission", cursorfix.Permission(e.binding.SessionID, "shell", "execute"))
			wantTimeout := now.Add(2147483 * time.Second)
			wantSettle := wantTimeout.Add(4 * time.Second)
			if !r.timeout.Equal(wantTimeout) || !r.settle.Equal(wantSettle) || !r.nativeUntil.Equal(wantSettle.Add(30*time.Minute)) {
				t.Errorf("deadlines: timeout=%v settle=%v native=%v; want %v, %v, %v", r.timeout, r.settle, r.nativeUntil, wantTimeout, wantSettle, wantSettle.Add(30*time.Minute))
			}
			if stored := e.request(t, r.token); !stored.SettledAt.Equal(wantSettle) {
				t.Errorf("stored settlement = %v; want %v", stored.SettledAt, wantSettle)
			}
		})
	}
}

func waitRequestTerminal(t *testing.T, r *pendingAuthorization) {
	t.Helper()
	until := time.Now().Add(testWaitBudget(cursorProgressWatchdog))
	for time.Now().Before(until) {
		if r.terminal.Load() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	if r.terminal.Load() {
		return
	}
	t.Fatal("response did not retire")
}

func TestCursorAckCommittedBeforeFirstByte(t *testing.T) {
	// Serial: shared verified pane fixture sets HOME and PATH.
	for _, decision := range []string{"allow", "deny", "timeout"} {
		t.Run(decision, func(t *testing.T) {
			e := newRequestEnv(t, "on", "synthetic-session")
			wire := &observedWire{}
			c := e.controller(t, wire, io.Discard)
			r := e.admit(t, c, `"wire"`, "session/request_permission", cursorfix.Permission(e.binding.SessionID, "shell", "execute"))
			wire.first = func() error {
				// A separate connection cannot see an uncommitted acknowledgement.
				db, err := sql.Open("sqlite", e.path)
				if err != nil {
					return err
				}
				defer db.Close()
				var ack sql.NullInt64
				var verdict, proof, origin, issued sql.NullString
				if err = db.QueryRow(`SELECT delivered_at,decision,proven_gone_how,decision_origin,response_state FROM permission_requests WHERE request_token=?`, r.token).Scan(&ack, &verdict, &proof, &origin, &issued); err != nil {
					return err
				}
				want := decision
				if want == "timeout" {
					want = "deny"
				}
				wantOrigin := store.DecisionOriginCaller
				if decision == "timeout" {
					wantOrigin = store.DecisionOriginTimeout
				}
				if !ack.Valid || verdict.String != want || proof.Valid || origin.String != wantOrigin || issued.String != store.ResponseRelayIssued {
					return fmt.Errorf("first byte without committed own ack or with invented proof: %v %v %v", ack, verdict, proof)
				}
				return nil
			}
			if decision == "timeout" {
				r.timeout = time.Now().Add(-time.Millisecond)
			} else {
				e.decide(t, r.token, decision)
			}
			if !e.request(t, r.token).DeliveredAt.IsZero() {
				t.Fatal("decision became acknowledgement")
			}
			if err := continuePermission(c, r); err != nil {
				t.Fatal(err)
			}
			if err := completedWrite(t, c.protocol); err != nil {
				t.Fatalf("first-byte boundary: %v (%v)", err, wire.err)
			}
			want := "reject-once"
			if decision == "allow" {
				want = "allow-once"
			}
			if !bytes.Contains(wire.bytes(), []byte(`"optionId":"`+want+`"`)) {
				t.Fatalf("wrong response %s", wire.bytes())
			}
			pr := e.request(t, r.token)
			if pr.ProvenGone() || pr.Closed() {
				t.Fatal("ack claimed execution/closure")
			}
		})
	}
}

func TestCursorOriginClaimIssueNonreplay(t *testing.T) {
	// The captured tool/plan envelopes and real controller share the store arbiter.
	for _, kind := range []string{"tool", "plan"} {
		for _, mode := range []string{"relay", "native"} {
			for _, cut := range []string{"positive", "closed before claim", "closed before issue", "closed after issue", "failed issue"} {
				t.Run(kind+"/"+mode+"/"+cut, func(t *testing.T) {
					relay := "on"
					if mode == "native" {
						relay = "off"
					}
					e := newRequestEnv(t, relay, "synthetic-session")
					wire := &observedWire{}
					c := e.controller(t, wire, io.Discard)
					method, params := "session/request_permission", cursorfix.Permission(e.binding.SessionID, "first", "execute")
					if kind == "plan" {
						method, params = "cursor/create_plan", json.RawMessage(`{"toolCallId":"first","name":"Plan","overview":"Overview","plan":"Actual plan"}`)
					}
					r := e.admit(t, c, `"origin"`, method, params)
					closeRequest := func() error {
						row, err := e.s.GetSpawn(e.binding.InstanceID)
						if err != nil {
							return err
						}
						if _, applied, err := e.s.MarkMissingIfSameLife(row.InstanceID, row.Snapshot); err != nil || applied != store.CondApplied {
							return fmt.Errorf("close: %v %v", applied, err)
						}
						return nil
					}
					release := blockProtocol(t, c.protocol)
					if mode == "relay" {
						e.decide(t, r.token, "allow")
					} else {
						option := "allow-once"
						if kind == "plan" {
							option = "accept"
						}
						c.choose(r.token, option)
					}
					if cut == "closed before claim" {
						if err := closeRequest(); err != nil {
							t.Fatal(err)
						}
					}
					if err := continuePermission(c, r); err != nil && cut != "closed before claim" {
						t.Fatal(err)
					}
					if cut == "closed before claim" {
						release()
						if r.queued || len(wire.bytes()) != 0 || e.request(t, r.token).ResponseState != "" {
							t.Fatal("closed request claimed response")
						}
						return
					}
					if cut == "closed before issue" {
						if err := closeRequest(); err != nil {
							t.Fatal(err)
						}
					}
					if cut == "failed issue" {
						storefix.InjectWriteFailure(t, e.path, storefix.WriteFailPermissionResponseIssue, e.binding.InstanceID)
					}
					wire.first = func() error {
						db, err := sql.Open("sqlite", e.path)
						if err != nil {
							return err
						}
						defer db.Close()
						var origin, state string
						var ack, proof sql.NullInt64
						if err := db.QueryRow("SELECT decision_origin,response_state,delivered_at,proven_gone_at FROM permission_requests WHERE request_token=?", r.token).Scan(&origin, &state, &ack, &proof); err != nil {
							return err
						}
						wantOrigin, wantState := store.DecisionOriginCaller, store.ResponseRelayIssued
						if mode == "native" {
							wantOrigin, wantState = store.DecisionOriginPane, store.ResponseNativeIssued
						}
						if origin != wantOrigin || state != wantState || ack.Valid != (mode == "relay") || proof.Valid {
							return fmt.Errorf("first byte origin=%s state=%s ack=%v proof=%v", origin, state, ack, proof)
						}
						// An independent writer proves the transaction ended before I/O.
						if _, err := db.Exec("BEGIN IMMEDIATE"); err != nil {
							return err
						}
						if _, err := db.Exec("ROLLBACK"); err != nil {
							return err
						}
						if cut == "closed after issue" {
							return closeRequest()
						}
						return nil
					}
					completion := observeQueuedRequest(t, c.protocol)
					release()
					writeErr := requestCompletion(t, completion)
					if (writeErr == nil) != (cut == "positive" || cut == "closed after issue") {
						t.Fatalf("completion: %v", writeErr)
					}
					raw := wire.bytes()
					if cut == "closed before issue" || cut == "failed issue" {
						if len(raw) != 0 {
							t.Fatalf("retired authority emitted %s", raw)
						}
					} else {
						want := "{\"id\":\"origin\",\"jsonrpc\":\"2.0\",\"result\":{\"outcome\":{\"optionId\":\"allow-once\",\"outcome\":\"selected\"}}}\n"
						if kind == "plan" {
							want = "{\"id\":\"origin\",\"jsonrpc\":\"2.0\",\"result\":{\"outcome\":{\"outcome\":\"accepted\"}}}\n"
						}
						if string(raw) != want {
							t.Fatalf("exact response=%q want=%q observer=%v", raw, want, wire.err)
						}
					}
					other, err := store.Open(e.path)
					if err != nil {
						t.Fatal(err)
					}
					defer other.Close()
					if ok, err := other.ClaimCursorPaneAnswer(e.binding, r.token, "allow", r.nativeUntil, 0, c.check); err == nil && ok {
						t.Fatal("reopened native claim replayed")
					}
					pr := e.request(t, r.token)
					if cut == "positive" || cut == "closed after issue" {
						if err := other.IssueCursorAnswer(e.binding, r.token, mode == "relay", r.nativeUntil, c.check); err == nil {
							t.Fatal("reopened issue replayed")
						}
					}
					if cut == "positive" && pr.ProvenGone() {
						t.Fatal("transport became execution proof")
					}
					c.choose(r.token, "allow-once")
					_ = continuePermission(c, r)
					if !bytes.Equal(raw, wire.bytes()) {
						t.Fatal("late callback replayed")
					}
				})
			}
		}
	}
}

// R1: proof may advance display permission_epoch while an independent claimed
// response still owns its request. A replaced life must nevertheless retire it.
func TestCursorIndependentClaimSurvivesOtherProof(t *testing.T) {
	for _, mode := range []string{"relay", "native"} {
		for _, replacement := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/replaced-life=%v", mode, replacement), func(t *testing.T) {
				relay := "on"
				if mode == "native" {
					relay = "off"
				}
				e := newRequestEnv(t, relay, "synthetic-session")
				e.startTurn(t)
				wire := &observedWire{}
				c := e.controller(t, wire, io.Discard)
				first := e.admit(t, c, `"first"`, "session/request_permission", cursorfix.Permission(e.binding.SessionID, "first", "execute"))
				second := e.admit(t, c, `"second"`, "session/request_permission", cursorfix.Permission(e.binding.SessionID, "second", "execute"))
				release := blockProtocol(t, c.protocol)
				for _, r := range []*pendingAuthorization{first, second} {
					if mode == "relay" {
						e.decide(t, r.token, "allow")
					} else {
						c.choose(r.token, "allow-once")
					}
				}
				if err := continuePermission(c, first); err != nil {
					t.Fatal(err)
				}
				if err := continuePermission(c, second); err != nil {
					t.Fatal(err)
				}
				claim := store.ResponseRelayClaimed
				if mode == "native" {
					claim = store.ResponseNativeClaimed
				}
				for _, r := range []*pendingAuthorization{first, second} {
					if e.request(t, r.token).ResponseState != claim {
						t.Fatal("fixture did not hold both committed claims")
					}
				}
				before, err := e.s.GetSpawn(e.binding.InstanceID)
				if err != nil {
					t.Fatal(err)
				}
				if err := e.s.ProveCursorToolRan(e.binding, first.token, "first", true, c.check); err != nil {
					t.Fatal(err)
				}
				after, err := e.s.GetSpawn(e.binding.InstanceID)
				if err != nil {
					t.Fatal(err)
				}
				if after.State != store.StateWorking || !e.request(t, first.token).ProvenGone() {
					t.Fatal("proof did not settle first request")
				}
				t.Logf("proof permission epoch %d -> %d", before.PermissionEpoch, after.PermissionEpoch)
				if replacement {
					e.exec(t, "UPDATE spawns SET life_number=life_number+1")
				}
				done1, done2 := observeQueuedRequest(t, c.protocol), observeQueuedRequest(t, c.protocol)
				release()
				_ = requestCompletion(t, done1)
				_ = requestCompletion(t, done2)
				want := "{\"id\":\"second\",\"jsonrpc\":\"2.0\",\"result\":{\"outcome\":{\"optionId\":\"allow-once\",\"outcome\":\"selected\"}}}\n"
				if replacement {
					want = ""
				}
				if got := string(wire.bytes()); got != want {
					t.Fatalf("independent claim response=%q want=%q", got, want)
				}
				if e.request(t, second.token).ProvenGone() {
					t.Fatal("first proof escaped its token")
				}
			})
		}
	}
}

func TestCursorOrderedToolPlanOrigins(t *testing.T) {
	for _, pair := range []string{"tt", "tp", "pt", "pp"} {
		t.Run(pair, func(t *testing.T) {
			e := newRequestEnv(t, "on", "synthetic-session")
			wire := &observedWire{}
			c := e.controller(t, wire, io.Discard)
			requests := make([]*pendingAuthorization, 2)
			for i, kind := range pair {
				method, params := "session/request_permission", cursorfix.Permission(e.binding.SessionID, fmt.Sprint("tool-", i), "execute")
				if kind == 'p' {
					method, params = "cursor/create_plan", json.RawMessage(fmt.Sprintf(`{"toolCallId":"plan-%d","name":"Plan","overview":"Overview","plan":"Steps"}`, i))
				}
				requests[i] = e.admit(t, c, fmt.Sprint(i+1), method, params)
			}
			e.decide(t, requests[0].token, "allow")
			if err := continuePermission(c, requests[0]); err != nil {
				t.Fatal(err)
			}
			if err := completedWrite(t, c.protocol); err != nil {
				t.Fatal(err)
			}
			if pr := e.request(t, requests[1].token); pr.Decision != "" || pr.DecisionOrigin != "" || pr.ResponseState != "" {
				t.Fatalf("first answer crossed request: %+v", pr)
			}
			option := "reject-once"
			if pair[1] == 'p' {
				option = "reject"
			}
			c.choose(requests[1].token, option)
			if err := continuePermission(c, requests[1]); err != nil {
				t.Fatal(err)
			}
			if err := completedWrite(t, c.protocol); err != nil {
				t.Fatal(err)
			}
			lines := bytes.Split(bytes.TrimSpace(wire.bytes()), []byte{'\n'})
			if len(lines) != 2 {
				t.Fatalf("responses=%s", wire.bytes())
			}
			for i, kind := range pair {
				result := `{"outcome":{"optionId":"allow-once","outcome":"selected"}}`
				if i == 1 {
					result = `{"outcome":{"optionId":"reject-once","outcome":"selected"}}`
				}
				if kind == 'p' {
					result = `{"outcome":{"outcome":"accepted"}}`
					if i == 1 {
						result = `{"outcome":{"outcome":"rejected"}}`
					}
				}
				want := fmt.Sprintf(`{"id":%d,"jsonrpc":"2.0","result":%s}`, i+1, result)
				if string(lines[i]) != want {
					t.Fatalf("ordered response=%s want=%s", lines[i], want)
				}
				pr := e.request(t, requests[i].token)
				origin, state := store.DecisionOriginCaller, store.ResponseRelayIssued
				if i == 1 {
					origin, state = store.DecisionOriginPane, store.ResponseNativeIssued
				}
				if pr.DecisionOrigin != origin || pr.ResponseState != state || pr.ProvenGone() {
					t.Fatalf("request history=%+v", pr)
				}
			}
		})
	}
}

// blockProtocol holds the real serialized writer ahead of a request response.
func blockProtocol(t *testing.T, p *protocol) func() {
	t.Helper()
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	var released atomic.Bool
	var completedAfterRelease bool
	var completion error
	barrierErr := errors.New("synthetic queue barrier")
	// The frame cannot expire during the test. Only the progress watchdog may
	// diagnose a stuck fixture; normal supervision must not open this barrier.
	deadline := time.Now().Add(24 * time.Hour)
	if end, ok := t.Deadline(); ok {
		deadline = end.Add(time.Hour)
	}
	unblock := func() {
		t.Helper()
		once.Do(func() {
			select {
			case <-done:
				t.Error("queue barrier completed before explicit release")
			default:
			}
			released.Store(true)
			close(release)
			select {
			case <-done:
				if !completedAfterRelease || !errors.Is(completion, barrierErr) {
					t.Errorf("queue barrier completed prematurely: afterRelease=%v err=%v", completedAfterRelease, completion)
				}
			case <-time.After(testWaitBudget(cursorProgressWatchdog)):
				p.close()
				t.Error("queue barrier completion watchdog expired")
			}
		})
	}
	t.Cleanup(unblock)
	if err := p.sendGuarded(map[string]any{"blocked": true}, deadline,
		func() error { close(entered); <-release; return barrierErr },
		func(err error) { completedAfterRelease = released.Load(); completion = err; close(done) }); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-done:
		t.Fatal("queue barrier completed before entry")
	case <-time.After(testWaitBudget(cursorProgressWatchdog)):
		p.close()
		t.Fatal("queue barrier entry watchdog expired")
	}
	return unblock
}

func TestCursorClaimedResponseVerificationOutlastsWriteAllowance(t *testing.T) {
	// b.gfx h4: verification consumes response authority, not just pipe-write time.
	for _, mode := range []string{"relay", "native"} {
		for _, decision := range []string{"allow", "deny"} {
			t.Run(mode+"/"+decision, func(t *testing.T) {
				relay := "on"
				if mode == "native" {
					relay = "off"
				}
				e := newRequestEnv(t, relay, "synthetic-session")
				wire := &observedWire{}
				c := e.controller(t, wire, io.Discard)
				clock := &requestTestClock{Clock: tmuxfix.NewClock(time.Now())}
				c.clock = clock
				r := e.admit(t, c, `"live"`, "session/request_permission", cursorfix.Permission(e.binding.SessionID, "shell", "execute"))
				releaseWriter := blockProtocol(t, c.protocol)
				option := "reject-once"
				if decision == "allow" {
					option = "allow-once"
				}
				if mode == "relay" {
					e.decide(t, r.token, decision)
				} else {
					c.choose(r.token, option)
				}
				enqueued := clock.Now()
				if err := continuePermission(c, r); err != nil {
					t.Fatal(err)
				}
				claim, issued := store.ResponseRelayClaimed, store.ResponseRelayIssued
				if mode == "native" {
					claim, issued = store.ResponseNativeClaimed, store.ResponseNativeIssued
				}
				if pr := e.request(t, r.token); pr.ResponseState != claim || (mode == "relay" && pr.DeliveredAt.IsZero()) {
					t.Fatalf("missing committed claim/ack before verification: %+v", pr)
				}
				next := <-c.protocol.outgoing
				realGuard := next.guard
				entered, release := make(chan error, 1), make(chan struct{})
				var once sync.Once
				unblock := func() { once.Do(func() { close(release) }) }
				t.Cleanup(unblock)
				var guards, issues atomic.Int32
				next.guard = func() error {
					err := realGuard()
					if guards.Add(1) == 1 {
						entered <- err
						if err == nil {
							<-release
						}
					}
					return err
				}
				c.protocol.outgoing <- next
				done := observeQueuedRequest(t, c.protocol, func(issue func() error) func() error {
					return func() error {
						if err := issue(); err != nil {
							return err
						}
						issues.Add(1)
						return nil
					}
				})
				releaseWriter()
				select {
				case err := <-entered:
					if err != nil {
						t.Fatalf("real initial verification failed before clock advance: %v", err)
					}
				case <-time.After(testWaitBudget(cursorProgressWatchdog)):
					t.Fatal("real response guard did not enter")
				}
				clock.advance(transportWriteWait + time.Millisecond)
				until := r.nativeUntil
				if mode == "relay" {
					until = r.settle
					if decision == "allow" {
						until = r.timeout
					}
				}
				if !clock.Now().After(enqueued.Add(transportWriteWait)) || !clock.Now().Before(until) || !time.Now().Before(next.deadline) {
					t.Fatal("clock fixture did not cross only the old response allowance while SQL remained live")
				}
				unblock()
				err := requestCompletion(t, done)
				want := fmt.Sprintf("{\"id\":\"live\",\"jsonrpc\":\"2.0\",\"result\":{\"outcome\":{\"optionId\":%q,\"outcome\":\"selected\"}}}\n", option)
				if err != nil || issues.Load() != 1 || string(wire.bytes()) != want {
					t.Fatalf("live claimed response failed or retired after enqueue+3s verification: completion=%v confirmed_issues=%d bytes=%q want=%q", err, issues.Load(), wire.bytes(), want)
				}
				if pr := e.request(t, r.token); pr.Decision != decision || pr.ResponseState != issued || pr.ProvenGone() || pr.Closed() || guards.Load() < 2 || !r.responseDeadline.Equal(next.deadline) {
					t.Fatalf("complete answer lost its acknowledged verdict or real verification: %+v guards=%d", pr, guards.Load())
				}
			})
		}
	}
}

func TestCursorResponseAllowanceFromEnqueue(t *testing.T) {
	// b.gfx h4: observe the real queued deadline; no arithmetic-only test seam.
	for _, tc := range []struct {
		name, mode, decision string
		lifetime             int
		query, pipe          int64
		capped               bool
		busy                 int
		allowance            time.Duration
	}{
		{"relay allow defaults", "on", "allow", 0, 0, 0, false, 0, 0},
		{"relay deny defaults", "on", "deny", 0, 0, 0, false, 0, 0},
		{"native allow defaults", "off", "allow", 0, 0, 0, false, 0, 0},
		{"native deny defaults", "off", "deny", 0, 0, 0, false, 0, 0},
		{"finite configured composition", "on", "allow", 0, 250, 50, false, 2000, 3*time.Second + 3*(2*time.Second+2*(250*time.Millisecond+50*time.Millisecond))},
		// Both original cutoffs lie between the old 3s and composed 42.6s.
		{"allow lifetime cap", "on", "allow", 30, 0, 0, true, 0, 0},
		{"settlement cap", "on", "deny", 30, 0, 0, true, 0, 0},
		{"query saturation", "off", "allow", 0, math.MaxInt64, 0, true, 0, 0},
		{"pipe saturation", "off", "deny", 0, 0, math.MaxInt64, true, 0, 0},
		{"composed multiplication saturation", "off", "allow", 0, math.MaxInt64 / int64(time.Millisecond) / 4, 1, true, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newRequestEnv(t, tc.mode, "synthetic-session")
			if tc.lifetime != 0 {
				e.rep.cfg.Relay.TimeoutSeconds = tc.lifetime
			}
			if tc.query != 0 {
				e.rep.cfg.Tmux.QueryTimeoutMs = tc.query
			}
			if tc.pipe != 0 {
				e.rep.cfg.Tmux.PipeCloseWaitMs = tc.pipe
			}
			if tc.busy != 0 {
				e.rep.cfg.Store.BusyTimeoutMs = tc.busy
			}
			wire := &observedWire{}
			c := e.controller(t, wire, io.Discard)
			clock := &requestTestClock{Clock: tmuxfix.NewClock(time.Now())}
			c.clock = clock
			r := e.admit(t, c, `"allowance"`, "session/request_permission", cursorfix.Permission(e.binding.SessionID, "shell", "execute"))
			release := blockProtocol(t, c.protocol)
			if tc.mode == "on" {
				e.decide(t, r.token, tc.decision)
			} else {
				option := "reject-once"
				if tc.decision == "allow" {
					option = "allow-once"
				}
				c.choose(r.token, option)
			}
			enqueued := clock.Now()
			if err := continuePermission(c, r); err != nil {
				t.Fatal(err)
			}
			want := enqueued.Add(42600 * time.Millisecond)
			if tc.allowance != 0 {
				want = enqueued.Add(tc.allowance)
			}
			if tc.capped {
				want = r.nativeUntil
				if tc.mode == "on" {
					want = r.settle
					if tc.decision == "allow" {
						want = r.timeout
					}
				}
			}
			next := <-c.protocol.outgoing
			if !next.deadline.Equal(want) || !r.responseDeadline.Equal(want) {
				t.Errorf("fixed response allowance=%s controller=%s want=%s (capped=%v)", next.deadline.Sub(enqueued), r.responseDeadline.Sub(enqueued), want.Sub(enqueued), tc.capped)
			}
			c.protocol.outgoing <- next
			done := observeQueuedRequest(t, c.protocol)
			// Cancel the observed claim before opening the writer, so arithmetic
			// coverage cannot accidentally authorize an answer.
			c.cancel()
			release()
			if err := requestCompletion(t, done); err == nil || len(wire.bytes()) != 0 {
				t.Fatalf("cancelled deadline observation emitted: %v %q", err, wire.bytes())
			}
		})
	}
	t.Run("ordinary frame keeps three seconds", func(t *testing.T) {
		wire := &observedWire{}
		p := newProtocol(wire, strings.NewReader(""))
		defer p.close()
		release := blockProtocol(t, p)
		before := time.Now()
		if err := p.send(map[string]bool{"ordinary": true}); err != nil {
			t.Fatal(err)
		}
		after := time.Now()
		next := <-p.outgoing
		if next.deadline.Before(before.Add(3*time.Second)) || next.deadline.After(after.Add(3*time.Second)) {
			t.Errorf("ordinary frame deadline changed: %s..%s got %s", before, after, next.deadline)
		}
		p.outgoing <- next
		release()
		if err := completedWrite(t, p); err != nil {
			t.Fatal(err)
		}
	})
}

func TestCursorQueuedAnswersLoseAuthority(t *testing.T) {
	// Serial: shared verified pane fixture sets HOME and PATH.
	for _, mode := range []string{"relay", "native"} {
		for _, decision := range []string{"allow", "deny"} {
			for _, loss := range []string{"deadline", "settlement retirement", "cancel", "runtime death", "connection", "session", "launch", "deleted ack", "deleted row", "closed"} {
				if mode == "native" && loss != "deadline" {
					continue // The existing relay matrix owns the other authority losses.
				}
				name := decision + "/" + loss
				if mode == "native" {
					name = "native/" + name
				}
				t.Run(name, func(t *testing.T) {
					relay := "on"
					if mode == "native" {
						relay = "off"
					}
					e := newRequestEnv(t, relay, "synthetic-session")
					if loss == "deadline" {
						e.rep.cfg.Relay.TimeoutSeconds = 30
					}
					wire := &observedWire{}
					c := e.controller(t, wire, io.Discard)
					clock := &requestTestClock{Clock: tmuxfix.NewClock(time.Now())}
					c.clock = clock
					r := e.admit(t, c, `9`, "session/request_permission", cursorfix.Permission(e.binding.SessionID, "shell", "execute"))
					hold := e.admit(t, c, `10`, "session/request_permission", cursorfix.Permission(e.binding.SessionID, "independent", "execute"))

					release := blockProtocol(t, c.protocol)
					if mode == "relay" {
						e.decide(t, r.token, decision)
					} else {
						option := "reject-once"
						if decision == "allow" {
							option = "allow-once"
						}
						c.choose(r.token, option)
					}
					if err := continuePermission(c, r); err != nil {
						t.Fatal(err)
					}
					pr := e.request(t, r.token)
					if !r.queued || (mode == "relay" && pr.DeliveredAt.IsZero()) || (mode == "native" && pr.ResponseState != store.ResponseNativeClaimed) {
						t.Fatalf("response not durably claimed: %+v", pr)
					}
					switch loss {
					case "deadline":
						until := r.settle
						if decision == "allow" {
							until = r.timeout
						}
						if mode == "native" {
							until = r.nativeUntil
						}
						// b.gfx h4: cross the original authority cutoff, without
						// expiring SQLite's independent wall-clock operation deadline.
						clock.advance(until.Sub(clock.Now()) + time.Millisecond)
					case "settlement retirement":
						clock.advance(r.settle.Sub(clock.Now()) + time.Millisecond)
						if err := continuePermission(c, r); err != nil {
							t.Fatal(err)
						}
					case "cancel":
						c.cancel()
					case "runtime death":
						if err := e.process.terminate(); err != nil {
							t.Fatal(err)
						}
					case "connection":
						e.exec(t, `UPDATE cursor_runtimes SET bound_connection_id='replacement'`)
					case "session":
						e.exec(t, `UPDATE spawns SET session_id='replacement'`)
					case "launch":
						e.exec(t, `UPDATE spawns SET launch_token='2222222222222222'`)
					case "deleted ack":
						e.exec(t, `UPDATE permission_requests SET delivered_at=NULL WHERE request_token=?`, r.token)
					case "deleted row":
						e.exec(t, `DELETE FROM permission_requests WHERE request_token=?`, r.token)
					case "closed":
						e.exec(t, `UPDATE permission_requests SET closed_at=CURRENT_TIMESTAMP WHERE request_token=?`, r.token)
					}
					release()
					waitRequestTerminal(t, r)
					if len(wire.bytes()) != 0 {
						t.Fatalf("retired %s emitted bytes: %s", decision, wire.bytes())
					}
					if got := e.request(t, hold.token); got.ProvenGone() || got.Closed() || got.Decision != "" {
						t.Fatal("independent hold lost")
					}
					c.choose(r.token, "allow-always")
					continuePermission(c, r)
					if len(wire.bytes()) != 0 {
						t.Fatal("retired answer replayed as native")
					}
				})
			}
		}
	}
}

func TestCursorMissingOrFailedAckEmitsNothing(t *testing.T) {
	// Serial: shared verified pane fixture sets HOME and PATH.
	for _, decision := range []string{"allow", "deny", "timeout"} {
		for _, failure := range []string{"failed mutation", "missing request", "stale connection"} {
			t.Run(decision+"/"+failure, func(t *testing.T) {
				e := newRequestEnv(t, "on", "synthetic-session")
				wire := &observedWire{}
				c := e.controller(t, wire, io.Discard)
				r := e.admit(t, c, `1`, "session/request_permission", cursorfix.Permission(e.binding.SessionID, "shell", "execute"))
				if decision == "timeout" {
					r.timeout = time.Now().Add(-time.Millisecond)
				} else {
					e.decide(t, r.token, decision)
				}
				switch failure {
				case "failed mutation":
					e.exec(t, `CREATE TRIGGER refuse_ack BEFORE UPDATE OF delivered_at ON permission_requests BEGIN SELECT RAISE(ABORT,'synthetic ack failure'); END`)
				case "missing request":
					e.exec(t, `DELETE FROM permission_requests WHERE request_token=?`, r.token)
				case "stale connection":
					e.exec(t, `UPDATE cursor_runtimes SET bound_connection_id='replacement'`)
				}
				continuePermission(c, r)
				continuePermission(c, r)
				if len(wire.bytes()) != 0 || r.queued {
					t.Fatal("ack failure emitted or queued a relay response")
				}
				if failure != "missing request" && !e.request(t, r.token).DeliveredAt.IsZero() {
					t.Fatal("failed ack committed")
				}
			})
		}
	}
}

// signaledDeadlineContext keeps an absolute deadline but lets the test dispatch
// its expiry after a real boundary, independently of setup scheduling.
type signaledDeadlineContext struct {
	context.Context
	deadline           time.Time
	done, storeEntered chan struct{}
	observed, finish   sync.Once
	mu                 sync.Mutex
	err                error
}

func newSignaledDeadlineContext(deadline time.Time) *signaledDeadlineContext {
	return &signaledDeadlineContext{Context: context.Background(), deadline: deadline, done: make(chan struct{}), storeEntered: make(chan struct{})}
}
func (c *signaledDeadlineContext) Deadline() (time.Time, bool) {
	// The response guard's first deadline query comes from the Store operation,
	// after current() has admitted it. Done() is also read by the frame supervisor.
	c.observed.Do(func() { close(c.storeEntered) })
	return c.deadline, true
}
func (c *signaledDeadlineContext) Done() <-chan struct{} { return c.done }
func (c *signaledDeadlineContext) Err() error            { c.mu.Lock(); defer c.mu.Unlock(); return c.err }
func (c *signaledDeadlineContext) end(err error) {
	c.finish.Do(func() { c.mu.Lock(); c.err = err; close(c.done); c.mu.Unlock() })
}

func TestCursorAckDeadlineAfterLockAndEvidence(t *testing.T) {
	// Serial: shared verified pane fixture sets HOME and PATH.
	for _, delay := range []string{"write lock", "evidence"} {
		for _, deadline := range []string{"allow deadline", "confirm_by"} {
			t.Run(delay+"/"+deadline, func(t *testing.T) {
				e := newRequestEnv(t, "on", "synthetic-session")
				c := e.controller(t, &observedWire{}, io.Discard)
				r := e.admit(t, c, `1`, "session/request_permission", cursorfix.Permission(e.binding.SessionID, "shell", "execute"))
				e.decide(t, r.token, "allow")
				until, allowUntil := r.settle, r.timeout
				cutoff := time.UnixMilli(time.Now().Add(testWaitBudget(cursorProgressWatchdog)).UnixMilli())
				if deadline == "allow deadline" {
					allowUntil = cutoff
				} else {
					until = cutoff
					e.exec(t, `UPDATE permission_requests SET settled_at=? WHERE request_token=?`, cutoff.UnixMilli(), r.token)
				}
				expiry := newSignaledDeadlineContext(cutoff)
				defer expiry.end(context.Canceled)
				entered, release := make(chan struct{}), make(chan struct{})
				var once sync.Once
				unblock := func() { once.Do(func() { close(release) }) }
				defer unblock()
				var checks atomic.Int32
				check := func(row store.Spawn) error {
					if err := c.check(row); err != nil {
						return err
					}
					checks.Add(1)
					if delay == "evidence" {
						close(entered)
						<-release
					}
					return nil
				}
				var rollback func()
				if delay == "write lock" {
					db, err := sql.Open("sqlite", e.path)
					if err != nil {
						t.Fatal(err)
					}
					defer db.Close()
					conn, err := db.Conn(context.Background())
					if err != nil {
						t.Fatal(err)
					}
					defer conn.Close()
					if _, err = conn.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil {
						t.Fatal(err)
					}
					var rollbackOnce sync.Once
					rollback = func() {
						rollbackOnce.Do(func() {
							if _, err := conn.ExecContext(context.Background(), "ROLLBACK"); err != nil {
								t.Error(err)
							}
						})
					}
					defer rollback()
				}
				var attempted, observedContext sync.Once
				operationContext := make(chan context.Context, 1)
				stop := observeRequestSQLite(t, e.s, sqliteobserve.Hooks{Before: func(ctx context.Context, q string) error {
					if q == "BEGIN IMMEDIATE" {
						observedContext.Do(func() { operationContext <- ctx })
					}
					return nil
				}, AfterExec: func(_ context.Context, q string, err error) {
					if delay == "write lock" && q == "BEGIN IMMEDIATE" && err != nil {
						attempted.Do(func() { close(entered) })
					}
				}})
				type result struct {
					acked bool
					err   error
				}
				done := make(chan result, 1)
				go func() {
					_, acked, err := e.s.WithContext(expiry).AckCursorDecision(e.binding, r.token, false, until, allowUntil, testWaitBudget(cursorProgressWatchdog), check)
					done <- result{acked, err}
				}()
				select {
				case <-entered:
				case <-time.After(testWaitBudget(cursorProgressWatchdog)):
					t.Fatal("acknowledgement boundary watchdog expired")
				}
				if !time.Now().Before(cutoff) {
					t.Fatal("acknowledgement fixture reached its real deadline during setup")
				}
				expiry.end(context.DeadlineExceeded)
				// The custom parent's cancellation propagates asynchronously. Keep the
				// real boundary held until the Store operation itself observes expiry.
				var operation context.Context
				select {
				case operation = <-operationContext:
				case <-time.After(testWaitBudget(cursorProgressWatchdog)):
					t.Fatal("acknowledgement operation context missing")
				}
				select {
				case <-operation.Done():
				case <-time.After(testWaitBudget(cursorProgressWatchdog)):
					t.Fatal("acknowledgement deadline did not propagate")
				}
				if !errors.Is(operation.Err(), context.DeadlineExceeded) {
					t.Fatalf("operation expiry=%v", operation.Err())
				}
				if rollback != nil {
					rollback()
				}
				unblock()
				select {
				case got := <-done:
					if got.acked || !errors.Is(got.err, context.DeadlineExceeded) {
						t.Fatalf("expired acknowledgement after %s/%s: %+v", delay, deadline, got)
					}
				case <-time.After(testWaitBudget(cursorProgressWatchdog)):
					t.Fatal("expired acknowledgement did not return")
				}
				// Drain real native work before checking for any late acknowledgement.
				stop()
				if delay == "evidence" && checks.Load() != 1 {
					t.Fatalf("real evidence checks=%d", checks.Load())
				}
				if !e.request(t, r.token).DeliveredAt.IsZero() {
					t.Fatal("expired acknowledgement committed after boundary release")
				}
			})
		}
	}
	// Keep the two original wall-clock cutoff obligations independent of the
	// causally injected in-flight context expiry above.
	for _, deadline := range []string{"allow deadline", "confirm_by"} {
		t.Run("expired original/"+deadline, func(t *testing.T) {
			e := newRequestEnv(t, "on", "synthetic-session")
			c := e.controller(t, &observedWire{}, io.Discard)
			r := e.admit(t, c, `1`, "session/request_permission", cursorfix.Permission(e.binding.SessionID, "shell", "execute"))
			e.decide(t, r.token, "allow")
			until, allowUntil := r.settle, r.timeout
			cutoff := time.UnixMilli(time.Now().Add(-time.Millisecond).UnixMilli())
			if deadline == "allow deadline" {
				allowUntil = cutoff
			} else {
				until = cutoff
				e.exec(t, `UPDATE permission_requests SET settled_at=? WHERE request_token=?`, cutoff.UnixMilli(), r.token)
			}
			_, acked, err := e.s.AckCursorDecision(e.binding, r.token, false, until, allowUntil, testWaitBudget(cursorProgressWatchdog), c.check)
			if acked || !e.request(t, r.token).DeliveredAt.IsZero() {
				t.Fatalf("expired original %s acknowledged: %v", deadline, err)
			}
		})
	}
}

func TestCursorAckPolicyCutoffAfterEvidence(t *testing.T) {
	// Serial: b.gfx uses the verified HOME/PATH fixture and the original Store ack.
	e := newRequestEnv(t, "on", "synthetic-session")
	c := e.controller(t, &observedWire{}, io.Discard)
	r := e.admit(t, c, `"policy-cutoff"`, "session/request_permission", cursorfix.Permission(e.binding.SessionID, "shell", "execute"))
	e.decide(t, r.token, "allow")
	before := e.request(t, r.token)
	if before.Decision != "allow" || !before.DeliveredAt.IsZero() {
		t.Fatal("fixture lacks an unacknowledged allow")
	}
	policy := tmuxfix.NewClock(time.Now())
	until, allowUntil := r.settle, r.timeout
	entered, release := make(chan time.Time, 1), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	operationContext := make(chan context.Context, 1)
	var observed sync.Once
	stop := observeRequestSQLite(t, e.s, sqliteobserve.Hooks{Before: func(ctx context.Context, q string) error {
		if q == "BEGIN IMMEDIATE" {
			observed.Do(func() { operationContext <- ctx })
		}
		return nil
	}})
	// This view borrows e.s's pool; only the owning fixture closes that pool.
	scoped := e.s.WithCursorAckPolicyClockForTest(policy.Now)
	type result struct {
		decision string
		acked    bool
		err      error
	}
	done := make(chan result, 1)
	var operation context.Context
	go func() {
		decision, acked, err := scoped.AckCursorDecision(e.binding, r.token, false, until, allowUntil, testWaitBudget(cursorProgressWatchdog), func(row store.Spawn) error {
			if err := c.check(row); err != nil {
				return err
			}
			entered <- policy.Now()
			<-release
			if operation == nil {
				return errors.New("test released evidence without observing its context")
			}
			return operation.Err()
		})
		done <- result{decision, acked, err}
	}()
	var entry time.Time
	select {
	case entry = <-entered:
	case <-time.After(testWaitBudget(cursorProgressWatchdog)):
		t.Fatal("policy-cutoff evidence boundary not reached")
	}
	if !entry.Before(allowUntil) {
		t.Fatalf("policy cutoff was not live at evidence entry: entry=%s cutoff=%s", entry, allowUntil)
	}
	select {
	case operation = <-operationContext:
	case <-time.After(testWaitBudget(cursorProgressWatchdog)):
		t.Fatal("ack operation context missing")
	}
	if err := operation.Err(); err != nil {
		t.Fatalf("Store context ended before policy expiry: %v", err)
	}
	policy.Advance(allowUntil.Sub(policy.Now()) + time.Millisecond)
	if policy.Now().Before(allowUntil) || !policy.Now().Before(until) {
		t.Fatalf("fixture must cross only allowUntil: now=%s allow=%s settlement=%s", policy.Now(), allowUntil, until)
	}
	if err := operation.Err(); err != nil {
		t.Fatalf("advancing policy time ended the Store context: %v", err)
	}
	unblock()
	var got result
	select {
	case got = <-done:
	case <-time.After(testWaitBudget(cursorProgressWatchdog)):
		t.Fatal("policy-cutoff acknowledgement did not return")
	}
	// Drain native work before inspecting durable delivery; no context is expired.
	stop()
	after := e.request(t, r.token)
	if got.err != nil {
		t.Fatalf("policy refusal came from an operation error: %v", got.err)
	}
	if got.acked || got.decision != "" || !after.DeliveredAt.IsZero() {
		t.Fatalf("late allow acknowledged after evidence crossed its policy cutoff: decision=%q acked=%v delivered_at=%v", got.decision, got.acked, after.DeliveredAt)
	}
	if after.Decision != before.Decision || after.ResponseState != before.ResponseState {
		t.Fatalf("policy expiry rewrote the original allow: before=%+v after=%+v", before, after)
	}
}

func TestCursorPartialAndAckOnlyNeverReplay(t *testing.T) {
	// Serial: shared verified pane fixture sets HOME and PATH.
	for _, cut := range []string{"partial output", "after ack before byte"} {
		t.Run(cut, func(t *testing.T) {
			e := newRequestEnv(t, "on", "synthetic-session")
			wire := &observedWire{partial: cut == "partial output"}
			c := e.controller(t, wire, io.Discard)
			r := e.admit(t, c, `1`, "session/request_permission", cursorfix.Permission(e.binding.SessionID, "shell", "execute"))
			e.decide(t, r.token, "allow")
			if cut == "after ack before byte" {
				_, ok, err := e.s.AckCursorDecision(e.binding, r.token, false, r.settle, r.timeout, 0, c.check)
				if err != nil || !ok {
					t.Fatalf("ack %v %v", ok, err)
				}
				// Reconstruct controller state after an acknowledgement without transport receipt.
				if err = continuePermission(c, r); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := continuePermission(c, r); err != nil {
					t.Fatal(err)
				}
				if err := completedWrite(t, c.protocol); err == nil {
					t.Fatal("partial output reported success")
				}
			}
			before := len(wire.bytes())
			c.choose(r.token, "allow-once")
			continuePermission(c, r)
			continuePermission(c, r)
			pr := e.request(t, r.token)
			if len(wire.bytes()) != before || pr.DeliveredAt.IsZero() || pr.ProvenGone() || pr.Closed() {
				t.Fatalf("ack/partial replay or false proof: %+v", pr)
			}
		})
	}
}

func TestProtocolGuardDelayCannotWriteExpiredResponse(t *testing.T) {
	// b.gfx h4: the real timeout supervises callbacks even if they never start.
	t.Run("real frame timeout", func(t *testing.T) {
		wire := &observedWire{}
		p := newProtocol(wire, bytes.NewReader(nil))
		defer p.close()
		release := make(chan struct{})
		defer close(release)
		var completions atomic.Int32
		done := make(chan error, 2)
		deadline := time.Now().Add(40 * time.Millisecond)
		park := func() error { <-release; return nil }
		if err := p.sendGuarded(map[string]bool{"allow": true}, deadline, park,
			func(err error) { completions.Add(1); done <- err }, park); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			if err == nil || time.Now().Before(deadline) {
				t.Fatalf("frame did not expire at its original deadline: %v", err)
			}
		case <-time.After(testWaitBudget(cursorProgressWatchdog)):
			t.Fatal("expired frame supervisor did not complete while callbacks were held")
		}
		if completions.Load() != 1 || len(wire.bytes()) != 0 {
			t.Fatalf("supervisor completion/output: %d %q", completions.Load(), wire.bytes())
		}
	})
	// Establish each worker boundary first, then deliberately retire its authority.
	// The result owns the whole writeFrame call, including its final write gate.
	for _, phase := range []string{"initial guard", "final guard", "issue"} {
		t.Run(phase, func(t *testing.T) {
			wire := &observedWire{}
			p := newProtocol(wire, bytes.NewReader(nil))
			defer p.close()
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			unblock := func() { once.Do(func() { close(release) }) }
			defer unblock()
			var calls, issues atomic.Int32
			park := func() { close(entered); <-release }
			deadline := time.Now().Add(testWaitBudget(cursorProgressWatchdog))
			authority := newFrameAuthority(deadline)
			defer authority.retire()
			next := outgoingFrame{raw: []byte("forbidden\n"), deadline: deadline,
				guard: func() error {
					call := calls.Add(1)
					if (phase == "initial guard" && call == 1) || (phase == "final guard" && call == 2) {
						park()
					}
					return nil
				}, issue: func() error {
					issues.Add(1)
					if phase == "issue" {
						park()
					}
					return nil
				}}
			result := make(chan frameResult, 1)
			go func() { result <- p.writeFrame(next, authority) }()
			select {
			case <-entered:
			case <-time.After(testWaitBudget(cursorProgressWatchdog)):
				t.Fatal("worker boundary watchdog expired")
			}
			if !time.Now().Before(deadline) {
				t.Fatal("worker boundary reached after fixture deadline")
			}
			authority.retire()
			unblock()
			select {
			case got := <-result:
				if got.err == nil {
					t.Error("retired verification worker succeeded")
				}
			case <-time.After(testWaitBudget(cursorProgressWatchdog)):
				t.Fatal("verification worker did not return after release")
			}
			wantIssues := int32(0)
			if phase == "issue" {
				wantIssues = 1
			}
			if len(wire.bytes()) != 0 || issues.Load() != wantIssues {
				t.Fatalf("completed worker output/issues: %q %d want %d", wire.bytes(), issues.Load(), wantIssues)
			}
		})
	}
}

func TestCursorResponseRetirementSupervisesParkedVerification(t *testing.T) {
	// b.gfx h4: control/close must not wait for a parked authority worker.
	for _, owner := range []string{"supervisor", "worker"} {
		for _, action := range []string{"cancel", "close"} {
			for _, phase := range []string{"initial guard", "confirmed issue", "unconfirmed issue"} {
				t.Run(owner+"/"+action+"/"+phase, func(t *testing.T) {
					e := newRequestEnv(t, "on", "synthetic-session")
					wire := &observedWire{}
					c := e.controller(t, wire, io.Discard)
					r := e.admit(t, c, `"supervised"`, "session/request_permission", cursorfix.Permission(e.binding.SessionID, "shell", "execute"))
					releaseWriter := blockProtocol(t, c.protocol)
					e.decide(t, r.token, "allow")
					if err := continuePermission(c, r); err != nil {
						t.Fatal(err)
					}
					next := <-c.protocol.outgoing
					realGuard, realIssue, realDone := next.guard, next.issue, next.done
					entered, release := make(chan error, 1), make(chan struct{})
					var once sync.Once
					unblock := func() { once.Do(func() { close(release) }) }
					defer unblock()
					park := func() { entered <- nil; <-release }
					var guards, issues, completions atomic.Int32
					next.guard = func() error {
						err := realGuard()
						if guards.Add(1) == 1 && phase == "initial guard" {
							if err != nil {
								entered <- err
							} else {
								park()
							}
						}
						return err
					}
					next.issue = func() error {
						if err := realIssue(); err != nil {
							if phase != "initial guard" {
								entered <- err
							}
							return err
						}
						issues.Add(1)
						if phase != "initial guard" {
							park()
						}
						if phase == "unconfirmed issue" {
							return errors.New("injected committed issue result loss")
						}
						return nil
					}
					done := make(chan error, 2)
					next.done = func(err error) { completions.Add(1); realDone(err); done <- err }
					worker := make(chan frameResult, 1)
					if owner == "supervisor" {
						c.protocol.outgoing <- next
					}
					releaseWriter()
					if owner == "worker" {
						go func() { worker <- c.protocol.writeFrame(next, next.authority) }()
					}
					select {
					case err := <-entered:
						if err != nil {
							t.Fatalf("real verification failed before retirement: %v", err)
						}
					case <-time.After(testWaitBudget(cursorProgressWatchdog)):
						t.Fatal("response verification did not park")
					}
					started := time.Now()
					if action == "cancel" {
						c.cancel()
					} else {
						c.close()
						c.protocol.close()
					}
					if owner == "supervisor" {
						prompt := true
						select {
						case err := <-done:
							if err == nil {
								t.Error("retired response completed successfully while verification was parked")
							}
						case <-time.After(testWaitBudget(time.Second)):
							prompt = false
							t.Errorf("%s did not retire %s before the parked worker returned", action, phase)
						}
						if prompt && action == "cancel" {
							controlDone := make(chan error, 1)
							deadline := started.Add(cancelWait)
							err := c.protocol.sendGuarded(map[string]string{"method": "session/cancel"}, deadline, nil, func(err error) { controlDone <- err })
							if err == nil {
								err = requestCompletion(t, controlDone)
							}
							if time.Now().After(deadline) {
								t.Error("parked response extended the control's original deadline")
							}
							if phase == "initial guard" && (err != nil || string(wire.bytes()) != "{\"method\":\"session/cancel\"}\n") {
								t.Errorf("unwritten initial-guard retirement blocked healthy control: %v %q", err, wire.bytes())
							}
						}
						// Assertions here concern the supervisor while the worker is held.
						if completions.Load() != 1 || bytes.Contains(wire.bytes(), []byte(`"id":"supervised"`)) {
							t.Error("parked supervisor completion/output mismatch")
						}
						unblock()
						if !prompt {
							_ = requestCompletion(t, done)
						}
						return
					}
					unblock()
					select {
					case got := <-worker:
						if got.err == nil {
							t.Error("retired real verification worker succeeded")
						}
						if completions.Load() != 0 {
							t.Error("unsupervised worker invoked the completion callback")
						}
						// Settle the captured accepted frame after its owned worker returns.
						next.done(got.err)
					case <-time.After(testWaitBudget(cursorProgressWatchdog)):
						t.Fatal("real verification worker did not finish after release")
					}

					wantIssues := int32(1)
					wantState := store.ResponseRelayIssued
					if phase == "initial guard" {
						wantIssues, wantState = 0, store.ResponseRelayClaimed
					}
					if completions.Load() != 1 || issues.Load() != wantIssues || bytes.Contains(wire.bytes(), []byte(`"id":"supervised"`)) {
						t.Errorf("late worker completion/issue/output: completions=%d issues=%d bytes=%q", completions.Load(), issues.Load(), wire.bytes())
					}
					if pr := e.request(t, r.token); pr.ResponseState != wantState || pr.DeliveredAt.IsZero() || pr.ProvenGone() || pr.Closed() {
						t.Fatalf("retirement changed durable issue/ack evidence: %+v", pr)
					}
				})
			}
		}
	}
}

func TestCursorRetirementDuringOwnedWritePreservesUncertainty(t *testing.T) {
	// b.gfx h4: retirement lets a started write finish once; only its bound
	// or a real write error makes the transport uncertain.
	for _, boundary := range []string{"cancel", "execution proof", "write return window", "pipe allowance"} {
		t.Run(boundary, func(t *testing.T) {
			e := newRequestEnv(t, "on", "synthetic-session")
			if boundary == "execution proof" {
				e.startTurn(t)
			}
			var reader io.ReadCloser
			var writer io.WriteCloser
			if boundary == "write return window" {
				var err error
				reader, writer, err = os.Pipe()
				if err != nil {
					t.Fatal(err)
				}
			} else {
				reader, writer = io.Pipe()
			}
			defer reader.Close()
			wire := &blockedProtocolWriter{WriteCloser: writer, entered: make(chan struct{})}
			var pane bytes.Buffer
			c := e.controller(t, wire, &pane)
			r := e.admit(t, c, `"partial-answer"`, "session/request_permission", cursorfix.Permission(e.binding.SessionID, "shell", "execute"))
			release := blockProtocol(t, c.protocol)
			e.decide(t, r.token, "allow")
			if err := continuePermission(c, r); err != nil {
				t.Fatal(err)
			}
			next := <-c.protocol.outgoing
			writeReturned := make(chan error, 1)
			resume := make(chan struct{})
			var resumeOnce sync.Once
			resumeWriter := func() { resumeOnce.Do(func() { close(resume) }) }
			t.Cleanup(resumeWriter)
			if boundary == "write return window" {
				wire.afterWrite = func(n int, err error) {
					if wire.calls.Load() != 1 {
						return
					}
					if err == nil && n != len(next.raw) {
						err = io.ErrShortWrite
					}
					writeReturned <- err
					<-resume
				}
			}
			originalDone := next.done
			var completions, issues atomic.Int32
			var issuedAt time.Time
			next.done = func(err error) { completions.Add(1); originalDone(err) }
			c.protocol.outgoing <- next
			done := observeQueuedRequest(t, c.protocol, func(issue func() error) func() error {
				return func() error {
					if err := issue(); err != nil {
						return err
					}
					issues.Add(1)
					issuedAt = time.Now()
					return nil
				}
			})
			read := make(chan error, 1)
			prefix := make([]byte, 1)
			go func() { _, err := io.ReadFull(reader, prefix); read <- err }()
			later := make(chan error, 1)
			if next.deadline.Sub(time.Now()) <= 2*transportWriteWait {
				t.Fatal("response's original deadline leaves no independent pipe allowance")
			}
			release()
			select {
			case <-wire.entered:
			case <-time.After(testWaitBudget(cursorProgressWatchdog)):
				t.Fatal("answer did not enter owned pipe Write")
			}
			// Verification setup must not consume this distinct frame's 3s.
			// It is still already queued when retirement happens below.

			if err := c.protocol.sendGuarded(map[string]bool{"later": true}, time.Now().Add(transportWriteWait), nil, func(err error) { later <- err }); err != nil {
				t.Fatal("fixture could not queue later frame before retirement:", err)
			}
			started := issuedAt

			// Read one byte before retirement. io.Pipe still blocks the write;
			// the OS-pipe case instead parks after its entire Write has returned.
			select {
			case err := <-read:
				if err != nil || string(prefix) != "{" {
					t.Fatalf("partial answer prefix=%q error=%v", prefix, err)
				}
			case <-time.After(testWaitBudget(cursorProgressWatchdog)):
				t.Fatal("owned pipe did not accept the first answer byte")
			}
			if boundary == "write return window" {
				select {
				case err := <-writeReturned:
					if err != nil {
						t.Fatalf("OS write did not return a complete successful frame: %v", err)
					}
				case <-time.After(testWaitBudget(cursorProgressWatchdog)):
					t.Fatal("successful OS write did not reach its return-window barrier")
				}
			}
			if boundary != "pipe allowance" {
				if time.Since(started) >= transportWriteWait {
					t.Fatal("retirement fixture missed the live write allowance")
				}
				if boundary == "cancel" || boundary == "write return window" {
					c.cancel()
				} else if err := c.execution(executionUpdate(e.binding.SessionID, "shell", "completed", flushShellOutput)); err != nil {
					t.Fatal(err)
				}
				if c.protocol.writeFailed.Load() {
					if boundary == "write return window" {
						t.Fatal("retirement failed a successful OS write before its phase was marked completed")
					}
					t.Fatal("retirement failed an already-started owned write before the reader resumed")
				}
				select {
				case err := <-done:
					t.Fatalf("retirement completed the still-blocked owned write: %v", err)
				default:
				}
				resumeWriter()
				// Resume the same reader, accepting the rest of this answer and
				// the already-queued later frame. Neither frame is resubmitted.
				laterRaw := []byte("{\"later\":true}\n")
				remainder := make([]byte, len(next.raw)-len(prefix)+len(laterRaw))
				go func() { _, err := io.ReadFull(reader, remainder); read <- err }()
				if err := requestCompletion(t, done); err != nil {
					t.Fatalf("retired started write did not finish successfully: %v", err)
				}
				if err := completedWrite(t, c.protocol); err != nil {
					t.Fatalf("session observed a failed completed write: %v", err)
				}
				if err := requestCompletion(t, later); err != nil {
					t.Fatalf("retirement failed the already-queued later frame: %v", err)
				}
				if err := completedWrite(t, c.protocol); err != nil {
					t.Fatal(err)
				}
				select {
				case err := <-read:
					if err != nil {
						t.Fatal(err)
					}
				case <-time.After(testWaitBudget(cursorProgressWatchdog)):
					t.Fatal("reader did not receive the completed answer and queued frame")
				}
				got, want := append(append([]byte(nil), prefix...), remainder...), append(append([]byte(nil), next.raw...), laterRaw...)
				if !bytes.Equal(got, want) || bytes.Count(got, []byte{'\n'}) != 2 {
					t.Fatalf("completed frames=%q want=%q", got, want)
				}
				freshRaw := []byte("{\"fresh\":true}\n")
				freshRead := make([]byte, len(freshRaw))
				go func() { _, err := io.ReadFull(reader, freshRead); read <- err }()
				fresh := make(chan error, 1)
				if err := c.protocol.sendGuarded(map[string]bool{"fresh": true}, time.Now().Add(transportWriteWait), nil, func(err error) { fresh <- err }); err != nil {
					t.Fatalf("retirement rejected a new frame: %v", err)
				}
				if err := requestCompletion(t, fresh); err != nil {
					t.Fatal(err)
				}
				if err := completedWrite(t, c.protocol); err != nil {
					t.Fatal(err)
				}
				select {
				case err := <-read:
					if err != nil || !bytes.Equal(freshRead, freshRaw) {
						t.Fatalf("new frame=%q error=%v", freshRead, err)
					}
				case <-time.After(testWaitBudget(cursorProgressWatchdog)):
					t.Fatal("reader did not receive the new frame")
				}
				pr := e.request(t, r.token)
				proof := boundary == "execution proof"
				if !r.sent.Load() || c.protocol.writeFailed.Load() || issues.Load() != 1 || completions.Load() != 1 || pr.ResponseState != store.ResponseRelayIssued || pr.DeliveredAt.IsZero() || pr.ProvenGone() != proof || (proof && pr.ProvenGoneHow != store.ProvenGoneToolRan) || pr.Closed() || !r.responseDeadline.Equal(next.deadline) {
					t.Fatalf("started-write completion lost its issue/ack/proof/deadline: sent=%v failed=%v issues=%d completions=%d request=%+v", r.sent.Load(), c.protocol.writeFailed.Load(), issues.Load(), completions.Load(), pr)
				}
				if strings.Contains(pane.String(), "delivery is unconfirmed") {
					t.Fatalf("successful completion reported uncertainty: %q", pane.String())
				}
				c.choose(r.token, "allow-once")
				if err := continuePermission(c, r); err != nil {
					t.Fatal(err)
				}
				if wire.calls.Load() != 3 || issues.Load() != 1 || completions.Load() != 1 {
					t.Fatalf("completed answer was resent: writes=%d issues=%d completions=%d", wire.calls.Load(), issues.Load(), completions.Load())
				}
				return
			}
			err := requestCompletion(t, done)
			if boundary == "pipe allowance" && (time.Since(started) < transportWriteWait || !time.Now().Before(next.deadline)) {
				t.Fatalf("pipe timeout did not shorten the original frame deadline: elapsed=%s original=%s", time.Since(started), next.deadline)
			}
			if !r.responseDeadline.Equal(next.deadline) {
				t.Fatal("pipe phase renewed the original response deadline")
			}
			if err == nil || err.Error() != "ACP transport write failed; delivery is uncertain" || !c.protocol.writeFailed.Load() {
				t.Fatalf("started write lost uncertainty: completion=%v failed=%v", err, c.protocol.writeFailed.Load())
			}
			if sessionErr := completedWrite(t, c.protocol); sessionErr == nil || sessionErr.Error() != err.Error() {
				t.Fatalf("session-facing write failure=%v want=%v", sessionErr, err)
			}
			if err := requestCompletion(t, later); err == nil {
				t.Fatal("failed transport completed its queued later frame successfully")
			}
			tail := make(chan []byte, 1)
			go func() { raw, err := io.ReadAll(reader); tail <- raw; read <- err }()
			select {
			case raw := <-tail:
				if err := <-read; err != nil || len(raw) != 0 {
					t.Fatalf("retired owned pipe lost clean EOF or emitted a late tail: %q %v", raw, err)
				}
			case <-time.After(testWaitBudget(cursorProgressWatchdog)):
				t.Fatal("retirement did not close the owned pipe")
			}
			if !strings.Contains(pane.String(), "delivery is unconfirmed and will not be retried") || r.sent.Load() || !r.terminal.Load() || issues.Load() != 1 || completions.Load() != 1 {
				t.Fatalf("request completion lost uncertainty/one-use issue: pane=%q sent=%v terminal=%v issues=%d completions=%d", pane.String(), r.sent.Load(), r.terminal.Load(), issues.Load(), completions.Load())
			}
			pr := e.request(t, r.token)
			if pr.DeliveredAt.IsZero() || pr.Decision != "allow" || pr.ResponseState != store.ResponseRelayIssued || pr.ProvenGone() || pr.Closed() {
				t.Fatalf("partial transport fabricated execution or lost committed acknowledgement: %+v", pr)
			}
			facts, err := api.GetPermission(e.s, api.RelayView{}, api.GetPermissionParams{RequestToken: r.token})
			if err != nil || facts.Delivery != api.DeliveryDelivered {
				t.Fatalf("public caller lost durable acknowledgement: %+v %v", facts, err)
			}
			c.choose(r.token, "allow-once")
			if err := continuePermission(c, r); err != nil {
				t.Fatal(err)
			}
			if err := c.protocol.notify("session/cancel", map[string]string{"sessionId": e.binding.SessionID}); err == nil {
				t.Fatal("retired transport admitted a later frame")
			}
			if wire.calls.Load() != 1 || issues.Load() != 1 || completions.Load() != 1 {
				t.Fatalf("uncertain answer or later frame replayed: writes=%d issues=%d completions=%d", wire.calls.Load(), issues.Load(), completions.Load())
			}
		})
	}
}

func TestCursorResponseAuthorityEventsFenceParkedGuard(t *testing.T) {
	// b.gfx h4 guards: exercise actual controller retirement signals, not
	// just a completed response's timer or a fabricated authority result.
	for _, event := range []string{"native expiry", "relay settlement", "execution proof"} {
		t.Run(event, func(t *testing.T) {
			mode := "on"
			if event == "native expiry" {
				mode = "off"
			}
			e := newRequestEnv(t, mode, "synthetic-session")
			e.startTurn(t)
			wire := &observedWire{}
			c := e.controller(t, wire, io.Discard)
			clock := &requestTestClock{Clock: tmuxfix.NewClock(time.Now())}
			c.clock = clock
			r := e.admit(t, c, `"event-answer"`, "session/request_permission", cursorfix.Permission(e.binding.SessionID, "shell", "execute"))
			releaseWriter := blockProtocol(t, c.protocol)
			if mode == "off" {
				c.choose(r.token, "allow-once")
			} else {
				e.decide(t, r.token, "allow")
			}
			if err := continuePermission(c, r); err != nil {
				t.Fatal(err)
			}
			next := <-c.protocol.outgoing
			realGuard, realIssue, realDone := next.guard, next.issue, next.done
			entered, release := make(chan struct{}), make(chan struct{})
			returned := make(chan error, 1)
			var once sync.Once
			unblock := func() { once.Do(func() { close(release) }) }
			t.Cleanup(unblock)
			next.guard = func() error {
				close(entered)
				<-release
				err := realGuard()
				returned <- err
				return err
			}
			var issues, completions atomic.Int32
			next.issue = func() error { issues.Add(1); return realIssue() }
			done := make(chan error, 2)
			next.done = func(err error) { completions.Add(1); realDone(err); done <- err }
			c.protocol.outgoing <- next
			releaseWriter()
			select {
			case <-entered:
			case <-time.After(testWaitBudget(cursorProgressWatchdog)):
				t.Fatal("response guard did not park")
			}
			switch event {
			case "native expiry", "relay settlement":
				until := r.settle
				if event == "native expiry" {
					until = r.nativeUntil
				}
				// Make the captured permission wake win the simultaneous timer
				// ordering. Do not dispatch the separate response timer first.
				clock.Clock.Advance(until.Sub(clock.Now()))
				err := continuePermission(c, r)
				if (event == "native expiry" && (err == nil || err.Error() != "Cursor native request timed out")) || (event == "relay settlement" && err != nil) {
					t.Fatalf("wrong authority event result: %v", err)
				}
			case "execution proof":
				if err := c.execution(executionUpdate(e.binding.SessionID, "shell", "completed", flushShellOutput)); err != nil {
					t.Fatal(err)
				}
				if got := e.request(t, r.token); got.ProvenGoneHow != store.ProvenGoneToolRan {
					t.Fatalf("real execution proof did not commit: %+v", got)
				}
			}
			if err := requestCompletion(t, done); err == nil || !r.terminal.Load() || r.sent.Load() {
				t.Fatalf("event did not retire parked response: completion=%v terminal=%v sent=%v", err, r.terminal.Load(), r.sent.Load())
			}
			unblock()
			select {
			case err := <-returned:
				if err == nil {
					t.Fatal("late real guard retained authority")
				}
			case <-time.After(testWaitBudget(cursorProgressWatchdog)):
				t.Fatal("late real guard did not return")
			}
			if issues.Load() != 0 || completions.Load() != 1 || len(wire.bytes()) != 0 || c.protocol.writeFailed.Load() {
				t.Fatalf("event lost known-unwritten retirement: issues=%d completions=%d bytes=%q failed=%v", issues.Load(), completions.Load(), wire.bytes(), c.protocol.writeFailed.Load())
			}
			if err := c.protocol.notify("session/cancel", map[string]string{"sessionId": e.binding.SessionID}); err != nil {
				t.Fatal(err)
			}
			if err := completedWrite(t, c.protocol); err != nil {
				t.Fatal(err)
			}
			if raw := wire.bytes(); bytes.Count(raw, []byte{'\n'}) != 1 || bytes.Contains(raw, []byte("event-answer")) {
				t.Fatalf("retired response leaked beside the healthy control: %q", raw)
			}
		})
	}
}

func TestCursorFailedAdmissionHasZeroRelayBytes(t *testing.T) {
	// Serial: shared verified pane fixture sets HOME and PATH.
	for _, fault := range []string{"insert failure", "ownership changed", "store closed"} {
		t.Run(fault, func(t *testing.T) {
			e := newRequestEnv(t, "on", "synthetic-session")
			wire := &observedWire{}
			c := e.controller(t, wire, io.Discard)
			switch fault {
			case "insert failure":
				e.exec(t, `CREATE TRIGGER refuse_request BEFORE INSERT ON permission_requests BEGIN SELECT RAISE(ABORT,'synthetic admission failure'); END`)
			case "ownership changed":
				e.exec(t, `UPDATE spawns SET pane_pid=pane_pid+1`)
			case "store closed":
				e.s.Close()
			}
			err := c.admit(frame{ID: []byte(`1`), Method: "session/request_permission", Params: cursorfix.Permission(e.binding.SessionID, "shell", "execute")}, e.binding.SessionID)
			if err == nil || len(c.requests) != 0 || len(wire.bytes()) != 0 {
				t.Fatalf("failed admission answered: %v %s", err, wire.bytes())
			}
		})
	}
}

func TestCursorAcknowledgedAnswerSurvivesFiniteStoreContention(t *testing.T) {
	// Serial: b.jf1 Task3 .01 regression uses the verified HOME/PATH fixture.
	for _, tc := range []struct{ decision, loss string }{
		{"allow", "none"}, {"deny", "none"}, {"allow", "expiry"}, {"deny", "expiry"}, {"allow", "cancel"}, {"deny", "cancel"}, {"allow", "runtime death"}, {"deny", "runtime death"},
		{"allow", "launch"}, {"deny", "launch"}, {"allow", "session"}, {"deny", "session"}, {"allow", "connection"}, {"deny", "connection"},
	} {
		t.Run(tc.decision+"/"+tc.loss, func(t *testing.T) {
			decision := tc.decision
			e := newRequestEnv(t, "on", "synthetic-session")
			e.rep.cfg.Relay.TimeoutSeconds = 20
			wire := &observedWire{}
			firstByte := make(chan time.Time, 1)
			if tc.loss == "runtime death" {
				wire.first = func() error { firstByte <- time.Now(); return nil }
			}
			c := e.controller(t, wire, io.Discard)
			if tc.loss == "expiry" {
				c.protocol.authorityContext = func(deadline time.Time) (context.Context, context.CancelFunc) {
					ctx := newSignaledDeadlineContext(deadline)
					return ctx, func() { ctx.end(context.Canceled) }
				}
			}
			first := e.admit(t, c, `"first"`, "session/request_permission", cursorfix.Permission(e.binding.SessionID, "first", "execute"))
			second := e.admit(t, c, `"second"`, "session/request_permission", cursorfix.Permission(e.binding.SessionID, "second", "execute"))
			holdFor := 80 * time.Millisecond
			deadlineEstablished := time.Now()
			if tc.loss == "expiry" {
				first.timeout = time.UnixMilli(time.Now().Add(30 * time.Second).UnixMilli())
				first.settle = first.timeout
				e.exec(t, `UPDATE permission_requests SET settled_at=? WHERE request_token=?`, first.settle.UnixMilli(), first.token)
				holdFor = 0
			}
			releaseWriter := blockProtocol(t, c.protocol)
			e.decide(t, first.token, decision)
			if err := continuePermission(c, first); err != nil {
				t.Fatal(err)
			}
			ackComplete := time.Now()
			if e.request(t, first.token).DeliveredAt.IsZero() {
				t.Fatal("first answer lacks durable acknowledgement")
			}

			// Observe the actual product guard, without replacing its authority lookup.
			next := <-c.protocol.outgoing
			originalGuard, originalDone := next.guard, next.done
			var expiry *signaledDeadlineContext
			if tc.loss == "expiry" {
				expiry = next.authority.ctx.(*signaledDeadlineContext)
				if !next.deadline.Equal(first.settle) {
					t.Fatal("expiry fixture lost the original settlement cap")
				}
			}
			guardErrors := make(chan error, 2)
			entered, releaseStore := make(chan struct{}), make(chan struct{})
			type guardObservation struct {
				entry, exit, deadline time.Time
				err                   error
				holderReleased        bool
			}
			guardEntered := make(chan time.Time, 1)
			guardReturned := make(chan guardObservation, 1)
			var guardCalls atomic.Int32
			type writeObservation struct {
				at  time.Time
				err error
			}
			finished := make(chan writeObservation, 1)
			next.guard = func() error {
				firstCall := guardCalls.Add(1) == 1
				observation := guardObservation{entry: time.Now(), deadline: next.deadline}
				if firstCall {
					guardEntered <- observation.entry
				}
				err := originalGuard()
				if firstCall {
					observation.exit, observation.err = time.Now(), err
					select {
					case <-releaseStore:
						observation.holderReleased = true
					default:
					}
					guardReturned <- observation
				}
				select {
				case guardErrors <- err:
				default:
				}
				return err
			}
			next.done = func(err error) {
				observation := writeObservation{at: time.Now(), err: err}
				originalDone(err)
				finished <- observation
			}
			c.protocol.outgoing <- next

			var once sync.Once
			unhold := func() { once.Do(func() { close(releaseStore) }) }
			t.Cleanup(unhold)
			holderDone := make(chan error, 1)
			go func() {
				mutation := map[string]string{
					"launch":     `UPDATE spawns SET launch_token='2222222222222222'`,
					"session":    `UPDATE spawns SET session_id='replacement'`,
					"connection": `UPDATE cursor_runtimes SET bound_connection_id='replacement'`,
				}[tc.loss]
				if mutation != "" {
					// The independent SQLite writer commits replacement only after
					// the real answer guard has begun waiting on BEGIN IMMEDIATE.
					db, err := sql.Open("sqlite", e.path)
					if err != nil {
						holderDone <- err
						return
					}
					defer db.Close()
					conn, err := db.Conn(context.Background())
					if err != nil {
						holderDone <- err
						return
					}
					defer conn.Close()
					if _, err = conn.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil {
						holderDone <- err
						return
					}
					defer conn.ExecContext(context.Background(), "ROLLBACK")
					close(entered)
					<-releaseStore
					if _, err = conn.ExecContext(context.Background(), mutation); err == nil {
						_, err = conn.ExecContext(context.Background(), "COMMIT")
					}
					holderDone <- err
					return
				}
				holderDone <- e.s.CheckCursorAnswer(e.binding, first.token, true, first.timeout, func(row store.Spawn) error {
					if err := c.check(row); err != nil {
						return err
					}
					close(entered)
					<-releaseStore
					return nil
				})
			}()
			select {
			case <-entered:
			case err := <-holderDone:
				t.Fatalf("real store holder failed: %v", err)
			case <-time.After(testWaitBudget(cursorProgressWatchdog)):
				t.Fatal("store holder did not enter")
			}
			holderEntered := time.Now()
			remaining := time.Until(next.deadline)
			started := time.Now()
			releaseWriter()
			var guardEntry time.Time
			select {
			case guardEntry = <-guardEntered:
			case <-time.After(testWaitBudget(cursorProgressWatchdog)):
				t.Fatalf("guard entry watchdog: holder=%s deadline=%s", holderEntered, next.deadline)
			}
			if guardEntry.Before(holderEntered) || !guardEntry.Before(next.deadline) {
				t.Fatal("guard missed held-store live-deadline boundary")
			}
			if tc.loss != "runtime death" && tc.loss != "cancel" && tc.loss != "expiry" {
				timer := time.AfterFunc(holdFor, unhold)
				defer timer.Stop()
			}
			if tc.loss == "cancel" {
				// b.dcj: cancel on the controller's owning goroutine at the same 40 ms loss point.
				cancelTimer := time.NewTimer(time.Until(guardEntry.Add(40 * time.Millisecond)))
				defer cancelTimer.Stop()
				<-cancelTimer.C
				select {
				case <-releaseStore:
					t.Fatal("store holder released before cancellation")
				default:
				}
				c.cancel()
				unhold()
			}
			if tc.loss == "runtime death" {
				if guardEntry.Before(holderEntered) || !guardEntry.Before(next.deadline) {
					t.Fatalf("runtime-death guard missed held-store precondition: holder=%s guardEntry=%s deadline=%s", holderEntered, guardEntry, next.deadline)
				}
				// Keep the original 40 ms loss point, but release contention only after real death.
				deathTimer := time.NewTimer(time.Until(guardEntry.Add(40 * time.Millisecond)))
				defer deathTimer.Stop()
				<-deathTimer.C
				deathRequested := time.Now()
				if err := e.process.terminate(); err != nil {
					t.Fatalf("runtime retirement: %v (guardEntry=%s requested=%s deadline=%s)", err, guardEntry, deathRequested, next.deadline)
				}
				if _, err := os.Stat(fmt.Sprintf("/proc/%d/stat", e.process.pid)); !os.IsNotExist(err) {
					t.Fatalf("terminated runtime pid=%d start=%s not independently confirmed gone: %v", e.process.pid, e.process.start, err)
				}
				deathConfirmed := time.Now()
				if !deathConfirmed.Before(next.deadline) {
					t.Fatalf("runtime death missed original frame deadline: guardEntry=%s requested=%s confirmed=%s deadline=%s", guardEntry, deathRequested, deathConfirmed, next.deadline)
				}
				holderReleased := time.Now()
				unhold()
				t.Logf("runtime death pid=%d start=%s holder=%s guardEntry=%s requested=%s confirmed=%s holderReleased=%s deadline=%s", e.process.pid, e.process.start, holderEntered, guardEntry, deathRequested, deathConfirmed, holderReleased, next.deadline)
				var observation guardObservation
				select {
				case observation = <-guardReturned:
				case <-time.After(testWaitBudget(cursorProgressWatchdog)):
					t.Fatalf("runtime-death guard did not return: guardEntry=%s confirmed=%s holderReleased=%s deadline=%s", guardEntry, deathConfirmed, holderReleased, next.deadline)
				}
				t.Logf("runtime-death guardExit=%s holderReleased=%v guardErr=%v", observation.exit, observation.holderReleased, observation.err)
				if observation.exit.Before(deathConfirmed) || observation.exit.Before(holderReleased) || !observation.holderReleased {
					t.Errorf("runtime-death guard returned before confirmed death and holder release: guardExit=%s confirmed=%s holderReleased=%s observedRelease=%v err=%v", observation.exit, deathConfirmed, holderReleased, observation.holderReleased, observation.err)
				}
			}
			if tc.loss == "expiry" {
				select {
				case <-expiry.storeEntered:
				case <-time.After(testWaitBudget(cursorProgressWatchdog)):
					t.Fatal("original guard did not enter Store before expiry")
				}
				expiredAt := time.Now()
				if !expiredAt.Before(next.deadline) {
					t.Fatal("setup reached the real frame cutoff before injected expiry")
				}
				expiry.end(context.DeadlineExceeded)
				var observation guardObservation
				select {
				case observation = <-guardReturned:
				case <-time.After(testWaitBudget(cursorProgressWatchdog)):
					t.Fatalf("expiry guard did not return: established=%s ack=%s holder=%s guardEntry=%s deadline=%s", deadlineEstablished, ackComplete, holderEntered, guardEntry, next.deadline)
				}
				t.Logf("expiry established=%s ack=%s holder=%s guardEntry=%s deadline=%s expiredAt=%s guardExit=%s holderReleased=%v guardErr=%v", deadlineEstablished, ackComplete, holderEntered, observation.entry, observation.deadline, expiredAt, observation.exit, observation.holderReleased, observation.err)
				if !observation.entry.Before(observation.deadline) {
					t.Errorf("fixture precondition failed: expiry guard entered after fixed deadline: entry=%s deadline=%s", observation.entry, observation.deadline)
				}
				if observation.holderReleased || observation.entry.Before(holderEntered) {
					t.Error("expiry holder did not remain held throughout the first guard")
				}
				if observation.exit.Before(expiredAt) || !errors.Is(observation.err, store.ErrStoreBusy) || !errors.Is(observation.err, context.DeadlineExceeded) {
					t.Errorf("expiry guard did not exhaust its fixed deadline under contention: entry=%s deadline=%s exit=%s err=%v", observation.entry, observation.deadline, observation.exit, observation.err)
				}
				unhold()
			}
			var writeResult writeObservation
			select {
			case writeResult = <-finished:
			case <-time.After(testWaitBudget(cursorProgressWatchdog)):
				t.Fatal("answer did not finish within existing frame budget")
			}
			writeErr := writeResult.err
			elapsed := time.Since(started)
			frameComplete := time.Now()
			if tc.loss == "runtime death" {
				frameComplete = writeResult.at
				elapsed = frameComplete.Sub(started)
				select {
				case at := <-firstByte:
					t.Logf("runtime-death firstByte=%s frameComplete=%s", at, frameComplete)
				default:
					t.Logf("runtime-death firstByte=none frameComplete=%s", frameComplete)
				}
			}
			select {
			case err := <-holderDone:
				if err != nil && tc.loss != "expiry" {
					t.Fatalf("holder lost real authority: %v", err)
				}
			case <-time.After(testWaitBudget(cursorProgressWatchdog)):
				t.Fatal("store holder completion watchdog expired")
			}
			unhold()
			var guardErr error
			select {
			case guardErr = <-guardErrors:
			case <-time.After(testWaitBudget(cursorProgressWatchdog)):
				t.Fatal("actual guard result did not arrive")
			}
			firstBytes := wire.bytes()
			pr := e.request(t, first.token)
			t.Logf("first guard=%v storeBusy=%v completion=%v elapsed=%s finiteHold=%s remainingFrame=%s remainingApproval=%s durableAck=%v firstBytes=%q", guardErr, errors.Is(guardErr, store.ErrStoreBusy), writeErr, elapsed, holdFor, remaining, time.Until(first.timeout), !pr.DeliveredAt.IsZero(), firstBytes)
			if tc.loss == "expiry" {
				t.Logf("expiry frameComplete=%s", frameComplete)
			}
			if pr.DeliveredAt.IsZero() || pr.ProvenGone() || pr.Closed() {
				t.Fatal("contention changed durable ack/proof")
			}
			if tc.loss != "none" {
				if tc.loss != "expiry" && elapsed < 40*time.Millisecond {
					t.Errorf("%s refused before the bounded acquisition wait: %s", tc.loss, elapsed)
				}
				if writeErr == nil {
					t.Errorf("%s lost authority but writer succeeded", tc.loss)
				}
				if tc.loss != "expiry" && errors.Is(guardErr, store.ErrStoreBusy) {
					t.Errorf("%s passed through fail-fast contention instead of rechecking authority", tc.loss)
				}
				if len(firstBytes) != 0 {
					t.Errorf("%s during store contention emitted bytes: %s", tc.loss, firstBytes)
				}
				if err := continuePermission(c, first); err != nil {
					t.Fatal(err)
				}
				if len(wire.bytes()) != 0 {
					t.Fatal("retired response replayed")
				}
				return
			}
			if writeErr != nil || bytes.Count(firstBytes, []byte(`"id":"first"`)) != 1 {
				t.Errorf("valid acknowledged %s answer lost under finite same-Store contention: guard=%v completion=%v bytes=%q", decision, guardErr, writeErr, firstBytes)
			}
			e.decide(t, second.token, decision)
			if err := continuePermission(c, second); err != nil {
				t.Fatal(err)
			}
			waitRequestTerminalOrSent := time.After(testWaitBudget(cursorProgressWatchdog))
			for !second.sent.Load() && !second.terminal.Load() {
				select {
				case <-waitRequestTerminalOrSent:
					if !second.sent.Load() && !second.terminal.Load() {
						t.Fatal("independent second answer did not finish")
					}
				default:
					time.Sleep(time.Millisecond)
				}
			}
			if bytes.Count(wire.bytes(), []byte(`"id":"second"`)) != 1 {
				t.Fatalf("independent later answer lost: %s", wire.bytes())
			}
			t.Logf("later independently acknowledged response=%s", wire.bytes())
		})
	}
}

func TestProtocolGuardFailureOnlyInitialFailurePreservesLaterAnswer(t *testing.T) {
	// b.jf1 Task3 .01: a later answer distinguishes request refusal from failed transport.
	for _, option := range []string{"allow-once", "reject-once"} {
		for _, failAt := range []int32{1, 2} {
			t.Run(fmt.Sprintf("%s/guard%d", option, failAt), func(t *testing.T) {
				wire := &observedWire{}
				p := newProtocol(wire, bytes.NewReader(nil))
				defer p.close()
				entered, release := make(chan struct{}), make(chan struct{})
				var once sync.Once
				unblock := func() { once.Do(func() { close(release) }) }
				defer unblock()
				var calls atomic.Int32
				firstDone, laterDone := make(chan error, 1), make(chan error, 1)
				guard := func() error {
					if calls.Add(1) == failAt {
						close(entered)
						<-release
						return fmt.Errorf("independent authority refused")
					}
					return nil
				}
				if err := p.sendGuarded(map[string]string{"id": "first", "optionId": option}, time.Now().Add(testWaitBudget(cursorProgressWatchdog)), guard, func(err error) { firstDone <- err }); err != nil {
					t.Fatal(err)
				}
				select {
				case <-entered:
				case <-time.After(testWaitBudget(cursorProgressWatchdog)):
					t.Fatal("guard not reached")
				}
				if err := p.sendGuarded(map[string]string{"id": "later", "optionId": option}, time.Now().Add(testWaitBudget(cursorProgressWatchdog)), nil, func(err error) { laterDone <- err }); err != nil {
					t.Fatal(err)
				}
				unblock()
				select {
				case err := <-firstDone:
					if err == nil {
						t.Fatal("failed guard succeeded")
					}
				case <-time.After(testWaitBudget(cursorProgressWatchdog)):
					t.Fatal("first completion missing")
				}
				select {
				case err := <-laterDone:
					if (err == nil) != (failAt == 1) {
						t.Fatalf("later completion after guard%d: %v", failAt, err)
					}
				case <-time.After(testWaitBudget(cursorProgressWatchdog)):
					t.Fatal("later completion missing")
				}
				if bytes.Contains(wire.bytes(), []byte(`"first"`)) || bytes.Contains(wire.bytes(), []byte(`"later"`)) != (failAt == 1) {
					t.Fatalf("guard%d wire=%s", failAt, wire.bytes())
				}
			})
		}
	}
}

// The actual SQLite issue succeeds; only the result delivered to the emitting
// consumer is lost. Driver-level COMMIT uncertainty is paired store coverage.
func TestCursorCommittedIssueLostResultDoesNotEmit(t *testing.T) {
	for _, relay := range []bool{true, false} {
		t.Run(fmt.Sprintf("relay=%v", relay), func(t *testing.T) {
			mode := "off"
			origin, issued := store.DecisionOriginPane, store.ResponseNativeIssued
			if relay {
				mode, origin, issued = "on", store.DecisionOriginCaller, store.ResponseRelayIssued
			}
			e := newRequestEnv(t, mode, "synthetic-session")
			wire := &observedWire{}
			c := e.controller(t, wire, io.Discard)
			r := e.admit(t, c, `"lost-result"`, "session/request_permission", cursorfix.Permission(e.binding.SessionID, "lost-result", "execute"))
			release := blockProtocol(t, c.protocol)
			if relay {
				e.decide(t, r.token, "allow")
			} else {
				c.choose(r.token, "allow-once")
			}
			if err := continuePermission(c, r); err != nil {
				t.Fatal(err)
			}
			lost := errors.New("injected committed issue result loss")
			var commits atomic.Int32
			done := observeQueuedRequest(t, c.protocol, func(issue func() error) func() error {
				return func() error {
					if err := issue(); err != nil {
						return err
					}
					other, err := store.Open(e.path)
					if err != nil {
						return err
					}
					defer other.Close()
					pr, err := other.GetPermissionRequest(e.binding.InstanceID, r.token)
					if err != nil {
						return err
					}
					if pr.DecisionOrigin != origin || pr.ResponseState != issued || pr.DeliveredAt.IsZero() == relay || pr.ProvenGone() {
						return fmt.Errorf("issue did not commit expected authority: %+v", pr)
					}
					commits.Add(1)
					return lost
				}
			})
			release()
			// The transport intentionally hides the underlying cause and reports
			// uncertain delivery. The commit counter below proves our lost-result
			// boundary, rather than an unrelated earlier failure, was reached.
			if err := requestCompletion(t, done); err == nil || err.Error() != "ACP transport write failed; delivery is uncertain" || !c.protocol.writeFailed.Load() || !r.terminal.Load() {
				t.Fatalf("completion=%v failed=%v terminal=%v", err, c.protocol.writeFailed.Load(), r.terminal.Load())
			}
			if commits.Load() != 1 || len(wire.bytes()) != 0 {
				t.Fatalf("commits=%d output=%q", commits.Load(), wire.bytes())
			}
			other, err := store.Open(e.path)
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			if err := other.IssueCursorAnswer(e.binding, r.token, relay, r.nativeUntil, c.check); err == nil {
				t.Fatal("reopened issue replayed")
			}
			if ok, err := other.ClaimCursorPaneAnswer(e.binding, r.token, "allow", r.nativeUntil, 0, c.check); err == nil && ok {
				t.Fatal("reopened claim replayed")
			}
			c.choose(r.token, "allow-once")
			if err := continuePermission(c, r); err != nil {
				t.Fatal(err)
			}
			if len(wire.bytes()) != 0 || commits.Load() != 1 {
				t.Fatal("late callback replayed uncertain issue")
			}
			pr := e.request(t, r.token)
			if pr.DecisionOrigin != origin || pr.ResponseState != issued || pr.DeliveredAt.IsZero() == relay || pr.ProvenGone() {
				t.Fatalf("uncertainty changed durable state: %+v", pr)
			}
		})
	}
}

func TestCursorKeyedPermissionWakeCannotDiscoverAnotherJob(t *testing.T) {
	// Serial: shared verified pane fixture sets HOME and PATH.
	e := newRequestEnv(t, "on", "synthetic-session")
	wire := &observedWire{}
	c := e.controller(t, wire, io.Discard)
	first := e.admit(t, c, `1`, "session/request_permission", cursorfix.Permission(e.binding.SessionID, "first", "execute"))
	second := e.admit(t, c, `2`, "session/request_permission", cursorfix.Permission(e.binding.SessionID, "second", "execute"))
	e.decide(t, second.token, "deny")
	before := e.request(t, second.token)
	wake := permissionWakeFor(first)
	for _, bad := range []string{"store", "token", "launch", "life", "connection", "session", "generation", "sequence", "deadline", "generic"} {
		t.Run(bad, func(t *testing.T) {
			w := wake
			switch bad {
			case "store":
				w.storeID += "other"
			case "token":
				w.token = "not-admitted"
			case "launch":
				w.binding.Token += "other"
			case "life":
				w.binding.Life++
			case "connection":
				w.binding.Connection += "other"
			case "session":
				w.binding.SessionID += "other"
			case "generation":
				w.generation++
			case "sequence":
				w.sequence++
			case "deadline":
				w.deadline = w.deadline.Add(time.Second)
			case "generic":
				w = requestWake{}
			}
			if progressed, err := c.continueRequest(w); err != nil || progressed {
				t.Fatalf("invalid wake progressed=%v error=%v", progressed, err)
			}
			if e.request(t, second.token) != before || len(wire.bytes()) != 0 || second.queued {
				t.Fatal("invalid wake discovered another decision")
			}
		})
	}
	// A valid first job can reread only itself while the second has deliverable work.
	if err := continuePermission(c, first); err != nil {
		t.Fatal(err)
	}
	if e.request(t, second.token) != before || second.queued || len(wire.bytes()) != 0 {
		t.Fatal("first job scanned another request")
	}
	if progressed, err := c.continueRequest(wake); err != nil || progressed {
		t.Fatalf("duplicate wake progressed=%v error=%v", progressed, err)
	}
	if err := continuePermission(c, second); err != nil {
		t.Fatal(err)
	}
	if err := completedWrite(t, c.protocol); err != nil {
		t.Fatal(err)
	}
	if got := wire.bytes(); bytes.Count(got, []byte{'\n'}) != 1 || !bytes.Contains(got, []byte(`"id":2`)) || !bytes.Contains(got, []byte(`"optionId":"reject-once"`)) {
		t.Fatalf("positive own-token response: %s", got)
	}
	if r := e.request(t, first.token); r.Decision != "" || r.ResponseState != "" {
		t.Fatalf("second touched first: %+v", r)
	}
	// Retiring the connection also retires its original timer, even with a live provider.
	late := permissionWakeFor(first)
	c.close()
	if progressed, err := c.continueRequest(late); err != nil || progressed {
		t.Fatalf("retired wake progressed=%v error=%v", progressed, err)
	}
	if len(wire.bytes()) == 0 {
		t.Fatal("negative controls used a disconnected worker")
	}
}

func TestCursorReplacementControllerDoesNotDiscoverDurableWork(t *testing.T) {
	// Serial: shared verified pane fixture sets HOME and PATH.
	e := newRequestEnv(t, "on", "synthetic-session")
	wire := &observedWire{}
	old := e.controller(t, wire, io.Discard)
	r := e.admit(t, old, `1`, "session/request_permission", cursorfix.Permission(e.binding.SessionID, "old", "execute"))
	e.decide(t, r.token, "allow")
	wake := permissionWakeFor(r)
	before := e.request(t, r.token)
	old.close()
	replacement := e.controller(t, wire, io.Discard)
	clock := &requestTestClock{Clock: tmuxfix.NewClock(time.Now().Add(-24 * time.Hour))}
	replacement.clock = clock
	var statements, reads atomic.Int64
	observeRequestSQLite(t, e.s, sqliteobserve.Hooks{Before: func(_ context.Context, q string) error {
		statements.Add(1)
		if strings.HasPrefix(strings.TrimSpace(q), "SELECT") && (strings.Contains(q, "permission_requests") || strings.Contains(q, "cursor_proofs") || strings.Contains(q, "cursor_inputs")) {
			reads.Add(1)
		}
		return nil
	}})
	for _, w := range []requestWake{wake, {}, {kind: permissionWait, deadline: time.Now().Add(24 * time.Hour)}} {
		if progressed, err := replacement.continueRequest(w); err != nil || progressed {
			t.Fatalf("replacement discovered history: %v %v", progressed, err)
		}
	}
	if len(replacement.requests) != 0 || replacement.open() || len(wire.bytes()) != 0 || e.request(t, r.token) != before {
		t.Fatal("replacement reconstructed a response job")
	}
	assertIdle := func(duration time.Duration) {
		t.Helper()
		beforeSQL, beforeReads := statements.Load(), reads.Load()
		scheduled, active := clock.counts()
		if active != 0 {
			t.Fatalf("idle controller retained %d timers", active)
		}
		clock.advance(duration)
		afterScheduled, afterActive := clock.counts()
		if statements.Load() != beforeSQL || reads.Load() != beforeReads || afterScheduled != scheduled || afterActive != 0 || len(replacement.events) != 0 {
			t.Fatalf("idle time discovered work: SQL %d->%d reads %d->%d timers %d->%d active=%d events=%d", beforeSQL, statements.Load(), beforeReads, reads.Load(), scheduled, afterScheduled, afterActive, len(replacement.events))
		}
	}
	assertIdle(24 * time.Hour)
	// A new provider event is the positive control for the same still-live binding.
	fresh := e.admit(t, replacement, `2`, "session/request_permission", cursorfix.Permission(e.binding.SessionID, "fresh", "execute"))
	e.decide(t, fresh.token, "deny")
	beforeReads := reads.Load()
	clock.advance(0)
	wake = nextRequestWake(t, replacement)
	if wake.token != fresh.token || wake.kind != permissionWait {
		t.Fatalf("wrong scheduled job: %+v", wake)
	}
	if _, err := replacement.continueRequest(wake); err != nil {
		t.Fatal(err)
	}
	if err := completedWrite(t, replacement.protocol); err != nil {
		t.Fatal(err)
	}
	select {
	case completion := <-replacement.events:
		if completion.kind != responseCompleted || completion.token != fresh.token {
			t.Fatalf("wrong completion: %+v", completion)
		}
		if progressed, err := replacement.continueRequest(completion); err != nil || !progressed {
			t.Fatalf("completion: %v %v", progressed, err)
		}
	case <-time.After(time.Second):
		t.Fatal("response completion was not delivered")
	}
	if reads.Load() == beforeReads {
		t.Fatal("live scheduled permission performed no native request read")
	}
	// A separately captured proof retains its own finite retry; idle time never
	// creates this job. Exercise the timer and real busy/released writer boundary.
	release := apitest.HoldWriteLock(t, e.path, time.Minute)
	if err := replacement.execution(executionUpdate(e.binding.SessionID, "fresh", "completed", flushShellOutput)); err != nil {
		t.Fatal(err)
	}
	if fresh.proof == nil {
		t.Fatal("proof was not retained under the writer lock")
	}
	proofID := fresh.proof.event.ID
	clock.advance(proofRetry)
	proofWake := nextRequestWake(t, replacement)
	if proofWake.kind != proofWait || proofWake.proofID != proofID {
		t.Fatalf("wrong scheduled proof: %+v", proofWake)
	}
	if _, err := replacement.continueRequest(proofWake); err != nil {
		t.Fatal(err)
	}
	if fresh.proof == nil {
		t.Fatal("busy proof completed before the writer released")
	}
	release()
	clock.advance(proofRetry)
	proofWake = nextRequestWake(t, replacement)
	if progressed, err := replacement.continueRequest(proofWake); err != nil || !progressed || fresh.proof != nil {
		t.Fatalf("live proof retry: %v %v %+v", progressed, err, fresh.proof)
	}
	frozen := append([]byte(nil), wire.bytes()...)
	assertIdle(48 * time.Hour)
	if !bytes.Equal(wire.bytes(), frozen) {
		t.Fatal("idle completion emitted additional bytes")
	}
	if bytes.Contains(wire.bytes(), []byte(`"id":1`)) || !bytes.Contains(wire.bytes(), []byte(`"id":2`)) || e.request(t, r.token) != before {
		t.Fatalf("new job adopted old work: %s", wire.bytes())
	}
}
