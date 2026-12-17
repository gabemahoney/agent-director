package api_test

// pause_test.go: pause's state guards, the input line cleared before /exit
// (b.9o4), its wait (SR-7.1, SR-7.2, SR-17) and its trail (SR-3.16, SR-14,
// SR-15), on uncovered rows (covered pause is keyless: pause_keyless_test.go): no call event on any return path, and its ad.provenance.disagree
// records (verb pause, source ad_send_keys) written before the wait whatever
// ends it. Which pane it types /exit into, with read-pane and send-keys, is
// readpane_pane_test.go's; its failed keys calls and adoption write
// sendkeys_action_test.go's; its per-reason disagree records
// TestKeysVerbsTrailProvenanceDisagree's; a closed Client
// TestPaneVerbsUnknownIDAndClosedClient's; the unwritable trail
// TestTrailFailOpen's.

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/procfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/internal/trail"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
	"github.com/gabemahoney/agent-director/pkg/api/errnames"
)

// pauAssertState fails unless id's row is in state want.
func pauAssertState(t *testing.T, e *killEnv, id, want string) {
	t.Helper()
	if got, err := e.st.GetSpawnState(id); err != nil || got != want {
		t.Errorf("row %s state = %q (%v); want %q", id, got, err, want)
	}
}

// pauSleeps sets the wait's poll interval and a sleeper that records each
// sleep, runs at(n) after the nth (when at is set) and really sleeps only when sleep;
// cleanup restores the knobs.
func pauSleeps(t *testing.T, interval time.Duration, sleep bool, at func(n int)) *[]time.Duration {
	t.Helper()
	prevInterval, prevSleep := api.PauseTestKnobs()
	t.Cleanup(func() { api.SetPauseTestKnobs(prevInterval, prevSleep) })
	var slept []time.Duration
	api.SetPauseTestKnobs(interval, func(d time.Duration) {
		slept = append(slept, d)
		if sleep {
			time.Sleep(d)
		}
		if at != nil {
			at(len(slept))
		}
	})
	return &slept
}

// b.j8z: direct Pause seconds must not wrap into an immediate or positive wait.
func TestPauseDirectTimeoutBounds(t *testing.T) {
	// Serial: pauSleeps replaces the process-wide pause sleeper.
	type timeoutCase struct {
		name    string
		seconds int64
		wait    bool
	}
	cases := []timeoutCase{
		{"zero", 0, false},
		{"negative", -1, false},
		{"ordinary", 30, true},
	}
	if strconv.IntSize == 64 {
		cases = append(cases,
			timeoutCase{"above maximum", config.MaxPauseTimeoutSeconds + 1, true},
			timeoutCase{"negative wraps positive", -9223372037, false})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newKillEnv(t)
			e.rowAgent = store.AgentClaude
			r := e.seedRow(t, killRowSpec{Opts: []apitest.SpawnOption{apitest.WithBusySendCapabilities(nil)}})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			slept := pauSleeps(t, time.Millisecond, false, func(n int) {
				if !tc.wait || n > 1 {
					cancel() // A wrong positive conversion must not hang the red run.
					return
				}
				if applied := apitest.ApplyAgentHook(t, e.dbPath, r.ID, "SessionEnd", r.Spawn.SessionID); !applied.Applied {
					t.Fatalf("SessionEnd: %+v", applied)
				}
			})
			_, err := e.pauseWithin(ctx, int(tc.seconds), pauseParams(r))
			if tc.wait {
				if err != nil || len(*slept) != 1 {
					t.Fatalf("Pause(%d) = %v, sleeps=%v; want ended after one injected sleep", tc.seconds, err, *slept)
				}
			} else if !errors.Is(err, api.ErrPauseTimeout) || len(*slept) != 0 {
				t.Fatalf("Pause(%d) = %v, sleeps=%v; want first-check ErrPauseTimeout without sleep", tc.seconds, err, *slept)
			}
			e.assertExitDelivered(t, r.Socket, r.Spawn.Identity.PaneID)
		})
	}
}

