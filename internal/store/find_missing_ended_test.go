package store_test

// The move of a live Codex row holding an end report to ended
// (MarkEndedIfSameLife; SR-6.5, MC-2): the end-report guard's refusals and the
// one instant at which it closes the row's requests and subagent records. Its
// columns and snapshot guards are in find_missing_writes_test.go and
// row_version_find_missing_test.go, its deny reason and trail in
// relay_close_test.go (package store), its rollbacks in store_errors_test.go.

import (
	"database/sql"
	"reflect"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// TestMarkPauseEndedGuards (b.ern) checks live-row completion and refusals for
// invalid exit evidence, stale snapshots and ineligible rows. Process-proven
// missing rows are covered below. Refusals leave the row and cleanup untouched.
func TestMarkPauseEndedGuards(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		agent  string
		state  string
		change func(*store.RowSnapshot, *store.ProcessExit)
	}{
		{name: "verified exit"},
		{name: "non-Codex", agent: store.AgentClaude},
		{name: "ended", state: store.StateEnded},
		{name: "missing", state: store.StateMissing},
		{name: "snapshot mismatch", change: func(s *store.RowSnapshot, _ *store.ProcessExit) { s.RowVersion++ }},
		{name: "no exited evidence", change: func(_ *store.RowSnapshot, e *store.ProcessExit) { *e = store.ProcessExit{} }},
		{name: "no pid", change: func(_ *store.RowSnapshot, e *store.ProcessExit) { e.PID = 0 }},
		{name: "no start", change: func(_ *store.RowSnapshot, e *store.ProcessExit) { e.Start = "" }},
		{name: "no time", change: func(_ *store.RowSnapshot, e *store.ProcessExit) { e.AtMillis = 0 }},
		{name: "another process", change: func(_ *store.RowSnapshot, e *store.ProcessExit) { e.PID++ }},
		{name: "another start", change: func(_ *store.RowSnapshot, e *store.ProcessExit) { e.Start = "other-start" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newV5Store(t)
			agent, state := tc.agent, tc.state
			if agent == "" {
				agent = store.AgentCodex
			}
			if state == "" {
				state = store.StateWaiting
			}
			id := f.seed(state, "pause-session", apitest.WithAgent(agent), apitest.WithLaunchIdentity(fullIdentity()))
			token := seedRequest(t, f, id)
			mix := f.seedCloseMix(id)
			row := rvExamine(t, f, id)
			exit := store.ProcessExit{PID: row.Identity.PanePID, Start: row.Identity.PaneStarttime, AtMillis: time.Now().UnixMilli()}
			snapshot := row.Snapshot
			if tc.change != nil {
				tc.change(&snapshot, &exit)
			}
			before, requests := f.rawColumns(id), f.reuseRequests(t, id)
			mark := store.TrailMark(t)
			var prior string
			var res store.CondResult
			var recorded bool
			var err error

			lo, hi := cmWindow(func() {
				prior, res, recorded, err = f.s.MarkPauseEndedIfSameLifeFrom(id, snapshot, exit)
			})

			if tc.name != "verified exit" {
				if err != nil || prior != "" || res != store.CondChanged || recorded {
					t.Fatalf("pause end = %q, %v, %t, %v; want unchanged", prior, res, recorded, err)
				}
				if after := f.rawColumns(id); !reflect.DeepEqual(after, before) {
					t.Errorf("refusal changed row: before %+v; after %+v", before, after)
				}
				if after := f.reuseRequests(t, id); !reflect.DeepEqual(after, requests) {
					t.Errorf("refusal changed requests: before %+v; after %+v", requests, after)
				}
				f.assertMixUnchanged(mix)
				for _, event := range []string{"ad.spawn.state_transition", "ad.row_mutation.committed", "ad.find_missing.tick"} {
					if lines := store.TrailEventsSince(t, mark, event, id); len(lines) != 0 {
						t.Errorf("refusal emitted %s: %v", event, lines)
					}
				}
				return
			}
			if err != nil || prior != state || res != store.CondApplied || !recorded {
				t.Fatalf("pause end = %q, %v, %t, %v; want applied with recorded exit", prior, res, recorded, err)
			}
			after := rvExamine(t, f, id)
			if after.State != store.StateEnded || after.SessionID != row.SessionID || after.EndReportedAtMillis != 0 || after.RowVersion != row.RowVersion+1 {
				t.Errorf("row = %+v; want ended, retained session, no end report and one version advance", after)
			}
			if value, c := after.ProcessConfirmation(); value != store.ProcessExited || c.Status != store.ConfirmationConfirmed || c.ConfirmedAtMillis != exit.AtMillis {
				t.Errorf("process = %s, %+v; want confirmed exit at %d", value, c, exit.AtMillis)
			}
			request, err := f.s.GetPermissionRequest(id, token)
			if err != nil || request.Decision != "deny" || request.DecisionReason != store.DecisionReasonEnded || request.ClosedAt.IsZero() || request.ProvenGoneHow != store.ProvenGoneAgentGone {
				t.Errorf("request = %+v, %v; want denied ended and proven agent_gone", request, err)
			}
			f.assertMixClosedInWindow(mix, lo, hi)
		})
	}
}

