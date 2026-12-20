package store

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func ctStart(t *testing.T, s *Store, id, prompt string) {
	t.Helper()
	g := agentGate("UserPromptSubmit", cxSession)
	g.ClaudeTurnStart, g.ClaudePromptID = true, prompt
	_, a, err := s.ApplyHookTransitionResult(id, g, StateWorking, false, g.Event, "", false)
	if err != nil || !a.Applied {
		t.Fatalf("start = %+v, %v", a, err)
	}
}

func ctRow(t *testing.T) (*Store, string, string) {
	t.Helper()
	s, path := openTempStore(t)
	id := "claude-turn"
	if err := insertAgentRow(s, Spawn{InstanceID: id, Agent: AgentClaude, CWD: t.TempDir(), RelayMode: "off"}); err != nil {
		t.Fatal(err)
	}
	if err := agentSessionStart(s, id, cxSession, filepath.Join(t.TempDir(), cxSession+".jsonl"), true); err != nil {
		t.Fatal(err)
	}
	ctStart(t, s, id, cxTurnID)
	return s, path, id
}

func ctSample(t *testing.T, s *Store, id string) ClaudeTurnSample {
	t.Helper()
	ts, err := s.ClaudeTurnSamples(id)
	if err != nil || len(ts) != 1 {
		t.Fatalf("ClaudeTurnSamples = %+v, %v", ts, err)
	}
	return ts[0]
}

// b.x5p: a start, state or independently revised evidence during transcript
// observation cannot be overwritten by the old sample, even if text repeats.
func TestClaudeTurnSampleGuards(t *testing.T) {
	for _, change := range []string{"none", "start", "same prompt start", "hook", "session", "path", "life", "launch", "permission", "observation", "old writer", "sample prompt"} {
		t.Run(change, func(t *testing.T) {
			s, path, id := ctRow(t)
			sample := ctSample(t, s, id)
			switch change {
			case "start":
				ctStart(t, s, id, cxNextTurn)
			case "same prompt start":
				ctStart(t, s, id, cxTurnID)
			case "hook":
				if err := agentHook(s, id, StateWorking, false, "PostToolUse"); err != nil {
					t.Fatal(err)
				}
			case "sample prompt":
				sample.PromptID = cxNextTurn
			case "none":
			default:
				set := map[string]string{"session": "session_id='changed'", "path": "jsonl_path='/other'", "life": "life_number=life_number+1", "launch": "launch_token='bbbbbbbbbbbbbbbb'", "permission": "permission_epoch=permission_epoch+1", "observation": "observation_version=observation_version+1", "old writer": "state_evidence=json_remove(state_evidence,'$.claude_turn')"}[change]
				if _, err := s.db.Exec("UPDATE spawns SET "+set+" WHERE instance_id=?", id); err != nil {
					t.Fatal(err)
				}
			}
			before := cxRawRow(t, s, path, id)
			mark := TrailMark(t)
			// b.svg: execution time is incidental; keep zero-wait admission.
			ok, wake, err := s.WithImmediateWorkBudgetForTest(30*time.Second).EndClaudeTurnSample(sample, 0)
			if err != nil || ok != (change == "none") || wake != "" {
				t.Fatalf("end = %v %q %v", ok, wake, err)
			}
			after := cxRawRow(t, s, path, id)
			lines := TrailEventsSince(t, mark, "ad.spawn.state_transition", id)
			if !ok {
				if !reflect.DeepEqual(before, after) || len(lines) != 0 {
					t.Fatal("stale end wrote state or trail")
				}
				return
			}
			row, err := s.GetSpawn(id)
			if err != nil || row.State != StateWaiting || row.FamilyState != StateWaiting || row.StateConfirmation(SettleRead{}).Source != EvidenceTranscript || after["last_seen_at"] != before["last_seen_at"] || len(lines) != 1 {
				t.Fatalf("recovery = %+v, %v, trail %d", row, err, len(lines))
			}
			// b.svg: execution time is incidental; keep zero-wait admission.
			if again, wake, err := s.WithImmediateWorkBudgetForTest(30*time.Second).EndClaudeTurnSample(sample, 0); err != nil || again || wake != "" {
				t.Fatalf("repeated end = %v %q %v", again, wake, err)
			}
		})
	}
}