// TestPauseGuards: an unknown id, a finished row and a non-waiting row are
// answered before any tmux call though the row's own session is up; the row is unchanged.
// On uncovered Codex, Cursor and typed Claude rows; covered pause guards are in
// pause_keyless_test.go.
func TestPauseGuards(t *testing.T) {
	t.Parallel()
	for _, rowAgent := range []string{"codex", "cursor", "claude"} {
		t.Run(rowAgent, func(t *testing.T) {
			seeded := func(state string) func(t *testing.T, e *killEnv) killRow {
				return func(t *testing.T, e *killEnv) killRow {
					spec := killRowSpec{State: state, Opts: []apitest.SpawnOption{apitest.WithBusySendCapabilities(nil)}}
					if rowAgent == store.AgentCodex && (state == store.StateWorking || state == store.StateAskUser || state == store.StateCheckPermission) {
						// b.y7g: busy Codex now reaches the process guard.
						spec.Agent = agentUnreadable
					}
					return e.seedRow(t, spec)
				}
			}
			cases := []struct {
				name    string
				seed    func(t *testing.T, e *killEnv) killRow
				unknown bool   // pause an id no row has
				want    string // "": the no-op success
			}{
				{"unknown id", seeded(store.StateWaiting), true, "ErrSpawnNotFound"},
				{"ended", seeded(store.StateEnded), false, ""},
				{"missing", seeded(store.StateMissing), false, ""},
				{"pending", seeded(store.StatePending), false, "ErrSpawnNotPausable"},
				{"pending beside a leftover", func(t *testing.T, e *killEnv) killRow {
					return e.seedPending(t, pendingFresh, pendingLeftover)
				}, false, "ErrSpawnNotPausable"},
				{"working", seeded(store.StateWorking), false, "ErrSpawnNotPausable"},
				{"ask_user", seeded(store.StateAskUser), false, "ErrSpawnNotPausable"},
				{"check_permission", seeded(store.StateCheckPermission), false, "ErrSpawnNotPausable"},
			}
			for _, tc := range cases {
				if rowAgent == store.AgentClaude && tc.name == "pending beside a leftover" {
					continue
				}
				t.Run(tc.name, func(t *testing.T) {
					e := newKillEnv(t)
					e.rowAgent = rowAgent
					r := tc.seed(t, e)
					id := r.ID
					if tc.unknown {
						id = "absent"
					}
					before := e.columns(t, r.ID)
					_, err := e.pause(api.PauseParams{InstanceID: id})
					if tc.want == "" && err != nil {
						t.Fatalf("err = %v; want the no-op success", err)
					} else if tc.want != "" {
						assertOneName(t, err, tc.want)
					}
					if rowAgent == store.AgentCodex && (tc.name == "working" || tc.name == "ask_user" || tc.name == "check_permission") {
						if got := jsonOf(t, api.ErrDetails(err)); got != `{"cause":"agent_process_unverifiable","signal_sent":false}` {
							t.Errorf("err_details = %s; want signal pause's process refusal", got)
						}
					}
					e.assertNoTmuxCall(t)
					e.assertRowUnchanged(t, r.ID, before)
				})
			}
		})
	}

}

// TestPauseClearsComposerBeforeExit (b.edd): waiting uncovered Claude gets
// exactly one C-c and no C-u before /exit and Enter; Codex and Cursor retain
// their 127 C-u presses in one call and never receive C-c.
func TestPauseClearsComposerBeforeExit(t *testing.T) {
	t.Parallel()
	for _, agent := range []string{store.AgentClaude, store.AgentCodex, store.AgentCursor} {
		t.Run(agent, func(t *testing.T) {
			t.Parallel()
			e := newKillEnv(t)
			e.rowAgent = agent
			r := e.seedRow(t, killRowSpec{State: store.StateWaiting,
				Opts: []apitest.SpawnOption{apitest.WithBusySendCapabilities(nil)}})

			if err := e.pauseToWait(r); !errors.Is(err, context.Canceled) {
				t.Fatalf("Pause = %v; want /exit delivered, then the wait", err)
			}
			e.assertExitDelivered(t, r.Socket, r.Spawn.Identity.PaneID)
		})
	}
}

