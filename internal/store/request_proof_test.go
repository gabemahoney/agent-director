package store

// request_proof_test.go — a hook's proof that permission requests' dialogs
// are gone (b.146 step 2c; ProveRequestsGone): which requests a PostToolUse's
// tool_ran and a main-agent end of turn's turn_end cover, the hook gate,
// "written before the hook" decided by its start time and by the read
// before the write, and what a proof releases: a request proven gone no
// longer holds its row (b.omt); of ApplyHookTransitionResult's hook moves, an
// unproven one holds only the move to working, not ask_user or a Stop's
// waiting (b.at1). The close's agent_gone proof is relay_close_test.go's.
// Seeds: relay_writes_test.go's relay rows.

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// proofAt is the instant a test proof records as proven_gone_at.
var proofAt = time.UnixMilli(1_790_000_000_123)

// turnEndProof starts after requests already recorded, beyond their whole second.
// Construct it after setup so repeated runs cannot outlive a shared cutoff.
func turnEndProof() RequestProof {
	return RequestProof{How: ProvenGoneTurnEnd, RecordedBefore: time.Now().Add(time.Second), At: proofAt}
}

// subagentTurnEndProof is turnEndProof for the turn of subagent agentID (its
// SubagentStop; b.wbs).
func subagentTurnEndProof(agentID string) func() RequestProof {
	return func() RequestProof {
		p := turnEndProof()
		p.AgentID = agentID
		return p
	}
}

// mainReq is relayReq(token) as the main agent's request (no agent_id).
func mainReq(token string) RelayRequest {
	r := relayReq(token)
	r.AgentID = ""
	return r
}

// seedProofRequests records on relayID: A the main agent's, B a subagent's
// (agent_id set), C recorded before schema v7 (no tool_use_id, no agent_id),
// and D another subagent's.
func seedProofRequests(t *testing.T, s *Store) {
	t.Helper()
	insertRelay(t, s, mainReq(tokenA))
	insertRelay(t, s, relayReq(tokenB))
	if err := agentPermissionRequest(s, relayID, tokenC, "Bash", `{}`, 0, ""); err != nil {
		t.Fatalf("insert C: %v", err)
	}
	insertRelay(t, s, relayReq(tokenD))
}

// proven is how each of tokens reads now: its proven_gone_how, "" when unproven.
func proven(t *testing.T, s *Store, tokens ...string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, tok := range tokens {
		pr := mustRequest(t, s, tok)
		if pr.ProvenGone() != (pr.ProvenGoneHow != "") {
			t.Errorf("%s: proven_gone_at %v with proven_gone_how %q; want both or neither", tok, pr.ProvenGoneAt, pr.ProvenGoneHow)
		}
		out[tok] = pr.ProvenGoneHow
	}
	return out
}

