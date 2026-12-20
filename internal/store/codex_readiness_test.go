package store_test

// b.e37: the persistence boundary for readiness, independent of log/process
// collection (covered by the API tests). All writes use the real SQLite store.
import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

func readinessSample(row store.Spawn) store.CodexReadinessSample {
	return store.CodexReadinessSample{InstanceID: row.InstanceID, Snapshot: row.Snapshot,
		Identity: row.Identity, LifeNumber: row.LifeNumber,
		ObservationVersion: row.ObservationVersion, PermissionEpoch: row.PermissionEpoch}
}

func readinessRow(t *testing.T, opts ...apitest.SpawnOption) (*v5Store, string, string) {
	t.Helper()
	f := newV5Store(t)
	id := hgSeed(t, f, hgRow{state: store.StatePending, opts: append([]apitest.SpawnOption{
		apitest.WithAgent(store.AgentCodex), apitest.WithNoPID(), apitest.WithProcStarttime(""),
		apitest.WithLifeNumber(3), apitest.WithRowVersion(9), apitest.WithPermissionEpoch(7),
		apitest.WithLaunchStartedAt(evidenceSeedMs), apitest.WithSettle(store.StatePending, evidenceSeedMs),
		apitest.WithLivenessNote("unreported"), apitest.WithIdleSince("2000-01-01 00:00:00"),
		apitest.WithLastSeenAt(time.Unix(946684800, 0)),
	}, opts...)})
	parent := f.seed(store.StateWaiting, "parent-session")
	if err := apitest.SeedParentChild(f.path, parent, id); err != nil {
		t.Fatal(err)
	}
	return f, id, parent
}

func assertReadinessUnchanged(t *testing.T, f *v5Store, id, parent string, before, ancestor map[string]any, mark int) {
	t.Helper()
	if after := hgRawRow(t, f, id); !reflect.DeepEqual(after, before) {
		t.Errorf("refused/rolled-back readiness changed row:\nbefore=%v\nafter=%v", before, after)
	}
	if after := hgRawRow(t, f, parent); !reflect.DeepEqual(after, ancestor) {
		t.Errorf("refused/rolled-back readiness changed ancestor:\nbefore=%v\nafter=%v", ancestor, after)
	}
	for _, event := range []string{"ad.spawn.state_transition", "ad.spawn.displayed_state_transition"} {
		if lines := store.TrailEventsSince(t, mark, event, id); len(lines) != 0 {
			t.Errorf("refused/rolled-back readiness emitted %s: %v", event, lines)
		}
	}
}

