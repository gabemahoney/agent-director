package store

// relay_close_test.go — the close of a row's relay requests (b.146 rule 12,
// closed_at; closeOrphanedRequests) by each write that runs it: find-missing's
// mark, its move of a Codex row holding an end report to ended, the terminal
// SessionEnd's move to ended and, as a backstop for a row
// an earlier release ended, resume's move to pending. Each closes every
// request that still awaits an answer, denying an undecided one and keeping a
// recorded verdict, with its own write or not at all; once the row is resumed
// a closed request holds nothing: the move to working, the idle-prompt
// Notification, the check_permission repair and the cap eviction all go
// ahead. Seeds: relay_writes_test.go's relay row.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// Tokens of the requests a close test records beside tokenA to tokenC.
const (
	tokenD = "dddddddd-dddd-4ddd-addd-dddddddddddd"
	tokenE = "eeeeeeee-eeee-4eee-aeee-eeeeeeeeeeee"
)

// mustRequest reads relayID's request token.
func mustRequest(t *testing.T, s *Store, token string) PermissionRow {
	t.Helper()
	pr, err := s.GetPermissionRequest(relayID, token)
	if err != nil {
		t.Fatalf("GetPermissionRequest(%s): %v", token, err)
	}
	return pr
}

// endRelayRow is the terminal SessionEnd of relayID's own agent; it must apply.
func endRelayRow(t *testing.T, s *Store) {
	t.Helper()
	if err := agentHook(s, relayID, StateEnded, false, "SessionEnd"); err != nil {
		t.Fatalf("SessionEnd: %v", err)
	}
}

// endRelayRowUnclosed ends relayID as a release before the ended close did:
// state ended with its ended_at, its requests left as they were.
func endRelayRowUnclosed(t *testing.T, path string) {
	t.Helper()
	withRaw(t, path, func(db *sql.DB) {
		mustExec(t, db, `UPDATE spawns SET state = 'ended', ended_at = CURRENT_TIMESTAMP WHERE instance_id = ?`, relayID)
	})
}

// moveRelayRow is resume's move of relayID to pending as it reads now; it must apply.
func moveRelayRow(t *testing.T, s *Store) {
	t.Helper()
	trailMove(t, s, mustGetSpawn(t, s, relayID))
}

// codexEndReportedAt is the end report moveCodexRow gives relayID (Unix ms).
const codexEndReportedAt int64 = 1790000123456

// makeRelayRowCodex makes relayID a Codex row, optionally holding an end report,
// as the row's own SessionEnd leaves it; its version and requests are kept.
func makeRelayRowCodex(t *testing.T, s *Store, endReported bool) {
	t.Helper()
	var report any
	if endReported {
		report = codexEndReportedAt
	}
	if _, err := s.db.Exec(`UPDATE spawns SET agent = ?, end_reported_at = ? WHERE instance_id = ?`, AgentCodex, report, relayID); err != nil {
		t.Fatalf("make %s a Codex row: %v", relayID, err)
	}
	// This fixture changes the historical provider, not a real resume.
	mustExec(t, s.db, `UPDATE busy_conversations SET provider='codex' WHERE instance_id=?`, relayID)
	mustExec(t, s.db, `UPDATE busy_send_launches SET provider='codex' WHERE instance_id=?`, relayID)

}

// endRelayRowCodex is find-missing's move to ended of relayID as a Codex row
// holding an end report; it must apply.
func endRelayRowCodex(t *testing.T, s *Store) {
	t.Helper()
	makeRelayRowCodex(t, s, true)
	if _, res, err := s.MarkEndedIfSameLife(relayID, mustGetSpawn(t, s, relayID).Snapshot); err != nil || res != CondApplied {
		t.Fatalf("MarkEndedIfSameLife = %v, %v; want CondApplied", res, err)
	}
}

// markRelayRowCodex is find-missing's mark of relayID as a Codex row with no end report.
func markRelayRowCodex(t *testing.T, s *Store) {
	t.Helper()
	makeRelayRowCodex(t, s, false)
	markRelayRow(t, s)
}

