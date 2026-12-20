package store

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// b.syg: a compaction hold is independent of lifecycle confirmation and keeps
// a generation tombstone after clearing, so the next compact cannot reuse it.
func TestClaudeCompactionLifecycle(t *testing.T) {
	s, path, id := ctRow(t)
	at := time.Unix(1900000000, 0)
	before := busyLaunchRow(t, s, id)
	sample, err := s.SampleClaudeCompaction(id)
	if err != nil || sample == nil {
		t.Fatalf("eligible initial sample = %+v, %v; want bound inactive generation zero", sample, err)
	}
	if sample.Active || sample.Generation != 0 || sample.Token != before.Identity.Token || sample.Session != before.SessionID ||
		sample.Life != before.LifeNumber || sample.Starts != before.TurnStarts || sample.ParentPID != before.Identity.PanePID || sample.ParentStart != before.Identity.PaneStarttime {
		t.Fatalf("initial binding = %+v; row = %+v", sample, before)
	}
	for generation := int64(1); generation <= 2; generation++ {
		if ok, err := s.SetClaudeCompactionHold(context.Background(), id, agentGate("PreCompact", cxSession), at); err != nil || !ok {
			t.Fatalf("set generation %d = %v, %v; want true", generation, ok, err)
		}
		setRow := busyLaunchRow(t, s, id)
		if !reflect.DeepEqual(setRow.StateConfirmation(SettleRead{}), before.StateConfirmation(SettleRead{})) || setRow.StateChangedMillis != before.StateChangedMillis {
			t.Fatal("PreCompact restamped lifecycle confirmation")
		}
		hold, err := s.ReadClaudeCompactionHold(id)
		if err != nil || hold == nil {
			t.Fatalf("active hold = %+v, %v", hold, err)
		}
		if !hold.Active || hold.Generation != generation || hold.ClaudeEndSample != sample.ClaudeEndSample {
			t.Fatalf("hold = %+v; want active generation %d with original launch binding", hold, generation)
		}
		// Read APIs grant no write authority and must leave every table alone.
		dump := dbDump(t, path)
		entry, err := s.SampleClaudeCompaction(id)
		if err != nil || !reflect.DeepEqual(entry, hold) || !reflect.DeepEqual(dump, dbDump(t, path)) {
			t.Fatalf("read-only sample = %+v, %v; want %+v and no writes", entry, err, hold)
		}
		for clear := 0; clear < 2; clear++ {
			ok, err := s.ClearClaudeCompactionHold(context.Background(), id, agentGate("PostCompact", cxSession), entry, at.Add(time.Second))
			if err != nil || ok != (clear == 0) {
				t.Fatalf("clear %d = %v, %v; want first clear only", clear, ok, err)
			}
		}
		if hold, err := s.ReadClaudeCompactionHold(id); err != nil || hold != nil {
			t.Fatalf("cleared hold = %+v, %v; want nil", hold, err)
		}
		sample, err = s.SampleClaudeCompaction(id)
		if err != nil || sample == nil || sample.Active || sample.Generation != generation {
			t.Fatalf("cleared sample = %+v, %v; want inactive generation %d", sample, err, generation)
		}
		after := busyLaunchRow(t, s, id)
		if after.State != before.State || after.TurnStarts != before.TurnStarts ||
			!reflect.DeepEqual(after.StateConfirmation(SettleRead{}), before.StateConfirmation(SettleRead{})) || after.StateChangedMillis != before.StateChangedMillis {
			t.Fatal("setting/clearing compaction changed lifecycle confirmation, state or real turn counter")
		}
		at = at.Add(2 * time.Second)
	}
}