func TestCodexReadinessCommit(t *testing.T) {
	for _, tc := range []struct {
		name, note string
		settle     int64
	}{
		{"immediate", "unreported", 0},
		{"settling", "unreported", 60000},
		{"preserve other liveness note", "probe_eacces", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, id, parent := readinessRow(t, apitest.WithLivenessNote(tc.note), apitest.WithDisplayObservation(storedIdleScreen))
			f.s.SetSettleMs(tc.settle)
			before := stampEvidence(t, f, id)
			raw := hgRawRow(t, f, id)
			mark, lo := store.TrailMark(t), time.Now().UnixMilli()
			applied, err := f.s.MarkCodexReadySample(readinessSample(before), 0)
			hi := time.Now().UnixMilli()
			if err != nil || !applied {
				t.Fatalf("readiness applied=%v err=%v; want true", applied, err)
			}
			after := rvExamine(t, f, id)
			if after.State != store.StateWaiting || after.RowVersion != before.RowVersion+1 ||
				after.PermissionEpoch != before.PermissionEpoch+1 || after.ObservationVersion != before.ObservationVersion+1 ||
				after.LaunchStartedAtMillis != 0 || after.IdleSince != "" || after.PID != before.Identity.PanePID || after.ProcStarttime != before.Identity.PaneStarttime {
				t.Fatalf("wrong readiness companions: before=%+v after=%+v", before, after)
			}
			settled, _, settleErr := apitest.ReadSettle(f.path, id)
			if settleErr != nil {
				t.Fatal(settleErr)
			}
			if after.StateChangedMillis < lo-1 || after.StateChangedMillis > hi+1 || settled != store.StatePending {
				t.Errorf("wrong settling interval: %+v", after)
			}
			wantNote, wantSince := before.LivenessNote, before.LivenessUnverifiedSince
			if tc.note == "unreported" {
				wantNote, wantSince = "", ""
			}
			if after.LivenessNote != wantNote || after.LivenessUnverifiedSince != wantSince {
				t.Errorf("liveness=%q/%q; want %q/%q", after.LivenessNote, after.LivenessUnverifiedSince, wantNote, wantSince)
			}
			// Check every other column, so adding an unintended companion fails.
			gotRaw := hgRawRow(t, f, id)
			for _, column := range []string{"state", "pid", "proc_starttime", "launch_started_at", "idle_since", "liveness_note", "liveness_unverified_since", "row_version", "permission_epoch", "observation_version", "state_changed_ms", "settled_state", "state_evidence", "settled_evidence", "display_observation", "family_state", "family_settled_state", "family_changed_ms"} {
				delete(raw, column)
				delete(gotRaw, column)
			}
			if !reflect.DeepEqual(raw, gotRaw) {
				t.Errorf("readiness overwrote unrelated columns:\nbefore=%v\nafter=%v", raw, gotRaw)
			}
			if after.SessionID != "" || after.JSONLPath != "" || after.CodexStartup != nil || !after.LastSeenAt.Equal(before.LastSeenAt) {
				t.Errorf("readiness manufactured hook facts: %+v", after)
			}
			confirmation := after.StateConfirmation(store.SettleRead{})
			want := store.Confirmation{Status: store.ConfirmationConfirmed, Source: "agent_log", ConfirmedAtMillis: after.StateChangedMillis, CheckedAtMillis: after.StateChangedMillis}
			if confirmation != want {
				t.Errorf("state evidence=%+v; want %+v", confirmation, want)
			}
			for _, rowID := range []string{id, parent} {
				state, _, _, err := apitest.ReadFamilyHistory(f.path, rowID)
				if err != nil || state != store.StateWaiting {
					t.Errorf("family %s=%s %v; want waiting", rowID, state, err)
				}
			}
			// A raw-pending row cannot show idle_screen. Its stale observation is
			// discarded without inventing a display-exit event.
			if after.DisplayObservation != "" || after.CommittedDisplay().State != store.StateWaiting {
				t.Errorf("stale display survived: %+v", after.CommittedDisplay())
			}
			lines := store.TrailEventsSince(t, mark, "ad.spawn.state_transition", id)
			if len(lines) != 1 {
				t.Fatalf("transitions=%v; want exactly one", lines)
			}
			for k, v := range map[string]any{"instance_id": id, "prior_state": "pending", "new_state": "waiting", "triggering_event_name": "codex_ready", "cause": "codex_tui_readiness_marker", "soft_refresh": false, "source": "ad_spawn_store"} {
				if lines[0][k] != v {
					t.Errorf("transition %s=%v; want %v", k, lines[0][k], v)
				}
			}
			if tc.settle > 0 {
				for _, age := range []int64{0, tc.settle} {
					view := store.SettleRead{SettleMs: tc.settle, NowMs: after.StateChangedMillis + age}
					row, err := f.s.GetSpawnSettled(id, view)
					if err != nil {
						t.Fatal(err)
					}
					state, source := store.StatePending, store.EvidenceAgentEvent
					if age == tc.settle {
						state, source = store.StateWaiting, "agent_log"
					}
					if row.ReportedState != state || row.StateConfirmation(view).Source != source {
						t.Errorf("settled age %d: state=%s evidence=%+v", age, row.ReportedState, row.StateConfirmation(view))
					}
				}
			}
			beforeRepeat, ancestor, repeatMark := hgRawRow(t, f, id), hgRawRow(t, f, parent), store.TrailMark(t)
			for _, sample := range []store.CodexReadinessSample{readinessSample(before), readinessSample(after)} {
				if applied, err := f.s.MarkCodexReadySample(sample, 0); err != nil || applied {
					t.Errorf("repeat=%v %v; want false", applied, err)
				}
			}
			assertReadinessUnchanged(t, f, id, parent, beforeRepeat, ancestor, repeatMark)
		})
	}
}