// b.88n: waiting-keys pause shares keyless pause's evidence guards when
// recovery has already marked the captured launch missing from process exit.
func TestMarkPauseEndedProcessMissing(t *testing.T) {
	t.Parallel()
	for _, tc := range []string{"process missing", "tmux missing", "unattributed missing", "malformed state", "stale state", "stale process", "another exit", "changed snapshot", "new launch"} {
		t.Run(tc, func(t *testing.T) {
			f := newV5Store(t)
			id := f.seed(store.StateWaiting, "pause-session", apitest.WithAgent(store.AgentCodex), apitest.WithLaunchIdentity(fullIdentity()))
			row := rvExamine(t, f, id)
			exit := store.ProcessExit{PID: row.Identity.PanePID, Start: row.Identity.PaneStarttime, AtMillis: time.Now().UnixMilli()}
			source := store.EvidenceProcess
			if tc == "tmux missing" {
				source = store.EvidenceTmux
			} else if tc == "unattributed missing" {
				source = ""
			}
			if _, res, _, err := f.s.RecoveryWrites(row).MarkMissingIfSameLifeFrom(id, row.Snapshot, source, exit); err != nil || res != store.CondApplied {
				t.Fatalf("mark missing = %v, %v; want applied", res, err)
			}
			snapshot := rvExamine(t, f, id).Snapshot
			switch tc {
			case "malformed state":
				setBusySendFact(t, f.path, `UPDATE spawns SET state_evidence = '{}' WHERE instance_id = ?`, id)
			case "stale state":
				setBusySendFact(t, f.path, `UPDATE spawns SET state_evidence = json_set(state_evidence, '$.life', life_number - 1) WHERE instance_id = ?`, id)
			case "stale process":
				setBusySendFact(t, f.path, `UPDATE spawns SET process_evidence = json_set(process_evidence, '$.token', 'old') WHERE instance_id = ?`, id)
			case "another exit":
				exit.Start = "another-process-start"
			case "changed snapshot":
				snapshot.RowVersion--
			case "new launch":
				res, version, err := f.s.MoveToPending(id, snapshot, exit.AtMillis, "resumed", "", "", store.LaunchOwner{})
				if err != nil || res != store.CondApplied {
					t.Fatalf("resume = %v, %v", res, err)
				}
				if res, err := f.s.RecordLaunchIdentity(id, version, "resumed", row.Identity); err != nil || res != store.CondApplied {
					t.Fatalf("record resumed identity = %v, %v", res, err)
				}
				fresh := rvExamine(t, f, id)
				if _, res, _, err := f.s.RecoveryWrites(fresh).MarkMissingIfSameLifeFrom(id, fresh.Snapshot, store.EvidenceProcess, exit); err != nil || res != store.CondApplied {
					t.Fatalf("mark resumed launch missing = %v, %v", res, err)
				}
			}
			before := rvExamine(t, f, id)
			mark := store.TrailMark(t)

			prior, res, recorded, err := f.s.MarkPauseEndedIfSameLifeFrom(id, snapshot, exit)

			after := rvExamine(t, f, id)
			if tc != "process missing" {
				if err != nil || res != store.CondChanged || prior != "" || recorded || !reflect.DeepEqual(before, after) {
					t.Fatalf("refused completion = %q, %v, %t, %v; row changed: %t", prior, res, recorded, err, !reflect.DeepEqual(before, after))
				}
				for _, event := range []string{"ad.spawn.state_transition", "ad.row_mutation.committed", "ad.find_missing.tick"} {
					if lines := store.TrailEventsSince(t, mark, event, id); len(lines) != 0 {
						t.Errorf("refusal emitted %s: %v", event, lines)
					}
				}
				return
			}
			if err != nil || res != store.CondApplied || prior != store.StateMissing || !recorded ||
				after.State != store.StateEnded || after.SessionID != before.SessionID || after.EndReportedAtMillis != 0 || after.RowVersion != before.RowVersion+1 {
				t.Fatalf("completion = %q, %v, %t, %v; row %+v; want ended with retained session and one version advance", prior, res, recorded, err, after)
			}
			if value, c := after.ProcessConfirmation(); value != store.ProcessExited || c.Status != store.ConfirmationConfirmed || c.ConfirmedAtMillis != exit.AtMillis {
				t.Errorf("process = %s, %+v; want confirmed exit at %d", value, c, exit.AtMillis)
			}
		})
	}
}