// TestProveRequestsGone (b.146 step 2c rule 1): tool_ran proves the requests
// carrying its tool_use_id, a subagent's included; turn_end, its hook started
// after them, proves every request with no agent_id, one recorded before v7
// included, never a subagent's; a subagent's turn_end (b.wbs) proves only
// that subagent's requests, never the main agent's or another subagent's (D);
// another or no tool_use_id, a foreign hook or an unknown proof proves
// nothing; a request already proven keeps its proof.
// Another row's requests with A's tool_use_id and B's agent_id are never
// touched.
func TestProveRequestsGone(t *testing.T) {
	toolRan := func(id string) RequestProof { return RequestProof{How: ProvenGoneToolRan, ToolUseID: id, At: proofAt} }
	subB := relayReq(tokenB).AgentID
	cases := []struct {
		name    string
		before  *RequestProof // an earlier proof, an hour before proofAt
		proof   func() RequestProof
		foreign bool
		wantErr bool
		want    map[string]string // A, B, C, D
	}{
		{name: "tool_ran, the main agent's tool_use_id", proof: func() RequestProof { return toolRan("toolu_" + tokenA[:8]) },
			want: map[string]string{tokenA: ProvenGoneToolRan, tokenB: "", tokenC: "", tokenD: ""}},
		{name: "tool_ran, a subagent's tool_use_id", proof: func() RequestProof { return toolRan("toolu_" + tokenB[:8]) },
			want: map[string]string{tokenA: "", tokenB: ProvenGoneToolRan, tokenC: "", tokenD: ""}},
		{name: "tool_ran, another tool_use_id", proof: func() RequestProof { return toolRan("toolu_other") },
			want: map[string]string{tokenA: "", tokenB: "", tokenC: "", tokenD: ""}},
		{name: "tool_ran, no tool_use_id", proof: func() RequestProof { return toolRan("") },
			want: map[string]string{tokenA: "", tokenB: "", tokenC: "", tokenD: ""}},
		{name: "turn_end", proof: turnEndProof,
			want: map[string]string{tokenA: ProvenGoneTurnEnd, tokenB: "", tokenC: ProvenGoneTurnEnd, tokenD: ""}},
		{name: "turn_end after A's tool ran", before: ptrProof(toolRan("toolu_" + tokenA[:8])), proof: turnEndProof,
			want: map[string]string{tokenA: ProvenGoneToolRan, tokenB: "", tokenC: ProvenGoneTurnEnd, tokenD: ""}},
		{name: "turn_end from another process", proof: turnEndProof, foreign: true,
			want: map[string]string{tokenA: "", tokenB: "", tokenC: "", tokenD: ""}},
		{name: "turn_end, B's subagent (b.wbs)", proof: subagentTurnEndProof(subB),
			want: map[string]string{tokenA: "", tokenB: ProvenGoneTurnEnd, tokenC: "", tokenD: ""}},
		{name: "turn_end, B's subagent from another process (b.wbs)", proof: subagentTurnEndProof(subB), foreign: true,
			want: map[string]string{tokenA: "", tokenB: "", tokenC: "", tokenD: ""}},
		{name: "an unknown proof", proof: func() RequestProof { return RequestProof{How: "agent_gone", At: proofAt} }, wantErr: true,
			want: map[string]string{tokenA: "", tokenB: "", tokenC: "", tokenD: ""}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := newRelayRow(t, "on", StateWorking)
			seedProofRequests(t, s)
			addOtherRelayRow(t, s)
			insertOther(t, s, mainReq(tokenA), 0)
			insertOther(t, s, relayReq(tokenB), 0)
			other := []PermissionRow{otherRequest(t, s, tokenA), otherRequest(t, s, tokenB)}
			if tc.before != nil {
				early := *tc.before
				early.At = proofAt.Add(-time.Hour)
				if n, err := s.ProveRequestsGone(relayID, agentGate("PostToolUse", ""), early); err != nil || n != 1 {
					t.Fatalf("earlier proof = %d, %v; want 1", n, err)
				}
			}
			gate := agentGate("Stop", "")
			if tc.foreign {
				gate = foreignGate("Stop", "")
			}

			proof := tc.proof()
			n, err := s.ProveRequestsGone(relayID, gate, proof)

			if (err != nil) != tc.wantErr || tc.wantErr && !errors.Is(err, errUnknownProof) {
				t.Fatalf("err = %v; want errUnknownProof %v", err, tc.wantErr)
			}
			var wantN int64
			for _, how := range tc.want {
				if how == proof.How {
					wantN++
				}
			}
			if n != wantN {
				t.Errorf("proved %d; want %d", n, wantN)
			}
			got := proven(t, s, tokenA, tokenB, tokenC, tokenD)
			for tok, how := range tc.want {
				if got[tok] != how {
					t.Errorf("%s proven_gone_how = %q; want %q", tok, got[tok], how)
				}
				if pr := mustRequest(t, s, tok); how == proof.How && !pr.ProvenGoneAt.Equal(proofAt) {
					t.Errorf("%s proven_gone_at = %v; want the proof's %v", tok, pr.ProvenGoneAt, proofAt)
				}
			}
			if tc.before != nil {
				if pr := mustRequest(t, s, tokenA); !pr.ProvenGoneAt.Equal(proofAt.Add(-time.Hour)) {
					t.Errorf("A proven_gone_at = %v; want its earlier proof's %v kept", pr.ProvenGoneAt, proofAt.Add(-time.Hour))
				}
			}
			for i, tok := range []string{tokenA, tokenB} {
				if got := otherRequest(t, s, tok); !reflect.DeepEqual(got, other[i]) {
					t.Errorf("%s's request %s changed:\n before %+v\n after  %+v", otherRelayID, tok, other[i], got)
				}
			}
		})
	}
}

// ptrProof is p's address.
func ptrProof(p RequestProof) *RequestProof { return &p }

// TestTurnEndCoversOnlyRequestsWrittenBeforeIt (b.146 step 2c rule 1, "written
// after the request"): the newest request a Stop, or a subagent's SubagentStop
// (b.wbs), may prove is read before its write, so request B of the same agent,
// committed by another process between that read and the write (as while the
// write waits for the lock), stays unproven though its created_at is before
// the hook's start; A, recorded before, is proven.
func TestTurnEndCoversOnlyRequestsWrittenBeforeIt(t *testing.T) {
	sub := relayReq(tokenA).AgentID
	for _, tc := range []struct {
		name    string
		a       RelayRequest
		agentID any // B's agent_id (nil: NULL)
		proof   func() RequestProof
	}{
		{"the main agent's Stop", mainReq(tokenA), nil, turnEndProof},
		{"a subagent's SubagentStop (b.wbs)", relayReq(tokenA), sub, subagentTurnEndProof(sub)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, path := newRelayRow(t, "on", StateWorking)
			insertRelay(t, s, tc.a)
			createdAt := mustRequest(t, s, tokenA).CreatedAt.UTC().Format("2006-01-02 15:04:05")
			eligible := tc.agentID == nil
			landed := false
			beforeEachExec(t, s, path, func(query string) {
				if landed || !strings.Contains(query, "SET proven_gone_at") {
					return
				}
				landed = true
				withRaw(t, path, func(db *sql.DB) {
					// Both requests qualify by time, so only the read boundary excludes B.
					mustExec(t, db, `INSERT INTO permission_requests (instance_id, request_token, tool_name, tool_input, agent_id, main_turn_end_eligible, created_at)
						VALUES (?, ?, 'Bash', '{}', ?, ?, ?)`, relayID, tokenB, tc.agentID, eligible, createdAt)
				})
			})

			n, err := s.ProveRequestsGone(relayID, agentGate("Stop", ""), tc.proof())

			if !landed || err != nil || n != 1 {
				t.Fatalf("ProveRequestsGone = %d, %v, B committed before its write %v; want 1 (A only), B committed", n, err, landed)
			}
			if got := proven(t, s, tokenA, tokenB); got[tokenA] != ProvenGoneTurnEnd || got[tokenB] != "" {
				t.Errorf("proven = %v; want A turn_end, B (committed after its read) unproven", got)
			}
		})
	}
}

