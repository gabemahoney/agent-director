package api_test

// resume_test.go covers resume's refusals before its lookup, its launch, a
// move not applied and the restore (SR-8.1, SR-8.3, SR-8.5, SR-14, SR-20.6).
// Transcripts, lookup verdicts and "duplicate session" have their own files.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/gabemahoney/agent-director/internal/layout"
	"github.com/gabemahoney/agent-director/internal/resumedelegate"
	"github.com/gabemahoney/agent-director/internal/spawn"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/procfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
	"github.com/gabemahoney/agent-director/pkg/api/errnames"
)

// TestResumeRefusedBeforeLookup (SR-8.1 steps 1 and 2, SR-3.2, SR-3.13,
// SR-22.6; AC-RES-19, Epic 19): step 1's guards, an unusable recorded name, a
// control-character id and an uncreatable socket directory refuse before the
// lookup, though a session holds the name and a caller id is set: no tmux call,
// nothing written, no vanished socket directory made again. Step 1 beats the
// name, which beats the id.
func TestResumeRefusedBeforeLookup(t *testing.T) {
	// Serial: it sets AGENT_DIRECTOR_INSTANCE_ID with t.Setenv; it checks every record written to the
	// shared trail since its mark.
	unusable := []apitest.SpawnOption{apitest.WithTmuxSessionName(preGqeDefaultName)}
	rewritten := func(name string) func(resumeRow, string) apitest.DescCase {
		return func(resumeRow, string) apitest.DescCase {
			return apitest.DescUnusableNameRewritten(name, apitest.RewrittenChars{Dot: true})
		}
	}
	type refusal struct {
		params api.ResumeParams
		later  string // competing failure after the per-call permission guard
		name   string
		state  string // "" ended; "unknown": no row
		id     string // "" a fresh id
		bare   bool   // no session id
		gone   bool   // its transcript removed
		opts   []apitest.SpawnOption
		socket string // "vanished": its recorded socket's per-user directory is gone; "parent": that directory's parent too
		want   string
		desc   func(r resumeRow, socket string) apitest.DescCase // nil: not checked
	}
	cases := []refusal{
		// No session id, no transcript and none ever written are advice_follow_resume_test.go's B4-B6.
		{name: "unknown id", state: "unknown", want: "ErrSpawnNotFound"},
		{name: "live row", state: store.StateWaiting, want: "ErrSpawnNotResumable"},
		{name: "pending row", state: store.StatePending, want: "ErrSpawnNotResumable"},
		{name: "unusable name, live row", state: store.StateWaiting, opts: unusable, want: "ErrSpawnNotResumable"},
		{name: "unusable name, no session id", bare: true, opts: unusable, want: "ErrNoSessionId"},
		{name: "unusable name, transcript missing", gone: true, opts: unusable, want: "ErrJsonlMissing"},
		{name: "unusable name, its socket's per-user directory vanished", socket: "vanished", opts: unusable,
			want: "ErrInternal", desc: rewritten(preGqeDefaultName)},
		{name: "catalogue name mix.$b", opts: []apitest.SpawnOption{apitest.WithTmuxSessionName("mix.$b")},
			want: "ErrInternal", desc: rewritten("mix.$b")},
		{name: "control character in the id", id: "legacy\n" + uuid.NewString()[:8],
			opts: []apitest.SpawnOption{apitest.WithTmuxSessionName("ctl-" + uuid.NewString()[:8])}, want: "ErrInternal",
			desc: func(r resumeRow, _ string) apitest.DescCase { return apitest.DescResumeInstanceIDControlChar(r.ID) }},
		// The recorded name holds the id, so is unusable too: the name's refusal wins.
		{name: "control character in the id and the recorded name", id: "legacy\x1b" + uuid.NewString()[:8], want: "ErrInternal",
			desc: func(r resumeRow, _ string) apitest.DescCase { return apitest.DescUnusableNameControlChar(r.Name) }},
		{name: "socket directory cannot be made", socket: "parent", want: "ErrTmuxNotAvailable",
			desc: func(_ resumeRow, socket string) apitest.DescCase {
				refuse := &tmux.SocketDirError{Socket: socket, Dir: filepath.Dir(socket), Reason: tmux.SocketDirNotCreatable}
				return apitest.DescSocketDir(socket, refuse.Dir, refuse.Error())
			}},
	}

	// b.8gf: a non-empty list must not overtake earlier guards.
	allow := []string{"Read(/notes/**)"}
	for i := range 5 {
		cases[i].params.Allow = allow
		cases[i].opts = append(cases[i].opts, apitest.WithAgent(store.AgentCodex))
	}
	cases = append(cases,
		refusal{name: "allow with invalid send mode before row lookup", state: "unknown", params: api.ResumeParams{Allow: allow, SendMode: ptr("bad")}, want: "ErrInvalidFlags"},
		refusal{name: "allow with uncovered Agent Defaults", opts: []apitest.SpawnOption{apitest.WithAgent(store.AgentCodex)}, params: api.ResumeParams{Allow: allow, ConfirmedDelivery: ptr(true)}, want: "ErrCantSend"})
	// Each late boundary is isolated: an earlier competing failure cannot hide
	// a guard incorrectly moved past a later one.
	for _, agent := range []string{store.AgentCodex, store.AgentCursor} {
		for _, later := range []string{"eligible", "HOME", "invalid key", "missing cwd", "file cwd", "missing transcript", "invalid transcript"} {
			cases = append(cases, refusal{name: agent + " allow before " + later, later: later,
				opts: []apitest.SpawnOption{apitest.WithAgent(agent)}, params: api.ResumeParams{Allow: allow}, want: "ErrPermissionsUnsupported"})
		}
	}
	cases = append(cases, refusal{name: "cursor allow before saved selection", later: "cursor selection",
		opts: []apitest.SpawnOption{apitest.WithAgent(store.AgentCursor)}, params: api.ResumeParams{Allow: allow}, want: "ErrPermissionsUnsupported"})
	for _, f := range unusableNameFixtures() {
		cases = append(cases, refusal{name: f.label, opts: []apitest.SpawnOption{apitest.WithTmuxSessionName(f.raw)},
			want: "ErrInternal", desc: func(resumeRow, string) apitest.DescCase { return f.desc }})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newKillEnv(t)
			caller := e.seedRow(t, killRowSpec{NoSession: true})
			t.Setenv("AGENT_DIRECTOR_INSTANCE_ID", caller.ID)
			if tc.state == "unknown" {
				id, mark := "unknown-"+uuid.NewString()[:8], trailMark(t)
				_, err := e.resume(id, tc.params)
				assertOneName(t, err, tc.want)
				e.assertKillCalls(t)
				assertResumeEvents(t, mark, id)
				return
			}
			spec := e.resumableSpec(rlkSettled(e), agentGone, tc.opts...)
			spec.ID = tc.id
			if tc.state != "" {
				spec.State = tc.state
			}
			socket, gone := "", ""
			switch tc.socket {
			case "vanished":
				socket = vanishedUserSocket(t)
				gone = filepath.Dir(socket)
			case "parent":
				socket = filepath.Join(userSocketDir(filepath.Join(t.TempDir(), "gone")), "default")
				gone = filepath.Dir(filepath.Dir(socket))
			}
			if socket != "" {
				spec.Opts = append(spec.Opts, apitest.WithTmuxSocket(socket))
			}
			switch tc.later {
			case "HOME":
				spec.Opts = append(spec.Opts, apitest.WithExtraEnv(map[string]string{"HOME": "/saved/home"}))
			case "invalid key":
				spec.Opts = append(spec.Opts, apitest.WithExtraEnv(map[string]string{"INVALID=KEY": "value"}))
			case "cursor selection":
				spec.Opts = append(spec.Opts, apitest.WithExtraEnv(map[string]string{"CURSOR_DATA_DIR": "relative"}))
			case "missing cwd":
				spec.CWD = filepath.Join(t.TempDir(), "gone")
			case "file cwd":
				spec.CWD = filepath.Join(t.TempDir(), "file")
				if err := os.WriteFile(spec.CWD, nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			var r resumeRow
			if tc.bare {
				r = e.seedOnServer(t, spec, e.seedRow)
			} else {
				r = e.seedResumableRow(t, spec)
			}
			e.seedHolder(t, r.killRow, holderNone)
			if tc.gone || tc.later == "missing transcript" {
				if err := os.Remove(r.JSONLPath); err != nil {
					t.Fatalf("remove transcript: %v", err)
				}
			}
			if tc.later == "invalid transcript" {
				if err := os.Remove(r.JSONLPath); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(r.JSONLPath, 0700); err != nil {
					t.Fatal(err)
				}
			}
			before := e.snapshotResume(t, r)

			p := tc.params
			p.Delivery = ordinaryResumeParams(e.st, r.ID).Delivery
			_, err := e.resumeWith(e.st, r.ID, p)

			assertOneName(t, err, tc.want)
			if tc.desc != nil && err != nil {
				apitest.AssertDescription(t, err.Error(), tc.desc(r, socket), r.ID, caller.ID, r.Token)
			}
			e.assertKillCalls(t)
			e.assertResumeWroteNothing(t, before)
			if _, err := os.Stat(gone); gone != "" && !errors.Is(err, os.ErrNotExist) {
				t.Errorf("stat %s: %v; want still missing", gone, err)
			}
		})
	}
}

// pendStartedAt is the started_at the launch tests seed, far from the clock's
// time, so a launch start taken from started_at would show.
var pendStartedAt = time.Date(2026, 9, 27, 8, 0, 0, 0, time.UTC)