// storeEndReportRaw writes v to id's end_reported_at as it is, bypassing the
// store's writes, so a value only a hand edit stores is expressible.
func (f *v5Store) storeEndReportRaw(id string, v any) {
	f.t.Helper()
	db, err := sql.Open("sqlite", f.path)
	if err != nil {
		f.t.Fatalf("raw sql.Open(%q): %v", f.path, err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`UPDATE spawns SET end_reported_at = ? WHERE instance_id = ?`, v, id); err != nil {
		f.t.Fatalf("set end_reported_at = %v: %v", v, err)
	}
}

// TestMarkEndedRefusedWithoutEndReport checks the move is refused, writing
// nothing, for a row that is not a Codex row holding an end report: a Claude
// row (even one a hand gave an end report), a Codex row whose end report is
// NULL, zero, negative, text or a real (only a positive integer is a report),
// and one whose report was cleared after the snapshot was read (a racing
// SessionStart). The row, its open and decided requests, its subagent records
// and the trail stay as they were.
func TestMarkEndedRefusedWithoutEndReport(t *testing.T) {
	cases := []struct {
		name  string
		opts  []apitest.SpawnOption
		raw   any  // stored over end_reported_at before the snapshot is read, when set
		clear bool // clear end_reported_at after the snapshot is read
	}{
		{name: "Claude row holding an end report", opts: []apitest.SpawnOption{apitest.WithEndReportedAt(rvEndReported)}},
		{name: "Codex row, NULL", opts: []apitest.SpawnOption{apitest.WithAgent(store.AgentCodex)}},
		{name: "Codex row, zero", opts: []apitest.SpawnOption{apitest.WithAgent(store.AgentCodex), apitest.WithEndReportedAt(0)}},
		{name: "Codex row, negative", opts: []apitest.SpawnOption{apitest.WithAgent(store.AgentCodex), apitest.WithEndReportedAt(-5)}},
		{name: "Codex row, text", opts: []apitest.SpawnOption{apitest.WithAgent(store.AgentCodex)}, raw: "reported"},
		{name: "Codex row, real", opts: []apitest.SpawnOption{apitest.WithAgent(store.AgentCodex)}, raw: 1.5},
		{name: "report cleared after the snapshot", opts: codexEnded, clear: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newV5Store(t)
			id := f.seed(store.StateWorking, "", append([]apitest.SpawnOption{apitest.WithLaunchIdentity(fullIdentity())}, tc.opts...)...)
			if tc.raw != nil {
				f.storeEndReportRaw(id, tc.raw)
			}
			decided := seedRequest(t, f, id)
			seedRequest(t, f, id)
			ok, err := f.s.DecidePermissionRequest(id, decided, "allow", "", store.WriterProcessDecide)
			wantBool(t, "DecidePermissionRequest", ok, err, true)
			mix := f.seedCloseMix(id)
			sp := rvExamine(t, f, id)
			if tc.clear {
				f.storeEndReportRaw(id, nil)
			}
			before, requests := f.rawColumns(id), f.reuseRequests(t, id)
			mark := store.TrailMark(t)

			prior, res, err := f.s.MarkEndedIfSameLife(id, sp.Snapshot)

			if err != nil || res != store.CondChanged || prior != "" {
				t.Fatalf("MarkEndedIfSameLife = %q, %v, %v; want \"\", CondChanged, nil", prior, res, err)
			}
			if after := f.rawColumns(id); !reflect.DeepEqual(after, before) {
				t.Errorf("row changed:\n before %+v\n after  %+v", before, after)
			}
			if after := f.reuseRequests(t, id); len(requests) != 2 || !reflect.DeepEqual(after, requests) {
				t.Errorf("requests %+v -> %+v; want the two seeded requests unchanged", requests, after)
			}
			f.assertMixUnchanged(mix)
			for _, ev := range []string{"ad.spawn.state_transition", "ad.row_mutation.committed", "ad.find_missing.tick"} {
				if lines := store.TrailEventsSince(t, mark, ev, id); len(lines) != 0 {
					t.Errorf("%s lines = %v; want none", ev, lines)
				}
			}
		})
	}
}