// setCreatedAt writes relayID's request token's created_at as the store's
// CURRENT_TIMESTAMP text (UTC, whole seconds).
func setCreatedAt(t *testing.T, path, token, createdAt string) {
	t.Helper()
	withRaw(t, path, func(db *sql.DB) {
		mustExec(t, db, `UPDATE permission_requests SET created_at = ? WHERE instance_id = ? AND request_token = ?`,
			createdAt, relayID, token)
	})
}

// b.n2z: precise admissions use a strict millisecond cut for both Stop and
// SubagentStop (b.wbs). NULL admissions retain b.omt's whole-second cut.
// No start proves nothing; tool_ran ignores RecordedBefore.
func TestTurnEndCutsAtTheHookStart(t *testing.T) {
	start := time.Date(2026, 10, 9, 12, 0, 0, 200_000_000, time.FixedZone("UTC+2", 2*3600)) // 10:00:00.2 UTC
	turnEnd := RequestProof{How: ProvenGoneTurnEnd, RecordedBefore: start, At: proofAt}
	sameMillisecond := turnEnd
	sameMillisecond.RecordedBefore = start.Add(900 * time.Microsecond)
	cases := []struct {
		name     string
		created  string    // A's created_at
		admitted time.Time // zero: legacy NULL precision
		proof    RequestProof
		wantErr  error
		want     string
	}{
		{"precise before in same second", "2026-10-09 10:00:00", start.Add(-100 * time.Millisecond), turnEnd, nil, ProvenGoneTurnEnd},
		{"precise equal millisecond", "2026-10-09 10:00:00", start, turnEnd, nil, ""},
		{"precise later in same second", "2026-10-09 10:00:00", start.Add(100 * time.Millisecond), turnEnd, nil, ""},
		{"precise equal overrides older created_at", "2026-10-09 09:59:59", start, turnEnd, nil, ""},
		{"precise later overrides older created_at", "2026-10-09 09:59:59", start.Add(100 * time.Millisecond), turnEnd, nil, ""},
		{"precise same millisecond with fractional start", "2026-10-09 10:00:00", start, sameMillisecond, nil, ""},
		{"legacy previous second", "2026-10-09 09:59:59", time.Time{}, turnEnd, nil, ProvenGoneTurnEnd},
		{"legacy same second", "2026-10-09 10:00:00", time.Time{}, turnEnd, nil, ""},
		{"legacy later second", "2026-10-09 10:00:01", time.Time{}, turnEnd, nil, ""},
		{"no hook start", "2026-10-09 09:00:00", start.Add(-time.Hour), RequestProof{How: ProvenGoneTurnEnd, At: proofAt}, errTurnEndNoStart, ""},
		{"tool_ran, created after RecordedBefore", "2026-10-09 10:00:01", start.Add(time.Second),
			RequestProof{How: ProvenGoneToolRan, ToolUseID: "toolu_" + tokenA[:8], RecordedBefore: start, At: proofAt}, nil, ProvenGoneToolRan},
	}
	origins := []struct {
		name string
		req  RelayRequest // A; a turn_end proof is its agent's
	}{
		{"main agent", mainReq(tokenA)},
		{"subagent (b.wbs)", relayReq(tokenA)},
	}
	for _, o := range origins {
		for _, tc := range cases {
			if o.req.AgentID != "" && tc.proof.How != ProvenGoneTurnEnd {
				continue // only turn_end depends on the origin
			}
			t.Run(o.name+"/"+tc.name, func(t *testing.T) {
				s, path := newRelayRow(t, "on", StateWorking)
				beforeEachExec(t, s, path, func(string) {}, &tc.admitted)
				req := o.req
				if tc.proof.How == ProvenGoneTurnEnd {
					req.ToolUseID = "" // b.n2z: no tool-run proof can discharge this request
				}
				insertRelay(t, s, req)
				setCreatedAt(t, path, tokenA, tc.created)
				if tc.admitted.IsZero() {
					mustExec(t, s.db, `UPDATE permission_requests SET admitted_at = NULL WHERE request_token = ?`, tokenA)
				} else if got := mustRequest(t, s, tokenA).AdmittedAt; !got.Equal(tc.admitted) {
					t.Fatalf("admitted_at = %v; want injected %v", got, tc.admitted)
				}
				proof := tc.proof
				proof.AgentID = o.req.AgentID
				event := "Stop"
				if proof.AgentID != "" {
					event = "SubagentStop"
				}

				n, err := s.ProveRequestsGone(relayID, agentGate(event, ""), proof)

				if !errors.Is(err, tc.wantErr) || (tc.wantErr == nil) != (err == nil) {
					t.Fatalf("err = %v; want %v", err, tc.wantErr)
				}
				var wantN int64
				if tc.want != "" {
					wantN = 1
				}
				if n != wantN {
					t.Errorf("proved %d; want %d", n, wantN)
				}
				if got := proven(t, s, tokenA)[tokenA]; got != tc.want {
					t.Errorf("A proven_gone_how = %q; want %q", got, tc.want)
				}
				if tc.want != "" && !mustRequest(t, s, tokenA).ProvenGoneAt.Equal(proofAt) {
					t.Error("proof did not retain its exact timestamp")
				}
			})
		}
	}
}