// closer is one write that closes relayID's requests still awaiting an
// answer, with what it writes and emits.
type closer struct {
	name       string
	unclosed   bool // an earlier release ended the row first, closing nothing
	close      func(t *testing.T, s *Store)
	reason     string // the deny's decision_reason
	writer     string // the deny's writer_process
	tick       bool   // a permission_orphan_closeout tick follows each closed request
	transition bool   // the row's ad.spawn.state_transition to ended follows the denies
	state      string // the row's state after the close
}

// closers are the writes that run the close.
var closers = []closer{
	{name: "find-missing's mark", close: markRelayRow, reason: DecisionReasonFindMissing, writer: WriterProcessFindMissing,
		tick: true, state: StateMissing},
	{name: "find-missing's mark of a Codex row with no end report", close: markRelayRowCodex, reason: DecisionReasonFindMissing,
		writer: WriterProcessFindMissing, tick: true, state: StateMissing},
	{name: "find-missing's move of a Codex row with an end report", close: endRelayRowCodex, reason: DecisionReasonEnded,
		writer: WriterProcessFindMissing, tick: true, state: StateEnded},
	{name: "the terminal SessionEnd", close: endRelayRow, reason: DecisionReasonEnded, writer: WriterProcessHook,
		transition: true, state: StateEnded},
	{name: "resume's move of a row an earlier release ended", unclosed: true, close: moveRelayRow, reason: DecisionReasonEnded,
		writer: WriterProcessResume, state: StatePending},
}

// closeTokens are the requests seedCloseRequests records, in request-id order.
var closeTokens = []string{tokenA, tokenB, tokenC, tokenD, tokenE}

// decideB records decide's deny (reason operator) on relayID's request B, not acked.
func decideB(t *testing.T, s *Store) {
	t.Helper()
	if ok, err := s.DecideRelayRequest(relayID, tokenB, "deny", DecisionReasonOperator, WriterProcessDecide, time.Time{}, DefaultLockWait); err != nil || !ok {
		t.Fatalf("decide B = %v, %v", ok, err)
	}
}

// seedCloseRequests records on relayID (left in check_permission): A
// undecided, B decided and not acked, C acked, and two from before v7, D
// decided and E undecided.
func seedCloseRequests(t *testing.T, s *Store) {
	t.Helper()
	insertRelay(t, s, relayReq(tokenA))
	insertRelay(t, s, relayReq(tokenB))
	decideB(t, s)
	insertRelay(t, s, relayReq(tokenC))
	if ok, err := s.DecideRelayRequest(relayID, tokenC, "allow", "", WriterProcessDecide, time.Time{}, DefaultLockWait); err != nil || !ok {
		t.Fatalf("decide C = %v, %v", ok, err)
	}
	if _, _, ok, err := s.AckRelayDecision(relayID, tokenC, time.Now(), DefaultLockWait, nil); err != nil || !ok {
		t.Fatalf("ack C = %v, %v", ok, err)
	}
	for _, tok := range []string{tokenD, tokenE} {
		if err := agentPermissionRequest(s, relayID, tok, "Bash", `{}`, 0, ""); err != nil {
			t.Fatalf("insert %s: %v", tok, err)
		}
	}
	if ok, err := s.DecidePermissionRequest(relayID, tokenD, "allow", "", WriterProcessDecide); err != nil || !ok {
		t.Fatalf("decide D = %v, %v", ok, err)
	}
}