// TestResumeLaunch (SR-8.1 step 3, SR-8.3, SR-3.3, SR-3.5, SR-3.6, SR-14;
// AC-RES-08, AC-LKP-05, AC-LKP-17): the lookup alone precedes the move (the
// clock's launch start, a new token, the launch socket, the caller's parent);
// one create there, labelled (by id once the chained label fails), runs
// `claude --resume <session> --settings <json>` and the row's args and env;
// the identity write at the move's version records the reply's server and
// pane (none after a lost reply; hooks before it ignored); one
// ad.resume.moved_to_pending and no WARN. The columns the move clears and
// keeps, and a lost identity write, are internal/store's.
func TestResumeLaunch(t *testing.T) {
	// Serial: it sets AGENT_DIRECTOR_INSTANCE_ID with t.Setenv.
	cases := []struct {
		name, state string
		parent      bool   // a caller with a parent; else a bare shell
		socket      string // "vanished": its recorded socket's per-user directory is gone; "none": no recorded socket
		setup       func(t *testing.T, e *resumeEnv, r resumableRow)
		labelByID   bool // the chained label fails and the session is labelled by id
		noIdentity  bool // the identity write records nothing
	}{
		{name: "ended row, caller with a parent", state: store.StateEnded, parent: true},
		{name: "missing row, bare shell", state: store.StateMissing},
		{name: "recorded socket's per-user directory vanished", state: store.StateEnded, socket: "vanished"},
		{name: "no recorded socket", state: store.StateMissing, socket: "none"},
		{name: "chained label fails, labelled by id", state: store.StateEnded, labelByID: true,
			setup: func(_ *testing.T, e *resumeEnv, _ resumableRow) {
				e.rec.Script(tmuxfix.AnySocket, tmuxfix.Script{Failure: tmux.FailLabel, Times: 1}, tmux.CallCreate)
			}},
		{name: "lost reply", state: store.StateEnded, noIdentity: true, setup: func(_ *testing.T, e *resumeEnv, _ resumableRow) {
			e.rec.Script(tmuxfix.AnySocket, tmuxfix.Script{Failure: tmux.FailUnrecognized, ExitStatus: 0, Applied: true}, tmux.CallCreate)
		}},
		// SR-22.9 (decision A7): the moved row records no pane until the
		// identity write, so hooks before it are ignored and it applies.
		// These drive the store's gated write directly; the hook handler's
		// SessionStart first waits for the identity write, bounded by the
		// pending grace (SR-13.4).
		{name: "hooks before the identity write ignored", state: store.StateEnded,
			setup: func(t *testing.T, e *resumeEnv, r resumableRow) {
				e.rec.AfterCall(tmux.CallCreate, func(tmuxfix.SocketCall, error) {
					for _, ev := range []string{"Stop", "SessionStart"} {
						got := apitest.ApplyAgentHook(t, e.dbPath, r.ID, ev, r.SessionID, apitest.HookTranscript(r.JSONLPath, true))
						if got.Applied || got.Reason != store.HookReasonNoPaneRecorded {
							t.Errorf("%s before the identity write = %+v; want not applied, %s", ev, got, store.HookReasonNoPaneRecorded)
						}
					}
				})
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newResumeEnv(t)
			opts, socket := []apitest.SpawnOption{apitest.WithStartedAt(pendStartedAt), apitest.WithTurnStarts(6)}, e.socket
			switch tc.socket {
			case "vanished":
				socket = vanishedUserSocket(t)
				opts = append(opts, apitest.WithTmuxSocket(socket))
			case "none":
				opts = append(opts, apitest.WithNoLaunchToken())
			}
			r := e.seedRow(t, resumableSpec{State: tc.state, Opts: opts})
			priorBusy := seedBusyCoveredConversation(t, e.dbPath, r.ID)
			parent := ""
			if tc.parent {
				parent = pendParent(t, e)
				t.Setenv("AGENT_DIRECTOR_INSTANCE_ID", parent)
			}
			// The reply's server and pane run, so the identity write reads their start times.
			e.rec.AfterCall(tmux.CallCreate, func(tmuxfix.SocketCall, error) {
				srv, _ := e.rec.Server(socket)
				e.pc.Set(srv.PID, procfix.Alive(apitest.LinuxProcStarttime))
				for _, s := range e.rec.Sessions(socket) {
					e.pc.Set(s.Panes[0].PID, procfix.Alive(apitest.DarwinProcStarttime))
				}
			})
			if tc.setup != nil {
				tc.setup(t, e, r)
			}
			wantStart, mark := e.moveStart().UnixMilli(), trailMark(t)
			var moved apitest.SpawnColumns
			var atMove []tmux.Call
			e.store.afterMove(func() {
				moved, atMove = e.columns(t, r.ID), pendCallKinds(e.rec)
				assertBusyProjection(t, e.dbPath, r.ID, priorBusy)
				assertBusyLaunchPhase(t, e.dbPath, r.ID, "resume", "candidate", store.BusySendCovered)
			})

			res, err := e.resume(r.ID)

			if err != nil || res.InstanceID != r.ID {
				t.Fatalf("Resume = %+v, %v; want %s launched", res, err, r.ID)
			}
			assertBusyLaunchPhase(t, e.dbPath, r.ID, "resume", "current", store.BusySendCovered)
			if facts := busyFacts(t, e.dbPath, r.ID); facts.Binding != priorBusy.Binding || facts.Coverage != store.BusySendCovered {
				t.Fatal("resume lost conversation or coverage")
			}
			if cols := e.columns(t, r.ID); cols.TurnStarts != int64(0) {
				t.Fatalf("resume counter=%v", cols.TurnStarts)
			}
			calls := []tmux.Call{tmux.CallLookup, tmux.CallCreate}
			if tc.labelByID {
				calls = append(calls, tmux.CallSetLabel)
			}
			if got := callKinds(e.rec); !reflect.DeepEqual(got, calls) || !slices.Equal(atMove, calls[:1]) {
				t.Errorf("tmux calls = %v, %v by the move; want %v, the lookup alone by the move", got, atMove, calls)
			}
			for _, c := range e.rec.SocketCalls() {
				if c.Socket != socket {
					t.Errorf("%v on %q; want every call on the launch socket %q", c.Call, c.Socket, socket)
				}
			}
			if calls := e.rec.Calls(); len(calls) != 0 {
				t.Errorf("name-based tmux calls = %v; want none", calls)
			}

			// The move's arguments (the columns it clears and keeps are internal/store's TestMoveToPendingApplied).
			create := e.rec.SocketCallsOf(tmux.CallCreate)[0]
			tok, _ := moved.LaunchToken.(string)
			bv, _ := r.Before.RowVersion.(int64)
			if moved.State != store.StatePending || moved.LaunchStartedAt != wantStart || wantStart == pendStartedAt.UnixMilli() ||
				!spawnTokenRE.MatchString(tok) || tok == r.Identity.Token || create.Token != tok || moved.TmuxSocket != socket ||
				moved.ParentID != pendRowNullOr(parent) || moved.RowVersion != bv+1 {
				t.Errorf("row at the move = %+v; want pending, the clock's start %d, a new token the create labels with (%q), %s, parent %#v, version %d",
					moved, wantStart, create.Token, socket, pendRowNullOr(parent), bv+1)
			}

			// The create.
			cmd := create.Command
			if create.Target != r.Name || create.Cwd != r.CWD || create.InstanceID != r.ID || create.StoreID != e.storeID ||
				len(cmd) != 7 || cmd[0] != "claude" || cmd[1] != "--resume" || cmd[2] != r.SessionID || cmd[3] != "--settings" ||
				cmd[5] != "--model" || cmd[6] != "opus" {
				t.Errorf("create = %+v; want name %s, cwd %s, id %s, this store's id, claude --resume %s --settings <json> --model opus",
					create, r.Name, r.CWD, r.ID, r.SessionID)
			}
			for k, v := range map[string]string{"AGENT_DIRECTOR_INSTANCE_ID": r.ID, "AGENT_DIRECTOR_LABEL_PROJECT": "resume-fixture"} {
				if create.Envs[k] != v {
					t.Errorf("create env %s = %q; want %q", k, create.Envs[k], v)
				}
			}

			// The labelled session and the identity write.
			s := rplSessionNamed(t, e.rec, socket, r.Name)
			if s.Label != tmuxfix.Valid(tok, r.ID, e.storeID) || s.Panes[0].AdPane != tok {
				t.Errorf("session label %+v, pane label %q; want ad1 %s <$N> %s <store id>, pane %s", s.Label, s.Panes[0].AdPane, tok, r.ID, tok)
			}
			if tc.labelByID {
				l := e.rec.SocketCallsOf(tmux.CallSetLabel)[0]
				if l.Target != s.ID || l.PaneID != s.Panes[0].ID || l.Token != tok || l.InstanceID != r.ID || l.StoreID != e.storeID {
					t.Errorf("label by id = %+v; want session %s pane %s with {%s %s <store id>}", l, s.ID, s.Panes[0].ID, tok, r.ID)
				}
			}
			after := e.columns(t, r.ID)
			if after.Agent != "claude" {
				t.Errorf("agent after the resume = %v; want the row's claude kept", after.Agent)
			}
			srv, _ := e.rec.Server(socket)
			identity := []any{int64(srv.PID), srv.Start, apitest.LinuxProcStarttime, s.Panes[0].ID, int64(s.Panes[0].PID), apitest.DarwinProcStarttime}
			if tc.noIdentity {
				identity = noIdentity
			} else if mv, _ := moved.RowVersion.(int64); after.RowVersion != mv+1 {
				t.Errorf("row_version after the identity write = %#v; want %d", after.RowVersion, mv+1)
			}
			if got := identityCols(after); !reflect.DeepEqual(got, identity) {
				t.Errorf("identity columns = %#v; want %#v", got, identity)
			}

			// The trail and the log.
			assertResumeEvents(t, mark, r.ID, "ad.resume.moved_to_pending")
			if l := pendTrail(t, "ad.resume.moved_to_pending", r.ID); len(l) == 1 {
				assertAPITrailStr(t, l[0], "prior_state", tc.state)
				assertAPITrailStr(t, l[0], "session_id", r.SessionID)
				assertAPITrailStr(t, l[0], "source", "ad_resume")
			}
			if strings.Contains(e.logs.String(), "WARN") {
				t.Errorf("client log = %q; want no WARN", e.logs.String())
			}
			if fi, err := os.Stat(filepath.Dir(socket)); tc.socket == "vanished" && (err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700) {
				t.Errorf("socket directory %s: %v; want a 0700 directory", filepath.Dir(socket), err)
			}
		})
	}
}

// F1: publication uncertainty must preserve the baseline lost-reply success,
// independently of covered authority; never restore or recreate the launch.
func TestResumeLostReplyPublicationPreservesSuccess(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		agent    string
		coverage store.BusySendCoverage
	}{
		{"claude", store.BusySendCovered},
		{"codex", store.BusySendNotCovered},
	} {
		for _, replaced := range []bool{false, true} {
			t.Run(tc.agent+"/"+map[bool]string{false: "publication error", true: "candidate replaced"}[replaced], func(t *testing.T) {
				e := newResumeEnv(t)
				opts := []apitest.SpawnOption{apitest.WithNoPreTrust()}
				if tc.agent == "codex" {
					opts = append(opts, codexRowOpts(seedCodexFolder(t, t.TempDir()).env())...)
				}
				r := e.seedResumable(t, store.StateEnded, opts...)
				old := ""
				if tc.agent == "codex" {
					e.cfg.Launch.CodexPath = codexReadinessStandIn(t)
					e.goal = func(spawn.CodexGoalEnvironment, spawn.CodexGoalInput) spawn.CodexGoalResult {
						return spawn.CodexGoalResult{}
					}
					old = seedResumeReadinessResources(t, e.storeID, r.Identity.Token)
				}
				prior := busyFacts(t, e.dbPath, r.ID)
				if tc.coverage == store.BusySendCovered {
					prior = seedBusyCoveredConversation(t, e.dbPath, r.ID)
				}
				e.rec.Script(tmuxfix.AnySocket, tmuxfix.Script{Failure: tmux.FailUnrecognized, ExitStatus: 0, Applied: true}, tmux.CallCreate)
				var replacement apitest.BusySendFacts
				var replacementRow apitest.SpawnColumns
				if !replaced {
					e.store.failPublication(nil)
				}
				e.rec.AfterCall(tmux.CallCreate, func(tmuxfix.SocketCall, error) {
					if !replaced {
						return
					}
					row, err := e.st.GetSpawn(r.ID)
					if err != nil {
						t.Fatal(err)
					}
					if _, res, err := readStoreForTest(e.st).MarkMissingIfSameLife(r.ID, row.Snapshot); err != nil || res != store.CondApplied {
						t.Fatalf("finish replaced launch=%v,%v", res, err)
					}
					row, err = e.st.GetSpawn(r.ID)
					if err != nil {
						t.Fatal(err)
					}
					if res, _, err := e.st.MoveToPendingWithExit(r.ID, row.Snapshot, e.clock.Now().UnixMilli(), "1122334455667788", e.socket, "", store.LaunchOwner{},
						store.BusySendDefaultsChoice{}, exitEvidenceFor(t, e.st, r.ID)); err != nil || res != store.CondApplied {
						t.Fatalf("stage replacement=%v,%v", res, err)
					}
					replacement, replacementRow = busyFacts(t, e.dbPath, r.ID), e.columns(t, r.ID)
				})

				result, err := e.resume(r.ID)
				if err != nil || result.InstanceID != r.ID || result.PreTrust != "skipped" {
					t.Fatalf("lost-reply resume=%+v,%v; want baseline instance_id/pre_trust success", result, err)
				}

				if tc.agent == "codex" {
					assertReadiness(t, e.storeID, e.store.moveToken, "watched")
					assertResumeReadinessResources(t, old, false)
				}

				if replaced {
					if facts := busyFacts(t, e.dbPath, r.ID); !reflect.DeepEqual(facts, replacement) || !reflect.DeepEqual(e.columns(t, r.ID), replacementRow) {
						t.Fatal("obsolete creator changed replacement facts or row")
					}
				} else {
					if logs := e.logs.String(); !strings.Contains(logs, "WARN") || !strings.Contains(logs, r.ID) || !strings.Contains(logs, errInjectedStore.Error()) {
						t.Fatalf("publication store error was not warned: %q", logs)
					}
					assertBusyLaunchPhase(t, e.dbPath, r.ID, "resume", "uncertain", tc.coverage)
				}
				assertBusyProjection(t, e.dbPath, r.ID, prior)
				facts := busyFacts(t, e.dbPath, r.ID)
				wantLaunches := 2
				if replaced {
					wantLaunches++
				}
				if len(facts.Launches) != wantLaunches || len(facts.Conversations) != 1 {
					t.Fatalf("post-create core facts=%+v", facts)
				}
				for _, launch := range facts.Launches {
					want := prior.Launches[0]
					if launch.ID == want.ID && tc.coverage == store.BusySendCovered {
						// A covered resume's staging records the earlier Launch's
						// End with its exit evidence (SR-6.2); the creator adds nothing.
						if launch.EndCause.String != "process_exited" || !launch.EndedAt.Valid || launch.Revision != want.Revision+1 {
							t.Fatalf("staging left the earlier Launch's End unrecorded: %+v", launch)
						}
						want.EndCause, want.EndedAt, want.Revision = launch.EndCause, launch.EndedAt, launch.Revision
					}
					if launch.ID == want.ID && !reflect.DeepEqual(launch, want) {
						t.Fatalf("creator changed the earlier published Launch: %+v", launch)
					}
					if !replaced && launch.Kind == "resume" && (launch.Token.String != e.store.moveToken || launch.Conversation != prior.Binding || launch.EndCause.Valid || launch.EndedAt.Valid) {
						t.Fatalf("failed publication lost exact candidate facts: %+v", launch)
					}
				}
				cols := e.columns(t, r.ID)
				if cols.State != store.StatePending || cols.LaunchOwnerPID != nil || cols.LaunchOwnerStarttime != nil || cols.LaunchOwnerPIDNS != nil {
					t.Fatalf("post-create row restored or owner retained: %+v", cols)
				}
				if e.store.restores != 0 || e.store.publications != 1 {
					t.Fatalf("restores=%d, publications=%d; want 0,1", e.store.restores, e.store.publications)
				}
				if got := callKinds(e.rec); !reflect.DeepEqual(got, []tmux.Call{tmux.CallLookup, tmux.CallCreate}) {
					t.Fatalf("post-create calls=%v; want one lookup and one create", got)
				}
				created := rplSessionNamed(t, e.rec, e.socket, r.Name)
				create := rstOneCreate(t, e)
				if created.Label != tmuxfix.Valid(create.Token, r.ID, e.storeID) || created.Panes[0].AdPane != create.Token {
					t.Fatal("failed publication lost the possibly running session")
				}
				if !replaced {
					adviceAssertManifest(t, "resume", "", "Lost tmux reply: success; no restore/retry.")
					adviceAssertManifest(t, "resume", "instance_id", "Successful creation with a lost tmux create reply returns instance_id and pre_trust for every agent, with no restoration or retry.")
					srv, _ := e.rec.Server(e.socket)
					e.pc.Set(srv.PID, procfix.Alive(apitest.LinuxProcStarttime))
					e.pc.Set(created.Panes[0].PID, procfix.Alive(apitest.DarwinProcStarttime))
					e.rec.SetCapture(e.socket, created.Panes[0].ID, "launch awaiting report-in")
					if got, err := api.Get(e.reads(), api.RelayView{}, r.ID); err != nil || got.State != store.StatePending {
						t.Fatalf("inspection get=%+v,%v", got, err)
					}
					if got, err := e.c.ReadPane(api.ReadPaneParams{InstanceID: r.ID}); err != nil || got.Pane != "launch awaiting report-in" {
						t.Fatalf("inspection read-pane=%+v,%v", got, err)
					}
					assertBusyLaunchPhase(t, e.dbPath, r.ID, "resume", "uncertain", tc.coverage)
					row, err := e.st.GetSpawn(r.ID)
					if err != nil {
						t.Fatal(err)
					}
					identity := store.LaunchIdentity{Token: create.Token, Socket: e.socket,
						ServerPID: srv.PID, ServerStart: srv.Start, ServerStarttime: apitest.LinuxProcStarttime,
						PaneID: created.Panes[0].ID, PanePID: created.Panes[0].PID, PaneStarttime: apitest.DarwinProcStarttime}
					if res, err := e.st.AdoptIdentityIfUnchanged(r.ID, row.Snapshot, identity); err != nil || res != store.CondApplied {
						t.Fatalf("later guarded adoption=%v,%v", res, err)
					}
					assertBusyLaunchPhase(t, e.dbPath, r.ID, "resume", "current", tc.coverage)
					if _, err := e.resume(r.ID); !errors.Is(err, api.ErrSpawnNotResumable) {
						t.Fatalf("pending launch retry=%v; want refusal", err)
					}
					if len(e.rec.SocketCallsOf(tmux.CallCreate)) != 1 || e.store.restores != 0 {
						t.Fatal("inspection/retry restored or duplicated the running launch")
					}
				}
			})
		}
	}
}