// TestProvenGoneRequestHoldsNothing (b.omt): request A still awaits an answer
// (a person answered it at the pane, which nothing records). Unproven, it
// holds the row in check_permission against a move to working, the idle
// prompt and find-missing's repair; proven gone it holds none of them, and
// OpenPermissionRequestsForSpawn still lists it. The main agent's turn end
// does not prove a subagent's request, which keeps holding.
func TestProvenGoneRequestHoldsNothing(t *testing.T) {
	writes := []struct {
		name string
		run  func(t *testing.T, s *Store)
		want string // the state written when nothing holds the row
	}{
		{"a move to working", func(t *testing.T, s *Store) {
			if err := agentHook(s, relayID, StateWorking, false, "PreToolUse"); err != nil {
				t.Fatalf("PreToolUse: %v", err)
			}
		}, StateWorking},
		{"the idle prompt", func(t *testing.T, s *Store) {
			if _, applied, err := s.ApplyHookWaitingIfWorking(relayID, agentGate("Notification", ""), "Notification", "", false); err != nil || !applied.Applied {
				t.Fatalf("ApplyHookWaitingIfWorking = %+v, %v; want applied", applied, err)
			}
		}, StateWaiting},
		{"find-missing's repair", func(t *testing.T, s *Store) {
			if _, _, err := s.RepairCheckPermissionIfSameLife(relayID, mustGetSpawn(t, s, relayID).Snapshot); err != nil {
				t.Fatalf("RepairCheckPermissionIfSameLife: %v", err)
			}
		}, StateWorking},
	}
	toolRanA := RequestProof{How: ProvenGoneToolRan, ToolUseID: "toolu_" + tokenA[:8], At: proofAt}
	proofs := []struct {
		name     string
		subagent bool                // A is a subagent's request
		proof    func() RequestProof // nil: none
		releases bool                // the proof proves A gone
	}{
		{"unproven", false, nil, false},
		{"its tool ran", false, func() RequestProof { return toolRanA }, true},
		{"the main agent's turn ended after it", false, turnEndProof, true},
		{"a subagent's request, the main agent's turn ended after it", true, turnEndProof, false},
		{"a subagent's request, its tool ran", true, func() RequestProof { return toolRanA }, true},
	}
	for _, w := range writes {
		for _, pf := range proofs {
			t.Run(w.name+"/"+pf.name, func(t *testing.T) {
				s, _ := newRelayRow(t, "on", StateWorking)
				req := mainReq(tokenA)
				if pf.subagent {
					req = relayReq(tokenA)
				}
				insertRelay(t, s, req)
				if pf.proof != nil {
					var wantN int64
					if pf.releases {
						wantN = 1
					}
					if n, err := s.ProveRequestsGone(relayID, agentGate("Stop", ""), pf.proof()); err != nil || n != wantN {
						t.Fatalf("ProveRequestsGone = %d, %v; want %d", n, err, wantN)
					}
				}

				w.run(t, s)

				want := StateCheckPermission
				if pf.releases {
					want = w.want
				}
				if got := mustGetSpawn(t, s, relayID).State; got != want {
					t.Errorf("state = %q; want %q", got, want)
				}
				if got := openTokens(t, s, relayID); !slices.Equal(got, []string{tokenA}) {
					t.Errorf("open requests = %v; want A listed (it still awaits an answer)", got)
				}
			})
		}
	}
}