// TestCloseClosesRelayRequests (b.146 rule 12; SR-A-2.5; b.59i, b.6qr): each
// close closes, with one closed_at, every request of its row that still awaits
// an answer and every unacked pre-v7 verdict: an undecided one is denied with the
// close's reason, a verdict its relay hook has not acked keeps its decision,
// reason and decided_at, including a decided one from before v7 (b.w21);
// an acked request is left as it was, and the row's version advances by one. The same
// close proves every request of the row gone (b.146 step 2c), closed now or
// before, agent_gone at the close's instant, except C, whose tool ran before:
// it keeps that proof. Another row's open request is left as it was,
// unproven. After the
// commit, in request-id order, each denied request gets one
// ad.row_mutation.committed with the close's writer, the mark's ticks follow
// each closed request, and the SessionEnd's state transition comes last; a
// request only closed gets no row mutation.
func TestCloseClosesRelayRequests(t *testing.T) {
	for _, c := range closers {
		t.Run(c.name, func(t *testing.T) {
			s, path := newRelayRow(t, "on", StateWorking)
			seedCloseRequests(t, s)
			addOtherRelayRow(t, s)
			insertOther(t, s, mainReq(tokenA), 0)
			other := otherRequest(t, s, tokenA)
			if n, err := s.ProveRequestsGone(relayID, agentGate("PostToolUse", ""),
				RequestProof{How: ProvenGoneToolRan, ToolUseID: "toolu_" + tokenC[:8], At: proofAt}); err != nil || n != 1 {
				t.Fatalf("C's tool ran = %d, %v; want C proven", n, err)
			}
			if c.unclosed {
				endRelayRowUnclosed(t, path)
			}
			before := map[string]PermissionRow{}
			for _, tok := range closeTokens {
				before[tok] = mustRequest(t, s, tok)
			}
			version := mustGetSpawn(t, s, relayID).RowVersion
			mark := TrailMark(t)
			from := time.Now().Truncate(time.Millisecond)

			c.close(t, s)

			to := time.Now()
			if sp := mustGetSpawn(t, s, relayID); sp.State != c.state || sp.RowVersion != version+1 {
				t.Errorf("row = %q at version %d; want %q at %d", sp.State, sp.RowVersion, c.state, version+1)
			}
			closedAt := mustRequest(t, s, tokenA).ClosedAt
			if closedAt.Before(from) || closedAt.After(to) {
				t.Errorf("closed_at = %v; want the close's time, in [%v, %v]", closedAt, from, to)
			}
			for tok, want := range map[string]struct {
				closed           bool
				decision, reason string
			}{
				tokenA: {true, "deny", c.reason},
				tokenB: {true, "deny", DecisionReasonOperator},
				tokenC: {false, "allow", ""},
				tokenD: {true, "allow", ""},
				tokenE: {true, "deny", c.reason},
			} {
				got, was := mustRequest(t, s, tok), before[tok]
				if got.Decision != want.decision || got.DecisionReason != want.reason || got.Closed() != want.closed ||
					want.closed && !got.ClosedAt.Equal(closedAt) {
					t.Errorf("%s = decision %q (%q), closed_at %v; want %q (%q), closed %v at the close's one instant %v",
						tok, got.Decision, got.DecisionReason, got.ClosedAt, want.decision, want.reason, want.closed, closedAt)
				}
				if was.Decision != "" && !got.DecidedAt.Equal(was.DecidedAt) || !got.DeliveredAt.Equal(was.DeliveredAt) {
					t.Errorf("%s: decided_at %v -> %v, delivered_at %v -> %v; want a recorded verdict's kept, no ack written",
						tok, was.DecidedAt, got.DecidedAt, was.DeliveredAt, got.DeliveredAt)
				}
				wantHow, wantAt := ProvenGoneAgentGone, closedAt
				if tok == tokenC {
					wantHow, wantAt = ProvenGoneToolRan, proofAt
				}
				if got.ProvenGoneHow != wantHow || !got.ProvenGoneAt.Equal(wantAt) {
					t.Errorf("%s = proven_gone_how %q at %v; want %q at %v", tok, got.ProvenGoneHow, got.ProvenGoneAt, wantHow, wantAt)
				}
				unproven := got
				unproven.ProvenGoneAt, unproven.ProvenGoneHow = was.ProvenGoneAt, was.ProvenGoneHow
				if !want.closed && !reflect.DeepEqual(unproven, was) {
					t.Errorf("%s changed beyond its proof:\n before %+v\n after  %+v", tok, was, got)
				}
			}
			if got := openTokens(t, s, relayID); len(got) != 0 {
				t.Errorf("requests awaiting an answer = %v; want none", got)
			}
			if got := otherRequest(t, s, tokenA); !reflect.DeepEqual(got, other) || got.ProvenGone() {
				t.Errorf("%s's request changed by the close:\n before %+v\n after  %+v", otherRelayID, other, got)
			}

			var want []string // event/token, in trail order
			for _, tok := range []string{tokenA, tokenB, tokenD, tokenE} {
				if tok == tokenA || tok == tokenE {
					want = append(want, "ad.row_mutation.committed/"+tok)
				}
				if c.tick {
					want = append(want, "ad.find_missing.tick/"+tok)
				}
			}
			if c.transition {
				want = append(want, "ad.spawn.state_transition")
			}
			if got := closeTrail(t, mark, c); !slices.Equal(got, want) {
				t.Errorf("trail after the close = %v; want %v", got, want)
			}
		})
	}
}