// b.x5p: permission/tool transitions keep the same start, while a fresh
// missing identity, rotated session, completed turn or erased record cannot
// inherit it. This exercises the actual SQL writers, not JSON helpers alone.
func TestClaudeTurnPromptPreservation(t *testing.T) {
	s, _, id := ctRow(t)
	for _, state := range []string{StateAskUser, StateCheckPermission, StateWorking} {
		if err := agentHook(s, id, state, false, "PermissionRequest"); err != nil {
			t.Fatal(err)
		}
	}
	if got := ctSample(t, s, id); got.PromptID != cxTurnID || got.TurnStarts != 1 {
		t.Fatalf("preserved = %+v", got)
	}
	ctStart(t, s, id, "")
	if ts, err := s.ClaudeTurnSamples(id); err != nil || len(ts) != 0 {
		t.Fatalf("missing prompt inherited = %+v %v", ts, err)
	}
	ctStart(t, s, id, cxNextTurn)
	if got := ctSample(t, s, id); got.PromptID != cxNextTurn || got.TurnStarts != 3 {
		t.Fatalf("new start = %+v", got)
	}
	if err := agentHook(s, id, StateWaiting, false, "Stop"); err != nil {
		t.Fatal(err)
	}
	if err := agentHook(s, id, StateWorking, false, "PostToolUse"); err != nil {
		t.Fatal(err)
	}
	if ts, err := s.ClaudeTurnSamples(id); err != nil || len(ts) != 0 {
		t.Fatalf("completed turn inherited = %+v %v", ts, err)
	}
	ctStart(t, s, id, cxTurnID)
	if err := agentSessionStart(s, id, cxNextTurn, "/other.jsonl", true); err != nil {
		t.Fatal(err)
	}
	if ts, err := s.ClaudeTurnSamples(id); err != nil || len(ts) != 0 {
		t.Fatalf("session inherited = %+v %v", ts, err)
	}
}

// b.x5p: a held UserPromptSubmit replaces identity/counter atomically without
// changing the permission state; once the dialog is gone its prompt remains.
func TestClaudeTurnHeldStart(t *testing.T) {
	s, _, id := ctRow(t)
	if err := agentPermissionRequest(s, id, "claude-turn-request", "Bash", "{}", 10, ""); err != nil {
		t.Fatal(err)
	}
	if err := agentHook(s, id, StateCheckPermission, false, "PermissionRequest"); err != nil {
		t.Fatal(err)
	}
	ctStart(t, s, id, cxNextTurn)
	row, err := s.GetSpawn(id)
	if err != nil || row.State != StateCheckPermission || row.TurnStarts != 2 {
		t.Fatalf("held start = %+v %v", row, err)
	}
	if _, err := s.db.Exec("UPDATE permission_requests SET proven_gone_at=CURRENT_TIMESTAMP WHERE instance_id=?", id); err != nil {
		t.Fatal(err)
	}
	if err := agentHook(s, id, StateWorking, false, "PostToolUse"); err != nil {
		t.Fatal(err)
	}
	if got := ctSample(t, s, id); got.PromptID != cxNextTurn {
		t.Fatalf("held prompt lost: %+v", got)
	}
}