// TestPauseClearsInputLineFirst (b.9o4, b.edd): pause clears a failed /exit
// or draft before typing /exit, using C-c on Claude and C-u on Codex, so the
// agent gets /exit alone, submitted once.
func TestPauseClearsInputLineFirst(t *testing.T) {
	// Serial: it changes the pause wait's process-wide poll knobs (api.SetPauseTestKnobs).
	for _, agent := range []string{"codex", "claude"} {
		t.Run(agent, func(t *testing.T) {
			for _, tc := range []struct{ name, typed string }{
				{"an unsubmitted /exit typed", exitText},
				{"a draft typed", "/mcp reconnect github"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					fastPausePolls(t)
					e := newKillEnv(t)
					e.rowAgent = agent
					r := e.seedRow(t, killRowSpec{Opts: []apitest.SpawnOption{apitest.WithBusySendCapabilities(nil)}})
					in := paneAgentExiting(t, e, r, false, 1)
					in.box = tc.typed

					if _, err := e.pause(pauseParams(r)); err != nil {
						t.Fatalf("Pause: %v; want the row ended (agent got %q, %q left typed)", err, in.submitted, in.box)
					}

					e.assertExitDelivered(t, r.Socket, r.Spawn.Identity.PaneID)
					in.assertSubmittedOnce(t, exitText)
					pauAssertState(t, e, r.ID, store.StateEnded)
				})
			}
		})
	}
}

// TestPauseWait: after /exit the wait polls at the interval until the row
// ends, stops on a cancelled context and returns a failed state read.
func TestPauseWait(t *testing.T) {
	// Serial: it changes the pause wait's process-wide poll knobs (api.SetPauseTestKnobs).
	for _, agent := range []string{"codex", "claude"} {
		t.Run(agent, func(t *testing.T) {
			const interval = 50 * time.Millisecond
			cases := []struct {
				name      string
				at        int // the sleep after which act runs (0: none)
				act       func(t *testing.T, e *killEnv, r killRow, cancel context.CancelFunc)
				failReads bool
				want      error
				state     string
			}{
				{"ended during the third sleep", 3, func(t *testing.T, e *killEnv, r killRow, _ context.CancelFunc) {
					if a := apitest.ApplyAgentHook(t, e.dbPath, r.ID, "SessionEnd", r.Spawn.SessionID); !a.Applied {
						t.Errorf("SessionEnd not applied: %s", a.Reason)
					}
					e.pc.Set(r.AgentPID, procfix.Gone()) // a Codex end report ends the row with its process gone
				}, false, nil, store.StateEnded},
				{"context cancelled during the second sleep", 2, func(_ *testing.T, _ *killEnv, _ killRow, cancel context.CancelFunc) {
					cancel()
				}, false, context.Canceled, store.StateWaiting},
				{"state read fails", 0, nil, true, errInjectedStore, store.StateWaiting},
			}
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					e := newKillEnv(t)
					e.rowAgent = agent
					r := e.seedRow(t, killRowSpec{Opts: []apitest.SpawnOption{apitest.WithBusySendCapabilities(nil)}})
					ctx, cancel := context.WithCancel(context.Background())
					defer cancel()
					slept := pauSleeps(t, interval, false, func(n int) {
						if n == tc.at {
							tc.act(t, e, r, cancel)
						}
					})
					if tc.failReads {
						e.store.failStateReads(nil)
					}
					_, err := e.pauseWithin(ctx, pauseTimeoutSeconds, pauseParams(r))
					if !errors.Is(err, tc.want) {
						t.Fatalf("err = %v; want %v", err, tc.want)
					}
					if details := api.ErrDetails(err); details != nil {
						t.Errorf("non-timeout err_details = %#v; want none", details)
					}
					if len(*slept) != tc.at {
						t.Errorf("sleeps = %v; want %d", *slept, tc.at)
					}
					for _, d := range *slept {
						if d != interval {
							t.Errorf("slept %v; want the poll interval %v", d, interval)
						}
					}
					e.assertExitDelivered(t, r.Socket, r.Spawn.Identity.PaneID)
					pauAssertState(t, e, r.ID, tc.state)
				})
			}
		})
	}
}

