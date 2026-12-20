package store_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

const lifecycleTS = "2006-01-02T15:04:05.000Z"

// storedDisplayExit is id's pending display_exit as the database holds it.
func storedDisplayExit(t *testing.T, path, id string) sql.NullString {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var raw sql.NullString
	if err := db.QueryRow(`SELECT display_exit FROM spawns WHERE instance_id=?`, id).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	return raw
}

// execRaw changes a column the store never writes the way a test needs.
func execRaw(t *testing.T, path, query string, args ...any) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

// displayedRow returns permissionObservation's row displaying state as
// committed: the needs_intelligence an earlier release stored
// (storedNeedsIntelligence), or the idle_screen display a hook into
// check_permission left standing.
func displayedRow(t *testing.T, state string) (*store.Store, string, string, []store.PermissionSample, time.Time, store.Spawn) {
	t.Helper()
	observation := storedNeedsIntelligence
	if state == store.StateIdleScreen {
		observation = `{"state":"idle_screen","since_ms":1792411205000,"unchanged_minutes":20,` +
			`"candidate":"","candidate_since_ms":0,"observed_at_ms":1792411205000,"permission_epoch":6}`
	}
	s, path, id, samples, now := permissionObservation(t, apitest.WithDisplayObservation(observation))
	committed, err := s.GetSpawn(id)
	if err != nil {
		t.Fatal(err)
	}
	if committed.CommittedDisplay().State != state {
		t.Fatalf("setup row is not displayed %s: %+v", state, committed)
	}
	// A historical displayed episode can carry a pane record even while a
	// hook has moved the raw state. Its immediate exit must clear both.
	execRaw(t, path, `UPDATE spawns SET display_evidence=json_object(
		'v', ?, 'life', life_number, 'token', launch_token, 'since', ?,
		'at', ?, 'src', 'pane', 'checked', ?, 'reason', NULL) WHERE instance_id=?`,
		state, committed.CommittedDisplay().SinceMillis, now.UnixMilli(), now.UnixMilli(), id)
	committed, err = s.GetSpawn(id)
	if err != nil || committed.DisplayEvidence == "" {
		t.Fatalf("display record seed: %+v %v", committed, err)
	}
	return s, path, id, samples, now, committed
}

// Find-missing's repair of a check_permission row whose dialog is gone ends a
// display of either state in the same transaction: the exit is recorded with
// the repair's own epoch and version change, and is emitted once, at the
// repair's commit time, after the commit.
func TestRepairCheckPermissionEndsDisplayImmediately(t *testing.T) {
	for _, state := range []string{store.StateNeedsIntelligence, store.StateIdleScreen} {
		t.Run(state, func(t *testing.T) {
			s, path, id, samples, now, committed := displayedRow(t, state)
			if err := apitest.SetPermissionFacts(path, samples[0].Request.RequestID, apitest.PermissionProof(now)); err != nil {
				t.Fatal(err)
			}
			before, err := s.GetSpawnSettled(id, store.SettleRead{})
			if err != nil {
				t.Fatal(err)
			}
			mark := store.TrailMark(t)
			next, res, err := s.RepairCheckPermissionIfSameLife(id, before.Snapshot)
			if err != nil || res != store.CondApplied || next != store.StateWorking {
				t.Fatalf("repair=%q %v %v; want working, applied", next, res, err)
			}
			after, err := s.GetSpawn(id)
			if err != nil {
				t.Fatal(err)
			}
			if after.State != store.StateWorking || after.DisplayObservation != "" || after.DisplayEvidence != "" || after.CommittedDisplay().State != store.StateWorking {
				t.Errorf("repaired row=%+v; want working with no observation", after)
			}
			if after.ObservationVersion != committed.ObservationVersion+1 || after.PermissionEpoch != committed.PermissionEpoch+1 {
				t.Errorf("version %d epoch %d; want %d and %d", after.ObservationVersion, after.PermissionEpoch, committed.ObservationVersion+1, committed.PermissionEpoch+1)
			}
			if raw := storedDisplayExit(t, path, id); raw.Valid {
				t.Errorf("exit still pending after its emission: %q", raw.String)
			}
			_, stamp, err := apitest.ReadSettle(path, id)
			if err != nil {
				t.Fatal(err)
			}
			assertDisplayRecords(t, mark, id, displayRecord{state, store.StateWorking, time.UnixMilli(stamp)})
		})
	}
}

// With no displayed episode a repair leaves no exit and emits nothing.
func TestRepairCheckPermissionOfOrdinaryRowEmitsNothing(t *testing.T) {
	s, path, id, samples, now := permissionObservation(t)
	if err := apitest.SetPermissionFacts(path, samples[0].Request.RequestID, apitest.PermissionProof(now)); err != nil {
		t.Fatal(err)
	}
	before, err := s.GetSpawnSettled(id, store.SettleRead{})
	if err != nil {
		t.Fatal(err)
	}
	mark := store.TrailMark(t)
	if next, res, err := s.RepairCheckPermissionIfSameLife(id, before.Snapshot); err != nil || res != store.CondApplied || next != store.StateWorking {
		t.Fatalf("repair=%q %v %v; want working, applied", next, res, err)
	}
	assertDisplayRecords(t, mark, id)
	if raw := storedDisplayExit(t, path, id); raw.Valid {
		t.Errorf("exit recorded for an ordinary row: %q", raw.String)
	}
}