// closeTrail is every trail line naming relayID since mark, as event/token
// (the state transition as its event alone), each checked against c's fields.
func closeTrail(t *testing.T, mark int, c closer) []string {
	t.Helper()
	var got []string
	for _, row := range readStoreTrailLines(t)[mark:] {
		if row["instance_id"] != relayID {
			continue
		}
		var fields map[string]string
		switch row["event"] {
		case "ad.spawn.state_transition":
			assertSpawnStateTransitionFields(t, row, relayID, StateCheckPermission, StateEnded, "SessionEnd", false)
			got = append(got, "ad.spawn.state_transition")
			continue
		case "ad.row_mutation.committed":
			fields = map[string]string{"source": "ad_store", "writer_process": c.writer, "mutation_kind": "update",
				"decision": "deny", "decision_reason": c.reason, "tool_name": "Bash"}
		case "ad.find_missing.tick":
			fields = map[string]string{"source": "ad_find_missing", "reconciliation_reason": "permission_orphan_closeout"}
		}
		for key, want := range fields {
			assertTrailStr(t, row, key, want)
		}
		got = append(got, fmt.Sprintf("%v/%v", row["event"], row["request_token"]))
	}
	return got
}

// errTestClose is the failure failClose's trigger raises.
const errTestClose = "test: the close fails"

// failClose makes every update of a permission request on the store at path
// fail, as the close's first statement does after its write's own statement.
func failClose(t *testing.T, path string) {
	t.Helper()
	withRaw(t, path, func(db *sql.DB) {
		mustExec(t, db, `CREATE TRIGGER ad_test_fail_close BEFORE UPDATE ON permission_requests
			BEGIN SELECT RAISE(ABORT, '`+errTestClose+`'); END`)
	})
}

// lockStore takes the write lock of the store at path until the test ends.
func lockStore(t *testing.T, path string) {
	t.Helper()
	holdStoreLock(t, path)
}