// TestPauseTimeout: a row that stays waiting gives ErrPauseTimeout at the
// real-clock deadline, the last sleep cut short so none passes it.
func TestPauseTimeout(t *testing.T) {
	// Serial: it changes the pause wait's process-wide poll knobs (api.SetPauseTestKnobs).
	for _, rowAgent := range []string{"codex", "cursor"} {
		t.Run(rowAgent, func(t *testing.T) {
			const interval = 600 * time.Millisecond
			e := newKillEnv(t)
			e.rowAgent = rowAgent
			r := e.seedRow(t, killRowSpec{})
			slept := pauSleeps(t, interval, true, nil)
			start := time.Now()
			_, err := e.pause(pauseParams(r))
			elapsed := time.Since(start)
			assertOneName(t, err, "ErrPauseTimeout")
			if !strings.Contains(err.Error(), r.ID+" did not reach ended within 1s") {
				t.Fatalf("err = %v; want ErrPauseTimeout for %s within 1s", err, r.ID)
			}
			if elapsed < pauseTimeoutSeconds*time.Second {
				t.Errorf("returned after %v; want at least the %d s timeout", elapsed, pauseTimeoutSeconds)
			}
			var total time.Duration
			for _, d := range *slept {
				if d <= 0 || d > interval {
					t.Errorf("slept %v; want within (0, %v]", d, interval)
				}
				total += d
			}
			if len(*slept) < 2 || (*slept)[0] != interval || total > pauseTimeoutSeconds*time.Second {
				t.Errorf("sleeps = %v (total %v); want the interval first, then one cut at the deadline", *slept, total)
			}
			e.assertExitDeliveredTimes(t, r.Socket, r.Spawn.Identity.PaneID, codexClearPresses)
			pauAssertState(t, e, r.ID, store.StateWaiting)
		})
	}

}

// ptrEntry is one pause entry point: api.Pause, or Client.Pause when client.
type ptrEntry struct {
	name   string
	client bool
}

// ptrEntries are both entry points.
var ptrEntries = []ptrEntry{{"Pause", false}, {"Client.Pause", true}}

// pause runs pause on id with ctx through the entry point (api.Pause waits
// pauseTimeoutSeconds, Client.Pause the config default).
func (en ptrEntry) pause(ctx context.Context, t *testing.T, e *killEnv, id string) error {
	t.Helper()
	p := api.PauseParams{InstanceID: id}
	if en.client {
		c, _ := e.client(t)
		_, err := c.Pause(ctx, p)
		return err
	}
	_, err := e.pauseWithin(ctx, pauseTimeoutSeconds, p)
	return err
}

// ptrCancelAfterEnter is a context cancelled when an Enter call returns,
// so a delivered /exit's wait ends at once.
func ptrCancelAfterEnter(t *testing.T, e *killEnv) context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	e.rec.AfterCall(callEnterKey, func(tmuxfix.SocketCall, error) { cancel() })
	return ctx
}

// ptrEnds ends r's row as its own agent after the Enter call.
func ptrEnds(t *testing.T, e *killEnv, r *killRow) { e.endAfterEnter(t, *r) }

// ptrUnusableSocket seeds a row with no recorded socket whose resolved
// socket directory is unusable.
func ptrUnusableSocket(t *testing.T, e *killEnv) killRow {
	e.ownSocketDir(t)
	r := e.seedRow(t, killRowSpec{NoSession: true, Opts: []apitest.SpawnOption{apitest.WithNoLaunchToken()}})
	if err := os.Chmod(filepath.Dir(e.defaultSocket), 0o755); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	return r
}

// ptrAssertOnlyDisagrees fails when a trail record for id written after mark
// is anything but pause's ad.provenance.disagree (none at all when none) or
// the state transition of the agent's own SessionEnd.
func ptrAssertOnlyDisagrees(t *testing.T, mark int, id string, none bool) {
	t.Helper()
	for _, l := range readAPITrailLines(t)[mark:] {
		// A Codex row's end is find-missing's guarded move by pause's end check:
		// its state transition and recovery tick are the end's, not pause's.
		if l["instance_id"] != id || l["event"] == "ad.spawn.state_transition" || l["event"] == "ad.find_missing.tick" {
			continue
		}
		if none || l["event"] != "ad.provenance.disagree" || l["verb"] != "pause" {
			t.Errorf("trail record %v (verb %v) for %s; want only pause's disagree records", l["event"], l["verb"], id)
		}
	}
}