// TestUnprovenRequestDoesNotHoldAskUserOrStop (b.at1): a background subagent's
// request A, open and not proven gone. Of ApplyHookTransitionResult's hook
// moves, only the main agent's move to working is held (the case that proves
// the setup holds); AskUserQuestion's PreToolUse (ask_user) and Stop (waiting)
// apply with A still open. The idle prompt's hold is
// TestProvenGoneRequestHoldsNothing's.
func TestUnprovenRequestDoesNotHoldAskUserOrStop(t *testing.T) {
	cases := []struct {
		event, target, want string
	}{
		{"PreToolUse", StateWorking, StateCheckPermission},
		{"PreToolUse", StateAskUser, StateAskUser},
		{"Stop", StateWaiting, StateWaiting},
	}
	for _, agent := range []string{AgentClaude, AgentCodex} {
		for _, tc := range cases {
			t.Run(agent+"/"+tc.event+" to "+tc.target, func(t *testing.T) {
				s, path := newRelayRow(t, "on", StateWorking)
				withRaw(t, path, func(db *sql.DB) { mustExec(t, db, "UPDATE spawns SET agent=? WHERE instance_id=?", agent, relayID) })
				insertRelay(t, s, relayReq(tokenA))

				if err := agentHook(s, relayID, tc.target, false, tc.event); err != nil {
					t.Fatalf("%s: %v", tc.event, err)
				}

				if got := mustGetSpawn(t, s, relayID).State; got != tc.want {
					t.Errorf("state = %q; want %q", got, tc.want)
				}
				if got := openTokens(t, s, relayID); !slices.Equal(got, []string{tokenA}) {
					t.Errorf("open requests = %v; want A listed (it still awaits an answer)", got)
				}
				if got := proven(t, s, tokenA)[tokenA]; got != "" {
					t.Errorf("A proven_gone_how = %q; want unproven", got)
				}
			})
		}
	}
}

// beforeEachExec replaces s's connection with one to path on which every Exec
// runs hook(query) first, on the caller's goroutine, before the statement
// reaches SQLite: another process's write lands between s's reads and its
// next write. The optional clock replaces only nowMsSQL, leaving real SQLite
// reads, writes and locking intact (b.n2z's deterministic insert times).
func beforeEachExec(t *testing.T, s *Store, path string, hook func(query string), now ...*time.Time) {
	t.Helper()
	dsn := fmt.Sprintf("%s?_pragma=busy_timeout(%d)&_pragma=foreign_keys(1)", path, DefaultBusyTimeoutMs)
	c := execHookConnector{drv: s.db.Driver(), dsn: dsn, hook: hook}
	if len(now) != 0 {
		c.now = now[0]
	}
	db := sql.OpenDB(c)
	db.SetMaxOpenConns(1)
	_ = s.db.Close()
	s.db = db
	t.Cleanup(func() { _ = db.Close() })
}

// execHookConnector opens connections to dsn through drv that run hook before
// each Exec.
type execHookConnector struct {
	drv  driver.Driver
	dsn  string
	hook func(query string)
	now  *time.Time
}

func (c execHookConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.drv.Open(c.dsn)
	if err != nil {
		return nil, err
	}
	return execHookConn{Conn: conn, hook: c.hook, now: c.now}, nil
}

func (c execHookConnector) Driver() driver.Driver { return c.drv }

// execHookConn is a driver connection that runs hook before each Exec.
type execHookConn struct {
	driver.Conn
	hook func(query string)
	now  *time.Time
}

func (c execHookConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	c.hook(query)
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, c.clockQuery(query), args)
}

func (c execHookConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, c.clockQuery(query), args)
}

func (c execHookConn) clockQuery(query string) string {
	if c.now != nil && !c.now.IsZero() {
		return strings.ReplaceAll(query, nowMsSQL, fmt.Sprint(c.now.UnixMilli()))
	}
	return query
}

// b.5to: independent attribution, whole-second and NULL-safe launch oracles.
// Relay-on proof/close/eviction and relay-off proof cannot consume each other.
// b.5to/b.iyw merge: the time/id cuts do not replace the current-turn guard.
// Commit a new start after the old end sampled its row and read the id ceiling.
func TestRelayOffStoreProofSupersededBeforeDelete(t *testing.T) {
	s, _ := newRelayRow(t, "off", StateWorking)
	start := agentGate("UserPromptSubmit", "merge-session")
	start.ClaudeTurnStart, start.ClaudePromptID = true, tokenA
	if _, applied, err := s.ApplyHookTransitionResult(relayID, start, StateWorking, false, start.Event, "", false); err != nil || !applied.Applied {
		t.Fatalf("first start = %+v, %v", applied, err)
	}
	record := recordOff(t, s, relayID, "")
	gate := agentGate("Stop", start.SessionID)
	var err error
	gate.ClaudeEnd, err = s.SampleClaudeEnd(relayID)
	if err != nil || gate.ClaudeEnd == nil {
		t.Fatalf("end sample = %+v, %v", gate.ClaudeEnd, err)
	}
	gate.ClaudePromptID = tokenA
	called := false
	s.claudeEndBeforeEffectForTest = func(effect string) {
		if effect != "proof" {
			return
		}
		called = true
		start.ClaudePromptID = tokenB
		if _, applied, err := s.ApplyHookTransitionResult(relayID, start, StateWorking, false, start.Event, "", false); err != nil || !applied.Applied {
			t.Fatalf("competing start = %+v, %v", applied, err)
		}
	}
	proof := RequestProof{How: ProvenGoneTurnEnd, RecordedBefore: record.created.Add(2 * time.Second)}
	if n, err := s.ProveRelayOffPromptsGone(relayID, gate, proof); err != nil || n != 0 || !called {
		t.Fatalf("superseded proof = %d, %v, observed=%v; want no deletion", n, err, called)
	}
	wantOffRecords(t, s, relayID, record)
}