// Metadata the store cannot read, an earlier encoding's included, reads as no
// display and is never a reason to refuse a lifecycle write: a hook, an end or
// a missing mark applies, leaves no observation and emits nothing for what it
// could not read. Writes judge a stored value exactly as reads do: a NUL makes
// an observation unreadable, and a BLOB holding a valid one shows its display,
// which a hook keeps and an end or a missing mark exits.
// Turn starts and adoptions invalidate a readable case-variant observation
// exactly as a read shows it (b.x9o CR14-2).
func TestLifecycleWritesIgnoreUnreadableDisplayMetadata(t *testing.T) {
	validExit := `{"prior_state":"needs_intelligence","new_state":"working","at_ms":1792411205000}`
	validObservation := `{"state":"needs_intelligence","since_ms":1792411205000,"request_token":"req-a","tool_name":"Bash",` +
		`"candidate":"","candidate_since_ms":0,"observed_at_ms":1792411205000,"permission_epoch":0}`
	shown := store.DisplayDetail{State: store.StateNeedsIntelligence, SinceMillis: 1792411205000, RequestToken: "req-a", ToolName: "Bash"}
	writes := []struct {
		name  string
		state string
		write func(t *testing.T, s *store.Store, path, id string)
	}{
		{"hook", store.StateWorking, func(t *testing.T, _ *store.Store, path, id string) {
			if got := apitest.ApplyAgentHook(t, path, id, "PreToolUse", ""); !got.Applied {
				t.Fatalf("hook not applied: %+v", got)
			}
		}},
		{"ended", store.StateEnded, func(t *testing.T, _ *store.Store, path, id string) {
			if got := apitest.ApplyAgentHook(t, path, id, "SessionEnd", ""); !got.Applied {
				t.Fatalf("end not applied: %+v", got)
			}
		}},
		{"missing", store.StateMissing, func(t *testing.T, s *store.Store, _, id string) {
			row, err := s.GetSpawn(id)
			if err != nil {
				t.Fatal(err)
			}
			if _, res, err := s.MarkMissingIfSameLife(id, row.Snapshot); err != nil || res != store.CondApplied {
				t.Fatalf("mark missing=%v %v", res, err)
			}
		}},
	}
	for _, w := range writes {
		for _, tc := range []struct {
			name  string
			opts  []apitest.SpawnOption
			blob  bool // the observation is stored as a BLOB
			shown bool // reads show the observation's display (shown)
		}{
			{"malformed observation", []apitest.SpawnOption{apitest.WithDisplayObservation("{not json")}, false, false},
			{"shapeless displayed observation", []apitest.SpawnOption{apitest.WithDisplayObservation(`{"state":"needs_intelligence"}`)}, false, false},
			{"earlier encoding's observation", []apitest.SpawnOption{apitest.WithDisplayObservation(`{"state":"stuck","reason":"permission_unanswered","since_ms":1792411205000,` +
				`"request_token":"req-old","tool_name":"Bash","candidate":"stuck","candidate_reason":"no_screen_change","candidate_since_ms":1792411205000,` +
				`"observed_at_ms":1792411205000,"permission_epoch":0}`)}, false, false},
			{"observation with a NUL", []apitest.SpawnOption{apitest.WithDisplayObservation(validObservation + "\x00x")}, false, false},
			{"BLOB observation with a NUL", []apitest.SpawnOption{apitest.WithDisplayObservation(validObservation + "\x00x")}, true, false},
			{"BLOB observation", []apitest.SpawnOption{apitest.WithDisplayObservation(validObservation)}, true, true},
			{"malformed own exit", []apitest.SpawnOption{apitest.WithDisplayExit(`{"prior_state":`)}, false, false},
			{"own exit into a Displayed State", []apitest.SpawnOption{apitest.WithDisplayExit(`{"prior_state":"needs_intelligence","new_state":"idle_screen","at_ms":1792411205000}`)}, false, false},
			{"own exit from an ordinary state", []apitest.SpawnOption{apitest.WithDisplayExit(`{"prior_state":"working","new_state":"waiting","at_ms":1792411205000}`)}, false, false},
			{"earlier encoding's own exit", []apitest.SpawnOption{apitest.WithDisplayExit(`{"new_state":"working","reason":"permission_unanswered","at_ms":1792411205000}`)}, false, false},
			{"own exit without a time", []apitest.SpawnOption{apitest.WithDisplayExit(`{"prior_state":"idle_screen","new_state":"working","at_ms":0}`)}, false, false},
		} {
			t.Run(w.name+"/"+tc.name, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "state.db")
				id, err := apitest.SeedSpawn(path, "lifecycle", store.StateCheckPermission, "", "on", "", true, tc.opts...)
				if err != nil {
					t.Fatal(err)
				}
				if tc.blob {
					execRaw(t, path, `UPDATE spawns SET display_observation = CAST(display_observation AS BLOB) WHERE instance_id=?`, id)
				}
				s, err := store.Open(path)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = s.Close() })
				want := store.DisplayDetail{State: store.StateCheckPermission}
				if tc.shown {
					want = shown
				}
				if seeded, err := s.GetSpawn(id); err != nil || seeded.CommittedDisplay() != want {
					t.Fatalf("seeded row displays %+v %v; want %+v", seeded.CommittedDisplay(), err, want)
				}
				mark := store.TrailMark(t)
				w.write(t, s, path, id)
				after, err := s.GetSpawn(id)
				if err != nil {
					t.Fatal(err)
				}
				if after.State != w.state {
					t.Errorf("state=%q; want %q", after.State, w.state)
				}
				if tc.shown && w.name == "hook" {
					if after.CommittedDisplay() != shown {
						t.Errorf("display=%+v; want %+v kept", after.CommittedDisplay(), shown)
					}
				} else if after.DisplayObservation != "" {
					t.Errorf("observation kept: %s", after.DisplayObservation)
				}
				if raw := storedDisplayExit(t, path, id); raw.Valid {
					t.Errorf("exit kept: %q", raw.String)
				}
				var records []displayRecord
				if tc.shown && w.name != "hook" {
					_, stamp, err := apitest.ReadSettle(path, id)
					if err != nil {
						t.Fatal(err)
					}
					records = append(records, displayRecord{store.StateNeedsIntelligence, w.state, time.UnixMilli(stamp)})
				}
				assertDisplayRecords(t, mark, id, records...)
			})
		}
	}
	// b.x9o CR14-2: readable case-variant keys must invalidate the display a
	// read shows, even on a same-state write with no other pane/turn evidence.
	for _, writer := range []string{"Codex turn start", "held Codex turn start", "adoption"} {
		t.Run(writer+"/case-variant idle display", func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "state.db")
			observation := `{"State":"idle_screen","since_ms":1792411205000,"unchanged_minutes":20,` +
				`"candidate":"","candidate_since_ms":0,"observed_at_ms":1792411205000,"permission_epoch":7}`
			id, err := apitest.SeedSpawn(path, "lifecycle", store.StateWorking, "", "on", "", true,
				apitest.WithAgent(store.AgentCodex), apitest.WithPermissionEpoch(7), apitest.WithDisplayObservation(observation))
			if err != nil {
				t.Fatal(err)
			}
			if writer == "held Codex turn start" {
				// The legacy request holds a working transition without moving
				// the working row into check_permission.
				if _, err := apitest.SeedPermissionRequest(path, id, "Bash", apitest.PermissionOwner("", -1)); err != nil {
					t.Fatal(err)
				}
			}
			s, err := store.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			shown := store.DisplayDetail{State: store.StateIdleScreen, SinceMillis: 1792411205000, UnchangedMinutes: 20}
			// No registered fixture seeds display_evidence; use displayedRow's
			// pane record so evidence removal cannot pass before the write.
			execRaw(t, path, `UPDATE spawns SET display_evidence=json_object(
				'v', ?, 'life', life_number, 'token', launch_token, 'since', ?,
				'at', ?, 'src', 'pane', 'checked', ?, 'reason', NULL) WHERE instance_id=?`,
				store.StateIdleScreen, shown.SinceMillis, shown.SinceMillis, shown.SinceMillis, id)
			before, err := s.GetSpawn(id)
			if err != nil || before.State != store.StateWorking || before.CommittedDisplay() != shown || before.DisplayEvidence == "" {
				t.Fatalf("setup display=%+v, raw=%q, evidence=%q, err=%v; want %+v on working with pane evidence",
					before.CommittedDisplay(), before.State, before.DisplayEvidence, err, shown)
			}
			if before.IdleSince != "" || before.PaneSHA256 != "" || before.PaneSinceMillis != 0 || before.PaneEpoch != -1 {
				t.Fatal("setup has idle_since or pane baseline evidence")
			}
			mark, from := store.TrailMark(t), time.Now().Truncate(time.Millisecond)
			if writer == "adoption" {
				if got, err := s.AdoptIdentityIfUnchanged(id, before.Snapshot, createdIdentity()); err != nil || got != store.CondApplied {
					t.Fatalf("adoption=%v %v; want applied", got, err)
				}
			} else {
				// FireHook does not propagate CodexTurnStart. Reuse its gated
				// seed-pane path with the main-thread UserPromptSubmit flags.
				err := storefix.WithSeedPane(path, id, func(gate store.HookGate) error {
					gate.Event, gate.CodexTurnStart = "UserPromptSubmit", true
					// No turn id: both the stored and incoming turn are absent.
					outcome, applied, err := s.ApplyHookTransitionResult(id, gate, store.StateWorking, false, gate.Event, "", false)
					want := store.UpsertUpdated
					if writer == "held Codex turn start" {
						want = store.UpsertNoChange
					}
					if err == nil && (!applied.Applied || outcome != want) {
						t.Fatalf("turn start=%v %+v; want %v, applied", outcome, applied, want)
					}
					return err
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			to := time.Now()
			// GetSpawn is a raw read: nothing after the writer may observe or
			// perform a lifecycle write that could drain its forgotten exit.
			after, err := s.GetSpawn(id)
			ordinary := store.DisplayDetail{State: store.StateWorking}
			if err != nil || after.State != store.StateWorking || after.CommittedDisplay() != ordinary || after.DisplayObservation != "" || after.DisplayEvidence != "" {
				t.Errorf("after write: raw=%q display=%+v observation=%q evidence=%q err=%v; want ordinary working with no display metadata",
					after.State, after.CommittedDisplay(), after.DisplayObservation, after.DisplayEvidence, err)
			}
			if after.ObservationVersion != before.ObservationVersion+1 || after.PermissionEpoch != before.PermissionEpoch {
				t.Errorf("version %d -> %d, epoch %d -> %d; want one invalidation and unchanged epoch",
					before.ObservationVersion, after.ObservationVersion, before.PermissionEpoch, after.PermissionEpoch)
			}
			if raw := storedDisplayExit(t, path, id); raw.Valid {
				t.Errorf("exit still pending after writer: %q", raw.String)
			}
			records := store.TrailEventsSince(t, mark, "ad.spawn.displayed_state_transition", id)
			if len(records) != 1 {
				t.Fatalf("immediate display records=%v; want one idle_screen-to-working exit", records)
			}
			stamp, _ := records[0]["ts"].(string)
			at, err := time.Parse(lifecycleTS, stamp)
			if err != nil || at.Before(from) || at.After(to) {
				t.Fatalf("exit timestamp=%q, err=%v; want within writer call [%s,%s]", stamp, err, from, to)
			}
			assertDisplayRecords(t, mark, id, displayRecord{store.StateIdleScreen, store.StateWorking, at})
		})
	}
	// Positive control: a readable pending exit of the row's own is emitted by
	// the same write, so the unreadable-metadata cases above are silent because
	// of what they hold.
	t.Run("hook/readable own exit is emitted", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "state.db")
		id, err := apitest.SeedSpawn(path, "lifecycle", store.StateCheckPermission, "", "on", "", true, apitest.WithDisplayExit(validExit))
		if err != nil {
			t.Fatal(err)
		}
		mark := store.TrailMark(t)
		if got := apitest.ApplyAgentHook(t, path, id, "PreToolUse", ""); !got.Applied {
			t.Fatalf("hook not applied: %+v", got)
		}
		assertDisplayRecords(t, mark, id, displayRecord{store.StateNeedsIntelligence, store.StateWorking, time.UnixMilli(1792411205000)})
		if raw := storedDisplayExit(t, path, id); raw.Valid {
			t.Errorf("emitted exit still pending: %q", raw.String)
		}
	})
}