// TestCloseWritesNothingUnlessItsWriteApplies (b.146 rule 12): the terminal
// SessionEnd, find-missing's move to ended and resume's move close the row's
// requests in their own write's transaction, both or neither: a gate that does
// not hold, a Claude row or one with no end report (the move), a live or stale or
// absent row, a close that fails, or a write lock held past the busy timeout
// leaves the row and every request as they were and emits nothing. A held
// lock is a store error, never ErrStoreBusy (neither verb names it).
func TestCloseWritesNothingUnlessItsWriteApplies(t *testing.T) {
	type result struct {
		applied bool
		reason  string // the hook's not-applied reason
		cond    CondResult
		err     error
	}
	end := func(id string, gate HookGate) func(s *Store) result {
		return func(s *Store) result {
			_, applied, err := s.ApplyHookTransitionResult(id, gate, StateEnded, false, "SessionEnd", "", false)
			return result{applied: applied.Applied, reason: applied.Reason, err: err}
		}
	}
	move := func(id string, stale bool) func(s *Store) result {
		return func(s *Store) result {
			sp, err := s.GetSpawn(relayID)
			if err != nil {
				return result{err: err}
			}
			if stale {
				sp.Snapshot.RowVersion--
			}
			res, _, err := s.MoveToPendingWithExit(id, sp.Snapshot, trailMoveStart, trailResumeToken, "/tmp/trail-sock", "", LaunchOwner{}, BusySendDefaultsChoice{}, busyExitIfAny(t, s, id))
			return result{applied: res == CondApplied, cond: res, err: err}
		}
	}
	endMove := func(id string, stale bool) func(s *Store) result {
		return func(s *Store) result {
			sp, err := s.GetSpawn(relayID)
			if err != nil {
				return result{err: err}
			}
			if stale {
				sp.Snapshot.RowVersion--
			}
			_, res, err := s.MarkEndedIfSameLife(id, sp.Snapshot)
			return result{applied: res == CondApplied, cond: res, err: err}
		}
	}
	codexReported := func(t *testing.T, s *Store) { makeRelayRowCodex(t, s, true) }
	cases := []struct {
		name    string
		ended   bool                            // an earlier release ended the row first (the move's cases)
		prep    func(t *testing.T, s *Store)    // changes the row before its state is read: what the move's guards judge
		arrange func(t *testing.T, path string) // before the write, after the state is read
		busyMs  int                             // the store's busy timeout; 0 the default
		write   func(s *Store) result
		want    result // err: nil none, errAnyStore any error
		wantMsg string // carried by the error
	}{
		{name: "SessionEnd/gate does not hold", write: end(relayID, foreignGate("SessionEnd", "")),
			want: result{reason: HookReasonPIDMismatch}},
		{name: "SessionEnd/absent row", write: end("relay-absent", agentGate("SessionEnd", ""))},
		{name: "SessionEnd/the close fails", arrange: failClose, write: end(relayID, agentGate("SessionEnd", "")),
			want: result{err: errAnyStore}, wantMsg: errTestClose},
		{name: "SessionEnd/write lock held past the busy timeout", arrange: lockStore, busyMs: 100,
			write: end(relayID, agentGate("SessionEnd", "")), want: result{err: errAnyStore}},
		{name: "ended move/Claude row", write: endMove(relayID, false), want: result{cond: CondChanged}},
		{name: "ended move/Claude row holding an end report", prep: func(t *testing.T, s *Store) {
			if _, err := s.db.Exec(`UPDATE spawns SET end_reported_at = ? WHERE instance_id = ?`, codexEndReportedAt, relayID); err != nil {
				t.Fatal(err)
			}
		}, write: endMove(relayID, false), want: result{cond: CondChanged}},
		{name: "ended move/Codex row with no end report", prep: func(t *testing.T, s *Store) { makeRelayRowCodex(t, s, false) },
			write: endMove(relayID, false), want: result{cond: CondChanged}},
		{name: "ended move/stale snapshot", prep: codexReported, write: endMove(relayID, true), want: result{cond: CondChanged}},
		{name: "ended move/row already ended", ended: true, prep: codexReported, write: endMove(relayID, false), want: result{cond: CondChanged}},
		{name: "ended move/absent row", prep: codexReported, write: endMove("relay-absent", false), want: result{cond: CondAbsent}},
		{name: "ended move/the close fails", prep: codexReported, arrange: failClose, write: endMove(relayID, false),
			want: result{err: errAnyStore}, wantMsg: errTestClose},
		{name: "ended move/write lock held past the busy timeout", prep: codexReported, arrange: lockStore, busyMs: 100,
			write: endMove(relayID, false), want: result{err: errAnyStore}},
		{name: "resume's move/live row", write: move(relayID, false), want: result{cond: CondChanged}},
		{name: "resume's move/stale snapshot", ended: true, write: move(relayID, true), want: result{cond: CondChanged}},
		{name: "resume's move/absent row", ended: true, write: move("relay-absent", false), want: result{cond: CondAbsent}},
		{name: "resume's move/the close fails", ended: true, arrange: failClose, write: move(relayID, false),
			want: result{err: errAnyStore}, wantMsg: errTestClose},
		{name: "resume's move/write lock held past the busy timeout", ended: true, arrange: lockStore, busyMs: 100,
			write: move(relayID, false), want: result{err: errAnyStore}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, path := newRelayRow(t, "on", StateWorking)
			insertRelay(t, s, relayReq(tokenA))
			insertRelay(t, s, relayReq(tokenB))
			decideB(t, s)
			if tc.prep != nil {
				tc.prep(t, s)
			}
			if tc.ended {
				endRelayRowUnclosed(t, path)
			}
			if tc.busyMs > 0 {
				short, err := OpenWithBusyTimeout(path, tc.busyMs)
				if err != nil {
					t.Fatalf("OpenWithBusyTimeout: %v", err)
				}
				t.Cleanup(func() { _ = short.Close() })
				s = short
			}
			rowBefore, reqsBefore := mustGetSpawn(t, s, relayID), requestDump(t, path)
			if tc.arrange != nil {
				tc.arrange(t, path)
			}
			mark := TrailMark(t)

			got := tc.write(s)

			if (tc.want.err == errAnyStore) != (got.err != nil) || errors.Is(got.err, ErrStoreBusy) {
				t.Fatalf("err = %v; want an error %v, never ErrStoreBusy", got.err, tc.want.err == errAnyStore)
			}
			if got.applied || got.reason != tc.want.reason || got.cond != tc.want.cond {
				t.Errorf("result = %+v; want not applied, reason %q, %v", got, tc.want.reason, tc.want.cond)
			}
			if tc.wantMsg != "" && !strings.Contains(got.err.Error(), tc.wantMsg) {
				t.Errorf("err = %v; want it to carry %q", got.err, tc.wantMsg)
			}
			if after := mustGetSpawn(t, s, relayID); !reflect.DeepEqual(after, rowBefore) {
				t.Errorf("row changed:\n before %+v\n after  %+v", rowBefore, after)
			}
			if !slices.EqualFunc(requestDump(t, path), reqsBefore, mapsEqual) {
				t.Errorf("requests changed by a write that did not apply")
			}
			for _, row := range readStoreTrailLines(t)[mark:] {
				if row["instance_id"] == relayID {
					t.Errorf("a write that did not apply emitted %v; want no trail line", row["event"])
				}
			}
		})
	}
}