func TestCodexReadinessFences(t *testing.T) {
	for _, field := range []string{"row revision", "started at", "session", "pid", "process start", "tmux name", "life", "observation", "permission", "token", "socket", "server pid", "server start", "server identity", "pane", "pane pid", "pane start", "missing token", "missing pane", "missing pane pid", "missing pane start", "absent row"} {
		t.Run(field, func(t *testing.T) {
			f, id, parent := readinessRow(t)
			sample := readinessSample(rvExamine(t, f, id))
			switch field {
			case "row revision":
				sample.Snapshot.RowVersion++
			case "started at":
				sample.Snapshot.StartedAt += "0"
			case "session":
				sample.Snapshot.SessionID = "other"
			case "pid":
				sample.Snapshot.PID++
			case "process start":
				sample.Snapshot.ProcStarttime = "other"
			case "tmux name":
				sample.Snapshot.TmuxSessionName += "other"
			case "life":
				sample.LifeNumber++
			case "observation":
				sample.ObservationVersion++
			case "permission":
				sample.PermissionEpoch++
			case "token":
				sample.Identity.Token = "b2b2b2b2b2b2b2b2"
			case "socket":
				sample.Identity.Socket += "other"
			case "server pid":
				sample.Identity.ServerPID++
			case "server start":
				sample.Identity.ServerStart++
			case "server identity":
				sample.Identity.ServerStarttime = "other"
			case "pane":
				sample.Identity.PaneID = "%999"
			case "pane pid":
				sample.Identity.PanePID++
			case "pane start":
				sample.Identity.PaneStarttime = "other"
			case "missing token":
				sample.Identity.Token = ""
			case "missing pane":
				sample.Identity.PaneID = ""
			case "missing pane pid":
				sample.Identity.PanePID = 0
			case "missing pane start":
				sample.Identity.PaneStarttime = ""
			case "absent row":
				sample.InstanceID = "absent"
			}
			before, ancestor, mark := hgRawRow(t, f, id), hgRawRow(t, f, parent), store.TrailMark(t)
			if applied, err := f.s.MarkCodexReadySample(sample, 0); err != nil || applied {
				t.Fatalf("mismatched %s applied=%v %v", field, applied, err)
			}
			assertReadinessUnchanged(t, f, id, parent, before, ancestor, mark)
		})
	}
}

func TestCodexReadinessIneligible(t *testing.T) {
	for _, condition := range []string{"claude", "cursor", "working", "waiting", "check_permission", "ended", "missing", "provenance_conflict", "end report before sample"} {
		t.Run(condition, func(t *testing.T) {
			opts := []apitest.SpawnOption{}
			if condition == "end report before sample" {
				identity, err := apitest.ContextWriter(os.Getpid())
				if err != nil {
					t.Fatal(err)
				}
				opts = append(opts, apitest.WithLaunchIdentity(identity))
			}
			if condition == "claude" || condition == "cursor" {
				opts = append(opts, apitest.WithAgent(condition))
			}
			if condition == "provenance_conflict" {
				opts = append(opts, apitest.WithLivenessNote(condition))
			}
			f, id, parent := readinessRow(t, opts...)
			switch condition {
			case "claude", "cursor", "provenance_conflict":
			case "end report before sample":
				outcome, applied, err := erEndReport(f, id, hgAgentParent(t, f, id))
				if err != nil || outcome != store.UpsertUpdated || !applied.Applied {
					t.Fatalf("end report=%v %+v %v", outcome, applied, err)
				}
			default:
				gate := hgGate("Stop", hgAgentParent(t, f, id), "")
				applied, err := f.s.ApplyHookTransition(id, gate, condition, false, gate.Event, "", false)
				if err != nil || !applied.Applied {
					t.Fatalf("hook=%+v %v", applied, err)
				}
			}
			row := rvExamine(t, f, id)
			before, ancestor, mark := hgRawRow(t, f, id), hgRawRow(t, f, parent), store.TrailMark(t)
			if applied, err := f.s.MarkCodexReadySample(readinessSample(row), 0); err != nil || applied {
				t.Fatalf("ineligible %s applied=%v %v", condition, applied, err)
			}
			assertReadinessUnchanged(t, f, id, parent, before, ancestor, mark)
		})
	}
}