// b.syg: only an owned, covered, unended Claude route can establish a hold.
func TestClaudeCompactionSetEligibility(t *testing.T) {
	for _, change := range []string{"eligible", "typed", "ended", "foreign parent", "foreign start", "foreign session"} {
		t.Run(change, func(t *testing.T) {
			s, path, id := ctRow(t)
			g := agentGate("PreCompact", cxSession)
			switch change {
			case "typed":
				id = "typed-compaction"
				if err := insertAgentRow(s, Spawn{InstanceID: id, Agent: AgentClaude, CWD: t.TempDir(), RelayMode: "off", LaunchCoverage: BusySendNotCovered}); err != nil {
					t.Fatal(err)
				}
				if err := agentSessionStart(s, id, cxSession, filepath.Join(t.TempDir(), cxSession+".jsonl"), true); err != nil {
					t.Fatal(err)
				}
			case "ended":
				if err := agentHook(s, id, StateEnded, false, "SessionEnd"); err != nil {
					t.Fatal(err)
				}
			case "foreign parent":
				g = foreignGate("PreCompact", cxSession)
			case "foreign start":
				g.ParentStart = "foreign"
			case "foreign session":
				g.SessionID = cxNextTurn
			}
			before := dbDump(t, path)
			ok, err := s.SetClaudeCompactionHold(context.Background(), id, g, time.Unix(1900000000, 0))
			if err != nil || ok != (change == "eligible") {
				t.Fatalf("set = %v, %v; eligible = %t", ok, err, change == "eligible")
			}
			if change != "eligible" && !reflect.DeepEqual(before, dbDump(t, path)) {
				t.Fatal("ineligible set changed store")
			}
		})
	}
}

// b.syg: evidence rebuilds keep the independent hold; only a real new-session
// SessionStart (/clear) invalidates its binding. Transcript recovery is no clear.
func TestClaudeCompactionEvidencePreservation(t *testing.T) {
	for _, writer := range []string{"state-changing tool", "permission", "clear session"} {
		t.Run(writer, func(t *testing.T) {
			s, _, id := ctRow(t)
			if writer == "state-changing tool" {
				if err := agentHook(s, id, StateAskUser, false, "Notification"); err != nil {
					t.Fatal(err)
				}
			}
			if ok, err := s.SetClaudeCompactionHold(context.Background(), id, agentGate("PreCompact", cxSession), time.Unix(1900000000, 0)); err != nil || !ok {
				t.Fatalf("set = %v, %v; want true", ok, err)
			}
			before, err := s.ReadClaudeCompactionHold(id)
			if err != nil || before == nil {
				t.Fatalf("hold = %+v, %v", before, err)
			}
			switch writer {
			case "state-changing tool":
				if err := agentHook(s, id, StateWorking, false, "PostToolUse"); err != nil {
					t.Fatal(err)
				}
			case "permission":
				if err := agentPermissionRequest(s, id, "compaction-permission", "Bash", "{}", 10, ""); err != nil {
					t.Fatal(err)
				}
			case "clear session":
				if err := agentSessionStart(s, id, cxNextTurn, filepath.Join(t.TempDir(), cxNextTurn+".jsonl"), true); err != nil {
					t.Fatal(err)
				}
			}
			after, err := s.ReadClaudeCompactionHold(id)
			if err != nil {
				t.Fatal(err)
			}
			if writer == "clear session" {
				if after != nil {
					t.Fatalf("/clear kept old hold: %+v", after)
				}
				return
			}
			if !reflect.DeepEqual(after, before) {
				t.Fatalf("%s erased/changed hold: %+v -> %+v", writer, before, after)
			}
		})
	}
}