// resumeRelayRow is resume of relayID, which is finished: the move to pending
// for a new launch, its identity write recording the agent's pane, then the
// agent's SessionStart, to waiting.
func resumeRelayRow(t *testing.T, s *Store) {
	t.Helper()
	version := trailMove(t, s, mustGetSpawn(t, s, relayID))
	if err := recordPaneAt(s, relayID, version, trailResumeToken); err != nil {
		t.Fatalf("identity write: %v", err)
	}
	if err := agentSessionStart(s, relayID, "sess-resumed", "", false); err != nil {
		t.Fatalf("SessionStart: %v", err)
	}
	if got := mustGetSpawn(t, s, relayID).State; got != StateWaiting {
		t.Fatalf("state after resume = %q; want waiting", got)
	}
}

// TestClosedRequestHoldsNothingAfterResume (b.146 rules 9, 12, problem 3;
// b.59i, b.6qr): request A, undecided or a verdict its relay hook never acked,
// on a row find-missing marked missing, its agent's SessionEnd ended, or an
// earlier release ended without closing it, no longer awaits an answer once
// the row is resumed: the row's move to working is not held, the idle-prompt
// Notification and find-missing's repair move a check_permission row on, and
// the cap eviction removes the request.
func TestClosedRequestHoldsNothingAfterResume(t *testing.T) {
	actions := []struct {
		name string
		do   func(t *testing.T, s *Store) // after the resume; checks its own result
	}{
		{"move to working", func(t *testing.T, s *Store) {
			if err := agentHook(s, relayID, StateWorking, false, "PreToolUse"); err != nil {
				t.Fatal(err)
			}
			if got := mustGetSpawn(t, s, relayID).State; got != StateWorking {
				t.Errorf("state = %q; want working, not held", got)
			}
		}},
		{"idle-prompt Notification", func(t *testing.T, s *Store) {
			if err := agentHook(s, relayID, StateCheckPermission, false, "PermissionRequest"); err != nil {
				t.Fatal(err)
			}
			if _, _, err := s.ApplyHookWaitingIfWorking(relayID, agentGate("Notification", ""), "Notification", "", false); err != nil {
				t.Fatalf("idle Notification: %v", err)
			}
			if sp := mustGetSpawn(t, s, relayID); sp.State != StateWaiting || sp.IdleSince == "" {
				t.Errorf("row = %q, idle_since %q; want waiting, idle_since set", sp.State, sp.IdleSince)
			}
		}},
		{"check_permission repair", func(t *testing.T, s *Store) {
			if err := agentHook(s, relayID, StateCheckPermission, false, "PermissionRequest"); err != nil {
				t.Fatal(err)
			}
			if state, res, err := s.RepairCheckPermissionIfSameLife(relayID, mustGetSpawn(t, s, relayID).Snapshot); err != nil ||
				res != CondApplied || state != StateWorking {
				t.Errorf("repair = %q, %v, %v; want working, applied", state, res, err)
			}
		}},
		{"cap eviction", func(t *testing.T, s *Store) {
			if _, applied, err := s.InsertRelayRequest(relayID, agentGate("PermissionRequest", ""), relayReq(tokenB), 1, DefaultLockWait); err != nil || !applied.Applied {
				t.Fatalf("insert B with cap 1 = %+v, %v", applied, err)
			}
			reqs, err := s.PermissionRequestsForSpawn(relayID)
			if err != nil || len(reqs) != 1 || reqs[0].RequestToken != tokenB {
				t.Errorf("requests after the eviction = %+v, %v; want B alone (A evicted)", reqs, err)
			}
		}},
	}
	for _, c := range closers {
		for _, decided := range []bool{false, true} {
			for _, a := range actions {
				t.Run(fmt.Sprintf("%s/decided %v/%s", c.name, decided, a.name), func(t *testing.T) {
					s, path := newRelayRow(t, "on", StateWorking)
					insertRelay(t, s, relayReq(tokenA))
					if decided {
						decideA(t, s, "allow")
					}
					if c.unclosed { // the resume's own move is the close
						endRelayRowUnclosed(t, path)
					} else {
						c.close(t, s)
					}
					if mustGetSpawn(t, s, relayID).Agent == AgentCodex {
						// Test-only future covering writer: this historical Codex
						// fixture retains the Claude-sized delivery envelope.
						busyLaunchAuthor(t, AgentCodex, v21ClaudeCapabilities())
					}
					resumeRelayRow(t, s)
					if got := openTokens(t, s, relayID); len(got) != 0 {
						t.Fatalf("requests awaiting an answer after the resume = %v; want none", got)
					}

					a.do(t, s)
				})
			}
		}
	}
}