// b.zpv: no read enters needs_intelligence, so one an earlier release stored
// ends at the first read that observes the row, at once rather than over
// settle_ms, with its exit record, in the commit that starts the open
// request's clock. Reads retain this seeded row's check_permission state;
// later reads, however late, have nothing to write.
func TestStoredNeedsIntelligenceEndsAtFirstRead(t *testing.T) {
	s, path, id, samples, now, _ := displayedRow(t, store.StateNeedsIntelligence)
	settle := store.SettleRead{SettleMs: 60000, NowMs: now.UnixMilli()}
	row, err := s.GetSpawnSettled(id, settle)
	if err != nil {
		t.Fatal(err)
	}
	ordinary := store.DisplayDetail{State: store.StateCheckPermission}
	mark := store.TrailMark(t)
	if got := commitUnlessBusy(t, func() (store.DisplayDetail, error) {
		// b.svg: execution time is incidental; keep zero-wait admission.
		d, _, err := s.WithImmediateWorkBudgetForTest(30*time.Second).ObserveNeedsIntelligence(row, samples, now, settle)
		return d, err
	}); got != ordinary {
		t.Fatalf("first read=%+v; want %+v at once", got, ordinary)
	}
	after, err := s.GetSpawnSettled(id, settle)
	if err != nil || after.DisplayObservation != "" || after.CommittedDisplay() != ordinary {
		t.Fatalf("row after the first read=%+v %v; want no observation", after, err)
	}
	pr, err := s.GetPermissionRequest(id, samples[0].Request.RequestToken)
	if err != nil || !pr.FallbackAt.Equal(samples[0].FallbackAt) || pr.FallbackBasis != samples[0].Basis || !pr.AwaitsAnswer() {
		t.Fatalf("request=%+v %v; want it open with clock %s %q", pr, err, samples[0].FallbackAt, samples[0].Basis)
	}
	exit := displayRecord{store.StateNeedsIntelligence, store.StateCheckPermission, now}
	assertDisplayRecords(t, mark, id, exit)
	samples[0].Request = pr
	release := apitest.HoldWriteLock(t, path, time.Minute)
	defer release()
	for _, at := range []time.Time{now.Add(time.Millisecond), now.Add(24 * time.Hour)} {
		// b.svg: execution time is incidental; keep zero-wait admission.
		if got, _, err := s.WithImmediateWorkBudgetForTest(30*time.Second).ObserveNeedsIntelligence(after, samples, at, settle); err != nil || got != ordinary {
			t.Fatalf("read at %s=%+v %v; want %+v without a write", at, got, err, ordinary)
		}
	}
	assertDisplayRecords(t, mark, id, exit)
}