// TestPauseTrailNoCallEvent: no return path of pause writes a call event
// (no ad.pause.*, no ad.send_keys.called); a path with no lookup writes nothing.
// Each case checks only its own row's records, so the cases run in parallel,
// except the one that takes its own TMUX_TMPDIR (t.Setenv).
func TestPauseTrailNoCallEvent(t *testing.T) {
	// Serial: its unusable-socket-directory case sets TMUX_TMPDIR (t.Setenv); its other cases run in
	// parallel.
	cases := []struct {
		name     string
		seed     sktSeed // nil: an unknown id
		outcome  string
		noLookup bool
		apiOnly  bool // Client.Pause would wait the config's 30 s
		ownTmux  bool // the seed takes its own TMUX_TMPDIR (ptrUnusableSocket), so the case is serial
	}{
		{name: "unknown id", outcome: "ErrSpawnNotFound", noLookup: true},
		{name: "ended row", seed: sktRow(killRowSpec{State: store.StateEnded, NoSession: true}), outcome: "ok", noLookup: true},
		{name: "missing row", seed: sktRow(killRowSpec{State: store.StateMissing, NoSession: true}), outcome: "ok", noLookup: true},
		{name: "pending row", seed: sktRow(killRowSpec{State: store.StatePending}), outcome: "ErrSpawnNotPausable", noLookup: true},
		{name: "working row, unverifiable process", seed: sktRow(killRowSpec{State: store.StateWorking, Agent: agentUnreadable}), outcome: "ErrSpawnNotPausable", noLookup: true},
		{name: "unusable socket directory", seed: ptrUnusableSocket, outcome: "ErrTmuxNotAvailable", noLookup: true,
			ownTmux: true},
		{name: "ours, row ends", seed: sktRow(killRowSpec{}, ptrEnds), outcome: "ok"},
		{name: "ours, wait times out", seed: sktRow(killRowSpec{}), outcome: "ErrPauseTimeout", apiOnly: true},
		{name: "ours, agent process gone, row left as it is", seed: sktRow(killRowSpec{Agent: agentGone}),
			outcome: "ErrInternal", apiOnly: true},
		{name: "leftover", seed: sktRow(killRowSpec{NoSession: true}, sktLeftover), outcome: "ErrTmuxSessionConflict"},
		{name: "pane not found", seed: sktRow(killRowSpec{NoSession: true}, rpnSeedPane), outcome: "ErrTmuxSessionConflict"},
		{name: "gone", seed: sktRow(killRowSpec{NoSession: true}), outcome: "ErrTmuxSendKeys"},
		{name: "different server", seed: sktRow(killRowSpec{}, ktrRebind), outcome: "ErrTmuxNotAvailable"},
		{name: "conflicting labels", seed: sktRow(killRowSpec{}, sktDuplicate), outcome: "ErrTmuxSessionConflict"},
		{name: "unreadable lookup", seed: sktRow(killRowSpec{}, ktrScript(tmux.FailTimeout, tmux.CallLookup)),
			outcome: "ErrTmuxUnresponsive"},
		{name: "tmux unavailable", seed: sktRow(killRowSpec{}, ktrScript(tmux.FailUnavailable, tmux.CallLookup)),
			outcome: "ErrTmuxNotAvailable"},
		{name: "/exit call timed out", seed: sktRow(killRowSpec{}, ktrScript(tmux.FailTimeout, tmux.CallSendText)),
			outcome: "ErrTmuxUnresponsive"},
		{name: "Enter call failed, follow-up ours", seed: sktRow(killRowSpec{}, ktrScript(tmux.FailUnrecognized, callEnterKey)),
			outcome: "ErrTmuxUnresponsive"},
		{name: "follow-up gone", seed: sktRow(killRowSpec{}, sktSessionGoesAfterTextFailure), outcome: "ErrTmuxSendKeys"},
	}
	for _, entry := range ptrEntries {
		for _, tc := range cases {
			if tc.apiOnly && entry.client {
				continue
			}
			t.Run(entry.name+"/"+tc.name, func(t *testing.T) {
				if !tc.ownTmux {
					t.Parallel()
				}
				e := newKillEnv(t)
				e.rowAgent = store.AgentCodex
				id := "pause-unknown-" + uuid.NewString()[:8]
				if tc.seed != nil {
					id = tc.seed(t, e).ID
				}
				mark := trailMark(t)

				err := entry.pause(context.Background(), t, e, id)

				if name, _ := errnames.Classify(err); (err == nil) != (tc.outcome == "ok") || (err != nil && name != tc.outcome) {
					t.Errorf("err = %v (class %q); want outcome %s", err, name, tc.outcome)
				}
				ptrAssertOnlyDisagrees(t, mark, id, tc.noLookup)
			})
		}
	}
}