// b.5to: every terminal route owns the off-record delete in its transaction;
// a later same-launch agent report must never resurrect those records.
func TestRelayOffStoreTerminal(t *testing.T) {
	for _, route := range []string{"SessionEnd", "missing", "ended", "keyless"} {
		for _, outcome := range []string{"apply", "delete-fails", "stale", "absent-row", "absent-table"} {
			t.Run(route+"/"+outcome, func(t *testing.T) {
				s, path := newRelayRow(t, "off", StateWorking)
				if route == "ended" {
					makeRelayRowCodex(t, s, false)
				}
				addOtherRelayRow(t, s)
				var other offRecord
				if outcome != "absent-table" {
					a := recordOff(t, s, relayID, "")
					recordOff(t, s, relayID, "child")
					mustExec(t, s.db, `UPDATE relay_off_prompts SET launch_token = NULL WHERE record_id = ?`, a.id)
					other = recordOff(t, s, otherRelayID, "")
				}
				insertRelay(t, s, mainReq(tokenA))
				if route == "ended" {
					var records []offRecord
					if outcome != "absent-table" {
						records = offRecords(t, s, relayID)
					}
					if _, applied, err := s.ApplyHookEndReport(relayID, agentGate("SessionEnd", ""), "SessionEnd", "", false); err != nil || !applied.Applied {
						t.Fatalf("Codex end report = %+v, %v", applied, err)
					}
					if row := mustGetSpawn(t, s, relayID); row.State != StateCheckPermission || row.EndReportedAtMillis == 0 {
						t.Fatalf("Codex report ended the row: %+v", row)
					}
					if outcome != "absent-table" {
						wantOffRecords(t, s, relayID, records...)
					}
				}
				row := mustGetSpawn(t, s, relayID)
				pub, err := s.GetBusySendPublishedLaunch(relayID)
				if err != nil {
					t.Fatal(err)
				}
				id, gate := relayID, agentGate("SessionEnd", "")
				if outcome == "stale" {
					row.Snapshot.RowVersion--
					row.Identity.PanePID++
					gate = foreignGate("SessionEnd", "")
				}
				if outcome == "absent-row" {
					id, row.InstanceID = "absent", "absent"
				}
				if outcome == "delete-fails" {
					mustExec(t, s.db, `CREATE TRIGGER off_terminal_failure BEFORE DELETE ON relay_off_prompts BEGIN SELECT RAISE(ABORT, 'off terminal failed'); END`)
				}
				before, mark := dbDump(t, path), TrailMark(t)
				applied := false
				switch route {
				case "SessionEnd":
					var result HookApplied
					_, result, err = s.ApplyHookTransitionResult(id, gate, StateEnded, false, "SessionEnd", "", false)
					applied = result.Applied
				case "missing", "ended":
					var result CondResult
					if route == "missing" {
						_, result, err = s.MarkMissingIfSameLife(id, row.Snapshot)
					} else {
						_, result, err = s.MarkEndedIfSameLife(id, row.Snapshot)
					}
					applied = result == CondApplied
				case "keyless":
					var result CondResult
					exit := ProcessExit{PID: row.Identity.PanePID, Start: row.Identity.PaneStarttime, AtMillis: proofAt.UnixMilli()}
					_, result, err = s.MarkKeylessPauseEndedWithin(context.Background(), row, pub, exit, time.Second)
					applied = result == CondApplied
				}
				want := outcome == "apply" || outcome == "absent-table"
				wantErr := outcome == "delete-fails" || outcome == "stale" && route == "keyless"
				if applied != want || (err != nil) != wantErr {
					t.Fatalf("terminal applied=%v, err=%v; want %v, error=%v", applied, err, want, wantErr)
				}
				if !want {
					if !reflect.DeepEqual(dbDump(t, path), before) {
						t.Error("refused/failed terminal changed row/closeout/records")
					}
					for _, line := range readStoreTrailLines(t)[mark:] {
						if line["instance_id"] == relayID {
							t.Errorf("failed terminal emitted %v", line["event"])
						}
					}
					return
				}
				if outcome == "absent-table" {
					wantOffAbsent(t, s)
				} else {
					wantOffRecords(t, s, relayID)
					wantOffRecords(t, s, otherRelayID, other)
				}
				if got := mustRequest(t, s, tokenA); !got.Closed() || got.ProvenGoneHow != ProvenGoneAgentGone {
					t.Errorf("terminal did not retain relay closeout: %+v", got)
				}
				if err := agentHook(s, relayID, StateWorking, false, "PreToolUse"); err != nil {
					t.Fatal(err)
				}
				if revived := mustGetSpawn(t, s, relayID); revived.State != StateWorking || revived.Identity.Token != row.Identity.Token {
					t.Fatalf("same-launch revival = %+v", revived)
				}
				if outcome != "absent-table" {
					wantOffRecords(t, s, relayID)
				}
			})
		}
	}
}