// b.syg: transcript recovery may end the real turn without clearing compaction
// or issuing an ordinary hint. Once cleared, the same recovery path hints once.
func TestClaudeCompactionRecoveryHint(t *testing.T) {
	for _, clear := range []bool{false, true} {
		t.Run(map[bool]string{false: "hold", true: "cleared"}[clear], func(t *testing.T) {
			s, _, id := ctRow(t)
			admitted, err := s.AdmitBusySend(BusySendAdmissionRequest{InstanceID: id, Text: []byte("held through transcript recovery")})
			if err != nil || admitted.Outcome != BusySendAdmitted || admitted.WakePath == "" {
				t.Fatalf("covered admission = %+v, %v", admitted, err)
			}
			at := time.Unix(1900000000, 0)
			if ok, err := s.SetClaudeCompactionHold(context.Background(), id, agentGate("PreCompact", cxSession), at); err != nil || !ok {
				t.Fatalf("set = %v, %v; want true", ok, err)
			}
			hold, err := s.SampleClaudeCompaction(id)
			if err != nil || hold == nil || !hold.Active {
				t.Fatalf("sample = %+v, %v", hold, err)
			}
			if clear {
				if ok, err := s.ClearClaudeCompactionHold(context.Background(), id, agentGate("PostCompact", cxSession), hold, at.Add(time.Second)); err != nil || !ok {
					t.Fatalf("clear = %v, %v", ok, err)
				}
			}
			sample := ctSample(t, s, id)
			// b.svg: execution time is incidental; keep zero-wait admission.
			applied, wake, err := s.WithImmediateWorkBudgetForTest(30*time.Second).EndClaudeTurnSample(sample, 0)
			want := ""
			if clear {
				want = admitted.WakePath
			}
			if err != nil || !applied || wake != want {
				t.Fatalf("recovery = %v, %q, %v; want applied with hint %q", applied, wake, err, want)
			}
			after, err := s.ReadClaudeCompactionHold(id)
			if err != nil || clear && after != nil || !clear && !reflect.DeepEqual(after, hold) {
				t.Fatalf("recovery changed hold: %+v, %v", after, err)
			}
			// b.svg: execution time is incidental; keep zero-wait admission.
			if again, wake, err := s.WithImmediateWorkBudgetForTest(30*time.Second).EndClaudeTurnSample(sample, 0); err != nil || again || wake != "" {
				t.Fatalf("repeat recovery = %v, %q, %v; want no second hint", again, wake, err)
			}
		})
	}
}

// b.syg: failed launch restores may recover ordinary evidence but never revive
// an old hold; publishing a fresh token starts again at generation zero.
func TestClaudeCompactionLaunchReplacement(t *testing.T) {
	for _, kind := range []string{"resume", "reuse"} {
		for _, finish := range []string{"failed restore", "new launch"} {
			t.Run(kind+"/"+finish, func(t *testing.T) {
				s, _, id := ctRow(t)
				if ok, err := s.SetClaudeCompactionHold(context.Background(), id, agentGate("PreCompact", cxSession), time.Unix(1900000000, 0)); err != nil || !ok {
					t.Fatalf("set = %v, %v; want true", ok, err)
				}
				// Model an older lifecycle writer that kept the optional member in
				// an otherwise applicable ended confirmation. Do not synthesize a hold.
				seedLegacyEndedStateEvidence(t, s, id)
				old := busyLaunchRow(t, s, id)
				if old.PriorStateEvidence() == "" {
					t.Fatal("legacy ended record is not applicable; restore test would be vacuous")
				}
				prior, _, err := s.ReadForReuse(id)
				if err != nil {
					t.Fatal(err)
				}
				v := busyLaunchStage(t, s, id, kind, AgentClaude, "1122334455667788")
				if finish == "failed restore" {
					var res CondResult
					if kind == "reuse" {
						res, err = s.RestoreAfterFailedReuse(id, v, prior.Life, time.Unix(3, 0))
					} else {
						res, err = s.RestoreAfterFailedResume(id, v, ResumePrior{State: old.State, Identity: old.Identity, TurnStarts: old.TurnStarts, StateEvidence: old.PriorStateEvidence()})
					}
					if err != nil || res != CondApplied {
						t.Fatalf("restore = %v, %v", res, err)
					}
					row := busyLaunchRow(t, s, id)
					if record, valid := decodeClaudeCompactionRecord(row.StateEvidence); valid && record.Active {
						t.Fatalf("failed %s restored active hold metadata: %+v", kind, record)
					}
					return
				}
				if res, err := s.RecordLaunchIdentity(id, v, "1122334455667788", testPane()); err != nil || res != CondApplied {
					t.Fatalf("publish = %v, %v", res, err)
				}
				if err := agentSessionStart(s, id, cxSession, filepath.Join(t.TempDir(), cxSession+".jsonl"), true); err != nil {
					t.Fatal(err)
				}
				sample, err := s.SampleClaudeCompaction(id)
				if err != nil || sample == nil || sample.Active || sample.Generation != 0 || sample.Token != "1122334455667788" {
					t.Fatalf("fresh launch inherited old hold: %+v, %v", sample, err)
				}
			})
		}
	}
}