// ptrLineClearDisagreeCases are pause's own rows of the keys verbs' disagree
// table (b.9o4): a line clear (C-u) that timed out or failed types no text,
// so the call's action is nothing_sent, on a Claude row and on a Codex row (whose clear is
// 127 presses in one call, RN-19).
func ptrLineClearDisagreeCases() []keysDisagreeCase {
	type setups = []func(*testing.T, *killEnv, *killRow)
	nothingSent := []disagreeWant{{reason: "server_restarted", server: "restarted", verdict: "ours", action: "nothing_sent",
		ours: true}}
	codex := codexSpec(store.StateWaiting, agentAlive, false)
	return []keysDisagreeCase{
		{name: "server_restarted, line clear timed out",
			setup: setups{ktrRestart, ktrScript(tmux.FailTimeout, tmux.CallSendKey)}, want: nothingSent},
		{name: "server_restarted on the lookup and the follow-up, line clear failed",
			setup: setups{ktrRestart, ktrScript(tmux.FailUnrecognized, tmux.CallSendKey)}, want: nothingSent},
		{name: "codex row, server_restarted, line clear timed out", spec: codex,
			setup: setups{ktrRestart, ktrScript(tmux.FailTimeout, tmux.CallSendKey)}, want: nothingSent},
		{name: "codex row, server_restarted on the lookup and the follow-up, line clear failed", spec: codex,
			setup: setups{ktrRestart, ktrScript(tmux.FailUnrecognized, tmux.CallSendKey)}, want: nothingSent},
	}
}

// ptrDisagreesAtFirstSleep drains accepted records at the wait's first sleep
// before reading them; nil until then. Knobs restored at cleanup.
func ptrDisagreesAtFirstSleep(t *testing.T, id string) func() []map[string]any {
	t.Helper()
	interval, sleep := api.PauseTestKnobs()
	t.Cleanup(func() { api.SetPauseTestKnobs(interval, sleep) })
	var seen []map[string]any
	api.SetPauseTestKnobs(interval, func(d time.Duration) {
		if seen == nil {
			drainTrail(t)
			seen = append([]map[string]any{}, pauseDisagrees(t, id)...)
		}
		sleep(d)
	})
	return func() []map[string]any { return seen }
}