// An unconfirmed COMMIT (errCommitUnconfirmed) is settled by one nonwaiting
// re-read at either observer: when the write landed the caller gets the
// committed display, and an exit's families, and the transition is emitted
// once; otherwise it gets the previous view with the error and no families,
// and nothing is stored or emitted.
func TestDisplayObservationUnconfirmedCommit(t *testing.T) {
	type observation func(store.Spawn) (store.DisplayDetail, map[string]string, error)
	for _, obs := range []struct {
		name, prior, display string
		// a row the observation moves to display, and the families a landed write returns (b.ob8 B1)
		setup func(*testing.T) (*store.Store, string, string, time.Time, observation, map[string]string)
	}{
		// The stored needs_intelligence ends in the commit that starts the
		// open request's clock (b.zpv).
		{"permission", store.StateNeedsIntelligence, store.StateCheckPermission, func(t *testing.T) (*store.Store, string, string, time.Time, observation, map[string]string) {
			s, path, id, samples, now := permissionObservation(t, apitest.WithDisplayObservation(storedNeedsIntelligence))
			return s, path, id, now, func(row store.Spawn) (store.DisplayDetail, map[string]string, error) {
				return s.ObserveNeedsIntelligence(row, samples, now, store.SettleRead{})
			}, nil
		}},
		{"exit", store.StateNeedsIntelligence, store.StateWaiting, func(t *testing.T) (*store.Store, string, string, time.Time, observation, map[string]string) {
			s, path, id, samples, now := permissionObservation(t, apitest.WithDisplayObservation(storedNeedsIntelligence))
			parent, err := apitest.SeedSpawn(path, "parent", store.StateWaiting, "", "off", "", false)
			if err != nil {
				t.Fatal(err)
			}
			if err := apitest.SeedParentChild(path, parent, id); err != nil {
				t.Fatal(err)
			}
			if err := apitest.SetPermissionFacts(path, samples[0].Request.RequestID, apitest.PermissionProof(now)); err != nil {
				t.Fatal(err)
			}
			if hook := storefix.ApplyAgentHook(t, s, id, "Stop", ""); !hook.Applied {
				t.Fatalf("Stop=%+v", hook)
			}
			requests, err := s.PermissionRequestsForSpawn(id)
			if err != nil {
				t.Fatal(err)
			}
			samples = nil
			for _, pr := range requests {
				samples = append(samples, store.PermissionSample{Request: pr})
			}
			at := now.Add(time.Hour)
			return s, path, id, at, func(row store.Spawn) (store.DisplayDetail, map[string]string, error) {
				return s.ObserveNeedsIntelligence(row, samples, at, store.SettleRead{})
			}, map[string]string{parent: store.StateWaiting, id: store.StateWaiting}
		}},
		{"pane", store.StateWorking, store.StateIdleScreen, func(t *testing.T) (*store.Store, string, string, time.Time, observation, map[string]string) {
			s, path, id, now := idleBaselineRow(t)
			return s, path, id, now, func(row store.Spawn) (store.DisplayDetail, map[string]string, error) {
				return s.ObserveIdleScreen(row, store.PaneSample{SHA256: "abc"}, now, time.Minute, store.SettleRead{})
			}, nil
		}},
	} {
		for _, tc := range []struct {
			name   string
			landed bool
		}{{"landed", true}, {"not landed", false}} {
			t.Run(obs.name+", "+tc.name, func(t *testing.T) {
				s, path, id, now, observe, wantFamilies := obs.setup(t)
				row, err := s.GetSpawnSettled(id, store.SettleRead{})
				if err != nil {
					t.Fatal(err)
				}
				requests, err := s.PermissionRequestsForSpawn(id)
				if err != nil {
					t.Fatal(err)
				}
				// Only the observation's own write transaction is disturbed: it
				// begins with BEGIN IMMEDIATE, and its COMMIT is the one affected.
				var writing atomic.Bool
				lost := errors.New("injected: COMMIT response lost")
				before := func(_ context.Context, q string) error {
					if q == "BEGIN IMMEDIATE" {
						writing.Store(true)
					}
					// The COMMIT never reaches SQLite, so the transaction rolls back.
					if !tc.landed && q == "COMMIT" && writing.CompareAndSwap(true, false) {
						return lost
					}
					return nil
				}
				afterCommit := func(context.Context) error {
					// SQLite has committed; only its answer is uncertain.
					if tc.landed && writing.CompareAndSwap(true, false) {
						return lost
					}
					return nil
				}
				store.ObserveDecisionBoundaryForTest(t, s, path, before, afterCommit)
				mark := store.TrailMark(t)
				got, families, err := observe(row)
				reader, rerr := store.Open(path)
				if rerr != nil {
					t.Fatal(rerr)
				}
				defer reader.Close()
				after, rerr := reader.GetSpawn(id)
				if rerr != nil {
					t.Fatal(rerr)
				}
				if tc.landed {
					if err != nil {
						t.Fatalf("landed observation=%+v %v; want the committed display and no error", got, err)
					}
					if want := after.CommittedDisplay(); got.State != obs.display || got != want {
						t.Errorf("display=%+v; want the committed %s %+v", got, obs.display, want)
					}
					if !reflect.DeepEqual(families, wantFamilies) {
						t.Errorf("families=%v; want %v", families, wantFamilies)
					}
					if after.ObservationVersion != row.ObservationVersion+1 {
						t.Errorf("version=%d; want %d", after.ObservationVersion, row.ObservationVersion+1)
					}
					assertDisplayRecords(t, mark, id, displayRecord{obs.prior, obs.display, now})
					return
				}
				if !errors.Is(err, store.ErrCommitUnconfirmedForTest) {
					t.Fatalf("observation=%+v %v; want the unconfirmed-commit error", got, err)
				}
				if got != row.CommittedDisplay() || families != nil {
					t.Errorf("display=%+v families=%v; want the previous %+v and no families", got, families, row.CommittedDisplay())
				}
				if after.ObservationVersion != row.ObservationVersion || after.DisplayObservation != row.DisplayObservation {
					t.Errorf("row changed though nothing landed: %+v", after)
				}
				if stored, rerr := reader.PermissionRequestsForSpawn(id); rerr != nil || !reflect.DeepEqual(stored, requests) {
					t.Errorf("requests=%+v %v; want them unchanged %+v", stored, rerr, requests)
				}
				assertDisplayRecords(t, mark, id)
			})
		}
	}
}

