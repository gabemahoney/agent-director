//go:build linux || darwin

package api_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"syscall"
	"testing"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/procfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
)

// exitLeaseResource adds the production helper-lease seam to holdBusyResource;
// identities are synthetic, while lock ownership and causal release are real.
type exitLeaseResource struct {
	Directory, DBPath, StoreID, LaunchID string
	Issuer                               store.BusySendIssuer
}

func holdExitLeaseResource(t *testing.T, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var spec exitLeaseResource
	if err := json.Unmarshal(data, &spec); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.SetBusySendLeaseDirectoryForTest(spec.Directory))
	if err := store.HoldBusySendHelperLeaseForTest(spec.DBPath, spec.StoreID, spec.LaunchID, spec.Issuer); err != nil {
		t.Fatal(err)
	}
}

func holdExitLease(t *testing.T, directory string, s *store.Store, launchID string, issuer store.BusySendIssuer) func() {
	t.Helper()
	data, err := json.Marshal(exitLeaseResource{directory, s.Path(), s.StoreID(), launchID, issuer})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "helper-lease.json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return holdBusyResource(t, "helper-lease", path)
}

func exitLeaseDirectory(t *testing.T) string {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("b.tdz: helper lifetime leases require Linux")
	}
	directory := filepath.Join(t.TempDir(), "leases")
	t.Cleanup(store.SetBusySendLeaseDirectoryForTest(directory))
	t.Cleanup(api.SetBusySendExitNamespaceForTest(func() (string, bool) { return exitNewNamespace, true }))
	return directory
}