// TestPauseTrailWrittenBeforeTheWait: records are accepted before the wait;
// after the FIFO drains they survive row end, timeout and caller cancellation.
func TestPauseTrailWrittenBeforeTheWait(t *testing.T) {
	// Serial: it changes the pause wait's process-wide poll knobs (api.SetPauseTestKnobs).
	var rows []keysDisagreeCase
	for _, tc := range keysDisagreeCases() {
		if tc.name == "server_restarted" || tc.name == "adopted and name_changed" {
			rows = append(rows, tc)
		}
	}
	outcomes := []struct {
		name    string
		prepare func(*testing.T, *killEnv, killRow) context.Context
		want    error // nil: success
		sleeps  bool  // the wait sleeps before it ends
	}{
		{"row ends", func(t *testing.T, e *killEnv, r killRow) context.Context {
			e.endAfterEnter(t, r)
			return context.Background()
		}, nil, false},
		{"wait times out", func(*testing.T, *killEnv, killRow) context.Context { return context.Background() },
			api.ErrPauseTimeout, true},
		{"caller cancels", func(t *testing.T, e *killEnv, _ killRow) context.Context { return ptrCancelAfterEnter(t, e) },
			context.Canceled, false},
	}
	for _, row := range rows {
		for _, oc := range outcomes {
			t.Run(row.name+"/"+oc.name, func(t *testing.T) {
				attempts := 1
				if oc.want == context.Canceled {
					attempts = 5
				}
				fastest := time.Duration(math.MaxInt64)
				for i := range attempts {
					t.Run(fmt.Sprintf("sample=%d", i), func(t *testing.T) {
						e := newKillEnv(t)
						e.rowAgent = store.AgentCodex
						r, other := e.seedKeysDisagreeCase(t, row)
						atSleep := ptrDisagreesAtFirstSleep(t, r.ID)
						mark := trailMark(t)

						ctx := oc.prepare(t, e, r)
						release := func() {}
						var reportingAt time.Time
						var baseline trail.DeliveryStatus
						if oc.want == context.Canceled {
							// Hold only after delivery, before its cancelled reporting phase.
							e.rec.AfterCall(callEnterKey, func(tmuxfix.SocketCall, error) {
								release = holdTrail(t)
								baseline = trail.Default().Status()
								reportingAt = time.Now() // after delivery, cancellation and holder admission
							})
						}
						type outcome struct {
							err error
							at  time.Time
						}
						done := make(chan outcome, 1)
						go func() {
							_, err := e.pauseWithin(ctx, pauseTimeoutSeconds, pauseParams(r))
							done <- outcome{err, time.Now()}
						}()
						var err error
						select {
						case got := <-done:
							err = got.err
							if oc.want == context.Canceled {
								took := got.at.Sub(reportingAt)
								fastest = min(fastest, took)
								t.Logf("provenance returned %v after cancelled reporting entry", took)
								if status := trail.Default().Status(); status.Pending != baseline.Pending+len(row.want) || status.Failed != baseline.Failed || status.Rejected != baseline.Rejected {
									t.Errorf("held provenance status=%+v; want %d accepted records", status, len(row.want))
								}
							}
						case <-time.After(5 * time.Second):
							t.Fatal("Pause did not return within its bound while reporting was held")
						}
						release()

						if (oc.want == nil) != (err == nil) || !errors.Is(err, oc.want) {
							t.Fatalf("err = %v; want %v", err, oc.want)
						}
						drainTrail(t)
						assertKeysDisagrees(t, e, pauseDisagrees(t, r.ID), r, "pause", other, row.want)
						if oc.sleeps {
							assertKeysDisagrees(t, e, atSleep(), r, "pause", other, row.want)
						}
						ptrAssertOnlyDisagrees(t, mark, r.ID, false)
					})
				}
				if oc.want == context.Canceled && fastest >= api.RecoveryTrailWait/2 {
					t.Errorf("TB1 provenance: fastest cancelled reporting took %v; want under %v", fastest, api.RecoveryTrailWait/2)
				}
			})
		}
	}
}

// ptrFailOpenRuns pauses one row per trail shape, ids prefix-<name>, and
// returns one line per call: its error, calls and row columns. With a working
// trail each wrote disagree records.
func ptrFailOpenRuns(t *testing.T, prefix string, working bool) []string {
	t.Helper()
	type setups = []func(*testing.T, *killEnv, *killRow)
	cases := []struct {
		name     string
		spec     killRowSpec
		setups   setups
		apiOnly  bool // the wait times out: Client.Pause would wait 30 s
		disagree int
	}{
		{name: "ours", setups: setups{ptrEnds}},
		{name: "adopted", spec: killRowSpec{NoServerIdentity: true, NoPane: true}, setups: setups{ptrEnds}, disagree: 1},
		{name: "restarted-timeout", setups: setups{ktrRestart}, apiOnly: true, disagree: 1},
		{name: "restarted-exit-timeout", setups: setups{ktrRestart, ktrScript(tmux.FailTimeout, tmux.CallSendText)}, disagree: 1},
		{name: "rebound", setups: setups{ktrRebind}, disagree: 1},
		{name: "gone", spec: killRowSpec{NoSession: true}},
	}
	var lines []string
	for _, tc := range cases {
		e := newKillEnv(t)
		e.rowAgent = store.AgentCodex
		spec := tc.spec
		spec.ID = prefix + "-" + tc.name
		r := sktRow(spec, tc.setups...)(t, e)
		err := ptrEntry{client: !tc.apiOnly}.pause(context.Background(), t, e, r.ID)
		if working {
			// b.ijd: pause bounds records at 50 ms; accepted records can reach disk later.
			drainTrail(t)
		}
		if n := len(pauseDisagrees(t, r.ID)); working && n != tc.disagree {
			t.Fatalf("working trail: %s wrote %d disagree records; want %d", r.ID, n, tc.disagree)
		}
		lines = append(lines, failOpenLine(t, e, tc.name, r.ID, err))
	}
	return lines
}