// TestResumeMoveNotApplied (SR-8.3, SR-8.6, SR-5.8; AC-RES-09, AC-RES-11):
// when a competing resume before or after this call's lookup changed the row,
// or the row was removed, or the move fails in the store, resume returns its
// error after its one lookup: no create, no restore, no ad.resume.* line, the
// row as the race left it.
func TestResumeMoveNotApplied(t *testing.T) {
	// Serial: it sets AGENT_DIRECTOR_INSTANCE_ID with t.Setenv (os.Setenv for the competing resume).
	competing := func(t *testing.T, e *resumeEnv, id string) {
		loser := os.Getenv("AGENT_DIRECTOR_INSTANCE_ID")
		os.Setenv("AGENT_DIRECTOR_INSTANCE_ID", pendParent(t, e)) //nolint:errcheck // put back below; t.Setenv restores it at cleanup
		defer os.Setenv("AGENT_DIRECTOR_INSTANCE_ID", loser)      //nolint:errcheck
		if _, err := e.resume(id); err != nil {
			t.Errorf("competing resume: %v", err)
		}
	}
	lostRace := apitest.DescResumeLostRace()
	cases := []struct {
		name        string
		race        func(t *testing.T, e *resumeEnv, id string) // nil: none
		afterLookup bool                                        // the race runs as this call's lookup returns, else after its read
		want        string
		desc        apitest.DescCase
		codex       bool
		noSession   bool // the row records a launch token but no session of that launch
	}{
		// Another write after the read loses the move the same way: advice_follow_resume_test.go's B3.
		// The winner's session is up at this call's lookup, a leftover, so its one re-read finds the row changed.
		{"a competing resume moved it before the lookup", competing, false, "ErrSpawnNotResumable", lostRace, false, false},
		// b.1n6: the winner's young session is then this id's own abandoned launch, refused through the same re-read.
		{"a competing resume moved it before the lookup, no session recorded", competing, false, "ErrSpawnNotResumable",
			lostRace, false, true},
		{"a competing resume moved it after the lookup", competing, true, "ErrSpawnNotResumable", lostRace, false, false},
		{"the row removed", func(t *testing.T, e *resumeEnv, id string) {
			if err := storefix.DeleteWithExit(t, e.st, id); err != nil {
				t.Errorf("DeleteSpawn: %v", err)
			}
		}, false, "ErrSpawnNotFound", apitest.DescCase{Name: "ErrSpawnNotFound, removed before the move"}, false, false},
		{"store error", nil, false, "ErrInternal", apitest.DescResumeMoveStoreError(), false, false},
		{name: "Codex store error", codex: true, want: "ErrInternal", desc: apitest.DescResumeMoveStoreError()},
		{name: "Codex changed row", codex: true, want: "ErrSpawnNotResumable", desc: lostRace,
			race: func(t *testing.T, e *resumeEnv, id string) {
				if err := e.st.SetParentID(id, pendParent(t, e)); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "Codex removed row", codex: true, want: "ErrSpawnNotFound", desc: apitest.DescCase{Name: "ErrSpawnNotFound, removed before the move"},
			race: func(t *testing.T, e *resumeEnv, id string) {
				if err := storefix.DeleteWithExit(t, e.st, id); err != nil {
					t.Fatal(err)
				}
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newResumeEnv(t)
			var opts []apitest.SpawnOption
			if tc.codex {
				t.Setenv("HOME", t.TempDir())
				e.cfg.Launch.CodexPath = codexReadinessStandIn(t)
				e.goal = func(spawn.CodexGoalEnvironment, spawn.CodexGoalInput) spawn.CodexGoalResult {
					return spawn.CodexGoalResult{}
				}
				opts = codexRowOpts(apitest.WithNoPreTrust())
			}
			if tc.noSession {
				opts = append(opts, apitest.WithLaunchIdentity(store.LaunchIdentity{Token: newToken(), Socket: e.socket}))
			}
			r := e.seedResumable(t, store.StateEnded, opts...)
			old := ""
			if tc.codex {
				old = seedResumeReadinessResources(t, e.storeID, r.Identity.Token)
				e.store.afterMove(func() {
					assertReadiness(t, e.storeID, e.store.moveToken, "watched")
					assertResumeReadinessResources(t, old, true)
				})
			}
			t.Setenv("AGENT_DIRECTOR_INSTANCE_ID", pendParent(t, e))
			raced, present, raceLines := r.Before, true, 0
			var during [2]int // the race's own tmux calls, as indexes into SocketCalls
			race := func() {
				during[0] = len(e.rec.SocketCalls())
				tc.race(t, e, r.ID)
				during[1] = len(e.rec.SocketCalls())
				raced, present = rstColumns(t, e, r.ID)
				raceLines = len(rstTrail(t, r.ID))
			}
			switch {
			case tc.race == nil:
				e.store.failMove(nil)
			case tc.afterLookup:
				ran := false // the competing resume's own lookup must not rerun it
				e.rec.AfterCall(tmux.CallLookup, func(tmuxfix.SocketCall, error) {
					if !ran {
						ran = true
						race()
					}
				})
			default:
				e.store.afterExamination(race)
			}

			_, err := e.resume(r.ID)

			assertOneName(t, err, tc.want)
			if tc.codex {
				if e.store.moveToken == "" {
					t.Fatal("failure preceded the conditional move")
				}
				assertReadiness(t, e.storeID, e.store.moveToken, "absent")
				assertResumeReadinessResources(t, old, true)
			}
			var forbid []string
			for _, s := range []any{r.Before.LaunchToken, e.storeID, e.store.moveToken, raced.LaunchToken} {
				if s, _ := s.(string); s != "" {
					forbid = append(forbid, s)
				}
			}
			_, desc := errnames.Classify(err)
			apitest.AssertDescription(t, desc, tc.desc, forbid...)
			var own []tmux.Call
			for i, c := range e.rec.SocketCalls() {
				if i < during[0] || i >= during[1] {
					own = append(own, c.Call)
				}
			}
			if !slices.Equal(own, []tmux.Call{tmux.CallLookup}) || len(e.rec.Calls()) != 0 {
				t.Errorf("this call's tmux calls = %v (%d name-based); want its one lookup", own, len(e.rec.Calls()))
			}
			if got, still := rstColumns(t, e, r.ID); still != present || !reflect.DeepEqual(got, raced) {
				t.Errorf("row after resume (present %v) = %+v; want as the race left it (present %v) %+v", still, got, present, raced)
			}
			if n := len(rstTrail(t, r.ID)); n != raceLines {
				t.Errorf("ad.resume.* lines = %d; want the race's %d", n, raceLines)
			}
		})
	}
}

// b.oxn: a failed ordinary resume restores the row while keeping a Notes
// commit made after the move's snapshot, before the guarded restore.
func TestSetNotesFailedResumeRestore(t *testing.T) {
	// Serial: it owns HOME and checks the entire trail around the Notes call.
	home := withTempHome(t)
	e := newResumeEnv(t)
	r := e.seedResumable(t, store.StateEnded, apitest.WithNotes("published before resume"))
	prior := seedBusyCoveredConversation(t, e.dbPath, r.ID)
	changed := false
	text := notesPrivacyMarker + " during failed resume"
	e.store.afterMove(func() {
		before, err := e.st.GetSpawn(r.ID)
		if err != nil || before.State != store.StatePending {
			t.Fatalf("resume did not move: %v", err)
		}
		if _, err := setNotesQuiet(t, e.c, e.rec, e.logs, api.SetNotesParams{InstanceID: r.ID, Notes: &text}); err != nil {
			t.Fatal(err)
		}
		after, err := e.st.GetSpawn(r.ID)
		if err != nil || after.RowVersion != before.RowVersion {
			t.Fatal("Notes advanced the restore's guarded row_version")
		}
		changed = true
	})
	e.rec.Script(tmuxfix.AnySocket, tmuxfix.Script{Failure: tmux.FailUnavailable, ExitStatus: 1, Times: 1}, tmux.CallCreate)
	mark := trailMark(t)
	_, err := e.resume(r.ID)
	assertOneSentinel(t, err, api.ErrTmuxNotAvailable)
	if !changed || e.store.restores != 1 {
		t.Fatal("resume did not attempt its restore after the Notes commit")
	}
	row := assertSpawnNotes(t, e.c, r.ID, text)
	if row.State != store.StateEnded || busyFacts(t, e.dbPath, r.ID).Binding != prior.Binding {
		t.Fatal("ordinary resume did not restore the same published conversation")
	}
	assertChangedNotes(t, e.c, r.ID, text)
	assertResumeEvents(t, mark, r.ID, "ad.resume.moved_to_pending", "ad.resume.restored")
	assertNotesPrivate(t, e.rec, []string{adConfigDir(home)}, mark, e.logs.String(), err.Error())
}

// TestResumeRestore (SR-8.5, SR-5.8, SR-13.2 path (i), SR-14; AC-RES-06,
// AC-RES-07, AC-RES-12): an unresponsive create leaves the row pending; any
// other failure gets one restore, which applied puts the row back but for the
// move's parent, the earlier Launch's Turn Start counter included, which only
// resume's prior carries (b.7si SR-1.4; a second resume then launches), after
// another write or the row's removal writes nothing, and on a store error
// leaves it pending, counter 0, with one WARN. The error carries its sentence,
// the trail records it, and the call charges Q + C plus A per label or kill; a
// Codex row (SR-7.7) is charged the same.
func TestResumeRestore(t *testing.T) {
	// Serial: it sets AGENT_DIRECTOR_INSTANCE_ID with t.Setenv.
	create, label, kill := tmux.CallCreate, tmux.CallSetLabel, tmux.CallKillSession
	fails := tmuxfix.Script{Failure: tmux.FailUnrecognized, ExitStatus: 1}
	once := func(s tmuxfix.Script) tmuxfix.Script { s.Times = 1; return s }
	unlabelled := map[tmux.Call]tmuxfix.Script{create: once(tmuxfix.Script{Failure: tmux.FailLabel}), label: fails}
	type descFn func(r resumableRow, s tmuxfix.SeedSession, rs apitest.ResumeRestore) apitest.DescCase
	createFailed := func(r resumableRow, _ tmuxfix.SeedSession, rs apitest.ResumeRestore) apitest.DescCase {
		return apitest.DescSessionCreateFailed(apitest.SessionCreateFailed{Name: r.Name}).AfterResumeRestore(rs)
	}
	notLabelled := func(ended bool) descFn {
		return func(r resumableRow, s tmuxfix.SeedSession, rs apitest.ResumeRestore) apitest.DescCase {
			return apitest.DescUnlabelledSession(apitest.UnlabelledSession{Name: r.Name, SessionID: s.ID, Ended: ended, Restore: rs})
		}
	}
	timedOut := func(unrecognised bool) descFn {
		return func(r resumableRow, _ tmuxfix.SeedSession, _ apitest.ResumeRestore) apitest.DescCase {
			return apitest.DescLaunchTimeout(apitest.LaunchTimeout{InstanceID: r.ID, Timeout: boundC, Unrecognised: unrecognised})
		}
	}
	_, a, _ := ceilDefaults()
	cases := []struct {
		name        string
		prior       string
		scripts     map[tmux.Call]tmuxfix.Script
		write       func(t *testing.T, e *resumeEnv, id string) // another write after the move (nil: none)
		onCreate    bool                                        // write runs as the create returns, else after the move
		failRestore bool
		noRestore   bool // the create is unresponsive: the row stays pending, no restore is attempted
		want        string
		calls       []tmux.Call // after the lookup and the create
		desc        descFn
		outcome     apitest.RestoreOutcome
		again       bool // a second resume launches
		noStart     bool // definite no-start evidence permits new-token cleanup
		codex       bool // the row is a Codex row, its CODEX_HOME a seeded folder under a test HOME
	}{
		{name: "create timed out", prior: store.StateEnded, scripts: map[tmux.Call]tmuxfix.Script{create: {Failure: tmux.FailTimeout}},
			noRestore: true, want: "ErrTmuxUnresponsive", desc: timedOut(false)},
		{name: "non-zero exit, unparseable reply", prior: store.StateMissing, noRestore: true, want: "ErrTmuxUnresponsive",
			scripts: map[tmux.Call]tmuxfix.Script{create: {Failure: tmux.FailUnrecognized, ExitStatus: 1, HadStdout: true}}, desc: timedOut(true)},
		{name: "create failed", prior: store.StateEnded, scripts: map[tmux.Call]tmuxfix.Script{create: once(fails)},
			want: "ErrTmuxSessionCreate", desc: createFailed, outcome: apitest.RestoreApplied, again: true},
		{name: "tmux not available", prior: store.StateMissing, noStart: true,
			scripts: map[tmux.Call]tmuxfix.Script{create: once(tmuxfix.Script{Failure: tmux.FailUnavailable})},
			want:    "ErrTmuxNotAvailable", outcome: apitest.RestoreApplied, again: true,
			desc: func(_ resumableRow, _ tmuxfix.SeedSession, rs apitest.ResumeRestore) apitest.DescCase {
				return apitest.DescTmuxNotRun().AfterResumeRestore(rs)
			}},
		{name: "session not labelled, killed by id", prior: store.StateEnded, scripts: unlabelled, calls: []tmux.Call{label, kill},
			want: "ErrTmuxSessionCreate", desc: notLabelled(true), outcome: apitest.RestoreApplied, again: true},
		{name: "session not labelled, its kill failed", prior: store.StateMissing,
			scripts: map[tmux.Call]tmuxfix.Script{create: unlabelled[create], label: fails, kill: fails}, calls: []tmux.Call{label, kill},
			want: "ErrTmuxSessionCreate", desc: notLabelled(false), outcome: apitest.RestoreApplied},
		{name: "row changed on the failing create", prior: store.StateEnded, scripts: map[tmux.Call]tmuxfix.Script{create: fails},
			write: func(t *testing.T, e *resumeEnv, id string) {
				if err := e.st.SetParentID(id, pendParent(t, e)); err != nil {
					t.Errorf("SetParentID: %v", err)
				}
			}, onCreate: true, want: "ErrTmuxSessionCreate", desc: createFailed, outcome: apitest.RestoreRowChanged},
		{name: "row removed after the move", prior: store.StateEnded, scripts: map[tmux.Call]tmuxfix.Script{create: fails},
			write: func(t *testing.T, e *resumeEnv, id string) {
				// Its conversation is covered: deleted as administrator
				// deletion does, with the test judging every owned process gone.
				row, err := e.st.GetSpawn(id)
				if err != nil {
					t.Errorf("GetSpawn: %v", err)
					return
				}
				scope, err := e.st.ReadBusySendExitScope(id)
				if err != nil {
					t.Errorf("ReadBusySendExitScope: %v", err)
					return
				}
				if res, err := e.st.DeleteBusySendCovered(id, row.Snapshot, store.BusySendExitEvidence{Scope: scope}); err != nil || res != store.CondApplied {
					t.Errorf("DeleteBusySendCovered = %v, %v; want applied", res, err)
				}
			}, want: "ErrTmuxSessionCreate", desc: createFailed, outcome: apitest.RestoreRowRemoved},
		{name: "restore store error", prior: store.StateEnded, scripts: map[tmux.Call]tmuxfix.Script{create: fails},
			failRestore: true, want: "ErrTmuxSessionCreate", desc: createFailed, outcome: apitest.RestoreStoreError},
		{name: "Codex row, create timed out", codex: true, prior: store.StateEnded,
			scripts:   map[tmux.Call]tmuxfix.Script{create: {Failure: tmux.FailTimeout}},
			noRestore: true, want: "ErrTmuxUnresponsive", desc: timedOut(false)},
		{name: "Codex row, create failed", codex: true, prior: store.StateEnded, scripts: map[tmux.Call]tmuxfix.Script{create: once(fails)},
			want: "ErrTmuxSessionCreate", desc: createFailed, outcome: apitest.RestoreApplied, again: true},
		{name: "Codex row, session not labelled, killed by id", codex: true, prior: store.StateEnded, scripts: unlabelled,
			calls: []tmux.Call{label, kill}, want: "ErrTmuxSessionCreate", desc: notLabelled(true), outcome: apitest.RestoreApplied, again: true},
		{name: "Codex row, tmux unavailable", codex: true, prior: store.StateMissing, noStart: true,
			scripts: map[tmux.Call]tmuxfix.Script{create: once(tmuxfix.Script{Failure: tmux.FailUnavailable})},
			want:    "ErrTmuxNotAvailable", outcome: apitest.RestoreApplied, again: true,
			desc: func(_ resumableRow, _ tmuxfix.SeedSession, rs apitest.ResumeRestore) apitest.DescCase {
				return apitest.DescTmuxNotRun().AfterResumeRestore(rs)
			}},
		{name: "Codex row, no server", codex: true, prior: store.StateEnded, noStart: true,
			scripts: map[tmux.Call]tmuxfix.Script{create: once(tmuxfix.Script{Failure: tmux.FailNoServer})},
			want:    "ErrTmuxSessionCreate", desc: createFailed, outcome: apitest.RestoreApplied, again: true},
		{name: "Codex row, unknown reply", codex: true, prior: store.StateMissing, noRestore: true,
			scripts: map[tmux.Call]tmuxfix.Script{create: {Failure: tmux.FailUnrecognized, ExitStatus: 1, HadStdout: true}},
			want:    "ErrTmuxUnresponsive", desc: timedOut(true)},
		{name: "Codex row, restore store error", codex: true, prior: store.StateEnded,
			scripts: map[tmux.Call]tmuxfix.Script{create: fails}, failRestore: true,
			want: "ErrTmuxSessionCreate", desc: createFailed, outcome: apitest.RestoreStoreError},
		{name: "Codex row, removed before restore", codex: true, prior: store.StateEnded,
			scripts: map[tmux.Call]tmuxfix.Script{create: fails}, onCreate: true,
			write: func(t *testing.T, e *resumeEnv, id string) {
				if err := storefix.DeleteWithExit(t, e.st, id); err != nil {
					t.Fatal(err)
				}
			},
			want: "ErrTmuxSessionCreate", desc: createFailed, outcome: apitest.RestoreRowRemoved},
		{name: "Codex row, changed before restore", codex: true, prior: store.StateEnded,
			scripts: map[tmux.Call]tmuxfix.Script{create: fails}, onCreate: true,
			write: func(t *testing.T, e *resumeEnv, id string) {
				if err := e.st.SetParentID(id, pendParent(t, e)); err != nil {
					t.Fatal(err)
				}
			},
			want: "ErrTmuxSessionCreate", desc: createFailed, outcome: apitest.RestoreRowChanged},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newResumeEnv(t)
			parent := pendParent(t, e)
			t.Setenv("AGENT_DIRECTOR_INSTANCE_ID", parent)
			opts := []apitest.SpawnOption{apitest.WithTurnStarts(4)} // the earlier Launch's counter, which the move resets
			if tc.codex {
				home := t.TempDir()
				t.Setenv("HOME", home)
				opts = append(opts, codexRowOpts(seedCodexFolder(t, filepath.Join(home, "codex")).env())...)
			}
			r := e.seedResumable(t, tc.prior, opts...)
			old := ""
			if tc.codex {
				e.cfg.Launch.CodexPath = codexReadinessStandIn(t)
				e.goal = func(spawn.CodexGoalEnvironment, spawn.CodexGoalInput) spawn.CodexGoalResult {
					return spawn.CodexGoalResult{}
				}
				old = seedResumeReadinessResources(t, e.storeID, r.Identity.Token)
				e.store.afterRestore(func() { assertResumeReadinessResources(t, old, true) })
				e.rec.AfterCall(create, func(c tmuxfix.SocketCall, _ error) {
					if len(e.rec.SocketCallsOf(create)) == 1 {
						assertResumeReadinessResources(t, old, true)
						assertReadiness(t, e.storeID, c.Token, "watched")
					}
				})
			}
			// These exercise local restore: Codex stays uncovered; a covered
			// Codex conversation would require a separate covering recipient.
			priorBusy := busyFacts(t, e.dbPath, r.ID)
			resumeCoverage := store.BusySendNotCovered
			if !tc.codex {
				priorBusy = seedBusyCoveredConversation(t, e.dbPath, r.ID)
				resumeCoverage = store.BusySendCovered
			}
			for call, s := range tc.scripts {
				e.rec.Script(tmuxfix.AnySocket, s, call)
			}
			var created tmuxfix.SeedSession
			e.rec.AfterCall(create, func(tmuxfix.SocketCall, error) {
				if s := e.rec.Sessions(e.socket); len(s) > 0 {
					created = s[0]
				}
			})
			var written apitest.SpawnColumns
			present := true
			if tc.write != nil {
				write := func() { tc.write(t, e, r.ID); written, present = rstColumns(t, e, r.ID) }
				if tc.onCreate {
					e.rec.AfterCall(create, func(tmuxfix.SocketCall, error) { write() })
				} else {
					e.store.afterMove(write)
				}
			}
			if tc.failRestore {
				e.store.failRestore(nil)
			}
			called, start, mark := e.clock.Now(), e.moveStart().UnixMilli(), trailMark(t)

			_, err := e.resume(r.ID)

			if tc.outcome != apitest.RestoreRowRemoved {
				assertBusyProjection(t, e.dbPath, r.ID, priorBusy)
				phase := "failed"
				if tc.noRestore || tc.outcome == apitest.RestoreRowChanged || tc.failRestore {
					phase = "uncertain"
				}
				assertBusyLaunchPhase(t, e.dbPath, r.ID, "resume", phase, resumeCoverage)
			}
			assertOneName(t, err, tc.want)
			if got, want := callKinds(e.rec), append([]tmux.Call{tmux.CallLookup, create}, tc.calls...); !reflect.DeepEqual(got, want) {
				t.Errorf("tmux calls = %v; want %v", got, want)
			}
			// SR-13.2 path (i): Q + C, and A per label or kill by id (Q + C + 2A at most).
			if got, want := e.clock.Now().Sub(called), resumeLookupQ+boundC+time.Duration(len(tc.calls))*a; got != want {
				t.Errorf("virtual time = %v; want %v", got, want)
			}
			for _, c := range e.rec.SocketCalls() {
				if c.Socket != e.socket || (c.Call == kill && c.Target != created.ID) {
					t.Errorf("%v on %q (target %q); want every call on %s, a kill by the session's id %s", c.Call, c.Socket, c.Target, e.socket, created.ID)
				}
			}
			c := rstOneCreate(t, e)
			restore := apitest.ResumeRestore{Outcome: tc.outcome}
			if tc.outcome == apitest.RestoreApplied {
				restore.PriorState = tc.prior
			}
			if err != nil {
				apitest.AssertDescription(t, err.Error(), tc.desc(r, created, restore), c.Token, e.storeID, r.Identity.Token,
					tmuxfix.LabelValue(c.Token, created.ID, r.ID, e.storeID))
			}
			moved := rstMoved(r, start, c.Token, e.socket)
			moved.ParentID = parent
			switch {
			case tc.noRestore || tc.outcome == apitest.RestoreStoreError:
				rstAssertRow(t, e, r.ID, moved)
			case tc.outcome == apitest.RestoreApplied:
				rstAssertRow(t, e, r.ID, rstRestored(r, parent))
			default: // the other write stands
				if got, still := rstColumns(t, e, r.ID); still != present || !reflect.DeepEqual(got, written) {
					t.Errorf("row after resume (present %v) = %+v; want as the write left it (present %v) %+v", still, got, present, written)
				}
			}
			if tc.calls != nil && (len(e.rec.Sessions(e.socket)) == 0) != tc.again {
				t.Errorf("sessions = %+v; want the unlabelled session present only when its kill failed", e.rec.Sessions(e.socket))
			}

			// The trail and the log.
			if m := pendTrail(t, "ad.resume.moved_to_pending", r.ID); len(m) != 1 || m[0]["prior_state"] != tc.prior ||
				m[0]["session_id"] != r.SessionID || m[0]["source"] != "ad_resume" {
				t.Errorf("ad.resume.moved_to_pending = %v; want prior_state %s, session_id %s, source ad_resume", m, tc.prior, r.SessionID)
			}
			var restoreErr any
			if tc.failRestore {
				restoreErr = errInjectedStore.Error()
			}
			if tc.noRestore {
				assertResumeEvents(t, mark, r.ID, "ad.resume.moved_to_pending")
			} else {
				assertResumeEvents(t, mark, r.ID, "ad.resume.moved_to_pending", "ad.resume.restored")
				rstAssertRestoredTrail(t, r.ID, tc.outcome == apitest.RestoreApplied, tc.want, restoreErr)
			}
			retainedWarning := !tc.noStart && !tc.noRestore && !tc.failRestore
			if tc.codex {
				assertResumeReadinessResources(t, old, false)
				want := "watched"
				if tc.noStart {
					want = "absent"
				}
				assertReadiness(t, e.storeID, c.Token, want)
			} else {
				wake, err := store.BusySendWakePath(e.storeID, c.Token)
				if err != nil {
					t.Fatal(err)
				}
				assertLaneOverlay(t, wake, !tc.noStart)
			}
			if retainedWarning {
				state := tc.prior
				if tc.outcome == apitest.RestoreRowRemoved {
					state = "absent"
				}
				if tc.outcome == apitest.RestoreRowChanged {
					state = "changed"
				}
				assertResumeRetainedWarning(t, e, c.Token, state)
			}
			logs := strings.TrimSpace(e.logs.String())
			if l := strings.Split(logs, "\n"); tc.failRestore && (len(l) != 1 || !strings.Contains(l[0], "WARN") ||
				!strings.Contains(l[0], r.ID) || strings.Contains(l[0], c.Token)) {
				t.Errorf("client log = %q; want one WARN line naming %s and no token", logs, r.ID)
			} else if !tc.failRestore && !retainedWarning && logs != "" {
				t.Errorf("client log = %q; want nothing", logs)
			}

			// AC-RES-12: with the cause gone, an immediate second resume launches.
			if tc.again {
				if _, err := e.resume(r.ID); err != nil {
					t.Fatalf("second resume: %v", err)
				}
				if st, n := e.columns(t, r.ID).State, len(e.rec.SocketCallsOf(create)); st != store.StatePending || n != 2 {
					t.Errorf("after the second resume: state %v, creates %d; want pending, 2", st, n)
				}
				assertBusyLaunchPhase(t, e.dbPath, r.ID, "resume", "current", resumeCoverage)
				if facts := busyFacts(t, e.dbPath, r.ID); facts.Binding != priorBusy.Binding || facts.Coverage != resumeCoverage {
					t.Fatalf("retry lost retained conversation coverage: %+v", facts)
				}
			}
		})
	}
}