// idleBaselineRow is a working row whose committed pane baseline "abc" has
// been unchanged for an hour at the time it returns, so a sample of "abc"
// then, with a one-minute timeout, enters idle_screen.
func idleBaselineRow(t *testing.T) (*store.Store, string, string, time.Time) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.db")
	now := time.Date(2026, 10, 19, 23, 59, 59, 123000000, time.UTC)
	id, err := apitest.SeedSpawn(path, "", store.StateWorking, "", "off", "", true, apitest.WithPermissionEpoch(7),
		apitest.WithPaneBaseline("abc", now.Add(-time.Hour).UnixMilli(), int64(7)))
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, path, id, now
}

// b.vch: a caller whose own COMMIT failed (rolled back) does not claim a
// peer's identical record. The peer, a second Store on the same path, commits
// the same plan from the same examined row, samples and time after the
// caller's rollback and before its re-read. The caller gets the
// unconfirmed-commit error and the previous outcome, the row holds the peer's
// commit, and the trail holds the peer's display transitions exactly once.
func TestDisplayObservationFailedCommitClaimsNoPeerRecord(t *testing.T) {
	type observe func(*store.Store, store.Spawn) (store.DisplayOutcome, error)
	for _, tc := range []struct {
		name     string
		advances bool // the plan advances observation_version; else it changes only display_evidence
		setup    func(*testing.T) (*store.Store, string, string, observe, []displayRecord)
	}{
		{"needs_intelligence observation", true, func(t *testing.T) (*store.Store, string, string, observe, []displayRecord) {
			s, path, id, samples, now := permissionObservation(t, apitest.WithDisplayObservation(storedNeedsIntelligence))
			return s, path, id, func(on *store.Store, row store.Spawn) (store.DisplayOutcome, error) {
				return on.ObserveNeedsIntelligenceOutcome(row, samples, now, store.SettleRead{})
			}, []displayRecord{{store.StateNeedsIntelligence, store.StateCheckPermission, now}}
		}},
		{"idle_screen observation", true, func(t *testing.T) (*store.Store, string, string, observe, []displayRecord) {
			s, path, id, now := idleBaselineRow(t)
			return s, path, id, func(on *store.Store, row store.Spawn) (store.DisplayOutcome, error) {
				return on.ObserveIdleScreenOutcome(row, store.PaneSample{SHA256: "abc"}, now, time.Minute, store.SettleRead{})
			}, []displayRecord{{store.StateWorking, store.StateIdleScreen, now}}
		}},
		// A second sample a second after the first changes only the record's checked time.
		{"idle_screen record only", false, func(t *testing.T) (*store.Store, string, string, observe, []displayRecord) {
			f := newV5Store(t)
			id := f.seed(store.StateWorking, "", rowVersionSeed()...)
			start := time.UnixMilli(evidenceSeedMs)
			pane := func(on *store.Store, row store.Spawn, at time.Time) (store.DisplayOutcome, error) {
				return on.ObserveIdleScreenOutcome(row, store.PaneSample{SHA256: "pane"}, at, time.Minute, store.SettleRead{})
			}
			commitUnlessBusy(t, func() (store.DisplayDetail, error) {
				row, err := f.s.GetSpawn(id)
				if err != nil {
					t.Fatal(err)
				}
				out, err := pane(f.s, row, start)
				return out.Display, err
			})
			return f.s, f.path, id, func(on *store.Store, row store.Spawn) (store.DisplayOutcome, error) {
				return pane(on, row, start.Add(time.Second))
			}, nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, path, id, observe, records := tc.setup(t)
			// b.svg: pin the production commit-outcome classification for this caller.
			s = s.WithImmediateWorkBudgetForTest(0)
			row, err := s.GetSpawnSettled(id, store.SettleRead{})
			if err != nil {
				t.Fatal(err)
			}
			peer, err := store.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer peer.Close()
			lost := errors.New("injected: COMMIT never reached SQLite")
			var failed, peerStarted atomic.Bool
			peerDone := make(chan struct{})
			var peerOut store.DisplayOutcome
			var peerErr error
			store.ObserveDecisionExecForTest(t, s, path, func(_ context.Context, q string) error {
				// The caller's COMMIT never reaches SQLite, so its transaction rolls back.
				if q == "COMMIT" && failed.CompareAndSwap(false, true) {
					return lost
				}
				return nil
			}, func(_ context.Context, q string, err error) {
				if q == "ROLLBACK" && err == nil && failed.Load() && peerStarted.CompareAndSwap(false, true) {
					// b.svg: the successful peer is independent of the injected caller.
					peerOut, peerErr = observe(peer.WithImmediateWorkBudgetForTest(30*time.Second), row)
					close(peerDone)
				}
			})
			mark := store.TrailMark(t)
			got, err := observe(s, row)
			select {
			case <-peerDone:
			case <-time.After(5 * time.Second):
				t.Fatal("the peer never observed after the caller's rollback")
			}
			if peerErr != nil || !peerOut.Committed {
				t.Fatalf("peer=%+v %v; want its identical plan committed", peerOut, peerErr)
			}
			if !errors.Is(err, store.ErrCommitUnconfirmedForTest) {
				t.Errorf("caller err=%v; want the unconfirmed-commit error", err)
			}
			if previous := (store.DisplayOutcome{Display: row.CommittedDisplay(), Evidence: row.DisplayEvidence}); !reflect.DeepEqual(got, previous) {
				t.Errorf("caller outcome=%+v; want the previous %+v, not committed", got, previous)
			}
			after, err := peer.GetSpawn(id)
			if err != nil {
				t.Fatal(err)
			}
			version := row.ObservationVersion
			if tc.advances {
				version++
			}
			if after.ObservationVersion != version || after.DisplayEvidence != peerOut.Evidence || after.CommittedDisplay() != peerOut.Display || !tc.advances && after.DisplayEvidence == row.DisplayEvidence {
				t.Errorf("row=%+v; want the peer's commit %+v at version %d", after, peerOut, version)
			}
			assertDisplayRecords(t, mark, id, records...)
		})
	}
}