// unknownExitLease extends the reusable helper-lease fixture with malformed
// regular final evidence, verified by the real probe before a lifecycle call.
func unknownExitLease(t *testing.T, directory string, s *store.Store, launchID string, issuer store.BusySendIssuer) {
	t.Helper()
	if err := os.Mkdir(directory, 0700); err != nil {
		t.Fatal(err)
	}
	process := store.BusySendLaunchProcess{Role: issuer.Role, PID: issuer.PID, StartTime: issuer.StartTime, PIDNamespace: issuer.PIDNamespace}
	path := store.BusySendHelperLeasePathForTest(s.Path(), s.StoreID(), launchID, process)
	if err := os.WriteFile(path, []byte("malformed helper lease"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := s.ProbeBusySendHelperLease(launchID, process); got != store.BusySendLeaseUnknown {
		t.Fatalf("malformed final lease probe = %s; want unknown evidence", got)
	}
}

// bu3sRenumberLeaseDevice models the old mount's persisted device number,
// changing only bytes 8:16 on the original inode (b.u3s).
func bu3sRenumberLeaseDevice(t *testing.T, path string) {
	t.Helper()
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || len(data) < 16 {
		t.Fatalf("read lease record: %v, %d bytes", err, len(data))
	}
	stat := before.Sys().(*syscall.Stat_t)
	want := bytes.Clone(data)
	binary.LittleEndian.PutUint64(want[8:16], uint64(stat.Dev)^0x0f)
	file, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	n, writeErr := file.WriteAt(want[8:16], 8)
	closeErr := file.Close()
	if writeErr != nil || n != 8 || closeErr != nil {
		t.Fatalf("rewrite device: wrote %d bytes, %v; close: %v", n, writeErr, closeErr)
	}
	after, err := os.Stat(path)
	if err != nil || !os.SameFile(before, after) || after.Mode() != before.Mode() || after.Size() != before.Size() {
		t.Fatalf("device substitution changed inode, mode or size: %v", err)
	}
	if after.Sys().(*syscall.Stat_t).Uid != stat.Uid {
		t.Fatal("device substitution changed owner")
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, want) {
		t.Fatalf("device substitution changed other record bytes: %v", err)
	}
}

// exitLeaseEvidence reuses the registered holder/tombstone publisher; renumbered
// released cases supply independent literal-v1 bytes before device substitution.
func exitLeaseEvidence(t *testing.T, directory string, s *store.Store, launchID string, issuer store.BusySendIssuer, evidence string, renumbered bool) {
	t.Helper()
	switch evidence {
	case "unknown guard":
		unknownExitLease(t, directory, s, launchID, issuer)
		return
	case "absent guard":
		return
	}
	p := store.BusySendLaunchProcess{Role: issuer.Role, PID: issuer.PID, StartTime: issuer.StartTime, PIDNamespace: issuer.PIDNamespace}
	path := store.BusySendHelperLeasePathForTest(s.Path(), s.StoreID(), launchID, p)
	want := store.BusySendLeaseReleased
	if evidence == "tombstone" {
		s.TombstoneBusySendHelperLease(context.Background(), launchID, p)
	} else {
		stop := holdExitLease(t, directory, s, launchID, issuer)
		if evidence == "held" {
			want = store.BusySendLeaseHeld
		} else {
			stop() // Reap the holder before touching its released record.
			if renumbered {
				info, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				stat := info.Sys().(*syscall.Stat_t)
				record := make([]byte, 24)
				copy(record[:8], "ADBSL001")
				binary.LittleEndian.PutUint64(record[8:16], uint64(stat.Dev))
				binary.LittleEndian.PutUint64(record[16:24], stat.Ino)
				if err := os.WriteFile(path, record, 0600); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	if got := s.ProbeBusySendHelperLease(launchID, p); got != want {
		t.Fatalf("control: %s lease before device substitution = %s; want %s", evidence, got, want)
	}
	if renumbered {
		bu3sRenumberLeaseDevice(t, path)
	}
}

// exitLeaseRefusal independently pins the exact unverifiable-helper refusal,
// including HO13's human repair pointer for held, unknown and absent evidence.
func exitLeaseRefusal(verb, id string, pid int) string {
	description := fmt.Sprintf("an owned helper process (pid %d) of the agent's Launch cannot be checked", pid)
	clears := `once that process can be checked gone; if its recorded pid namespace is gone, as after a container or pod restart, a human can clear it with agent-director-admin forget-pid-namespace (docs/operator-actions.md "After a container or pod restart")`
	switch verb {
	case "resume":
		return fmt.Sprintf("ErrSpawnNotResumable: spawn %s: %s, so the earlier Launch cannot be shown unable to deliver; nothing was written and nothing was launched; retry resume %s; for Claude, state delivery as busy_send or typed on the call or in the recorded Template", id, description, clears)
	case "reuse":
		return fmt.Sprintf("ErrInstanceIdCollision: spawn of instance %s: %s, so its earlier Launch cannot be shown unable to deliver and nothing was changed; spawn again %s; for Claude, state delivery as busy_send or typed in the Template or on the call", id, description, clears)
	case "pause":
		return fmt.Sprintf("ErrSpawnNotPausable: pause %s: the agent exited but %s, so its keyless shutdown is not established; inspect with get, and retry pause %s", id, description, clears)
	default:
		return "ErrSpawnNotDeletable"
	}
}

// TestBusySendExitLeaseMaintenanceFailure: b.tdz CR2 keeps a real covered
// delete's success when its same-namespace tombstone fails, and reports only
// one fixed-class internal diagnostic, never the sensitive filesystem error.
func TestBusySendExitLeaseMaintenanceFailure(t *testing.T) {
	// Serial: replaces lease directory/exit namespace and reads the shared trail.
	directory := exitLeaseDirectory(t)
	t.Cleanup(api.SetBusySendExitNamespaceForTest(func() (string, bool) { return exitOldNamespace, true }))
	issuer := lcHelper
	issuer.PIDNamespace = exitOldNamespace
	l := newLifecycleEnv(t, killRowSpec{State: store.StateWaiting, NoSession: true}, procfix.Gone(), issuer)
	l.endBySessionEnd(t, l.r.killRow)
	launch := currentLaunch(t, l.dbPath, l.r.ID)
	issued, held := lcLookup(t, l.c, "lc-0"), l.held(t)
	binding := busyFacts(t, l.dbPath, l.r.ID).Binding
	// Install the failure after issue so only the lifecycle tombstone can
	// emit a maintenance diagnostic. Chmod makes the failure umask-independent.
	if err := os.Mkdir(directory, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(directory, 0755); err != nil {
		t.Fatal(err)
	}
	drainTrail(t)
	mark := trailMark(t)

	if err := lcDelete.run(t, l, l.c); err != nil {
		t.Fatalf("covered delete with failed optional tombstone: %v; want unchanged success", err)
	}

	l.assertRetired(t, lcDelete, l.c, issued, held, binding)
	l.assertNoInput(t)
	drainTrail(t)
	var records []map[string]any
	for _, record := range readAPITrailLines(t)[mark:] {
		if record["event"] == "ad.busy_send.lease_maintenance_failed" {
			records = append(records, record)
		}
	}
	if len(records) != 1 {
		t.Fatalf("maintenance events=%d; want exactly one tombstone diagnostic", len(records))
	}
	record := records[0]
	if ts, ok := record["ts"].(string); !ok || !apiTSRe.MatchString(ts) {
		t.Errorf("maintenance timestamp=%v; want UTC timestamp", record["ts"])
	}
	assertTrailRecord(t, record, []string{"event", "ts", "source", "operation", "error_class"}, map[string]any{
		"event":       "ad.busy_send.lease_maintenance_failed",
		"source":      "ad_store",
		"operation":   "tombstone",
		"error_class": "unexpected",
	}, directory, strconv.Itoa(issuer.PID), issuer.PIDNamespace, launch.Token.String,
		"store: helper lease directory must be private to its owner (0700)", "permission denied")
	if entries, err := os.ReadDir(directory); err != nil || len(entries) != 0 {
		t.Errorf("invalid lease directory has %d entries, %v; want no published evidence", len(entries), err)
	}
}

// TestBusySendExitLeaseLifecycle is b.tdz's HO13 regression at the real
// Client boundary. The first plain resume, reuse and covered delete proceed
// after the holder child exits, without forget-pid-namespace. Held, unknown
// and absent cases guard every refusal's no-write promise (TR1).
func TestBusySendExitLeaseLifecycle(t *testing.T) {
	// Serial: replaces the process-wide lease directory and exit namespace reader.
	runExitLeaseLifecycle(t, false)
}

// b.u3s: renumbered legacy leases and tombstones recover; held helpers retain
// their exact refusals, custody and no-write guarantees.
func TestBu3sResumeAfterRestartWithRenumberedDevice(t *testing.T) {
	// Serial: replaces the process-wide lease directory and exit namespace reader.
	runExitLeaseLifecycle(t, true)
}

// runExitLeaseLifecycle shares all outcome assertions across matching-device
// controls and the b.u3s device-renumbering cases.
func runExitLeaseLifecycle(t *testing.T, renumbered bool) {
	t.Helper()
	evidenceStates := []string{"released", "held", "absent guard", "unknown guard"}
	if renumbered {
		evidenceStates = []string{"released", "tombstone", "held"}
	}
	for _, evidence := range evidenceStates {
		t.Run(evidence, func(t *testing.T) {
			for _, verb := range []lcVerb{lcResume, lcReuse, lcDelete} {
				t.Run(verb.name, func(t *testing.T) {
					directory := exitLeaseDirectory(t)
					issuer := lcHelper
					issuer.PIDNamespace = exitOldNamespace
					l := newLifecycleEnv(t, killRowSpec{State: store.StateWaiting, NoSession: true}, procfix.Gone(), issuer)
					launch := currentLaunch(t, l.dbPath, l.r.ID)
					exitLeaseEvidence(t, directory, l.st, launch.ID, issuer, evidence, renumbered)
					l.endBySessionEnd(t, l.r.killRow)
					before, fence := l.snapshot(t), storefix.ReadLaunchFence(t, l.st, launch.ID)
					issued, held := lcLookup(t, l.c, "lc-0"), l.held(t)

					err := verb.run(t, l, l.c)
					if evidence != "released" && evidence != "tombstone" {
						if want := exitLeaseRefusal(verb.name, l.r.ID, issuer.PID); err == nil || err.Error() != want {
							t.Fatalf("%s with %s lease = %v; want %s", verb.name, evidence, err, want)
						}
						// Delete's per-id result is an err_name string, not a wrapped error.
						if verb.name != "delete" {
							assertOneName(t, err, verb.refusal)
						}
						if got := api.ErrDetails(err); got != nil {
							t.Errorf("err_details = %+v; want absent", got)
						}
						if !reflect.DeepEqual(l.snapshot(t), before) || !reflect.DeepEqual(storefix.ReadLaunchFence(t, l.st, launch.ID), fence) {
							t.Error("lease refusal changed row, delivery, creates or launch fence")
						}
						if len(l.rec.SocketCallsOf(tmux.CallKillPane))+len(l.rec.SocketCallsOf(tmux.CallKillSession)) != 0 {
							t.Error("lease refusal attempted process teardown")
						}
						trailVerb := verb.name
						if trailVerb == "reuse" {
							trailVerb = "spawn"
						}
						assertExitRefusedTrail(t, l.r.ID, trailVerb, "owned_process_unverifiable", "helper", float64(issuer.PID), exitOldNamespace, exitNewNamespace)
					} else {
						if err != nil {
							t.Fatalf("first %s with %s lease: %v; want automatic recovery", verb.name, evidence, err)
						}
						l.assertRetired(t, verb, l.c, issued, held, before.facts.Binding)
						if verb.name != "delete" {
							row, err := l.st.GetSpawn(l.r.ID)
							if err != nil || row.State != store.StatePending || len(l.rec.SocketCallsOf(tmux.CallCreate)) != 1 {
								t.Fatalf("automatic %s row = %+v, %v; want pending and exactly one create", verb.name, row, err)
							}
							if verb.name == "resume" && row.SessionID != l.r.Spawn.SessionID {
								t.Error("resume lost the saved conversation")
							}
						} else {
							l.assertNoTmuxCall(t)
						}
					}
					l.assertNoInput(t)
				})
			}
		})
	}
}

// TestBusySendExitLeasePause covers b.tdz's verified keyless pause through
// Client.Pause. A prior verified agent exit has recorded logical Launch End
// but left a live row, so an unverifiable helper must refuse without writes,
// a signal or a running-helper poll, including unknown evidence (TR1).
// Released evidence completes the pause.
func TestBusySendExitLeasePause(t *testing.T) {
	// Serial: replaces pause hooks, the lease directory and exit namespace reader.
	runExitLeasePause(t, false)
}

// b.u3s: renumbered released/tombstoned leases establish keyless shutdown;
// a held foreign helper still refuses without signalling or writing.
func TestBu3sPauseWithRenumberedLeaseDevice(t *testing.T) {
	// Serial: replaces pause hooks, the lease directory and exit namespace reader.
	runExitLeasePause(t, true)
}

// runExitLeasePause shares keyless-pause assertions across matching-device
// controls and b.u3s, retaining all original absent/unknown guards.
func runExitLeasePause(t *testing.T, renumbered bool) {
	t.Helper()
	evidenceStates := []string{"released", "held", "absent guard", "unknown guard"}
	if renumbered {
		evidenceStates = []string{"released", "tombstone", "held"}
	}
	for _, evidence := range evidenceStates {
		t.Run(evidence, func(t *testing.T) {
			directory := exitLeaseDirectory(t)
			e := newKeylessEnv(t, killRowSpec{State: store.StateWaiting})
			issuer := kpHelper
			issuer.PIDNamespace = exitOldNamespace
			e.issueHelper(t, issuer)
			launch := currentLaunch(t, e.dbPath, e.r.ID)
			exitLeaseEvidence(t, directory, e.st, launch.ID, issuer, evidence, renumbered)
			e.pc.Set(e.r.AgentPID, procfix.Gone())
			if _, err := e.st.EndBusySendLaunch(e.r.ID, e.r.Spawn.Identity.Token); err != nil {
				t.Fatal(err)
			}
			e.atSleep = func() { t.Fatal("foreign helper entered running-helper polling") }
			held := e.held(t)
			before, cols := busyFacts(t, e.dbPath, e.r.ID), e.columns(t, e.r.ID)
			fence := storefix.ReadLaunchFence(t, e.st, launch.ID)

			_, err := e.c.Pause(context.Background(), api.PauseParams{InstanceID: e.r.ID})
			if evidence != "released" && evidence != "tombstone" {
				assertOneName(t, err, "ErrSpawnNotPausable")
				if want := exitLeaseRefusal("pause", e.r.ID, issuer.PID); err.Error() != want {
					t.Errorf("pause refusal = %q; want %q", err, want)
				}
				if got := jsonOf(t, api.ErrDetails(err)); got != `{"cause":"owned_process_unverifiable","signal_sent":false}` {
					t.Errorf("pause err_details = %s; want owned_process_unverifiable, signal_sent false", got)
				}
				if !reflect.DeepEqual(busyFacts(t, e.dbPath, e.r.ID), before) || !reflect.DeepEqual(e.columns(t, e.r.ID), cols) ||
					!reflect.DeepEqual(storefix.ReadLaunchFence(t, e.st, launch.ID), fence) {
					t.Error("lease pause refusal changed lifecycle, process or delivery facts")
				}
				assertExitRefusedTrail(t, e.r.ID, "pause", "owned_process_unverifiable", "helper", float64(issuer.PID), exitOldNamespace, exitNewNamespace)
			} else {
				if err != nil {
					t.Fatalf("pause with %s lease: %v; want verified shutdown", evidence, err)
				}
				e.assertEnded(t)
				if cause, open := e.launchEnd(t); cause != "process_exited" || open {
					t.Errorf("Launch End = %q, open = %t; want process_exited, false", cause, open)
				}
			}
			e.assertSignals(t, 0)
			e.assertKept(t, held)
		})
	}
}

// TestBusySendExitLeaseTombstone: b.tdz preserves a same-namespace identity
// proof (absent pid or reused pid with a different start time) so the next
// reader, in another namespace, resumes without a human repair.
func TestBusySendExitLeaseTombstone(t *testing.T) {
	// Serial: it replaces the process-wide lease directory and exit namespace reader.
	for _, tc := range []struct {
		name    string
		process procfix.Process
	}{
		{"pid absent", procfix.Gone()},
		{"pid reused", procfix.Alive(lcHelper.StartTime + "9")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exitLeaseDirectory(t)
			namespace := exitOldNamespace
			t.Cleanup(api.SetBusySendExitNamespaceForTest(func() (string, bool) { return namespace, true }))
			issuer := lcHelper
			issuer.PIDNamespace = exitOldNamespace
			l := newLifecycleEnv(t, killRowSpec{State: store.StateWaiting}, tc.process, issuer)
			launch := currentLaunch(t, l.dbPath, l.r.ID)
			l.setAfterCall(tmux.CallKillPane, procfix.Gone(), l.r.AgentPID)
			if res, err := l.c.Kill(api.KillParams{InstanceID: l.r.ID}); err != nil || !res.KillSent {
				t.Fatalf("same-namespace verified kill = %+v, %v", res, err)
			}
			process := store.BusySendLaunchProcess{Role: issuer.Role, PID: issuer.PID, StartTime: issuer.StartTime, PIDNamespace: issuer.PIDNamespace}
			if got := l.st.ProbeBusySendHelperLease(launch.ID, process); got != store.BusySendLeaseReleased {
				t.Errorf("same-namespace proof left lease %s; want released tombstone", got)
			}
			l.sweep(t, l.c)
			namespace = exitNewNamespace
			c, _ := l.client(t) // a new Client must recover from durable evidence alone
			if res, err := c.Resume(api.ResumeParams{InstanceID: l.r.ID, Delivery: ptr("busy_send")}); err != nil || res.InstanceID != l.r.ID {
				t.Fatalf("first cross-namespace resume after tombstone = %+v, %v; want automatic recovery", res, err)
			}
			l.assertNoInput(t)
		})
	}
}

// TestBusySendExitLeaseKillInformational: b.tdz keeps kill's successful
// process teardown separate from a held foreign helper's exit refusal.
func TestBusySendExitLeaseKillInformational(t *testing.T) {
	// Serial: replaces the process-wide lease directory and exit namespace reader.
	runExitLeaseKill(t, false)
}

// b.u3s: kill's teardown still succeeds with a held foreign helper; only
// released/tombstoned evidence permits it to lift custody after renumbering.
func TestBu3sKillWithRenumberedLeaseDevice(t *testing.T) {
	// Serial: replaces the process-wide lease directory and exit namespace reader.
	runExitLeaseKill(t, true)
}

// runExitLeaseKill retains the original held-helper teardown scenario and
// shares its checks with b.u3s released, tombstoned and held evidence.
func runExitLeaseKill(t *testing.T, renumbered bool) {
	t.Helper()
	evidenceStates := []string{"held"}
	if renumbered {
		evidenceStates = []string{"released", "tombstone", "held"}
	}
	for _, evidence := range evidenceStates {
		t.Run(evidence, func(t *testing.T) {
			directory := exitLeaseDirectory(t)
			issuer := lcHelper
			issuer.PIDNamespace = exitOldNamespace
			l := newLifecycleEnv(t, killRowSpec{State: store.StateWaiting}, procfix.Gone(), issuer)
			launch := currentLaunch(t, l.dbPath, l.r.ID)
			exitLeaseEvidence(t, directory, l.st, launch.ID, issuer, evidence, renumbered)
			if renumbered {
				// Separate prior logical End's finalization from physical exit.
				if _, err := l.st.EndBusySendLaunch(l.r.ID, l.r.Spawn.Identity.Token); err != nil {
					t.Fatal(err)
				}
			}
			l.setAfterCall(tmux.CallKillPane, procfix.Gone(), l.r.AgentPID)
			cols, held, issued := l.columns(t, l.r.ID), l.held(t), lcLookup(t, l.c, "lc-0")
			fence := storefix.ReadLaunchFence(t, l.st, launch.ID)

			res, err := l.c.Kill(api.KillParams{InstanceID: l.r.ID})
			if err != nil || !res.KillSent {
				t.Fatalf("kill with %s lease = %+v, %v; want successful teardown", evidence, res, err)
			}
			after := storefix.ReadLaunchFence(t, l.st, launch.ID)
			if !after.Ended {
				t.Error("kill did not record logical Launch End")
			}
			if evidence == "held" {
				assertExitRefusedTrail(t, l.r.ID, "kill", "owned_process_unverifiable", "helper", float64(issuer.PID), exitOldNamespace, exitNewNamespace)
				if (renumbered && !reflect.DeepEqual(after, fence)) || len(after.Prompts) != 1 || !after.Prompts[0].Fenced {
					t.Errorf("held-helper custody changed: %+v; want logical end with original fence", after)
				}
			} else {
				if len(after.Prompts) != 0 {
					t.Errorf("kill retained unestablished custody after helper release: %+v", after.Prompts)
				}
				drainTrail(t)
				if records := pendTrail(t, "ad.launch.exit_refused", l.r.ID); len(records) != 0 {
					t.Errorf("kill refused released helper evidence: %+v", records)
				}
			}
			if !reflect.DeepEqual(l.columns(t, l.r.ID), cols) || (renumbered &&
				(!reflect.DeepEqual(l.held(t), held) || !reflect.DeepEqual(lcLookup(t, l.c, "lc-0"), issued))) {
				t.Error("kill changed row state, Held Messages or the issued Result")
			}
			if len(l.rec.SocketCallsOf(tmux.CallKillPane)) != 1 || len(l.rec.SocketCallsOf(tmux.CallKillSession)) != 1 || len(l.rec.SocketCallsOf(tmux.CallCreate)) != 0 {
				t.Error("kill did not perform exactly one pane/session teardown with no create")
			}
			l.assertNoInput(t)
		})
	}
}