// rstResumeAsync runs e.resume in its own goroutine, so a hook may end it with
// runtime.Goexit; returned is false when it was ended that way.
func rstResumeAsync(e *resumeEnv, id string) (err error, returned bool) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, err = e.resume(id)
		returned = true
	}()
	<-done
	return err, returned
}

// TestResumeRestoreSkippedOnUnresponsiveCreate: a resume stopped after its
// move, before its create, leaves the row pending with its launch start and
// new token, and attempts no restore (an unresponsive create is
// TestResumeRestore's).
func TestResumeRestoreSkippedOnUnresponsiveCreate(t *testing.T) {
	t.Parallel()
	e := newResumeEnv(t)
	r := e.seedResumable(t, store.StateEnded)
	e.store.afterMove(func() { runtime.Goexit() })
	start, mark := e.moveStart(), trailMark(t)

	err, returned := rstResumeAsync(e, r.ID)

	if got := callKinds(e.rec); returned || !reflect.DeepEqual(got, []tmux.Call{tmux.CallLookup}) {
		t.Fatalf("resume returned %v (err %v) with calls %v; want it stopped after the lookup, before any other tmux call", returned, err, got)
	}
	token, _ := e.columns(t, r.ID).LaunchToken.(string)
	if !spawnTokenRE.MatchString(token) || token == r.Identity.Token {
		t.Errorf("launch_token = %q; want a new 16-hex token", token)
	}
	rstAssertRow(t, e, r.ID, rstMoved(r, start.UnixMilli(), token, e.socket))
	assertResumeEvents(t, mark, r.ID) // no ad.resume.restored: no restore attempted
	if e.logs.Len() != 0 {
		t.Errorf("client log = %q; want nothing", e.logs.String())
	}
}