// FallbackClock is the one rule for a fallen-back request's clock, and
// RecordPermissionFallbacks persists exactly what it answers.
func TestFallbackClockIsWhatRecordPermissionFallbacksPersists(t *testing.T) {
	at := time.Date(2026, 10, 19, 23, 59, 59, 123000000, time.UTC)
	created := time.Date(2026, 10, 19, 22, 59, 59, 0, time.UTC) // stored with second precision
	admitted := at.Add(-50 * time.Minute)
	settled := at.Add(-5 * time.Minute)
	confirmBy := at.Add(-4 * time.Minute)
	gone := at.Add(-2 * time.Minute)
	stored := at.Add(-20 * time.Minute)
	v7 := apitest.PermissionTimes(created, admitted, settled, time.Time{}, time.Time{}, "")
	for _, tc := range []struct {
		name        string
		agent       string
		relay       string
		facts       []apitest.PermissionOption
		obs         store.FallbackObservation
		wantStart   time.Time
		wantBasis   string
		wantGoneAt  time.Time
		persistsNil bool // no clock is stored at all
	}{
		{name: "live hook", agent: store.AgentClaude, relay: "on", facts: []apitest.PermissionOption{v7},
			obs: store.FallbackObservation{ConfirmBy: confirmBy}, wantGoneAt: at, persistsNil: true},
		{name: "process gone, time not recorded", agent: store.AgentClaude, relay: "on", facts: []apitest.PermissionOption{v7},
			obs: store.FallbackObservation{ConfirmBy: confirmBy, ProcessGone: true}, wantStart: at, wantBasis: store.FallbackProcess, wantGoneAt: at},
		{name: "process gone, time recorded", agent: store.AgentClaude, relay: "on",
			facts: []apitest.PermissionOption{apitest.PermissionTimes(created, admitted, settled, gone, time.Time{}, "")},
			obs:   store.FallbackObservation{ConfirmBy: confirmBy, ProcessGone: true}, wantStart: gone, wantBasis: store.FallbackProcess, wantGoneAt: gone},
		{name: "hook could not be checked", agent: store.AgentClaude, relay: "on", facts: []apitest.PermissionOption{v7},
			obs: store.FallbackObservation{ConfirmBy: confirmBy, CantTell: true}, wantStart: confirmBy, wantBasis: store.FallbackDeadline, wantGoneAt: at},
		{name: "cursor with relay", agent: store.AgentCursor, relay: "on", facts: []apitest.PermissionOption{v7},
			obs: store.FallbackObservation{ConfirmBy: confirmBy}, wantStart: confirmBy, wantBasis: store.FallbackDeadline, wantGoneAt: at},
		{name: "cursor without relay, admitted", agent: store.AgentCursor, relay: "off", facts: []apitest.PermissionOption{v7},
			obs: store.FallbackObservation{ConfirmBy: confirmBy}, wantStart: admitted, wantBasis: store.FallbackAdmission, wantGoneAt: at},
		{name: "cursor without relay, no admission", agent: store.AgentCursor, relay: "off",
			facts: []apitest.PermissionOption{apitest.PermissionTimes(created, time.Time{}, settled, time.Time{}, time.Time{}, "")},
			obs:   store.FallbackObservation{ConfirmBy: confirmBy}, wantStart: created, wantBasis: store.FallbackAdmission, wantGoneAt: at},
		{name: "recorded before schema v7", agent: store.AgentClaude, relay: "on",
			facts: []apitest.PermissionOption{apitest.PermissionTimes(created, admitted, time.Time{}, time.Time{}, time.Time{}, "")},
			obs:   store.FallbackObservation{ConfirmBy: confirmBy}, wantStart: confirmBy, wantBasis: store.FallbackDeadline, wantGoneAt: at},
		{name: "stored clock kept", agent: store.AgentClaude, relay: "on",
			facts: []apitest.PermissionOption{apitest.PermissionTimes(created, admitted, settled, time.Time{}, stored, store.FallbackDeadline)},
			obs:   store.FallbackObservation{ConfirmBy: confirmBy, ProcessGone: true}, wantStart: stored, wantBasis: store.FallbackDeadline, wantGoneAt: at},
		{name: "time not positive", agent: store.AgentClaude, relay: "on", facts: []apitest.PermissionOption{v7},
			obs: store.FallbackObservation{ConfirmBy: time.UnixMilli(0), CantTell: true}, wantGoneAt: at, persistsNil: true},
		{name: "time beyond year 9999", agent: store.AgentClaude, relay: "on", facts: []apitest.PermissionOption{v7},
			obs: store.FallbackObservation{ConfirmBy: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC), CantTell: true}, wantGoneAt: at, persistsNil: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "state.db")
			id, err := apitest.SeedSpawn(path, "fallback", store.StateCheckPermission, "", "on", "", true)
			if err != nil {
				t.Fatal(err)
			}
			seed, err := apitest.SeedPermissionRequest(path, id, "Bash", append([]apitest.PermissionOption{apitest.PermissionToken(storefix.TestRequestTokenA)}, tc.facts...)...)
			if err != nil {
				t.Fatal(err)
			}
			if tc.agent != store.AgentClaude || tc.relay != "on" {
				execRaw(t, path, `UPDATE spawns SET agent=?, relay_mode=? WHERE instance_id=?`, tc.agent, tc.relay, id)
			}
			s, err := store.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close() })
			pr, err := s.GetPermissionRequest(id, seed.RequestToken)
			if err != nil {
				t.Fatal(err)
			}
			tc.obs.RequestID = pr.RequestID
			start, basis := store.FallbackClock(tc.agent, tc.relay, pr, tc.obs, at)
			if !start.Equal(tc.wantStart) || basis != tc.wantBasis {
				t.Fatalf("FallbackClock=%s %q; want %s %q", start, basis, tc.wantStart, tc.wantBasis)
			}
			goneAt, err := s.RecordPermissionFallbacks(at, store.DefaultLockWait, []store.FallbackObservation{tc.obs})
			if err != nil {
				t.Fatal(err)
			}
			got, err := s.GetPermissionRequest(id, seed.RequestToken)
			if err != nil {
				t.Fatal(err)
			}
			if !got.FallbackAt.Equal(start) || got.FallbackBasis != basis {
				t.Errorf("persisted clock=%s %q; FallbackClock said %s %q", got.FallbackAt, got.FallbackBasis, start, basis)
			}
			if tc.persistsNil && (!got.FallbackAt.IsZero() || got.FallbackBasis != "") {
				t.Errorf("a clock was stored for a request that has none: %s %q", got.FallbackAt, got.FallbackBasis)
			}
			if !got.HookGoneAt.Equal(tc.wantGoneAt) || !goneAt[pr.RequestID].Equal(tc.wantGoneAt) {
				t.Errorf("hook_gone_at=%s (returned %s); want %s", got.HookGoneAt, goneAt[pr.RequestID], tc.wantGoneAt)
			}
		})
	}
}