// b.5to: old terminal writers leave physical records. Resume/reuse retain
// them; only a later real record cleans earlier launches, scoped to its owner.
func TestRelayOffStoreRelaunch(t *testing.T) {
	for _, route := range []string{"resume", "reuse"} {
		for _, oldNull := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/old-null=%v", route, oldNull), func(t *testing.T) {
				s, path := newRelayRow(t, "off", StateWorking)
				old := recordOff(t, s, relayID, "")
				if oldNull {
					mustExec(t, s.db, `UPDATE relay_off_prompts SET launch_token = NULL WHERE record_id = ?`, old.id)
					old.launch = sql.NullString{}
				}
				addOtherRelayRow(t, s)
				other := recordOff(t, s, otherRelayID, "")
				endRelayRowUnclosed(t, path)
				if route == "resume" {
					resumeRelayRow(t, s)
				} else {
					_, version := trailReset(t, s, relayID)
					if err := recordPaneAt(s, relayID, version, trailReuseToken); err != nil {
						t.Fatal(err)
					}
					if err := agentSessionStart(s, relayID, "reused", "", false); err != nil {
						t.Fatal(err)
					}
				}
				wantOffRecords(t, s, relayID, old)
				if n, err := s.ProveRelayOffPromptsGone(relayID, agentGate("Stop", ""), turnEndProof()); n != 0 || err != nil {
					t.Fatalf("old-only proof = %d, %v; want no match", n, err)
				}
				wantOffRecords(t, s, relayID, old)
				if !oldNull {
					// Also exercise non-NULL old -> NULL current cleanup.
					mustExec(t, s.db, `UPDATE spawns SET launch_token = NULL WHERE instance_id = ?`, relayID)
				}
				current := recordOff(t, s, relayID, "")
				if current.id <= old.id || current.launch == old.launch {
					t.Errorf("relaunch identities old=%+v, current=%+v", old, current)
				}
				wantOffRecords(t, s, relayID, current)
				wantOffRecords(t, s, otherRelayID, other)
			})
		}
	}
}