// Real competing writers run at the existing pre-UPDATE seam. The reverse
// ordering checks that readiness does not prevent subsequent hooks or reuse.
func TestCodexReadinessCompetingWrites(t *testing.T) {
	for _, change := range []string{"SessionStart", "SessionEnd", "end transition", "liveness", "observation", "permission", "reuse", "reuse other agent", "readiness"} {
		for _, first := range []bool{false, true} {
			if first && change == "observation" {
				continue
			}
			name := change + " before readiness"
			if first {
				name = "readiness before " + change
			}
			t.Run(name, func(t *testing.T) {
				f, id, parent := readinessRow(t, apitest.WithDisplayObservation(storedIdleScreen))
				sample := readinessSample(rvExamine(t, f, id))
				changeRow := func() {
					row := rvExamine(t, f, id)
					switch change {
					case "SessionStart":
						sessionStart(hgHookSession, hgHookPath, true)(t, f, id)
					case "SessionEnd", "end transition", "reuse", "reuse other agent":
						outcome, applied, err := erEndReport(f, id, hgAgentParent(t, f, id))
						if err != nil || outcome != store.UpsertUpdated || !applied.Applied {
							t.Fatalf("end report=%v %+v %v", outcome, applied, err)
						}
						if change == "SessionEnd" {
							break
						}
						row = rvExamine(t, f, id)
						if _, result, err := f.s.MarkEndedIfSameLife(id, row.Snapshot); err != nil || result != store.CondApplied {
							t.Fatalf("end=%v %v", result, err)
						}
						if change == "end transition" {
							break
						}
						row = rvExamine(t, f, id)
						fresh := store.Spawn{Agent: store.AgentCodex, CWD: t.TempDir(), RelayMode: "off", StartedAt: time.Now(), LaunchStartedAtMillis: time.Now().UnixMilli(), Identity: store.LaunchIdentity{Token: "b2b2b2b2b2b2b2b2", Socket: row.Identity.Socket}}
						if change == "reuse other agent" {
							fresh.Agent = store.AgentCursor
						}
						fresh = storefix.WithExit(t, f.s, id, fresh)
						if result, _, _, err := f.s.ResetForReuse(id, row.Snapshot, row.Agent, fresh); err != nil || result != store.CondApplied {
							t.Fatalf("reuse=%v %v", result, err)
						}
					case "liveness":
						if _, result, err := f.s.MarkMissingIfSameLife(id, row.Snapshot); err != nil || result != store.CondApplied {
							t.Fatalf("missing=%v %v", result, err)
						}
					case "observation":
						observeUnlessBusy(t, f.s, row, nil, time.Now())
						if rvExamine(t, f, id).ObservationVersion <= row.ObservationVersion {
							t.Fatal("observation did not advance; race is vacuous")
						}
					case "permission":
						if applied, err := f.s.UpsertOpenPermissionRequest(id, hgGate("PermissionRequest", hgAgentParent(t, f, id), ""), storefix.TestRequestTokenA, "Bash", `{}`, 0, ""); err != nil || !applied.Applied {
							t.Fatalf("permission=%+v %v", applied, err)
						}
						if applied := storefix.ApplyAgentHook(t, f.s, id, "PermissionRequest", ""); !applied.Applied {
							t.Fatal("permission state transition refused")
						}
					case "readiness":
						if applied, err := f.s.MarkCodexReadySample(readinessSample(row), 0); err != nil || applied == first {
							t.Fatalf("competing readiness=%v %v; want %v", applied, err, !first)
						}
					}
				}
				if first {
					if applied, err := f.s.MarkCodexReadySample(sample, 0); err != nil || !applied {
						t.Fatalf("first readiness=%v %v", applied, err)
					}
					changeRow()
					row := rvExamine(t, f, id)
					want := map[string]string{"SessionStart": "waiting", "SessionEnd": "waiting", "end transition": "ended", "reuse": "pending", "reuse other agent": "pending", "liveness": "missing", "observation": "waiting", "permission": "check_permission", "readiness": "waiting"}[change]
					if row.State != want {
						t.Errorf("later %s state=%s; want %s", change, row.State, want)
					}
					wantLife := sample.LifeNumber
					if change == "reuse other agent" {
						wantLife++
					}
					if strings.HasPrefix(change, "reuse") && (row.LifeNumber != wantLife || row.Identity.Token == sample.Identity.Token || row.CodexStartup != nil) {
						t.Errorf("new Start not published: %+v", row)
					}
					return
				}
				var before, ancestor map[string]any
				var mark int
				ran := false
				store.SetHookBeforeUpdateForTest(f.s, func() {
					store.SetHookBeforeUpdateForTest(f.s, nil)
					ran = true
					changeRow()
					before, ancestor, mark = hgRawRow(t, f, id), hgRawRow(t, f, parent), store.TrailMark(t)
				})
				t.Cleanup(func() { store.SetHookBeforeUpdateForTest(f.s, nil) })
				if applied, err := f.s.MarkCodexReadySample(sample, 0); err != nil || applied {
					t.Fatalf("stale readiness=%v %v", applied, err)
				}
				if !ran {
					t.Fatal("pre-UPDATE seam never ran")
				}
				assertReadinessUnchanged(t, f, id, parent, before, ancestor, mark)
			})
		}
	}
}