// b.gyr: a later write failure must not publish clocks from a rolled-back transaction.
func TestRecordPermissionFallbacksReturnsNilOnRollback(t *testing.T) {
	at := time.Date(2026, 10, 19, 23, 59, 59, 123000000, time.UTC)
	path := filepath.Join(t.TempDir(), "state.db")
	id, err := apitest.SeedSpawn(path, "fallback-rollback", store.StateCheckPermission, "", "on", "", true)
	if err != nil {
		t.Fatal(err)
	}
	var requests []apitest.PermissionRequestSeed
	for _, tool := range []string{"Bash", "Read"} {
		request, err := apitest.SeedPermissionRequest(path, id, tool,
			apitest.PermissionTimes(at.Add(-time.Hour), at.Add(-50*time.Minute), at.Add(-5*time.Minute), time.Time{}, time.Time{}, ""))
		if err != nil {
			t.Fatal(err)
		}
		requests = append(requests, request)
	}
	// A persistent trigger also applies to the store's separate write connection.
	execRaw(t, path, `CREATE TRIGGER fail_second_fallback BEFORE UPDATE ON permission_requests
 WHEN OLD.tool_name='Read' BEGIN SELECT RAISE(ABORT,'injected fallback failure'); END`)
	s, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	var observations []store.FallbackObservation
	for _, request := range requests {
		observations = append(observations, store.FallbackObservation{
			RequestID: request.RequestID, ConfirmBy: at.Add(-4 * time.Minute), ProcessGone: true,
		})
	}
	stored, err := s.RecordPermissionFallbacks(at, store.DefaultLockWait, observations)
	if err == nil {
		t.Fatal("RecordPermissionFallbacks succeeded despite the injected write failure")
	}
	if stored != nil {
		t.Errorf("RecordPermissionFallbacks returned rolled-back clocks: %v; want nil", stored)
	}
	first, err := s.GetPermissionRequest(id, requests[0].RequestToken)
	if err != nil {
		t.Fatal(err)
	}
	if !first.HookGoneAt.IsZero() || !first.FallbackAt.IsZero() || first.FallbackBasis != "" {
		t.Errorf("first request's fallback write was not rolled back: %+v", first)
	}
}