// b.n2z: retain attribution/launch checks with precise insert times: the
// in-second survivor is exactly at the cut, rather than implicitly legacy.
func TestRelayOffStoreProof(t *testing.T) {
	start := time.Date(2026, 10, 9, 12, 0, 0, 900_000_000, time.FixedZone("UTC+2", 2*3600))
	for _, tc := range []struct {
		name, agent, child, how string
		nullLaunch, noStart     bool
		want                    int
	}{
		{"main", AgentClaude, "", ProvenGoneTurnEnd, false, false, 0},
		{"main-null", AgentClaude, "", ProvenGoneTurnEnd, true, false, 0},
		{"child", AgentClaude, "child", ProvenGoneTurnEnd, false, false, 1},
		{"codex-main", AgentCodex, "", ProvenGoneTurnEnd, false, false, 0},
		{"codex-child", AgentCodex, "child", ProvenGoneTurnEnd, false, false, -1},
		{"tool", AgentClaude, "", ProvenGoneToolRan, false, false, -1},
		{"missing-start", AgentClaude, "", ProvenGoneTurnEnd, false, true, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, path := newRelayRow(t, "off", StateWorking)
			insertAt := start.Add(-time.Second)
			beforeEachExec(t, s, path, func(string) {}, &insertAt)
			if tc.agent == AgentCodex {
				makeRelayRowCodex(t, s, false)
			}
			if tc.nullLaunch {
				mustExec(t, s.db, `UPDATE spawns SET launch_token = NULL WHERE instance_id = ?`, relayID)
			}
			for i, child := range []string{"", "child", "another", tc.child, tc.child, tc.child} {
				at := start.Add(-time.Second)
				if i == 3 {
					at = start // equal millisecond stays unproven
				}
				if i == 4 {
					at = start.Add(time.Second)
				}
				insertAt = at
				r := recordOff(t, s, relayID, child)
				ageOff(t, s, r.id, at)
			}
			// The last, old-launch record is otherwise eligible. Both NULL and
			// non-NULL current tokens must exclude it without cleaning it up.
			mustExec(t, s.db, `UPDATE relay_off_prompts SET launch_token = 'older' WHERE record_id = (SELECT MAX(record_id) FROM relay_off_prompts)`)
			addOtherRelayRow(t, s)
			other := recordOff(t, s, otherRelayID, tc.child)
			before := offRecords(t, s, relayID)
			insertRelay(t, s, mainReq(tokenA))
			if _, err := s.ProveRequestsGone(relayID, agentGate("Stop", ""), turnEndProof()); err != nil {
				t.Fatal(err)
			}
			if err := s.inImmediateTx(relayID, func(ctx context.Context, conn *sql.Conn) error {
				_, err := closeOrphanedRequests(ctx, conn, relayID, DecisionReasonEnded, proofAt.UnixMilli())
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if _, applied, err := s.InsertRelayRequest(relayID, agentGate("PermissionRequest", ""), relayReq(tokenB), 1, DefaultLockWait); err != nil || !applied.Applied {
				t.Fatalf("relay eviction = %+v, %v", applied, err)
			}
			if _, err := s.GetPermissionRequest(relayID, tokenA); err == nil {
				t.Error("relay-only setup did not evict A")
			}
			wantOffRecords(t, s, relayID, before...)
			requests := requestDump(t, path)
			proof := RequestProof{How: tc.how, AgentID: tc.child, ToolUseID: "toolu_" + tokenB[:8], RecordedBefore: start, At: proofAt}
			if tc.noStart {
				proof.RecordedBefore = time.Time{}
			}
			n, err := s.ProveRelayOffPromptsGone(relayID, agentGate("Stop", ""), proof)
			want := append([]offRecord(nil), before...)
			if tc.want >= 0 {
				want = append(want[:tc.want], want[tc.want+1:]...)
			}
			if tc.noStart && !errors.Is(err, errTurnEndNoStart) || !tc.noStart && err != nil || n != int64(len(before)-len(want)) {
				t.Errorf("off proof = %d, %v; want %d, no-start=%v", n, err, len(before)-len(want), tc.noStart)
			}
			wantOffRecords(t, s, relayID, want...)
			wantOffRecords(t, s, otherRelayID, other)
			if !reflect.DeepEqual(requestDump(t, path), requests) {
				t.Error("off proof changed relay-on requests")
			}
		})
	}
}

// b.5to: a second real connection commits after MAX-id was read and before
// DELETE takes the writer. Time-eligible new rows and replaced owners survive.
func TestRelayOffStoreProofRaces(t *testing.T) {
	for _, race := range []string{"main-record", "child-record", "pane", "launch", "delete-fails"} {
		t.Run(race, func(t *testing.T) {
			s, path := newRelayRow(t, "off", StateWorking)
			child := ""
			if race == "child-record" {
				child = "child"
			}
			a := recordOff(t, s, relayID, child)
			proof := turnEndProof()
			proof.AgentID = child
			other, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			var b offRecord
			landed := false
			beforeEachExec(t, s, path, func(q string) {
				if landed || !strings.HasPrefix(q, "DELETE FROM relay_off_prompts") {
					return
				}
				landed = true
				switch race {
				case "main-record", "child-record":
					b = recordOff(t, other, relayID, child)
					ageOff(t, other, b.id, a.created)
					b.created = a.created // both eligible; only the id ceiling saves B
				case "pane":
					mustExec(t, other.db, `UPDATE spawns SET pane_pid = pane_pid + 1 WHERE instance_id = ?`, relayID)
				case "launch":
					mustExec(t, other.db, `UPDATE spawns SET launch_token = 'replacement' WHERE instance_id = ?`, relayID)
				case "delete-fails":
					mustExec(t, other.db, `CREATE TRIGGER off_proof_failure BEFORE DELETE ON relay_off_prompts BEGIN SELECT RAISE(ABORT, 'off proof failed'); END`)
				}
			})
			n, err := s.ProveRelayOffPromptsGone(relayID, agentGate("Stop", ""), proof)
			if !landed || (err != nil) != (race == "delete-fails") {
				t.Fatalf("proof race reached=%v, err=%v", landed, err)
			}
			if b.id != 0 {
				if n != 1 {
					t.Errorf("proof crossed MAX-id read: deleted %d; want only A", n)
				}
				wantOffRecords(t, s, relayID, b)
			} else {
				if n != 0 {
					t.Errorf("proof ignored write-time ownership/failure: deleted %d", n)
				}
				wantOffRecords(t, s, relayID, a)
			}
		})
	}
}

// b.5to R1-1: keep a real record transaction uncommitted through the proof's
// pre-write read and native SQLite busy callback, then commit and finish the
// same DELETE. The callback is observed, never replaced by a synthetic retry.
// b.n2z: inject the SQL admission clock too, so the ID case's pending row
// remains time-eligible after precise relay-off inserts are introduced.
func TestRelayOffStoreProofWaitsForWriter(t *testing.T) {
	start := time.Date(2026, 10, 9, 12, 0, 0, 900_000_000, time.UTC)
	for _, cut := range []string{"id", "same-second", "later"} {
		t.Run(cut, func(t *testing.T) {
			s, path := newRelayRow(t, "off", StateWorking)
			insertAt := start.Add(-time.Second)
			beforeEachExec(t, s, path, func(string) {}, &insertAt)
			var before, survivors []offRecord
			pendingTime := start.Add(-time.Second).Truncate(time.Second)
			if cut != "id" {
				// B is at the precise cut (or later), while its display timestamp
				// stays at whole seconds as it did before b.n2z.
				insertAt = start
				if cut == "later" {
					insertAt = start.Add(time.Second)
				}
				b := recordOff(t, s, relayID, "")
				pendingTime = start.Truncate(time.Second)
				if cut == "later" {
					pendingTime = pendingTime.Add(time.Second)
				}
				ageOff(t, s, b.id, pendingTime)
				b.created = pendingTime
				before, survivors = append(before, b), append(survivors, b)
			}
			// A's higher ID puts B below the captured ceiling: only the time
			// cut protects B when the contended DELETE eventually executes.
			insertAt = start.Add(-time.Second)
			a := recordOff(t, s, relayID, "")
			ageOff(t, s, a.id, start.Add(-time.Second))
			a.created = start.Add(-time.Second).Truncate(time.Second)
			before = append(before, a)
			// A fixture trigger gives the pending INSERT an injected timestamp
			// inside its transaction. In the ID case both A and C are eligible;
			// in the time cases B and C are in the proof's second or later.
			mustExec(t, s.db, fmt.Sprintf(`CREATE TRIGGER age_pending_off AFTER INSERT ON relay_off_prompts
 BEGIN UPDATE relay_off_prompts SET created_at = '%s' WHERE record_id = NEW.record_id; END`, storeTimestamp(pendingTime)))
			pending := a
			pending.id = a.id + 1
			pending.input = `{"pending":true}`
			pending.created = pendingTime
			survivors = append(survivors, pending)
			writer, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer writer.Close()
			boundary := installDeadlineBoundary(t, writer, path)
			boundary.now = &pendingTime
			park, commit, ready := nativeBarrier(t)
			defer commit()
			committed := make(chan struct{})
			boundary.before = func(_ context.Context, q string) error {
				if q == "COMMIT" {
					park()
				}
				return nil
			}
			boundary.afterCommit = func(context.Context) error { close(committed); return nil }
			writerDone := make(chan error, 1)
			go func() {
				out, applied, err := writer.ApplyRelayOffPermission(relayID, agentGate("PermissionRequest", ""),
					RelayOffPrompt{ToolName: pending.tool, ToolInput: pending.input}, "", false)
				if err == nil && (out != UpsertUpdated || !applied.Applied) {
					err = fmt.Errorf("pending record = %s, %+v; want applied", out, applied)
				}
				writerDone <- err
			}()
			awaitNativeEvent(t, ready, "pending record before COMMIT")
			wantOffRecords(t, s, relayID, before...) // the new row is still invisible
			attempted := make(chan struct{})
			beforeEachExec(t, s, path, func(q string) {
				if strings.HasPrefix(q, "DELETE FROM relay_off_prompts") {
					select {
					case <-committed:
						t.Error("competing record committed before proof attempted DELETE")
					default:
					}
					close(attempted)
				}
			})
			type proofResult struct {
				n   int64
				err error
			}
			proofDone := make(chan proofResult, 1)
			go func() {
				n, err := s.ProveRelayOffPromptsGone(relayID, agentGate("Stop", ""),
					RequestProof{How: ProvenGoneTurnEnd, RecordedBefore: start, At: proofAt})
				proofDone <- proofResult{n, err}
			}()
			awaitNativeEvent(t, attempted, "proof DELETE with writer still held")
			// Entry alone does not prove SQLite has tried the lock. Observe the
			// real proof in its native busy callback before releasing the writer.
			// The pinned driver's Linux nanosleep is an OS syscall, invisible to
			// synctest; sampling the stack neither sleeps nor changes its retry.
			watchdog := time.NewTimer(2 * time.Second)
			defer watchdog.Stop()
			stacks := make([]byte, 64<<10)
			waiting := false
			for !waiting {
				select {
				case <-watchdog.C:
					t.Fatal("proof did not enter SQLite's native busy callback")
				case got := <-proofDone:
					t.Fatalf("proof finished before pending record COMMIT: deleted %d, err=%v", got.n, got.err)
				default:
				}
				n := runtime.Stack(stacks, true)
				if n == len(stacks) {
					stacks = make([]byte, 2*len(stacks))
					continue
				}
				for _, stack := range strings.Split(string(stacks[:n]), "\n\n") {
					if strings.Contains(stack, "store.(*Store).ProveRelayOffPromptsGone(") &&
						strings.Contains(stack, "sqlite/lib._sqliteDefaultBusyCallback(") {
						waiting = true
						break
					}
				}
				runtime.Gosched()
			}
			select {
			case <-committed:
				t.Fatal("competing record committed before proof reached SQLite busy wait")
			default:
			}
			commit()
			if err := <-writerDone; err != nil {
				t.Fatal(err)
			}
			got := <-proofDone
			if got.err != nil || got.n != 1 {
				t.Errorf("proof crossed %s cut after writer commit: deleted %d, err=%v; want only A", cut, got.n, got.err)
			}
			wantOffRecords(t, s, relayID, survivors...)
		})
	}
}

// b.5to: returning successfully while the independent writer is still held
// proves no write was attempted; a zero DELETE count alone would not do so.
func TestRelayOffStoreProofNoWrite(t *testing.T) {
	for _, kind := range []string{"absent", "empty", "old-only"} {
		t.Run(kind, func(t *testing.T) {
			s, path := newRelayRow(t, "off", StateWorking)
			if kind != "absent" {
				r := recordOff(t, s, relayID, "")
				if kind == "empty" {
					mustExec(t, s.db, `DELETE FROM relay_off_prompts`)
				} else {
					mustExec(t, s.db, `UPDATE relay_off_prompts SET launch_token = NULL WHERE record_id = ?`, r.id)
				}
			}
			before := dbDump(t, path)
			release := holdStoreLock(t, path)
			defer release()
			type result struct {
				n   int64
				err error
			}
			done := make(chan result, 1)
			go func() {
				n, err := s.ProveRelayOffPromptsGone(relayID, agentGate("Stop", ""), turnEndProof())
				done <- result{n, err}
			}()
			select {
			case got := <-done:
				if got.n != 0 || got.err != nil {
					t.Errorf("no-match proof under writer = %+v; want no write", got)
				}
			case <-time.After(2 * time.Second):
				release()
				<-done
				t.Fatal("no-match proof waited for writer release")
			}
			if !reflect.DeepEqual(dbDump(t, path), before) {
				t.Error("no-match proof changed records or schema")
			}
		})
	}
}