// TestMarkEndedClosesRecordsAtOneInstant checks an applied move closes the
// row's requests and its subagent records at one instant of the store's clock
// (SR-8.1, b.xjn): an undecided request is denied with reason ended and closed,
// a decided one keeps its verdict (and stays open for its ack), every request is
// proven agent_gone, and each entry's lost_at equals those instants. It emits no state transition: the
// row's record is the caller's.
func TestMarkEndedClosesRecordsAtOneInstant(t *testing.T) {
	f := newV5Store(t)
	id := f.seed(store.StateWaiting, "", append([]apitest.SpawnOption{apitest.WithLaunchIdentity(fullIdentity())}, codexEnded...)...)
	decided, undecided := seedRequest(t, f, id), seedRequest(t, f, id)
	ok, err := f.s.DecidePermissionRequest(id, decided, "allow", "", store.WriterProcessDecide)
	wantBool(t, "DecidePermissionRequest", ok, err, true)
	mix := f.seedCloseMix(id)
	sp := rvExamine(t, f, id)
	mark := store.TrailMark(t)

	var res store.CondResult
	lo, hi := cmWindow(func() {
		_, res, err = f.s.MarkEndedIfSameLife(id, sp.Snapshot)
	})

	if err != nil || res != store.CondApplied {
		t.Fatalf("MarkEndedIfSameLife = %v, %v; want CondApplied, nil", res, err)
	}
	f.assertMixClosedInWindow(mix, lo, hi)
	entry, _ := f.entryOf(id, cmRecord)
	at := entry.LostAt.(int64)
	reqs := f.reuseRequests(t, id)
	if len(reqs) != 2 {
		t.Fatalf("requests = %+v; want the two seeded", reqs)
	}
	for _, r := range reqs {
		wantDecision, wantReason := "allow", ""
		if r.RequestToken == undecided {
			wantDecision, wantReason = "deny", store.DecisionReasonEnded
		}
		closedOK := r.RequestToken != undecided || r.ClosedAt.UnixMilli() == at // a decided request awaits its ack: not closed
		if r.Decision != wantDecision || r.DecisionReason != wantReason || !closedOK ||
			r.ProvenGoneHow != store.ProvenGoneAgentGone || r.ProvenGoneAt.UnixMilli() != at {
			t.Errorf("request %s = decision %q (%q), closed_at %v, proven %q at %v; want %q (%q), proven agent_gone (closed too if undecided) at %d",
				r.RequestToken, r.Decision, r.DecisionReason, r.ClosedAt, r.ProvenGoneHow, r.ProvenGoneAt, wantDecision, wantReason, at)
		}
	}
	if lines := store.TrailEventsSince(t, mark, "ad.spawn.state_transition", id); len(lines) != 0 {
		t.Errorf("state transition lines = %v; want none from the move", lines)
	}
}