// A request recorded before schema v7 whose creation time is unknown has no
// clock whatever its basis: there is nothing to start it from.
func TestFallbackClockOfPreV7RequestWithoutCreationTime(t *testing.T) {
	at := time.Date(2026, 10, 19, 23, 59, 59, 123000000, time.UTC)
	for _, o := range []store.FallbackObservation{
		{ConfirmBy: at.Add(-time.Minute), CantTell: true},
		{ConfirmBy: at.Add(-time.Minute), ProcessGone: true},
	} {
		if start, basis := store.FallbackClock(store.AgentClaude, "on", store.PermissionRow{}, o, at); !start.IsZero() || basis != "" {
			t.Errorf("%+v: clock=%s %q; want none", o, start, basis)
		}
	}
}

// b.x9o: a lost COMMIT reply proves the exact evidence or none. In
// particular a record-only commit cannot borrow an unchanged version as its
// proof; a second reader's later record defeats the original landed check.
func TestDisplayRecordCommitUncertainty(t *testing.T) {
	for _, kind := range []string{"entry", "record only"} {
		for _, cut := range []string{"landed", "rolled back", "newer record"} {
			t.Run(kind+"/"+cut, func(t *testing.T) {
				f := newV5Store(t)
				id := f.seed(store.StateWorking, "", rowVersionSeed()...)
				start := time.UnixMilli(evidenceSeedMs)
				read := func(s *store.Store) store.Spawn {
					t.Helper()
					row, err := s.GetSpawn(id)
					if err != nil {
						t.Fatal(err)
					}
					return row
				}
				observe := func(s *store.Store, row store.Spawn, at time.Time) (store.DisplayOutcome, error) {
					return s.ObserveIdleScreenOutcome(row, store.PaneSample{SHA256: "pane"}, at, time.Minute, store.SettleRead{})
				}
				commitUnlessBusy(t, func() (store.DisplayDetail, error) {
					out, err := observe(f.s, read(f.s), start)
					return out.Display, err
				})
				before := read(f.s)
				now := start.Add(time.Second)
				if kind == "entry" {
					now = start.Add(time.Minute)
				}
				other, err := store.Open(f.path)
				if err != nil {
					t.Fatal(err)
				}
				defer other.Close()
				lost := errors.New("display commit reply lost")
				var fired atomic.Bool
				var winner store.Spawn
				// b.svg: unconfirmed-commit classification keeps the production budget.
				f.s = f.s.WithImmediateWorkBudgetForTest(0)
				store.ObserveDecisionBoundaryForTest(t, f.s, f.path, func(_ context.Context, q string) error {
					if q == "COMMIT" && cut == "rolled back" && fired.CompareAndSwap(false, true) {
						return lost
					}
					return nil
				}, func(context.Context) error {
					if cut == "rolled back" || !fired.CompareAndSwap(false, true) {
						return nil
					}
					if cut == "newer record" {
						// b.svg: the successful competing writer has incidental execution time.
						out, err := observe(other.WithImmediateWorkBudgetForTest(30*time.Second), read(other), now.Add(time.Second))
						if err != nil || !out.Committed {
							t.Fatalf("newer record failed: %+v %v", out, err)
						}
						winner = read(other)
					}
					return lost
				})
				out, err := observe(f.s, before, now)
				if !fired.Load() {
					t.Fatal("uncertain commit cut never fired")
				}
				after := read(other)
				if cut == "landed" {
					if err != nil || !out.Committed || out.Evidence == before.DisplayEvidence || out.Evidence != after.DisplayEvidence || out.Display != after.CommittedDisplay() {
						t.Fatalf("exact landed record not recovered: %+v %v", out, err)
					}
					first := start
					if kind == "entry" {
						first = now
					}
					want := store.Confirmation{Status: store.ConfirmationConfirmed, ConfirmedAtMillis: first.UnixMilli(), CheckedAtMillis: now.UnixMilli(), Source: store.EvidencePane}
					if rec := after.DisplayConfirmation(out.Display, out.Evidence); rec != want {
						t.Fatalf("landed record %+v; want %+v", rec, want)
					}
					return
				}
				if !errors.Is(err, store.ErrCommitUnconfirmedForTest) || out.Committed || out.Evidence != before.DisplayEvidence || out.Display != before.CommittedDisplay() || out.Families != nil {
					t.Fatalf("unresolved commit claimed evidence: %+v %v", out, err)
				}
				want := before
				if cut == "newer record" {
					want = winner
				}
				if after.DisplayEvidence != want.DisplayEvidence || after.DisplayObservation != want.DisplayObservation || after.ObservationVersion != want.ObservationVersion || after.PaneSinceMillis != want.PaneSinceMillis {
					t.Fatal("uncertain observer overwrote the committed snapshot")
				}
			})
		}
	}
}