func TestCodexReadinessFirstHook(t *testing.T) {
	for _, event := range []string{"SessionStart", "SessionEnd"} {
		t.Run(event, func(t *testing.T) {
			f, id, _ := readinessRow(t)
			if applied, err := f.s.MarkCodexReadySample(readinessSample(rvExamine(t, f, id)), 0); err != nil || !applied {
				t.Fatalf("readiness=%v %v", applied, err)
			}
			row := rvExamine(t, f, id)
			path := filepath.Join(t.TempDir(), "rollout.jsonl")
			gate := hgGate(event, hgAgentParent(t, f, id), hgHookSession)
			if event == "SessionStart" {
				gate.SessionStart, gate.CodexStartup, gate.Examined = true, true, row.Snapshot
				if applied, changed, err := f.s.RecordSessionStartIdentity(id, gate, path, true); err != nil || changed || !applied.Applied {
					t.Fatalf("first start=%+v changed=%v %v", applied, changed, err)
				}
			} else {
				if _, applied, err := f.s.ApplyHookEndReport(id, gate, event, path, true); err != nil || !applied.Applied {
					t.Fatalf("first end=%+v %v", applied, err)
				}
			}
			after := rvExamine(t, f, id)
			if after.State != store.StateWaiting || after.SessionID != hgHookSession || after.JSONLPath != path || after.LastSeenAt.Equal(row.LastSeenAt) {
				t.Fatalf("first hook facts=%+v", after)
			}
			if event == "SessionStart" {
				if after.CodexStartup == nil || !after.ContextEvidence().FreshCodexWriter() || after.EndReportedAtMillis != 0 {
					t.Errorf("first startup provenance=%+v", after)
				}
			} else {
				if after.EndReportedAtMillis == 0 || after.CodexStartup != nil {
					t.Errorf("first end facts=%+v", after)
				}
				if _, result, err := f.s.MarkEndedIfSameLife(id, after.Snapshot); err != nil || result != store.CondApplied {
					t.Fatalf("pause end transition=%v %v", result, err)
				}
				ended := rvExamine(t, f, id)
				if ended.State != store.StateEnded || ended.SessionID != hgHookSession || ended.JSONLPath != path {
					t.Errorf("ended lost first hook identity: %+v", ended)
				}
			}
		})
	}
}

