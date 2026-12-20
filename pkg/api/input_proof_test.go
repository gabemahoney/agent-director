package api_test

// input_proof_test.go: late native proof of an input attempt a launch already
// persisted, reconciled by ReconcileInputProof and by the shared first reads
// (get, status, list, find-missing, sweep). The row is a covered Claude row
// whose launch persisted its attempt before busy send covered it
// (seedSQLiteOwner): covering Claude stops new ordinary typing, not the
// reconciliation of its historical attempts.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/gabemahoney/agent-director/internal/store"
	"os"
	"reflect"
	"testing"

	"github.com/gabemahoney/agent-director/internal/inputdelivery"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

func TestInputProofOnePassKeepsExactCapturedProvenance(t *testing.T) {
	t.Parallel()
	e, r, launch := sqliteSubmission(t, killRowSpec{State: store.StatePending})
	const text = "late <>& 🌍"
	l, owner := seedSQLiteOwner(t, e, r, launch, text)
	if owner.Confirmation.Source != "store" {
		t.Fatalf("intent became receipt: %+v", owner.Confirmation)
	}
	before := len(e.rec.SocketCalls())
	first, err := api.ReconcileInputProof(context.Background(), e.st, r.Spawn)
	if err != nil || !reflect.DeepEqual(first.Attempt, owner) || first.LaunchRevision != l.Revision {
		t.Fatalf("empty pass=%+v %v", first, err)
	}
	raw := sqliteProofRecord(t, launch, text)
	if err := os.WriteFile(launch.Capability.Transcript, append(append([]byte(nil), raw...), '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := api.ReconcileInputProof(context.Background(), e.st, r.Spawn)
	if err != nil || got.Attempt == nil || got.Attempt.Phase != "submitted" {
		t.Fatalf("proof=%+v %v", got, err)
	}
	a := got.Attempt
	if got.Identity != owner.Identity || got.LaunchRevision != l.Revision+1 || a.RequestID != owner.RequestID || a.Revision != owner.Revision+1 || !bytes.Equal(a.Proof.Raw, raw) || a.Proof.RawSHA256 != inputdelivery.Hash(raw) || a.Confirmation.Source != "transcript" || a.Confirmation.At.IsZero() {
		t.Fatalf("lost provenance: %+v", got)
	}
	if a.Proof.Path != launch.Capability.Transcript || a.Proof.SessionID != r.Spawn.SessionID || a.Proof.Offset != 0 || a.Confirmation.Value != "submitted" || a.Confirmation.Revision != a.Revision {
		t.Fatalf("incorrect proof basis: %+v", a)
	}
	again, err := api.ReconcileInputProof(context.Background(), e.st, r.Spawn)
	if err != nil || !reflect.DeepEqual(again, got) || len(e.rec.SocketCalls()) != before {
		t.Fatalf("repeat pass changed evidence or dispatched: %+v %v", again, err)
	}
}

type staleProofStore struct {
	*apiProofPersistence
	before func()
}
type apiProofPersistence struct {
	inputdelivery.Persistence
	id string
}

func (s *apiProofPersistence) StoreID() string { return s.id }
func (s *staleProofStore) SaveInputAttempt(ctx context.Context, l inputdelivery.Launch, g inputdelivery.Guard, a *inputdelivery.Attempt) (*inputdelivery.Launch, *inputdelivery.Attempt, error) {
	if s.before != nil {
		f := s.before
		s.before = nil
		f()
	}
	return s.Persistence.SaveInputAttempt(ctx, l, g, a)
}

func TestInputProofRejectsStaleCaptureAndNeverStartsWork(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"empty", "cancelled", "wrong launch", "wrong life", "wrong process", "wrong session", "stale commit"} {
		t.Run(mode, func(t *testing.T) {
			e, r, launch := sqliteSubmission(t, killRowSpec{State: store.StatePending})
			if mode == "empty" {
				before, err := e.st.ReadInputLaunch(context.Background(), r.Token)
				if err != nil {
					t.Fatal(err)
				}
				got, err := api.ReconcileInputProof(context.Background(), e.st, r.Spawn)
				if err != nil || got.Attempt != nil {
					t.Fatalf("empty=%+v %v", got, err)
				}
				after, err := e.st.ReadInputLaunch(context.Background(), r.Token)
				if err != nil || !reflect.DeepEqual(before, after) || after.Identity.PaneID != "" {
					t.Fatalf("empty proof pass bound or changed capability: %+v %v", after, err)
				}
				e.assertNoTmuxCall(t)
				return
			}
			_, owner := seedSQLiteOwner(t, e, r, launch, "late")
			raw := sqliteProofRecord(t, launch, "late")
			if err := os.WriteFile(launch.Capability.Transcript, append(raw, '\n'), 0600); err != nil {
				t.Fatal(err)
			}
			row := r.Spawn
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			s := &staleProofStore{apiProofPersistence: &apiProofPersistence{Persistence: e.st, id: e.storeID}}
			switch mode {
			case "cancelled":
				cancel()
			case "wrong launch":
				row.Identity.Token = "0123456789abcdef"
			case "wrong life":
				row.LifeNumber++
			case "wrong process":
				row.Identity.PaneStarttime += "0"
			case "wrong session":
				row.SessionID = "wrong"
			case "stale commit":
				s.before = func() {
					l, a := sqliteAttempt(t, e, r)
					a.ManualInterference = true
					g := sqliteGuard(r.Spawn, e.storeID)
					g.Manual = true
					if _, _, err := e.st.SaveInputAttempt(context.Background(), *l, g, a); err != nil {
						t.Fatal(err)
					}
				}
			}
			before := len(e.rec.SocketCalls())
			got, err := api.ReconcileInputProof(ctx, s, row)
			if err == nil || got.Attempt != nil {
				t.Fatalf("stale proof accepted: %+v %v", got, err)
			}
			_, after := sqliteAttempt(t, e, r)
			if after.RequestID != owner.RequestID || after.Phase != "enter_attempted" || after.Proof != nil || len(e.rec.SocketCalls()) != before {
				t.Fatalf("stale pass changed intent: %+v", after)
			}
			if mode == "stale commit" && !errors.Is(err, inputdelivery.ErrStale) {
				t.Fatalf("wrong stale result: %v", err)
			}
			e.assertNoCalls(t, tmux.CallKillSession)
		})
	}
}

// b.x9o: each first public check must retain the complete native identity,
// including cwd, and record late proof without reacquiring input authority.
func TestInputProofSharedFirstRead(t *testing.T) {
	t.Parallel()
	for _, surface := range []string{"status", "get", "list", "find-missing", "sweep"} {
		for _, finished := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/finished=%v", surface, finished), func(t *testing.T) {
				e, r, launch := sqliteSubmission(t, killRowSpec{State: store.StatePending})
				const text = "late <>& 🌍"
				seedSQLiteOwner(t, e, r, launch, text)
				var err error
				if err := seedAgentState(e.st, e.dbPath, r.ID, store.StateWaiting); err != nil {
					t.Fatal(err)
				}
				if finished {
					row, err := e.st.GetSpawn(r.ID)
					if err != nil {
						t.Fatal(err)
					}
					if _, applied, err := readStoreForTest(e.st).MarkMissingIfSameLife(r.ID, row.Snapshot); err != nil || applied != store.CondApplied {
						t.Fatalf("finish=%v %v", applied, err)
					}
				}
				before, owner := sqliteAttempt(t, e, r)
				raw := sqliteProofRecord(t, launch, text)
				if err := os.WriteFile(launch.Capability.Transcript, append(append([]byte(nil), raw...), '\n'), 0600); err != nil {
					t.Fatal(err)
				}
				callMark := len(e.rec.SocketCalls())
				c, _ := e.client(t)
				switch surface {
				case "status":
					_, err = c.Status(r.ID)
				case "get":
					_, err = c.Get(r.ID)
				case "list":
					_, err = c.List(api.ListParams{})
				case "find-missing", "sweep":
					var result api.SweepResult
					if surface == "sweep" {
						result, err = c.Sweep(context.Background())
					} else {
						result, err = c.FindMissing(context.Background())
					}
					if err == nil {
						apitest.AssertConfirmationsShape(t, jsonOf(t, result))
						assertLists(t, result, nil, nil)
						// b.915: omit finished-at-selection output, but still persist
						// the late proof checked below without gaining input authority.
						if finished {
							if result.Checks == nil || len(result.Checks) != 0 {
								t.Fatalf("finished proof recovery checks = %+v; want []", result.Checks)
							}
						} else if len(result.Checks) != 1 || result.Checks[0].InstanceID != r.ID || result.Checks[0].Completion != "complete" || result.Checks[0].Reason != nil {
							t.Fatalf("proof recovery check = %+v", result)
						}
					}
				}
				if err != nil {
					t.Fatal(err)
				}
				after, proof := sqliteAttempt(t, e, r)
				if proof.Phase != "submitted" || proof.Proof == nil || !bytes.Equal(proof.Proof.Raw, raw) || proof.Proof.RawSHA256 != inputdelivery.Hash(raw) || proof.Identity != owner.Identity || proof.Identity.CWD == "" || proof.Revision != owner.Revision+1 || after.Revision != before.Revision+1 || proof.Confirmation.Source != "transcript" {
					t.Fatalf("shared proof lost identity/provenance: %+v", proof)
				}
				for _, call := range e.rec.SocketCalls()[callMark:] {
					switch call.Call {
					case tmux.CallLookup, tmux.CallListPanes, tmux.CallCapture:
					default:
						t.Fatalf("read gained command authority: %+v", call)
					}
				}
			})
		}
	}
}