// b.x5p: a failed/ambiguous commit supplies no recovery or wake authority,
// even with eligible Held work and when SQLite committed before its ack was lost.
func TestClaudeTurnCommitOutcomes(t *testing.T) {
	for _, cut := range []string{"none", "stale", "busy", "statement", "commit"} {
		t.Run(cut, func(t *testing.T) {
			s, path, id := ctRow(t)
			admitted, err := s.AdmitBusySend(BusySendAdmissionRequest{InstanceID: id, Text: []byte("held through recovery")})
			if err != nil || admitted.Outcome != BusySendAdmitted || admitted.WakePath == "" {
				t.Fatalf("covered admission = %+v, %v; want Held work with a recorded wake", admitted, err)
			}
			sample := ctSample(t, s, id)
			injected := errors.New("injected Claude recovery failure")
			if cut == "stale" {
				ctStart(t, s, id, cxNextTurn)
			} else if cut == "busy" {
				other, err := Open(path)
				if err != nil {
					t.Fatal(err)
				}
				defer other.Close()
				conn, err := other.db.Conn(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close()
				if _, err = conn.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil {
					t.Fatal(err)
				}
				defer conn.ExecContext(context.Background(), "ROLLBACK")
			} else if cut == "statement" {
				ObserveDecisionBoundaryForTest(t, s, path, func(_ context.Context, q string) error {
					if strings.Contains(q, "UPDATE spawns") {
						return injected
					}
					return nil
				}, nil)
			} else if cut == "commit" {
				ObserveDecisionBoundaryForTest(t, s, path, nil, func(context.Context) error { return injected })
			}
			mark := TrailMark(t)
			// b.svg: busy and commit-outcome cells stay production; other cells borrow longer.
			subject := s
			if cut == "none" || cut == "stale" {
				subject = s.WithImmediateWorkBudgetForTest(30 * time.Second)
			}
			ok, wake, err := subject.EndClaudeTurnSample(sample, 0)
			wantWake, wantEvents := "", 0
			if cut == "none" {
				wantWake, wantEvents = admitted.WakePath, 1
			}
			wantError := cut == "busy" || cut == "statement" || cut == "commit"
			if ok != (cut == "none") || wake != wantWake || (err != nil) != wantError || CommitUnconfirmed(err) != (cut == "commit") || errors.Is(err, ErrStoreBusy) != (cut == "busy") {
				t.Fatalf("%s = %v %q %v", cut, ok, wake, err)
			}
			if got := len(TrailEventsSince(t, mark, "ad.spawn.state_transition", id)); got != wantEvents {
				t.Fatalf("transition count = %d; want %d", got, wantEvents)
			}
		})
	}
}

// b.x5p: compact SessionStart has a separate soft-refresh writer. It keeps
// a same-session prompt, but a new session must lose that old correlation.
func TestClaudeTurnCompactPromptIdentity(t *testing.T) {
	for _, session := range []string{cxSession, cxNextTurn} {
		t.Run(session, func(t *testing.T) {
			s, _, id := ctRow(t)
			g := agentGate("SessionStart", session)
			g.SessionStartSoftRefresh = true
			applied, err := fireSessionStart(s, id, g, filepath.Join(t.TempDir(), session+".jsonl"), true)
			if err != nil || !applied.Applied {
				t.Fatalf("compact start = %+v, %v", applied, err)
			}
			row, err := s.GetSpawn(id)
			if err != nil || row.State != StateWorking || row.SessionID != session || row.TurnStarts != 1 {
				t.Fatalf("compact row = %+v, %v", row, err)
			}
			samples, err := s.ClaudeTurnSamples(id)
			want := 0
			if session == cxSession {
				want = 1
			}
			if err != nil || len(samples) != want {
				t.Fatalf("compact samples = %+v, %v; want %d", samples, err, want)
			}
			if want == 1 && samples[0].PromptID != cxTurnID {
				t.Fatalf("same-session compact changed prompt: %+v", samples[0])
			}
			if session != cxSession {
				g = agentGate("SessionStart", cxSession)
				g.SessionStartSoftRefresh = true
				if _, err := fireSessionStart(s, id, g, row.JSONLPath, true); err != nil {
					t.Fatal(err)
				}
				if samples, err := s.ClaudeTurnSamples(id); err != nil || len(samples) != 0 {
					t.Fatalf("returning to old session resurrected prompt: %+v, %v", samples, err)
				}
			}
		})
	}
}

// b.x5p: raw recovery uses the ordinary settle record; a read's evidence
// follows its returned state, and repeat observations never restart the clock.
func TestClaudeTurnSettle(t *testing.T) {
	s, _, id := ctRow(t)
	s.SetSettleMs(10000)
	if _, err := s.db.Exec("UPDATE spawns SET state_changed_ms=state_changed_ms-30000 WHERE instance_id=?", id); err != nil {
		t.Fatal(err)
	}
	sample := ctSample(t, s, id)
	// b.svg: execution time is incidental; keep zero-wait admission.
	if ok, _, err := s.WithImmediateWorkBudgetForTest(30*time.Second).EndClaudeTurnSample(sample, 0); err != nil || !ok {
		t.Fatalf("end = %v %v", ok, err)
	}
	raw, err := s.GetSpawn(id)
	if err != nil {
		t.Fatal(err)
	}
	for _, delta := range []int64{0, 10000} {
		read := SettleRead{SettleMs: 10000, NowMs: raw.StateChangedMillis + delta}
		row, err := s.GetSpawnSettled(id, read)
		want, source := StateWorking, EvidenceAgentEvent
		if delta > 0 {
			want, source = StateWaiting, EvidenceTranscript
		}
		if err != nil || row.ReportedState != want || row.StateConfirmation(read).Source != source {
			t.Fatalf("settled %d = %+v %v", delta, row, err)
		}
	}
}