// TestResumeRestoreReuseAfterFailedResume (AC-RES-12's reuse half; SR-8.5,
// SR-10.2, SR-10.4): after a restored resume failure, with the cause removed,
// a reuse launches (Gone, the retained life); while a holder holds the name it is
// refused and writes nothing.
func TestResumeRestoreReuseAfterFailedResume(t *testing.T) {
	// Serial: it checks every record written to the shared trail since its mark.
	cases := []struct {
		name, prior string
		want        error
		// arrange sets up the resume's failure; remove (nil: a spent script) takes its cause away.
		arrange func(*testing.T, *killEnv, reuseRow) (remove func())
	}{
		{"launch failure", store.StateEnded, api.ErrTmuxSessionCreate, func(_ *testing.T, e *killEnv, r reuseRow) func() {
			e.rec.Script(r.Socket, tmuxfix.Script{Failure: tmux.FailUnrecognized, ExitStatus: 1, Times: 1}, tmux.CallCreate)
			return nil
		}},
		{"duplicate session with a holder", store.StateMissing, api.ErrTmuxSessionConflict, func(t *testing.T, e *killEnv, r reuseRow) func() {
			sc := e.arrangeHeld(t, r.resumeRow, heldSpec{Holder: holderNone})
			return func() { e.removeHolders(t, sc) }
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name+"/"+tc.prior, func(t *testing.T) {
			e := newKillEnv(t)
			r := e.seedReusable(t, agentGone, reuseRowSpec{State: tc.prior, Held: true, Age: rlkSettled(e), Bare: true})
			remove := tc.arrange(t, e, r)

			_, err := e.resume(r.ID)

			assertOneSentinel(t, err, tc.want)
			if cols := e.columns(t, r.ID); cols.State != tc.prior || cols.LifeNumber != reuseLife {
				t.Fatalf("after the failed resume: {state %v, life %#v}; want restored to %s, life %d", cols.State, cols.LifeNumber, tc.prior, reuseLife)
			}
			if rs := pendTrail(t, "ad.resume.restored", r.ID); len(rs) != 1 || rs[0]["applied"] != true {
				t.Fatalf("ad.resume.restored = %v; want one applied", rs)
			}
			p := reuseParams(t, r, reuseRequest{})
			if remove != nil {
				held := e.snapshotReuse(t, r)
				_, logs, err := e.reuse(t, p)
				assertOneSentinel(t, err, api.ErrTmuxSessionConflict)
				if err == nil {
					t.Fatalf("reuse while the holder holds %q succeeded (log %q)", r.Name, logs)
				}
				// The failed resume already pre-trusted this cwd, so the trust file is no longer as seeded.
				e.assertWroteNothing(t, held, exceptTrust)
				remove()
			}
			before := e.snapshotReuse(t, r)

			if _, logs, err := e.reuse(t, p); err != nil {
				t.Fatalf("reuse with the cause removed: %v (log %q)", err, logs)
			}

			if cols := e.columns(t, r.ID); cols.State != store.StatePending || cols.LifeNumber != reuseLife {
				t.Errorf("after the reuse: {state %v, life %#v}; want pending, life %d", cols.State, cols.LifeNumber, reuseLife)
			}
			if got := callKinds(e.rec)[before.calls:]; !slices.Equal(got, []tmux.Call{tmux.CallLookup, tmux.CallCreate}) {
				t.Errorf("reuse tmux calls = %v; want its lookup, then the create", got)
			}
			gone := (tmux.Result{Verdict: tmux.Gone}).Token()
			if rs := before.since(t, "ad.spawn.reused"); len(rs) != 1 || rs[0]["lookup_outcome"] != gone || rs[0]["prior_state"] != tc.prior {
				t.Errorf("ad.spawn.reused = %v; want one with lookup_outcome %s, prior_state %s", rs, gone, tc.prior)
			}
		})
	}
}

// b.8gf: an older durable row resumes its latest conversation with only this
// call's rules. Finish each actual fixture launch before using the same row again.
func TestResumeAllowLifetime(t *testing.T) {
	t.Parallel()
	e := newResumeEnv(t)
	cfgPath := filepath.Join(filepath.Dir(e.dbPath), "config.toml")
	if err := os.WriteFile(cfgPath, []byte("[defaults]\ndisable_ask_user = true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := api.New(api.Options{StorePath: e.dbPath, ConfigPath: cfgPath, TmuxClient: e.rec})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	api.SetClockForTest(c, e.clock.Now)
	api.SetProcCheckerForTest(c, e.pc)
	provider := t.TempDir()
	providerSettings := filepath.Join(provider, "settings.json")
	const independent = `{"permissions":{"deny":["Write(/protected/**)"]},"custom":"retained"}`
	if err := os.WriteFile(providerSettings, []byte(independent), 0600); err != nil {
		t.Fatal(err)
	}
	r := e.seedResumable(t, store.StateEnded, apitest.WithNoPreTrust(),
		apitest.WithRawAgentArgs(`["--model","opus","old initial prompt"]`),
		apitest.WithExtraEnv(map[string]string{"CLAUDE_CONFIG_DIR": provider, "SAVED": "value"}))
	history, err := apitest.ReadSessionHistoryAllLives(e.dbPath, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	transcripts := map[string][]byte{}
	for _, path := range []string{r.JSONLPath, r.HistoryJSONLPath} {
		transcripts[path], err = os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
	}
	providerBefore := delegateFiles(t, provider)
	e.rec.AfterCall(tmux.CallCreate, func(tmuxfix.SocketCall, error) {
		srv, _ := e.rec.Server(e.socket)
		e.pc.Set(srv.PID, procfix.Alive(apitest.LinuxProcStarttime))
		for _, session := range e.rec.Sessions(e.socket) {
			e.pc.Set(session.Panes[0].PID, procfix.Alive(apitest.DarwinProcStarttime))
		}
	})
	for i, allow := range [][]string{{"Read(/notes/A)"}, nil, {"Read(/notes/B)"}} {
		result, err := c.Resume(api.ResumeParams{InstanceID: r.ID, Allow: allow, Delivery: ptr("busy_send")})
		if err != nil || result.InstanceID != r.ID || result.PreTrust != "skipped" {
			t.Fatalf("launch %d: %+v, %v", i, result, err)
		}
		creates := e.rec.SocketCallsOf(tmux.CallCreate)
		if len(creates) != i+1 {
			t.Fatalf("creates = %d; want %d", len(creates), i+1)
		}
		created := creates[i]
		if !slices.Equal(created.Command[:4], []string{"claude", "--resume", r.SessionID, "--settings"}) ||
			!slices.Equal(created.Command[5:], []string{"--model", "opus"}) || created.Envs["SAVED"] != "value" {
			t.Fatalf("latest conversation/saved options changed: %+v", created)
		}
		var settings struct {
			Permissions struct{ Allow, Deny []string }
		}
		if err := json.Unmarshal([]byte(created.Command[4]), &settings); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(settings.Permissions.Allow, allow) || !slices.Equal(settings.Permissions.Deny, []string{"AskUserQuestion"}) {
			t.Fatalf("launch %d permissions %+v; want only %q and configured deny", i, settings.Permissions, allow)
		}
		for _, event := range []string{"SessionStart", "SessionEnd"} {
			if got := apitest.ApplyAgentHook(t, e.dbPath, r.ID, event, r.SessionID, apitest.HookTranscript(r.JSONLPath, true)); !got.Applied {
				t.Fatalf("%s: %+v", event, got)
			}
		}
		current := e.columns(t, r.ID)
		if current.State != store.StateEnded || current.SessionID != r.Before.SessionID || current.JSONLPath != r.Before.JSONLPath ||
			current.AgentArgs != r.Before.AgentArgs || current.ExtraEnv != r.Before.ExtraEnv || current.LifeNumber != r.Before.LifeNumber {
			t.Fatalf("launch %d changed saved conversation/inputs: %+v", i, current)
		}
		if got, err := apitest.ReadSessionHistoryAllLives(e.dbPath, r.ID); err != nil || !reflect.DeepEqual(got, history) {
			t.Fatalf("history changed: %+v, %v", got, err)
		}
		if !reflect.DeepEqual(delegateFiles(t, provider), providerBefore) {
			t.Fatal("provider settings changed")
		}
		facts, err := json.Marshal(busyFacts(t, e.dbPath, r.ID))
		if err != nil || strings.Contains(string(facts), "Read(/notes/") {
			t.Fatalf("allow persisted in busy-send facts: %s, %v", facts, err)
		}
		for path, want := range transcripts {
			if got, err := os.ReadFile(path); err != nil || !slices.Equal(got, want) {
				t.Fatalf("transcript %s changed: %v", path, err)
			}
		}
		session := rplSessionNamed(t, e.rec, e.socket, r.Name)
		e.pc.Set(session.Panes[0].PID, procfix.Gone())
		if err := e.rec.KillSessionID(e.socket, session.ID); err != nil {
			t.Fatal(err)
		}
	}
}

// E1/E8/E9: an invalid Target cannot inspect or attribute a Source. Every
// refusal compares the whole durable store, including custody and closeouts.
func TestResumeFromGuardOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, state, want string
		opts              []apitest.SpawnOption
		params            api.ResumeParams
	}{
		{name: "missing", want: "ErrSpawnNotFound"},
		{name: "working", state: store.StateWorking, want: "ErrSpawnNotResumable"},
		{name: "pending", state: store.StatePending, want: "ErrSpawnNotResumable"},
		{name: "invalid_mode", state: store.StateEnded, want: "ErrInvalidFlags", params: api.ResumeParams{SendMode: ptr("bad")}},
		{name: "invalid_delivery", state: store.StateEnded, want: "ErrInvalidFlags", params: api.ResumeParams{Delivery: ptr("bad")}},
		{name: "environment", state: store.StateEnded, want: "ErrReservedEnvKey", opts: []apitest.SpawnOption{apitest.WithExtraEnv(map[string]string{"HOME": "/saved/private"})}},
		{name: "invalid_name", state: store.StateEnded, want: "ErrInternal", opts: []apitest.SpawnOption{apitest.WithTmuxSessionName("invalid.name")}},
		{name: "target_read", state: store.StateEnded, want: "ErrInternal"},
		{name: "target_lookup", state: store.StateEnded, want: "ErrTmuxUnresponsive"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newResumeEnv(t)
			a := e.seedResumable(t, store.StateEnded, apitest.WithNoPreTrust())
			if tc.state == "" {
				if err := storefix.DeleteWithExit(t, e.st, a.ID); err != nil {
					t.Fatal(err)
				}
			} else if tc.state != store.StateEnded {
				storefix.SeedRawLifecycleState(t, e.dbPath, a.ID, tc.state)
			}
			// Options that require a different recorded row use the same seed factory.
			if len(tc.opts) > 0 {
				a = e.seedResumable(t, tc.state, append([]apitest.SpawnOption{apitest.WithNoPreTrust()}, tc.opts...)...)
			}
			source := "source-" + uuid.NewString()
			if tc.name == "target_read" {
				e.store.readErrID = a.ID
			}
			if tc.name == "target_lookup" {
				e.rec.Script(tmuxfix.AnySocket, tmuxfix.Script{Failure: tmux.FailTimeout}, tmux.CallLookup)
			}
			p := tc.params
			p.ResumeFrom = source
			if p.Delivery == nil {
				p.Delivery = ptr("busy_send")
			}
			before := resumeImage(t, e.dbPath)
			_, err := e.resume(a.ID, p)
			assertResumeFromError(t, err, tc.want, nil)
			if slices.Contains(e.store.readIDs, source) {
				t.Error("Target refusal inspected Source")
			}
			assertResumeImage(t, e.dbPath, before)
			if len(e.rec.SocketCallsOf(tmux.CallCreate)) != 0 || e.store.moveToken != "" {
				t.Error("Target refusal reached claim/create")
			}
		})
	}
}

// SR-1.2/1.3: absent, empty and self have ordinary success and refusal shapes.
func TestResumeFromOrdinaryEquivalence(t *testing.T) {
	t.Parallel()
	for _, from := range []string{"absent", "empty", "self"} {
		for _, bare := range []bool{false, true} {
			t.Run(from+"/"+fmt.Sprint(bare), func(t *testing.T) {
				e := newResumeEnv(t)
				a := e.seedRow(t, resumableSpec{NoSession: bare, Opts: []apitest.SpawnOption{apitest.WithNoPreTrust()}})
				p := ordinaryResumeParams(e.st, a.ID)
				if from == "self" {
					p.ResumeFrom = a.ID
				}
				before := resumeImage(t, e.dbPath)
				res, err := e.resume(a.ID, p)
				if bare {
					assertResumeFromError(t, err, "ErrNoSessionId", nil)
					assertResumeImage(t, e.dbPath, before)
					return
				}
				if err != nil || res.InstanceID != a.ID {
					t.Fatalf("ordinary resume=%+v %v", res, err)
				}
				c := rstOneCreate(t, e)
				if !slices.Equal(apitest.ResumeSelectors(c.Command), []string{a.SessionID}) {
					t.Errorf("ordinary session=%q", c.Command)
				}
			})
		}
	}
}

// E2/E5/E8: Source means the current row in this store, never history or a
// session-id lookup. A live Source with no current session fails at that guard.
func TestResumeFromSessionSelection(t *testing.T) {
	t.Parallel()
	for _, scene := range []string{"empty_target", "source_missing", "session_not_row", "source_empty_ended", "source_empty_live", "cursor", "codex"} {
		t.Run(scene, func(t *testing.T) {
			e := newResumeEnv(t)
			opts := []apitest.SpawnOption{apitest.WithNoPreTrust()}
			if scene == "cursor" {
				opts = append(opts, apitest.WithAgent(store.AgentCursor))
			}
			if scene == "codex" {
				opts = append(opts, codexRowOpts(seedCodexFolder(t, t.TempDir()).env())...)
				e.cfg.Launch.CodexPath = codexReadinessStandIn(t)
				e.goal = func(spawn.CodexGoalEnvironment, spawn.CodexGoalInput) spawn.CodexGoalResult {
					return spawn.CodexGoalResult{}
				}
			}
			a := e.seedRow(t, resumableSpec{NoSession: true, Opts: opts})
			b := e.seedSource(t, a)
			from, want := b.ID, ""
			switch scene {
			case "source_missing":
				from = "absent-" + uuid.NewString()
				want = "ErrSpawnNotFound"
			case "session_not_row":
				from = b.SessionID
				want = "ErrSpawnNotFound"
			case "source_empty_ended", "source_empty_live":
				state := store.StateEnded
				if scene == "source_empty_live" {
					state = store.StateWaiting
				}
				b = e.seedRow(t, resumableSpec{CWD: a.CWD, NoSession: true, State: state, Opts: []apitest.SpawnOption{apitest.WithNoPreTrust()}})
				e.launchedHere(t, b.ID)
				from = b.ID
				want = "ErrNoSessionId"
			case "cursor", "codex":
				want = "ErrAgentCapabilityUnsupported"
			}
			before := resumeImage(t, e.dbPath)
			res, err := e.resume(a.ID, api.ResumeParams{ResumeFrom: from, Delivery: func() *string {
				if scene == "cursor" || scene == "codex" {
					return nil
				}
				return ptr("busy_send")
			}()})
			if want != "" {
				if strings.HasPrefix(scene, "source_empty") && len(e.store.holderKeys) != 0 {
					t.Error("empty Source session queried a holder")
				}
				assertResumeFromError(t, err, want, api.ResumeFromDetails{ResumeFrom: from})
				if scene == "codex" {
					apitest.AssertDescription(t, err.Error(), apitest.DescResumeFromCodexGap())
				}
				if scene == "cursor" {
					apitest.AssertDescription(t, err.Error(), apitest.DescResumeFromCursorGap())
				}
				assertResumeImage(t, e.dbPath, before)
				rstAssertRow(t, e, b.ID, b.Before)
				if e.store.moveToken != "" || len(e.rec.SocketCallsOf(tmux.CallCreate)) != 0 {
					t.Error("refusal reached claim/create")
				}
				return
			}
			if err != nil || res.InstanceID != a.ID {
				t.Fatalf("adoption=%+v %v", res, err)
			}
			if got := e.columns(t, a.ID); got.SessionID != b.SessionID || got.JSONLPath != b.JSONLPath || got.LifeNumber != a.Before.LifeNumber {
				t.Errorf("selected tuple/life=%+v", got)
			}
			if c := rstOneCreate(t, e); !slices.Equal(apitest.ResumeSelectors(c.Command), []string{b.SessionID}) || c.InstanceID != a.ID {
				t.Errorf("adopted launch=%+v", c)
			}
			rstAssertRow(t, e, b.ID, b.Before)
		})
	}
}

// Launch Context is compared without disclosing selectors, homes or secrets.
// A row's default folder is under the home its Launch was recorded under or,
// when none is recorded (a typed Launch), under this process's HOME: a typed
// row with no selector adopts, or is adopted, beside a row of this home and is
// refused beside a row recorded under another home. A row with a usable
// absolute selector is compared by that selector, even when its extra env
// also sets HOME. A row with an unusable selector, or with no selector and an
// extra env that sets HOME, has no comparable folder, and an
// unusable HOME that a typed row needs is the HOME refusal, not a mismatch
// (TestResumeFromDifferentHomes launches rows under two homes;
// TestResumeFromUnusableHome checks the public HOME refusal).
func TestResumeFromContext(t *testing.T) {
	// Serial: hostile ambient account selectors and HOME are process-wide.
	for _, scene := range []string{"equal", "cleaned", "explicit_default", "cwd", "account", "agent", "all", "relative", "target_relative",
		"source_typed", "source_typed_computed", "target_typed", "source_other_home", "target_other_home", "home_in_env", "selector_with_home", "resuming_home_unusable", "cursor_source"} {
		t.Run(scene, func(t *testing.T) {
			e := newResumeEnv(t)
			home := t.TempDir()
			launchHome := os.Getenv("HOME")
			t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(t.TempDir(), "hostile"))
			targetEnv := map[string]string{"RESUME_FIXTURE": "target"}
			if scene == "target_relative" {
				targetEnv["CLAUDE_CONFIG_DIR"] = "relative-private"
			}
			a := e.seedResumable(t, store.StateEnded, apitest.WithNoPreTrust(), apitest.WithExtraEnv(targetEnv))
			sourceEnv := map[string]string{"SECRET": "source-private"}
			cwd := a.CWD
			agent := store.AgentClaude
			var differs []string
			switch scene {
			case "cleaned":
				cwd = a.CWD + "/./"
				sourceEnv["CLAUDE_CONFIG_DIR"] = filepath.Join(os.Getenv("HOME"), ".claude") + "/./"
			case "explicit_default":
				sourceEnv["CLAUDE_CONFIG_DIR"] = filepath.Join(os.Getenv("HOME"), ".claude")
			case "cwd":
				cwd = home
				differs = []string{"cwd"}
			case "account":
				sourceEnv["CLAUDE_CONFIG_DIR"] = home
				differs = []string{"account_folder"}
			case "agent":
				agent = store.AgentCodex
				sourceEnv["CODEX_HOME"] = filepath.Join(os.Getenv("HOME"), ".claude")
				differs = []string{"agent"}
			case "all":
				agent = store.AgentCodex
				cwd = home
				sourceEnv["CODEX_HOME"] = home
				differs = []string{"agent", "cwd", "account_folder"}
			case "cursor_source":
				// Cursor has no Account Folder; the different agent is the
				// cause, so the message gives no folder reason.
				agent = store.AgentCursor
				differs = []string{"agent", "account_folder"}
			case "relative":
				sourceEnv["CLAUDE_CONFIG_DIR"] = "relative-private"
				differs = []string{"account_folder"}
			case "target_relative", "source_other_home", "target_other_home":
				differs = []string{"account_folder"}
			case "home_in_env":
				sourceEnv["HOME"] = launchHome
				differs = []string{"account_folder"}
			case "selector_with_home":
				// The Target's default folder, selected explicitly; the
				// different saved HOME doesn't make the folder unknown.
				sourceEnv["CLAUDE_CONFIG_DIR"] = filepath.Join(launchHome, ".claude")
				sourceEnv["HOME"] = home
			}
			b := e.seedRow(t, resumableSpec{CWD: cwd, NoPath: scene == "source_typed_computed", Opts: []apitest.SpawnOption{apitest.WithAgent(agent), apitest.WithExtraEnv(sourceEnv), apitest.WithNoPreTrust()}})
			// A typed Launch is uncovered and records no home; launchedUnder
			// records the home a covered Claude Launch ran under.
			typed := func(id string) {
				t.Helper()
				if err := apitest.SeedBusySendCoverage(e.dbPath, id, store.BusySendNotCovered, store.BusySendNotCovered); err != nil {
					t.Fatal(err)
				}
			}
			switch scene {
			case "source_typed", "source_typed_computed", "resuming_home_unusable":
				e.launchedUnder(t, launchHome, a.ID)
				typed(b.ID)
			case "target_typed":
				typed(a.ID)
				e.launchedUnder(t, launchHome, b.ID)
			case "source_other_home":
				typed(a.ID)
				e.launchedUnder(t, home, b.ID)
			case "target_other_home":
				e.launchedUnder(t, home, a.ID)
				typed(b.ID)
			case "agent", "all", "cursor_source":
				e.launchedUnder(t, launchHome, a.ID) // a Codex or Cursor row records no home
			default:
				e.launchedUnder(t, launchHome, a.ID, b.ID)
			}
			before := resumeImage(t, e.dbPath)
			if scene == "resuming_home_unusable" {
				t.Setenv("HOME", "")
			}
			_, err := e.resume(a.ID, api.ResumeParams{ResumeFrom: b.ID, Delivery: ptr("busy_send")})
			if scene == "resuming_home_unusable" {
				// The typed Source's folder needs this process's HOME: the
				// HOME refusal (ErrStoreOpen, reason no_home, at Client.Resume),
				// never a mismatch, and nothing is written.
				if err == nil || !errors.Is(err, layout.ErrNoHome) || errors.Is(err, api.ErrResumeFromMismatch) ||
					!strings.Contains(err.Error(), "default Account Folder under this process's HOME") {
					t.Fatalf("unusable HOME: %v; want the HOME refusal from the Source's folder", err)
				}
				assertResumeImage(t, e.dbPath, before)
				if e.store.moveToken != "" || len(e.rec.SocketCallsOf(tmux.CallCreate)) != 0 {
					t.Error("HOME refusal reached claim/create")
				}
				return
			}
			if len(differs) > 0 {
				assertResumeFromError(t, err, "ErrResumeFromMismatch", api.ResumeFromMismatchDetails{ResumeFrom: b.ID, Differs: differs})
				// CR-VJ-2: an unknown folder is told apart from a different one.
				unknown := map[string]string{"home_in_env": "Source", "relative": "Source", "target_relative": "Target"}[scene]
				if got := strings.Contains(err.Error(), "Account Folder cannot be established"); got != (unknown != "") ||
					(unknown != "" && !strings.Contains(err.Error(), "the "+unknown+"'s Account Folder cannot be established")) {
					t.Errorf("refusal %q does not say the %q folder is unknown", err, unknown)
				}
				for i, private := range []string{home, launchHome, "source-private", "relative-private"} {
					if strings.Contains(err.Error(), private) {
						t.Errorf("context refusal leaked account data (value %d withheld)", i)
					}
				}
				assertResumeImage(t, e.dbPath, before)
				if e.store.moveToken != "" || len(e.rec.SocketCallsOf(tmux.CallCreate)) != 0 {
					t.Error("context refusal reached claim/create")
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				c := rstOneCreate(t, e)
				if !slices.Equal(apitest.ResumeSelectors(c.Command), []string{b.SessionID}) || c.Envs["RESUME_FIXTURE"] != "target" || c.Envs["SECRET"] != "" || c.Envs["CLAUDE_CONFIG_DIR"] != "" {
					t.Errorf("Target context not retained: %+v", c)
				}
				// A computed path is the one ordinary resume and find-missing
				// compose under this process's HOME (spawn.JsonlPath).
				if got := e.columns(t, a.ID); got.SessionID != b.SessionID || got.JSONLPath != b.JSONLPath {
					t.Errorf("adopted tuple=%+v, want the Source's session at its transcript", got)
				}
				rstAssertRow(t, e, b.ID, b.Before)
			}
		})
	}
}

// CR-01: rows that agent-director processes under two homes launched into one
// store, neither selecting a folder, differ in account_folder even when resumed
// from the Target's home; rows launched under one home still adopt.
func TestResumeFromDifferentHomes(t *testing.T) {
	// Serial: it changes process HOME.
	for _, same := range []bool{false, true} {
		t.Run(fmt.Sprintf("same_home=%t", same), func(t *testing.T) {
			setenvIfChanged(t, "AGENT_DIRECTOR_INSTANCE_ID", "")
			e := newReuseEnv(t)
			e.ensureServer(&killRow{Socket: e.defaultSocket})
			e.syncServers()
			cwd, sourceHome, targetHome := t.TempDir(), t.TempDir(), t.TempDir()
			if same {
				targetHome = sourceHome
			}
			source, session := launchUnderHome(t, e, sourceHome, cwd)
			target, _ := launchUnderHome(t, e, targetHome, cwd)
			before, creates := resumeImage(t, e.dbPath), len(e.rec.SocketCallsOf(tmux.CallCreate))
			_, err := e.resume(target, api.ResumeParams{ResumeFrom: source, Delivery: ptr("busy_send")})
			if same {
				if err != nil {
					t.Fatal(err)
				}
				// The create call holds home paths: print only its count and selectors.
				cs := e.rec.SocketCallsOf(tmux.CallCreate)[creates:]
				var selectors []string
				if len(cs) == 1 {
					selectors = apitest.ResumeSelectors(cs[0].Command)
				}
				if len(cs) != 1 || !slices.Equal(selectors, []string{session}) {
					t.Errorf("adopting launch: %d creates, selectors %q; want one create resuming only %s", len(cs), selectors, session)
				}
				return
			}
			assertResumeFromError(t, err, "ErrResumeFromMismatch", api.ResumeFromMismatchDetails{ResumeFrom: source, Differs: []string{"account_folder"}})
			for i, private := range []string{sourceHome, targetHome} {
				if strings.Contains(err.Error(), private) {
					t.Errorf("refusal leaked home %d", i)
				}
			}
			assertResumeImage(t, e.dbPath, before)
			if len(e.rec.SocketCallsOf(tmux.CallCreate)) != creates {
				t.Error("refusal launched")
			}
		})
	}
}

// launchUnderHome spawns a busy-send Claude row in cwd through Client.Spawn
// with HOME set to home and no account selector, reports a session in with
// its transcript under that home's default folder and ends the launch. HOME
// stays home; it returns the row's id and session.
func launchUnderHome(t *testing.T, e *killEnv, home, cwd string) (string, string) {
	t.Helper()
	t.Setenv("HOME", home)
	id, session := "home-"+uuid.NewString()[:8], rlfNewSession()
	c, _ := e.client(t)
	if _, err := c.Spawn(api.SpawnParams{Delivery: ptr("busy_send"), Agent: "claude", InstanceID: id, CWD: cwd}); err != nil {
		t.Fatalf("Spawn(%s): %v", id, err)
	}
	path := apitest.SeedJsonl(t, cwd, session)
	if got := apitest.ApplyAgentHook(t, e.dbPath, id, "SessionStart", session, apitest.HookTranscript(path, true)); !got.Applied {
		t.Fatalf("SessionStart %s = %+v; want applied", session, got)
	}
	rlfEndLife(t, e, id)
	return id, session
}

// E9: late preparation, store reads and the locked CAS must not publish a
// partial adoption, even when there are permissions and subagents to close.
func TestResumeFromRefusalAtomicity(t *testing.T) {
	t.Parallel()
	for _, scene := range []string{"source_read", "target_scope", "source_scope", "composition", "move_io", "target_changed", "source_changed", "source_removed"} {
		t.Run(scene, func(t *testing.T) {
			e := newResumeEnv(t)
			opts := []apitest.SpawnOption{apitest.WithNoPreTrust()}
			if scene == "composition" {
				opts = append(opts, apitest.WithRawAgentArgs(`["--model","bad\u0000arg"]`))
			}
			a := e.seedResumable(t, store.StateEnded, opts...)
			b := e.seedSource(t, a)
			if _, err := apitest.SeedPermissionRequest(e.dbPath, a.ID, "Bash"); err != nil {
				t.Fatal(err)
			}
			if err := apitest.SeedSubagent(e.dbPath, a.ID, "running"); err != nil {
				t.Fatal(err)
			}
			want := "ErrInternal"
			var details any
			switch scene {
			case "source_read":
				e.store.readErrID = b.ID
			case "target_scope":
				e.store.scopeErrID = a.ID
			case "source_scope":
				e.store.scopeErrID = b.ID
			case "composition":
				want = "ErrTmuxSessionCreate"
			case "move_io":
				e.store.failMove(nil)
			case "target_changed":
				want = "ErrSpawnNotResumable"
			case "source_changed", "source_removed":
				want = "ErrSpawnNotResumable"
				details = api.NotResumableDetails{Cause: "resume_from_changed", ResumeFrom: b.ID}
			}
			before := resumeImage(t, e.dbPath)
			if strings.HasSuffix(scene, "changed") || scene == "source_removed" {
				e.store.beforeClaim = func(api.RowSnapshot, *store.BusySendExitEvidence, *store.ResumeSource) {
					switch scene {
					case "target_changed":
						if err := e.st.SetParentID(a.ID, pendParent(t, e)); err != nil {
							t.Fatal(err)
						}
					case "source_changed":
						if err := e.st.SetParentID(b.ID, pendParent(t, e)); err != nil {
							t.Fatal(err)
						}
					case "source_removed":
						if err := storefix.DeleteWithExit(t, e.st, b.ID); err != nil {
							t.Fatal(err)
						}
					}
					before = resumeImage(t, e.dbPath)
				}
			}
			_, err := e.resume(a.ID, api.ResumeParams{ResumeFrom: b.ID, Delivery: ptr("busy_send")})
			assertResumeFromError(t, err, want, details)
			assertResumeImage(t, e.dbPath, before)
			if len(e.rec.SocketCallsOf(tmux.CallCreate)) != 0 || e.store.restores != 0 {
				t.Error("pre-move failure created/restored")
			}
		})
	}
}

// F1: distinct adoption must preserve Target refusal precedence even when its
// published conversation requires a foreign covering provider.
func TestResumeFromDelegationUnavailable(t *testing.T) {
	// Serial: delegateEnv owns HOME and retained-runtime files.
	for _, scene := range []string{"pending", "working", "reserved_HOME", "missing_cwd"} {
		t.Run(scene, func(t *testing.T) {
			e := newDelegateEnv(t)
			want := "ErrSpawnNotResumable"
			from := "source-" + uuid.NewString()
			switch scene {
			case "pending", "working":
				storefix.SeedRawLifecycleState(t, e.dbPath, e.row.ID, scene)
			case "reserved_HOME":
				e.row = e.seedResumable(t, store.StateEnded, apitest.WithAgent("codex"), apitest.WithExtraEnv(map[string]string{"HOME": t.TempDir()}))
				want = "ErrReservedEnvKey"
			case "missing_cwd":
				removeCwd(t, e.row.CWD, false)
				want = "ErrCwdNotFound"
			}
			if err := apitest.SeedBusySendCoverage(e.dbPath, e.row.ID, store.BusySendCovered, store.BusySendCovered); err != nil {
				t.Fatal(err)
			}
			e.ready(t, "covering", 1, []string{"claude", "codex"}, "", true, e.probeScript(acceptsAdoption))
			e.run(t, func(resumedelegate.Request) ([]byte, bool, error) { return delegateResult(e.row.ID), true, nil })
			before, files := resumeImage(t, e.dbPath), delegateFiles(t, e.home)
			for range 2 {
				_, err := e.c.Resume(api.ResumeParams{InstanceID: e.row.ID, ResumeFrom: from})
				assertResumeFromError(t, err, want, nil)
				e.assertProbes(t)
				assertResumeImage(t, e.dbPath, before)
				if got := delegateFiles(t, e.home); !reflect.DeepEqual(got, files) {
					t.Error("refusal changed retained files")
				}
				if len(e.calls) != 0 || len(e.rec.SocketCallsOf(tmux.CallCreate)) != 0 {
					t.Error("refusal delegated/launched")
				}
			}
		})
	}
}

// H4-H7/HR: create outcomes, not injected sentinels, determine restore. Every
// expected row is the original Target or a causally observed newer write.
func TestResumeFromLaunchOutcomes(t *testing.T) {
	t.Parallel()
	type outcome struct {
		name, prior, pair, interference, want, phase string
		script                                       tmuxfix.Script
		restore, success                             bool
	}
	cases := []outcome{
		{name: "labelled", prior: store.StateEnded, success: true, phase: "current"},
		{name: "lost_reply", prior: store.StateMissing, script: tmuxfix.Script{Failure: tmux.FailUnrecognized, ExitStatus: 0, Applied: true}, success: true, phase: "current"},
		{name: "timeout", prior: store.StateEnded, script: tmuxfix.Script{Failure: tmux.FailTimeout, Applied: true}, want: "ErrTmuxUnresponsive", phase: "uncertain"},
		{name: "unparseable", prior: store.StateMissing, script: tmuxfix.Script{Failure: tmux.FailUnrecognized, ExitStatus: 1, HadStdout: true}, want: "ErrTmuxUnresponsive", phase: "uncertain"},
		{name: "create_failure", prior: store.StateEnded, script: tmuxfix.Script{Failure: tmux.FailUnrecognized, ExitStatus: 1}, restore: true, want: "ErrTmuxSessionCreate", phase: "failed"},
		{name: "missing_prior", prior: store.StateMissing, script: tmuxfix.Script{Failure: tmux.FailUnavailable}, restore: true, want: "ErrTmuxNotAvailable", phase: "failed"},
		{name: "no_session", prior: store.StateEnded, pair: "session", script: tmuxfix.Script{Failure: tmux.FailUnrecognized, ExitStatus: 1}, restore: true, want: "ErrTmuxSessionCreate", phase: "failed"},
		{name: "no_path", prior: store.StateMissing, pair: "path", script: tmuxfix.Script{Failure: tmux.FailUnrecognized, ExitStatus: 1}, restore: true, want: "ErrTmuxSessionCreate", phase: "failed"},
		{name: "no_pair", prior: store.StateEnded, pair: "both", script: tmuxfix.Script{Failure: tmux.FailUnrecognized, ExitStatus: 1}, restore: true, want: "ErrTmuxSessionCreate", phase: "failed"},
		{name: "changed", prior: store.StateMissing, interference: "changed", script: tmuxfix.Script{Failure: tmux.FailUnrecognized, ExitStatus: 1}, restore: true, want: "ErrTmuxSessionCreate", phase: "uncertain"},
		{name: "absent", prior: store.StateEnded, interference: "absent", script: tmuxfix.Script{Failure: tmux.FailUnrecognized, ExitStatus: 1}, restore: true, want: "ErrTmuxSessionCreate"},
		{name: "restore_io", prior: store.StateEnded, interference: "io", script: tmuxfix.Script{Failure: tmux.FailUnrecognized, ExitStatus: 1}, restore: true, want: "ErrTmuxSessionCreate", phase: "uncertain"},
		{name: "timeout_newer", prior: store.StateMissing, interference: "ended", script: tmuxfix.Script{Failure: tmux.FailTimeout}, want: "ErrTmuxUnresponsive", phase: "uncertain"},
		{name: "early_exit", prior: store.StateEnded, interference: "ended", success: true, phase: "current"},
	}
	for _, covered := range []bool{false, true} {
		for _, tc := range cases {
			t.Run(fmt.Sprintf("%t/%s", covered, tc.name), func(t *testing.T) {
				e := newResumeEnv(t)
				e.pc.Set(os.Getpid(), procfix.Alive(apitest.LinuxProcStarttime))
				// Both coverage seeds leave the Target's Launch uncovered.
				opts := []apitest.SpawnOption{apitest.WithNoPreTrust(), withNamedFolder(t.TempDir())}
				a := e.seedRow(t, resumableSpec{State: tc.prior, NoSession: tc.pair == "session" || tc.pair == "both", NoPath: tc.pair == "path" || tc.pair == "both", Opts: opts})
				b := e.seedSource(t, a)
				if covered {
					seedBusyCoveredConversation(t, e.dbPath, a.ID)
				} else if err := apitest.SeedBusySendCoverage(e.dbPath, a.ID, store.BusySendNotCovered, store.BusySendNotCovered); err != nil {
					t.Fatal(err)
				}
				original := e.columns(t, a.ID)
				view := resumeView(t, e, a.ID)
				if tc.script.Failure != 0 {
					script := tc.script
					script.Times = 1
					e.rec.Script(tmuxfix.AnySocket, script, tmux.CallCreate)
				}
				if tc.interference == "io" {
					e.store.failRestore(nil)
				}
				var newer apitest.SpawnColumns
				e.rec.AfterCall(tmux.CallCreate, func(tmuxfix.SocketCall, error) {
					if len(e.rec.SocketCallsOf(tmux.CallCreate)) != 1 {
						return
					}
					if e.columns(t, a.ID).LaunchOwnerPID == nil {
						t.Fatal("move recorded no launch owner")
					}
					switch tc.interference {
					case "changed":
						if err := e.st.SetParentID(a.ID, pendParent(t, e)); err != nil {
							t.Fatal(err)
						}
						newer = e.columns(t, a.ID)
					case "ended":
						storefix.SeedRawLifecycleState(t, e.dbPath, a.ID, store.StateEnded)
						if err := e.st.SetParentID(a.ID, pendParent(t, e)); err != nil {
							t.Fatal(err)
						}
						newer = e.columns(t, a.ID)
					case "absent":
						if err := storefix.DeleteWithExit(t, e.st, a.ID); err != nil {
							t.Fatal(err)
						}
					}
				})
				delivery := "typed"
				coverage := store.BusySendNotCovered
				if covered {
					delivery = "busy_send"
					coverage = store.BusySendCovered
				}
				res, err := e.resume(a.ID, api.ResumeParams{ResumeFrom: b.ID, Delivery: ptr(delivery)})
				if tc.success {
					if err != nil || res.InstanceID != a.ID {
						t.Fatalf("successful create=%+v %v", res, err)
					}
				} else {
					assertResumeFromError(t, err, tc.want, nil)
					if res != (api.ResumeResult{}) {
						t.Error("failure returned a result")
					}
				}
				attempts := 0
				if tc.restore {
					attempts = 1
				}
				if e.store.restores != attempts {
					t.Errorf("restore attempts=%d; want %d", e.store.restores, attempts)
				}
				create := rstOneCreate(t, e)
				if !slices.Equal(apitest.ResumeSelectors(create.Command), []string{b.SessionID}) {
					t.Error("create did not select only the adopted session")
				}
				applied := tc.restore && tc.interference == ""
				if tc.restore {
					rstAssertRestoredTrail(t, a.ID, applied, tc.want, func() any {
						if tc.interference == "io" {
							return errInjectedStore.Error()
						}
						return nil
					}())
				}
				if tc.interference == "absent" {
					if _, ok := rstColumns(t, e, a.ID); ok {
						t.Error("restore recreated deleted row")
					}
					return
				}
				if tc.phase != "" {
					assertBusyLaunchPhase(t, e.dbPath, a.ID, "resume", tc.phase, coverage)
				}
				got := e.columns(t, a.ID)
				// Owner columns hold only pending rows. An applied resume restore
				// retains them on its terminal row (TestLaunchOwnerHoldEnds).
				if got.State == store.StatePending && (got.LaunchOwnerPID != nil || got.LaunchOwnerStarttime != nil || got.LaunchOwnerPIDNS != nil) {
					t.Error("finished call retained launch owner")
				}
				switch {
				case applied:
					if got.State != original.State || got.SessionID != original.SessionID || got.JSONLPath != original.JSONLPath {
						t.Errorf("restored tuple=%v/%v/%v; want %v/%v/%v", got.State, got.SessionID, got.JSONLPath, original.State, original.SessionID, original.JSONLPath)
					}
					if after := resumeView(t, e, a.ID); !reflect.DeepEqual(after, view) {
						t.Errorf("restored public view=%+v; before=%+v", after, view)
					}
				case tc.interference == "changed" || tc.interference == "ended":
					// Owner release can advance the version, but cannot replace newer data.
					got.RowVersion = newer.RowVersion
					if tc.interference == "changed" {
						got.LaunchOwnerPID = newer.LaunchOwnerPID
						got.LaunchOwnerStarttime = newer.LaunchOwnerStarttime
						got.LaunchOwnerPIDNS = newer.LaunchOwnerPIDNS
					}
					if !reflect.DeepEqual(got, newer) {
						t.Errorf("completion overwrote newer row: %+v want %+v", got, newer)
					}
				default:
					if got.State != store.StatePending || got.SessionID != b.SessionID || got.JSONLPath != b.JSONLPath {
						t.Errorf("retained adoption=%+v", got)
					}
				}
				rstAssertRow(t, e, b.ID, b.Before)
				if applied || (tc.want == "ErrTmuxUnresponsive" && tc.interference == "") {
					contender := e.seedSource(t, b)
					_, claimErr := e.resume(contender.ID, api.ResumeParams{ResumeFrom: b.ID, Delivery: ptr("busy_send")})
					if applied {
						if claimErr != nil {
							t.Fatalf("restored claim did not release holder: %v", claimErr)
						}
					} else {
						assertResumeFromError(t, claimErr, "ErrSessionInUse", api.SessionInUseDetails{SessionID: b.SessionID, HolderInstanceID: a.ID, HolderState: store.StatePending, ResumeFrom: b.ID})
						if tc.name == "timeout" {
							created := rplSessionNamed(t, e.rec, e.socket, a.Name)
							srv, _ := e.rec.Server(e.socket)
							row, readErr := e.st.GetSpawn(a.ID)
							if readErr != nil {
								t.Fatal(readErr)
							}
							identity := store.LaunchIdentity{Token: create.Token, Socket: e.socket, ServerPID: srv.PID, ServerStart: srv.Start,
								ServerStarttime: apitest.LinuxProcStarttime, PaneID: created.Panes[0].ID, PanePID: created.Panes[0].PID, PaneStarttime: apitest.DarwinProcStarttime}
							if applied, err := e.st.AdoptIdentityIfUnchanged(a.ID, row.Snapshot, identity); err != nil || applied != store.CondApplied {
								t.Fatalf("later authorized identity = %v %v", applied, err)
							}
							if hook := apitest.ApplyAgentHook(t, e.dbPath, a.ID, "SessionStart", b.SessionID, apitest.HookTranscript(b.JSONLPath, true)); !hook.Applied {
								t.Fatalf("later SessionStart = %+v", hook)
							}
							if now := e.columns(t, a.ID); now.State != store.StateWaiting || now.SessionID != b.SessionID || now.JSONLPath != b.JSONLPath {
								t.Errorf("later authorized report = %+v", now)
							}
						}
					}
				}
			})
		}
	}
}

// A duplicate-name re-lookup timeout is an ErrTmuxUnresponsive with an applied
// restore, unlike a create timeout. Both use the ordinary finished-launch path.
func TestResumeFromDuplicateOutcome(t *testing.T) {
	// Serial: arrangeHeld snapshots the shared trail.
	for _, timeout := range []bool{false, true} {
		t.Run(fmt.Sprint(timeout), func(t *testing.T) {
			e := newKillEnv(t)
			a := e.seedResumable(t, rlkSettled(e), agentGone, apitest.WithNoPreTrust())
			b := e.seedResumeSource(t, a)
			spec := heldSpec{Holder: holderForeign}
			want := "ErrTmuxSessionConflict"
			if timeout {
				spec.Relookup = tmuxfix.Script{Failure: tmux.FailTimeout}
				want = "ErrTmuxUnresponsive"
			}
			scene := e.arrangeHeld(t, a, spec)
			w := &hookedResumeStore{st: e.st}
			before, err := api.Get(e.st, api.RelayView{}, a.ID)
			if err != nil {
				t.Fatal(err)
			}
			_, err = e.resumeWith(w, a.ID, api.ResumeParams{ResumeFrom: b.ID, Delivery: ptr("busy_send")})
			assertResumeFromError(t, err, want, nil)
			if w.restores != 1 {
				t.Errorf("restore attempts=%d", w.restores)
			}
			e.assertHeldRestored(t, scene)
			after, err := api.Get(e.st, api.RelayView{}, a.ID)
			if err != nil {
				t.Fatal(err)
			}
			if after.SessionID != before.SessionID || after.JSONLPath != before.JSONLPath || !reflect.DeepEqual(after.PriorSessions, before.PriorSessions) {
				t.Error("duplicate-name restore changed public conversation/history")
			}
			rstAssertRestoredTrail(t, a.ID, true, want, nil)
		})
	}
}

// A later ordinary resume selects the adopted current session on either row,
// while the other row's live claim prevents concurrent use of that session.
func TestResumeFromLaterOrdinary(t *testing.T) {
	t.Parallel()
	e := newResumeEnv(t)
	a := e.seedResumable(t, store.StateEnded, apitest.WithNoPreTrust())
	b := e.seedSource(t, a)
	if _, err := e.resume(a.ID, api.ResumeParams{ResumeFrom: b.ID, Delivery: ptr("busy_send")}); err != nil {
		t.Fatal(err)
	}
	_, err := e.resume(b.ID, api.ResumeParams{Delivery: ptr("busy_send")})
	assertSessionInUse(t, err, b.SessionID, a.ID, store.StatePending)
	finish := func(id string) {
		t.Helper()
		for _, event := range []string{"SessionStart", "SessionEnd"} {
			if got := apitest.ApplyAgentHook(t, e.dbPath, id, event, b.SessionID, apitest.HookTranscript(b.JSONLPath, true)); !got.Applied {
				t.Fatalf("%s: %+v", event, got)
			}
		}
		for _, session := range e.rec.Sessions(e.socket) {
			for _, pane := range session.Panes {
				e.pc.Set(pane.PID, procfix.Gone())
			}
			adviceEndSession(t, e.rec, e.socket, session.ID)
		}
	}
	finish(a.ID)
	if _, err := e.resume(a.ID, api.ResumeParams{Delivery: ptr("busy_send")}); err != nil {
		t.Fatal(err)
	}
	finish(a.ID)
	if _, err := e.resume(b.ID, api.ResumeParams{Delivery: ptr("busy_send")}); err != nil {
		t.Fatal(err)
	}
	creates := e.rec.SocketCallsOf(tmux.CallCreate)
	if len(creates) != 3 {
		t.Fatalf("creates = %+v", creates)
	}
	for i, c := range creates {
		wantID := a.ID
		if i == 2 {
			wantID = b.ID
		}
		if c.InstanceID != wantID || !slices.Equal(apitest.ResumeSelectors(c.Command), []string{b.SessionID}) {
			t.Errorf("ordinary continuation %d = %+v", i, c)
		}
	}
}

// File preparation can fail after Source validation without publishing any
// pending/history/custody record. Files are a separate, recoverable effect.
func TestResumeFromPreparationFailure(t *testing.T) {
	// Serial: it owns HOME to deny the private launch-file directory.
	t.Setenv("HOME", t.TempDir())
	e := newResumeEnv(t)
	a := e.seedResumable(t, store.StateEnded, apitest.WithNoPreTrust())
	b := e.seedSource(t, a)
	private := filepath.Join(os.Getenv("HOME"), ".config", "agent-director")
	if err := os.MkdirAll(private, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(private, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(private, 0700) })
	before := resumeImage(t, e.dbPath)
	_, err := e.resume(a.ID, api.ResumeParams{ResumeFrom: b.ID, Delivery: ptr("busy_send")})
	assertResumeFromError(t, err, "ErrTmuxSessionCreate", nil)
	assertResumeImage(t, e.dbPath, before)
	if e.store.moveToken != "" || len(e.rec.SocketCallsOf(tmux.CallCreate)) != 0 {
		t.Error("file preparation failure reached move/create")
	}
}