// Resume keeps the life and conversation but publishes a new Start through
// the same move and identity writers used after a successful create.
func publishReadinessResume(t *testing.T, f *v5Store, r moveRow) store.Spawn {
	t.Helper()
	result, version, err := f.move(r, r.examined.ParentID)
	if err != nil || result != store.CondApplied {
		t.Fatalf("resume move=%v %v; want applied", result, err)
	}
	identity, err := apitest.ContextWriter(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if result, err := f.s.RecordLaunchIdentity(r.id, version, moveToken, identity); err != nil || result != store.CondApplied {
		t.Fatalf("resume identity=%v %v; want applied", result, err)
	}
	return rvExamine(t, f, r.id)
}

// b.e37 SR-7.3: a real finish/resume, in either ordering, must not let an
// earlier Start's readiness authorize the retained session's new Start.
func TestCodexReadinessResumePublication(t *testing.T) {
	for _, first := range []bool{false, true} {
		name := "resume before readiness"
		if first {
			name = "readiness before resume"
		}
		t.Run(name, func(t *testing.T) {
			f := newV5Store(t)
			r := seedMoveRow(t, f, moveSpec{state: store.StatePending, noEndReport: true, opts: []apitest.SpawnOption{
				apitest.WithNoEndedAt(),
				apitest.WithDisplayObservation(storedIdleScreen),
			}})
			old := stampEvidence(t, f, r.id)
			sample := readinessSample(old)
			var resumed store.Spawn
			var before, ancestor map[string]any
			var mark int
			ran := false
			finishAndResume := func() {
				ran = true
				gate := hgGate("SessionEnd", hgAgentParent(t, f, r.id), old.SessionID)
				if outcome, applied, err := f.s.ApplyHookEndReport(r.id, gate, gate.Event, old.JSONLPath, true); err != nil || outcome != store.UpsertUpdated || !applied.Applied {
					t.Fatalf("end report=%v %+v %v", outcome, applied, err)
				}
				ended := rvExamine(t, f, r.id)
				if ended.EndReportedAtMillis == 0 {
					t.Fatal("SessionEnd did not record the old Start's end")
				}
				if _, result, err := f.s.MarkEndedIfSameLife(r.id, ended.Snapshot); err != nil || result != store.CondApplied {
					t.Fatalf("end transition=%v %v", result, err)
				}
				r.examined = rvExamine(t, f, r.id)
				resumed = publishReadinessResume(t, f, r)
				before, ancestor, mark = hgRawRow(t, f, r.id), hgRawRow(t, f, old.ParentID), store.TrailMark(t)
			}
			if first {
				if applied, err := f.s.MarkCodexReadySample(sample, 0); err != nil || !applied {
					t.Fatalf("old readiness=%v %v; want applied", applied, err)
				}
				if ready := rvExamine(t, f, r.id); ready.State != store.StateWaiting || ready.StateConfirmation(store.SettleRead{}).Source != store.EvidenceAgentLog {
					t.Fatalf("old readiness did not establish waiting with log evidence: %+v", ready)
				}
				finishAndResume()
			} else {
				store.SetHookBeforeUpdateForTest(f.s, func() {
					store.SetHookBeforeUpdateForTest(f.s, nil)
					finishAndResume()
				})
				t.Cleanup(func() { store.SetHookBeforeUpdateForTest(f.s, nil) })
			}
			if applied, err := f.s.MarkCodexReadySample(sample, 0); err != nil || applied {
				t.Fatalf("old readiness crossed resume publication: applied=%v err=%v", applied, err)
			}
			if !ran {
				t.Fatal("finish/resume interleaving never ran")
			}
			assertReadinessUnchanged(t, f, r.id, old.ParentID, before, ancestor, mark)
			if resumed.State != store.StatePending || resumed.Identity.Token != moveToken || resumed.Identity.Token == old.Identity.Token ||
				resumed.LifeNumber != old.LifeNumber || resumed.SessionID != old.SessionID || resumed.JSONLPath != old.JSONLPath ||
				(resumed.Identity.PanePID == old.Identity.PanePID && resumed.Identity.PaneStarttime == old.Identity.PaneStarttime) ||
				resumed.EndReportedAtMillis != 0 || resumed.CodexStartup != nil ||
				resumed.LaunchStartedAtMillis != moveLaunchMillis || !reflect.DeepEqual(f.historyAllLives(r.id), r.history) {
				t.Fatalf("resume failed to publish a distinct pending Start with the retained conversation: %+v", resumed)
			}
			if confirmation := resumed.StateConfirmation(store.SettleRead{}); confirmation.Status != store.ConfirmationConfirmed || confirmation.Source != store.EvidenceCallerCommand {
				t.Fatalf("resume inherited old readiness evidence: %+v", confirmation)
			}
			if applied, err := f.s.MarkCodexReadySample(readinessSample(resumed), 0); err != nil || !applied {
				t.Fatalf("current Start readiness=%v %v; want applied", applied, err)
			}
			ready := rvExamine(t, f, r.id)
			if ready.State != store.StateWaiting || ready.StateConfirmation(store.SettleRead{}).Source != store.EvidenceAgentLog ||
				ready.Identity != resumed.Identity || ready.SessionID != old.SessionID || ready.JSONLPath != old.JSONLPath ||
				!ready.LastSeenAt.Equal(resumed.LastSeenAt) || ready.CodexStartup != nil || !reflect.DeepEqual(f.historyAllLives(r.id), r.history) {
				t.Fatalf("current readiness changed retained hook facts or lacked its own evidence: %+v", ready)
			}
		})
	}
}

// b.e37 SR-2.4: readiness waiting must still admit the first real SessionStart
// of a resumed conversation, without archiving it or claiming fresh startup.
func TestCodexReadinessResumedFirstHook(t *testing.T) {
	f := newV5Store(t)
	r := seedMoveRow(t, f, moveSpec{opts: []apitest.SpawnOption{apitest.WithLastSeenAt(time.Unix(946684800, 0))}})
	resumed := publishReadinessResume(t, f, r)
	if resumed.SessionID == "" || resumed.JSONLPath == "" || len(r.history) == 0 || !resumed.LastSeenAt.Equal(r.examined.LastSeenAt) {
		t.Fatal("resume fixture lost retained session, transcript, history or last-seen facts")
	}
	if applied, err := f.s.MarkCodexReadySample(readinessSample(resumed), 0); err != nil || !applied {
		t.Fatalf("resumed readiness=%v %v; want applied", applied, err)
	}
	ready := rvExamine(t, f, r.id)
	if ready.State != store.StateWaiting || ready.SessionID != resumed.SessionID || ready.JSONLPath != resumed.JSONLPath ||
		!ready.LastSeenAt.Equal(resumed.LastSeenAt) || ready.CodexStartup != nil || !reflect.DeepEqual(f.historyAllLives(r.id), r.history) {
		t.Fatalf("readiness manufactured retained-session hook facts: %+v", ready)
	}
	path := filepath.Join(t.TempDir(), "resumed-rollout.jsonl")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	gate := hgGate("SessionStart", hgAgentParent(t, f, r.id), resumed.SessionID)
	gate.SessionStart, gate.Examined = true, ready.Snapshot
	mark := store.TrailMark(t)
	if applied, changed, err := f.s.RecordSessionStartIdentity(r.id, gate, path, true); err != nil || changed || !applied.Applied {
		t.Fatalf("first resumed SessionStart=%+v changed=%v err=%v", applied, changed, err)
	}
	after := rvExamine(t, f, r.id)
	if after.State != store.StateWaiting || after.SessionID != resumed.SessionID || after.JSONLPath != path ||
		after.PID != gate.ParentPID || after.ProcStarttime != gate.ParentStart || after.Identity != resumed.Identity ||
		!after.LastSeenAt.After(ready.LastSeenAt) || after.RowVersion != ready.RowVersion+1 || after.LifeNumber != resumed.LifeNumber ||
		after.EndReportedAtMillis != 0 || after.CodexStartup != nil || after.ContextEvidence().FreshCodexWriter() {
		t.Fatalf("first resumed SessionStart did not record exactly the current hook's facts: %+v", after)
	}
	if history := f.historyAllLives(r.id); !reflect.DeepEqual(history, r.history) {
		t.Errorf("unchanged resumed session was archived: before=%+v after=%+v", r.history, history)
	}
	for _, event := range []string{"ad.session.archived", "ad.session.archive_failed"} {
		if lines := store.TrailEventsSince(t, mark, event, r.id); len(lines) != 0 {
			t.Errorf("unchanged resumed session emitted %s: %v", event, lines)
		}
	}
	lines := store.TrailEventsSince(t, mark, "ad.spawn.state_transition", r.id)
	if len(lines) != 1 || lines[0]["triggering_event_name"] != "SessionStart" || lines[0]["prior_state"] != "waiting" || lines[0]["new_state"] != "waiting" {
		t.Errorf("first resumed hook transition=%v; want one waiting-to-waiting SessionStart", lines)
	}
}

func TestCodexReadinessWriteOutcomes(t *testing.T) {
	for _, cut := range []string{"busy", "canceled", "deadline", "failed update", "failed family refresh", "failed commit", "lost commit acknowledgement"} {
		t.Run(cut, func(t *testing.T) {
			f, id, parent := readinessRow(t, apitest.WithDisplayObservation(storedIdleScreen))
			row := stampEvidence(t, f, id)
			before, ancestor, mark := hgRawRow(t, f, id), hgRawRow(t, f, parent), store.TrailMark(t)
			// b.svg: deadline, busy and commit-outcome cells keep the production budget.
			f.s = f.s.WithImmediateWorkBudgetForTest(0)
			s, release := f.s, func() {}
			injected, hit := errors.New("readiness injected failure"), false
			switch cut {
			case "busy":
				release = apitest.HoldWriteLock(t, f.path, time.Minute)
			case "canceled", "deadline":
				ctx, cancel := context.WithCancel(context.Background())
				if cut == "deadline" {
					cancel()
					ctx, cancel = context.WithDeadline(context.Background(), time.Unix(1, 0))
				}
				cancel()
				s = s.WithContext(ctx)
			default:
				store.ObserveDecisionBoundaryForTest(t, s, f.path, func(_ context.Context, q string) error {
					match := (cut == "failed update" && strings.HasPrefix(q, "UPDATE spawns SET ") && strings.Contains(q, "AND end_reported_at IS NULL")) ||
						(cut == "failed family refresh" && strings.Contains(q, "family_state = aggregate.value")) || (cut == "failed commit" && q == "COMMIT")
					if match {
						hit = true
						return injected
					}
					return nil
				}, func(context.Context) error {
					if cut == "lost commit acknowledgement" {
						hit = true
						return injected
					}
					return nil
				})
			}
			start := time.Now()
			applied, err := s.MarkCodexReadySample(readinessSample(row), 0)
			release()
			if time.Since(start) > time.Second {
				t.Errorf("nonwaiting write took %v", time.Since(start))
			}
			if applied || err == nil || store.CommitUnconfirmed(err) != (cut == "lost commit acknowledgement" || cut == "failed commit") {
				t.Fatalf("%s applied=%v err=%v", cut, applied, err)
			}
			if strings.HasPrefix(cut, "failed") || cut == "lost commit acknowledgement" {
				if !hit || !errors.Is(err, injected) {
					t.Fatalf("failure boundary not exercised: hit=%v err=%v", hit, err)
				}
			}
			if cut == "busy" && !errors.Is(err, store.ErrStoreBusy) {
				t.Errorf("busy error=%v", err)
			}
			if cut == "canceled" && !errors.Is(err, context.Canceled) {
				t.Errorf("cancellation=%v", err)
			}
			if cut == "deadline" && !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("deadline=%v", err)
			}
			if cut != "lost commit acknowledgement" {
				assertReadinessUnchanged(t, f, id, parent, before, ancestor, mark)
			} else {
				// SQLite committed, but the caller cannot claim success or emit it.
				fresh, err := store.Open(f.path)
				if err != nil {
					t.Fatal(err)
				}
				defer fresh.Close()
				after, err := fresh.GetSpawn(id)
				if err != nil || after.State != store.StateWaiting {
					t.Fatalf("lost acknowledgement did not follow real commit: %+v %v", after, err)
				}
				if lines := store.TrailEventsSince(t, mark, "ad.spawn.state_transition", id); len(lines) != 0 {
					t.Errorf("unconfirmed move emitted success: %v", lines)
				}
			}
		})
	}
}

func TestCodexReadinessAbandonedCommit(t *testing.T) {
	f, id, _ := readinessRow(t)
	sample := readinessSample(rvExamine(t, f, id))
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	store.ObserveDecisionBoundaryForTest(t, f.s, f.path, nil, func(context.Context) error { close(entered); <-release; return nil })
	t.Cleanup(unblock)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type result struct {
		applied bool
		err     error
	}
	done := make(chan result, 1)
	mark := store.TrailMark(t)
	go func() {
		applied, err := f.s.WithContext(ctx).MarkCodexReadySample(sample, store.DefaultLockWait)
		done <- result{applied, err}
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("native COMMIT never reached")
	}
	cancel()
	select {
	case got := <-done:
		if got.applied || !store.CommitUnconfirmed(got.err) || !errors.Is(got.err, context.Canceled) {
			t.Errorf("abandoned result=%+v", got)
		}
	case <-time.After(time.Second):
		t.Error("caller waited for native COMMIT reply")
	}
	unblock()
	if _, err := f.s.GetSpawnWithin(id, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	if lines := store.TrailEventsSince(t, mark, "ad.spawn.state_transition", id); len(lines) != 0 {
		t.Errorf("abandoned worker emitted success: %v", lines)
	}
}
