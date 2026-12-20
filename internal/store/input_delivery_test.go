package store_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/inputdelivery"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/codexfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
	"github.com/google/uuid"
)

// inputStoreFixture is an uncovered (Codex) launch's native input records on
// a real store. Its attempt's watermark validates the rollout, whose first
// line is the session metadata meta, so proof needs no live descriptor.
type inputStoreFixture struct {
	s       *store.Store
	path    string
	l       *inputdelivery.Launch
	g       inputdelivery.Guard
	a       *inputdelivery.Attempt
	rollout string
	meta    []byte
}

func newInputStore(t *testing.T, leaveUnbound ...bool) *inputStoreFixture {
	t.Helper()
	return newInputStoreWithNativePreparation(t, false, leaveUnbound...)
}

// The compatibility case authors its record through the candidate's real
// native preparation; other persistence tests retain their focused seed.
func newInputStoreWithNativePreparation(t *testing.T, prepare bool, leaveUnbound ...bool) *inputStoreFixture {
	t.Helper()
	s, path := storefix.OpenTempStore(t)
	li := store.LaunchIdentity{Token: "fedcba9876543210", Socket: apitest.TestSocket, PaneID: apitest.TestPaneID, PanePID: apitest.TestPanePID, PaneStarttime: apitest.LinuxProcStarttime}
	seedIdentity := li
	if prepare {
		seedIdentity.PaneID, seedIdentity.PanePID, seedIdentity.PaneStarttime = "", 0, ""
	}
	session := uuid.NewString()
	id, err := apitest.SeedSpawn(path, "", store.StatePending, t.TempDir(), "off", session, false, apitest.WithAgent(store.AgentCodex), apitest.WithLaunchIdentity(seedIdentity), apitest.WithLifeNumber(2))
	if err != nil {
		t.Fatal(err)
	}
	row, err := s.GetSpawn(id)
	if err != nil {
		t.Fatal(err)
	}
	i := inputdelivery.Identity{StoreID: s.StoreID(), Token: li.Token, InstanceID: id, Socket: li.Socket, Agent: store.AgentCodex, CWD: row.CWD, LifeNumber: row.LifeNumber}
	l := inputdelivery.Launch{Identity: i, Revision: 1, EvidenceDir: t.TempDir(), Capability: inputdelivery.Capability{Agent: i.Agent, Version: "0.159.2", CWD: i.CWD, Socket: i.Socket, Token: i.Token, InstanceID: i.InstanceID, Created: time.Now().UTC(), Safe: true, KeymapPinned: true}}
	meta, err := json.Marshal(map[string]any{"type": "session_meta", "payload": map[string]any{"id": session, "cwd": i.CWD, "cli_version": "0.159.2", "timestamp": l.Capability.Created.Add(time.Second).Format(time.RFC3339Nano)}})
	if err != nil {
		t.Fatal(err)
	}
	f := &inputStoreFixture{s: s, path: path, rollout: filepath.Join(t.TempDir(), "rollout.jsonl"), meta: append(meta, '\n')}
	if prepare {
		observed := &inputdelivery.ProgramVersion{Program: "/synthetic/codex", Output: "codex-cli 0.159.2"}
		if _, _, err := inputdelivery.PrepareWithVersion(i, []string{observed.Program}, map[string]string{"BASH_ENV": ""}, true, observed, s); err != nil {
			t.Fatal(err)
		}
		if result, err := s.RecordLaunchIdentity(id, row.RowVersion, li.Token, li); err != nil || result != store.CondApplied {
			t.Fatalf("publish native pane identity: %v, %v", result, err)
		}
		row, err = s.GetSpawn(id)
		if err != nil {
			t.Fatal(err)
		}
	} else {
		if err := s.CreateInputLaunch(context.Background(), l); err != nil {
			t.Fatal(err)
		}
	}
	committed, err := s.ReadInputLaunch(context.Background(), li.Token)
	if err != nil {
		t.Fatal(err)
	}
	if prepare {
		t.Cleanup(func() { _ = os.RemoveAll(committed.EvidenceDir) })
	}
	i.PaneID, i.PID, i.Starttime = li.PaneID, li.PanePID, li.PaneStarttime
	g := inputdelivery.Guard{Identity: i, RowVersion: row.RowVersion, PermissionEpoch: row.PermissionEpoch, State: row.State, SessionID: session}
	if len(leaveUnbound) == 0 || !leaveUnbound[0] {
		committed, err = s.BindInputLaunch(context.Background(), *committed, g)
		if err != nil {
			t.Fatal(err)
		}
	}
	f.l, f.g = committed, g
	f.a, err = inputdelivery.NewAttempt(i, "hello <>& café 🌍", map[string]inputdelivery.Watermark{f.rollout: f.mark(f.meta)})
	if err != nil {
		t.Fatal(err)
	}
	f.a.NativeSessionID = session
	return f
}

// mark is the watermark a Codex snapshot records for rollout data.
func (f *inputStoreFixture) mark(data []byte) inputdelivery.Watermark {
	return inputdelivery.Watermark{Size: int64(len(data)), PrefixSHA256: inputdelivery.Hash(data), SessionID: f.g.SessionID, MetadataSHA256: inputdelivery.Hash(bytes.TrimSuffix(f.meta, []byte("\n")))}
}

func (f *inputStoreFixture) save(t *testing.T) {
	t.Helper()
	l, a, err := f.s.SaveInputAttempt(context.Background(), *f.l, f.g, f.a)
	if err != nil {
		t.Fatal(err)
	}
	f.l, f.a = l, a
}
func (f *inputStoreFixture) raw(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", f.path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// proof is the attempt's exact rollout user record, with its JSONL whitespace,
// recorded as its proof right after the metadata line.
func (f *inputStoreFixture) proof() []byte {
	text, _ := json.Marshal(f.a.Payload)
	raw := []byte(fmt.Sprintf(" \t{ \"type\":\"response_item\", \"payload\":{ \"type\":\"message\", \"role\":\"user\", \"id\":\"turn-1\", \"content\":[{\"type\":\"input_text\",\"text\":%s}], \"internal_chat_message_metadata_passthrough\":{\"content_item_kinds\":[\"user.text\"]} } } \t", text))
	f.a.Phase = "submitted"
	f.a.Proof = &inputdelivery.Proof{Path: f.rollout, SessionID: f.g.SessionID, RecordID: "turn-1", Offset: int64(len(f.meta)), Raw: raw, RawSHA256: inputdelivery.Hash(raw)}
	return raw
}

// b.rho: public mismatches/absence precede native ownership checks, including
// the already-bound shortcut, and a matching public guard retains ErrStale.
func TestRowGuardInputPreconditions(t *testing.T) {
	for _, operation := range []string{"bind", "already bound", "native intent", "manual intent"} {
		for _, mode := range []string{"match", "public stale", "both stale", "launch stale", "captured stale", "absent"} {
			t.Run(operation+"/"+mode, func(t *testing.T) {
				f := newInputStore(t, operation == "bind")
				id := f.g.Identity.InstanceID
				vf := &v5Store{t: t, path: f.path, s: f.s}
				expected := f.g.RowVersion // also exercises pointer-to-zero
				g, launch := f.g, *f.l
				if mode == "public stale" || mode == "both stale" || mode == "launch stale" {
					rvSoftRefresh(t, vf, id)
				}
				current := rvExamine(t, vf, id)
				if mode == "public stale" || mode == "launch stale" {
					g.RowVersion = current.RowVersion
				}
				if mode == "launch stale" {
					launch.Revision++
				}
				if mode == "captured stale" {
					g.RowVersion++
				}
				if mode == "absent" {
					g.Identity.InstanceID = "absent-row-guard"
				}
				g.IfRowVersion = &expected
				originalExpected := expected
				if operation == "manual intent" {
					g.Manual = true
					f.a.Phase, f.a.ManualInterference = "manual_input", true
				}
				rowBefore := vf.rawColumns(id)
				var got *inputdelivery.Launch
				var attempt *inputdelivery.Attempt
				var err error
				if operation == "bind" || operation == "already bound" {
					got, err = f.s.BindInputLaunch(context.Background(), launch, g)
				} else {
					got, attempt, err = f.s.SaveInputAttempt(context.Background(), launch, g, f.a)
				}
				switch mode {
				case "match":
					if err != nil || got == nil || (operation == "native intent" || operation == "manual intent") && attempt == nil {
						t.Errorf("matching public and native guards must succeed; got %T", err)
					}
				case "captured stale":
					if !errors.Is(err, inputdelivery.ErrStale) {
						t.Errorf("matching public guard must retain captured ErrStale; got %T", err)
					}
				case "absent":
					if !errors.Is(err, store.ErrSpawnNotFound) {
						t.Errorf("public missing row must precede native ErrStale; got %T", err)
					}
				default:
					assertRowGuardMismatch(t, err, current.RowVersion, current.State)
				}
				stored, readErr := f.s.ReadInputLaunch(context.Background(), f.l.Identity.Token)
				if readErr != nil || stored == nil {
					t.Fatal("could not read durable input launch")
				}
				storedAttempt, readErr := f.s.ReadInputAttempt(context.Background(), *stored, f.a.RequestID)
				if readErr != nil {
					t.Fatal("could not read durable input attempt")
				}
				if mode != "match" {
					if got != nil || attempt != nil || !reflect.DeepEqual(stored, f.l) || storedAttempt != nil {
						t.Error("refused public/native guard exposed success or changed a journal record")
					}
				} else if !reflect.DeepEqual(stored, got) || !reflect.DeepEqual(storedAttempt, attempt) {
					t.Error("matching guard result differs from durable launch/attempt")
				}
				if !reflect.DeepEqual(vf.rawColumns(id), rowBefore) || expected != originalExpected {
					t.Error("input precondition changed the spawns row or caller's expected version")
				}
			})
		}
	}
}

// b.rho: optional public preconditions belong to individual calls, never to
// persisted journal ownership. Re-supplying one compares again; nil clears it.
func TestRowGuardInputPreconditionIsCallOwned(t *testing.T) {
	f := newInputStore(t)
	id := f.g.Identity.InstanceID
	vf := &v5Store{t: t, path: f.path, s: f.s}
	expected := f.g.RowVersion
	originalExpected := expected
	f.g.IfRowVersion = &expected
	f.save(t)
	beforeLaunch, beforeAttempt := *f.l, *f.a
	rvSoftRefresh(t, vf, id)
	current := rvExamine(t, vf, id)
	f.g.RowVersion = current.RowVersion // independent, newly captured native authority
	f.a.Phase, f.a.BytesAttempted = "text_attempted", len(f.a.Payload)
	l, a, err := f.s.SaveInputAttempt(context.Background(), *f.l, f.g, f.a)
	assertRowGuardMismatch(t, err, current.RowVersion, current.State)
	stored, readErr := f.s.ReadInputLaunch(context.Background(), f.l.Identity.Token)
	if readErr != nil || !reflect.DeepEqual(stored, &beforeLaunch) || l != nil || a != nil {
		t.Fatal("re-supplied stale precondition changed launch ownership")
	}
	storedAttempt, readErr := f.s.ReadInputAttempt(context.Background(), beforeLaunch, f.a.RequestID)
	if readErr != nil || !reflect.DeepEqual(storedAttempt, &beforeAttempt) {
		t.Fatal("re-supplied stale precondition changed the attempt")
	}
	f.g.IfRowVersion = nil
	f.save(t)
	if expected != originalExpected {
		t.Error("store changed the caller's original expected version")
	}
}

func TestInputDeliveryRecordsRetainPhasesBytesAndHistory(t *testing.T) {
	t.Parallel()
	f := newInputStore(t)
	f.a.Phase = "not_started"
	f.save(t)
	first := *f.a
	f.a, _ = inputdelivery.NewAttempt(f.g.Identity, first.Payload, first.Watermark)
	f.a.NativeSessionID = f.g.SessionID
	f.save(t)
	if f.a.LastQueue != nil || f.a.Confirmation.Source != "store" {
		t.Fatalf("unknown queue/intent=%+v", f.a)
	}
	f.a.Phase, f.a.BytesAttempted = "text_attempted", len(f.a.Payload)
	zero := 0
	f.a.LastQueue = &zero
	f.save(t)
	f.a.Phase, f.a.EnterAttempted = "enter_attempted", true
	f.save(t)
	raw := f.proof()
	f.g.ProofOnly = true
	f.save(t)
	f.g.ProofOnly = false
	proved := *f.a
	f.a, _ = inputdelivery.NewAttempt(f.g.Identity, "", nil)
	f.a.Phase, f.a.ManualInterference = "manual_input", true
	f.g.Manual = true
	f.save(t)
	if err := f.s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(f.path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	l, err := s.ReadInputLaunch(context.Background(), f.g.Identity.Token)
	if err != nil || !reflect.DeepEqual(l, f.l) {
		t.Fatalf("launch=%+v %v", l, err)
	}
	for _, want := range []*inputdelivery.Attempt{&first, &proved, f.a} {
		got, err := s.ReadInputAttempt(context.Background(), *l, want.RequestID)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("reopened=%+v want=%+v err=%v", got, want, err)
		}
	}
	db := f.raw(t)
	var kind, record string
	var blob []byte
	if err := db.QueryRow(`SELECT typeof(proof_raw),proof_raw,record FROM input_attempts WHERE request_id=?`, proved.RequestID).Scan(&kind, &blob, &record); err != nil {
		t.Fatal(err)
	}
	if kind != "blob" || !bytes.Equal(blob, raw) || proved.Proof.RawSHA256 != inputdelivery.Hash(blob) {
		t.Fatal("proof bytes were reencoded")
	}
	var metadata inputdelivery.Attempt
	if err := json.Unmarshal([]byte(record), &metadata); err != nil {
		t.Fatal(err)
	}
	if len(metadata.Proof.Raw) != 0 || proved.Confirmation.Source != "transcript" || proved.Confirmation.Revision != proved.Revision {
		t.Fatal("proof has duplicate authority or wrong provenance")
	}
}

func TestInputDeliveryImmutableRequestsAndCapturedGuards(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"payload", "snapshot", "watermark", "life", "process", "session", "epoch", "row revision", "launch revision", "new unresolved request", "proof creates request", "proof adds Enter"} {
		t.Run(mode, func(t *testing.T) {
			f := newInputStore(t)
			f.save(t)
			before := *f.a
			l := *f.l
			g := f.g
			switch mode {
			case "payload":
				f.a.Payload += "changed"
				f.a.PayloadSHA256 = inputdelivery.Hash([]byte(f.a.Payload))
			case "snapshot":
				f.a.SnapshotAt = f.a.SnapshotAt.Add(time.Second)
			case "watermark":
				f.a.Watermark = map[string]inputdelivery.Watermark{}
			case "life":
				g.Identity.LifeNumber++
			case "process":
				g.Identity.Starttime += "0"
			case "session":
				g.SessionID = "another"
			case "epoch":
				g.PermissionEpoch++
			case "row revision":
				g.RowVersion++
			case "launch revision":
				l.Revision++
			case "new unresolved request", "proof creates request":
				f.a, _ = inputdelivery.NewAttempt(g.Identity, "new", nil)
				g.ProofOnly = mode == "proof creates request"
			case "proof adds Enter":
				g.ProofOnly = true
				f.a.Phase, f.a.EnterAttempted = "enter_attempted", true
			}
			got, a, err := f.s.SaveInputAttempt(context.Background(), l, g, f.a)
			if err == nil || got != nil || a != nil {
				t.Fatalf("changed request/guard admitted: %+v %+v %v", got, a, err)
			}
			current, err := f.s.ReadInputAttempt(context.Background(), *f.l, before.RequestID)
			if err != nil || !reflect.DeepEqual(current, &before) {
				t.Fatalf("refusal changed durable owner: %+v %v", current, err)
			}
		})
	}
}

func TestInputDeliveryRestartRequiresConfirmedCurrentZeroIntent(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"confirmed", "unknown provenance", "historical", "manual interference"} {
		t.Run(mode, func(t *testing.T) {
			f := newInputStore(t)
			f.a.Phase = "not_started"
			f.save(t)
			old := *f.a
			switch mode {
			case "unknown provenance":
				if _, err := f.raw(t).Exec(`UPDATE input_attempts SET record=json_remove(record,'$.confirmation') WHERE request_id=?`, old.RequestID); err != nil {
					t.Fatal(err)
				}
			case "historical":
				f.a, _ = inputdelivery.NewAttempt(f.g.Identity, "new current", nil)
				f.save(t)
			case "manual interference":
				f.a.ManualInterference = true
				f.g.Manual = true
				f.save(t)
				old = *f.a
				f.g.Manual = false
			}
			next := old
			next.Phase = "attempt_started"
			next.SnapshotAt = old.SnapshotAt.Add(time.Second)
			next.Watermark = map[string]inputdelivery.Watermark{f.rollout: f.mark(append(append([]byte(nil), f.meta...), "later turn\n"...))}
			l, a, err := f.s.SaveInputAttempt(context.Background(), *f.l, f.g, &next)
			if mode == "confirmed" {
				if err != nil || a.RequestID != old.RequestID || a.Revision != old.Revision+1 || l.CurrentRequestID != old.RequestID || !a.SnapshotAt.Equal(next.SnapshotAt) {
					t.Fatalf("confirmed restart=%+v %+v %v", l, a, err)
				}
			} else if err == nil || l != nil || a != nil {
				t.Fatalf("unsafe restart=%+v %+v %v", l, a, err)
			}
		})
	}
}

func TestInputDeliveryActualConnectionDurabilityAndAtomicity(t *testing.T) {
	t.Parallel()
	f := newInputStore(t)
	db := f.raw(t)
	// SQLite evaluates these table-valued PRAGMAs on the connection doing INSERT.
	_, err := db.Exec(`CREATE TRIGGER require_full BEFORE INSERT ON input_attempts BEGIN SELECT CASE WHEN (SELECT synchronous FROM pragma_synchronous)!=2 OR (SELECT journal_mode FROM pragma_journal_mode)!='wal' THEN RAISE(ABORT,'intent not FULL WAL') END; END`)
	if err != nil {
		t.Fatal(err)
	}
	var observed []string
	store.ObserveDecisionBoundaryForTest(t, f.s, f.path, func(_ context.Context, q string) error { observed = append(observed, q); return nil }, nil)
	f.save(t)
	if len(observed) == 0 {
		t.Fatal("actual connection not observed")
	}
	full, begin, insert := -1, -1, -1
	for i, q := range observed {
		if q == "PRAGMA synchronous = FULL" {
			full = i
		}
		if strings.HasPrefix(q, "BEGIN") {
			begin = i
		}
		if strings.HasPrefix(q, "INSERT INTO input_attempts") {
			insert = i
		}
	}
	if full < 0 || begin <= full || insert <= begin {
		t.Fatalf("durability admission order=%q", observed)
	}
	before := *f.a
	old := *f.l
	remove := storefix.InjectWriteFailure(t, f.path, storefix.WriteFailInputCurrent, f.g.Identity.InstanceID)
	f.a.Phase, f.a.BytesAttempted = "text_attempted", len(f.a.Payload)
	if l, a, err := f.s.SaveInputAttempt(context.Background(), old, f.g, f.a); err == nil || l != nil || a != nil {
		t.Fatalf("partial transaction published: %+v %+v %v", l, a, err)
	}
	got, err := f.s.ReadInputAttempt(context.Background(), old, before.RequestID)
	if err != nil || !reflect.DeepEqual(got, &before) {
		t.Fatalf("attempt escaped rollback: %+v %v", got, err)
	}
	launch, err := f.s.ReadInputLaunch(context.Background(), old.Identity.Token)
	if err != nil || !reflect.DeepEqual(launch, &old) {
		t.Fatalf("current escaped rollback: %+v %v", launch, err)
	}
	remove()
	f.save(t)
	if f.a.Phase != "text_attempted" || f.a.Revision != before.Revision+1 || f.l.Revision != old.Revision+1 {
		t.Fatalf("retry did not atomically save current and attempt: %+v %+v", f.l, f.a)
	}
}

func TestInputDeliveryCommitFailureAndCancellation(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"before commit", "unknown committed", "cancel before commit", "late commit"} {
		t.Run(mode, func(t *testing.T) {
			f := newInputStore(t)
			f.save(t)
			before := *f.a
			old := *f.l
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			unblock := func() { once.Do(func() { close(release) }) }
			defer unblock()
			store.ObserveDecisionBoundaryForTest(t, f.s, f.path, func(_ context.Context, q string) error {
				if q == "COMMIT" && mode == "before commit" {
					return errors.New("injected COMMIT refusal")
				}
				if strings.HasPrefix(q, "UPDATE input_launches") && mode == "cancel before commit" {
					cancel()
				}
				return nil
			}, func(context.Context) error {
				if mode == "unknown committed" {
					return errors.New("commit acknowledgement lost")
				}
				if mode == "late commit" {
					close(entered)
					<-release
				}
				return nil
			})
			f.a.Phase, f.a.BytesAttempted = "text_attempted", len(f.a.Payload)
			type result struct {
				l   *inputdelivery.Launch
				a   *inputdelivery.Attempt
				err error
			}
			done := make(chan result, 1)
			go func() { l, a, err := f.s.SaveInputAttempt(ctx, old, f.g, f.a); done <- result{l, a, err} }()
			if mode == "late commit" {
				select {
				case <-entered:
					cancel()
				case <-time.After(5 * time.Second):
					t.Fatal("commit was not entered")
				}
			}
			var got result
			select {
			case got = <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("cancelled caller waited for native completion")
			}
			unblock()
			if got.err == nil || got.l != nil || got.a != nil {
				t.Fatalf("unconfirmed result published: %+v", got)
			}
			if mode == "unknown committed" && !errors.Is(got.err, inputdelivery.ErrUnconfirmed) {
				t.Fatalf("lost uncertainty: %v", got.err)
			}
			// Read from a fresh handle after abandonment; do not adopt its revision
			// into the old worker or reinterpret the durable intent as delivery.
			s, err := store.Open(f.path)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			l, err := s.ReadInputLaunch(context.Background(), old.Identity.Token)
			if err != nil {
				t.Fatal(err)
			}
			a, err := s.ReadInputAttempt(context.Background(), *l, before.RequestID)
			if err != nil {
				t.Fatal(err)
			}
			committed := mode == "unknown committed" || mode == "late commit"
			if committed {
				if a.Phase != "text_attempted" || a.RequestID != before.RequestID || a.Proof != nil || a.EnterAttempted {
					t.Fatalf("late intent=%+v", a)
				}
			} else if !reflect.DeepEqual(a, &before) {
				t.Fatalf("failed commit changed owner: %+v", a)
			}
			if committed {
				if err := s.CheckInputGuard(context.Background(), &old, f.g); !errors.Is(err, inputdelivery.ErrStale) {
					t.Fatalf("obsolete revision regained authority: %v", err)
				}
			}
		})
	}
}

// b.xdb/R2-1: actual candidate native records remain readable by the strict
// base wire decoder, retaining the original evidence/lock directory.
func TestInputDeliveryNativeBaseReaderCompatibility(t *testing.T) {
	t.Parallel()
	f := newInputStoreWithNativePreparation(t, true)
	var data []byte
	if err := f.raw(t).QueryRow(`SELECT record FROM input_launches WHERE store_id=? AND launch_token=?`, f.l.Identity.StoreID, f.l.Identity.Token).Scan(&data); err != nil {
		t.Fatal(err)
	}
	base, err := codexfix.DecodeBaseLaunch(data)
	if err != nil {
		t.Fatalf("candidate native launch rejected by fe283988 strict decoder: %v", err)
	}
	if base.EvidenceDir != f.l.EvidenceDir || base.Capability.Version != "0.159.2" || !base.Capability.KeymapPinned {
		t.Fatal("base reader lost native capability or retained evidence directory")
	}
	reopened, err := store.Open(f.path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	l, err := reopened.ReadInputLaunch(context.Background(), f.l.Identity.Token)
	if err != nil || l == nil {
		t.Fatalf("read legacy launch = %+v, %v", l, err)
	}
	if l.EvidenceDir != f.l.EvidenceDir {
		t.Fatalf("native evidence directory changed: got %q; want %q", l.EvidenceDir, f.l.EvidenceDir)
	}
	t.Run("readiness uses retained evidence directory", func(t *testing.T) {
		if runtime.GOOS != "linux" {
			t.Skip("native Codex readiness is supported on Linux")
		}
		path := filepath.Join(l.EvidenceDir, "codex-tui.log")
		if err := os.WriteFile(path, []byte("tui startup initial frame scheduled\n"), 0600); err != nil {
			t.Fatal(err)
		}
		session, err := (inputdelivery.Native{Store: reopened, Guard: f.g}).Open(l.Identity)
		if err != nil {
			t.Fatal(err)
		}
		defer session.Close()
		if ready, err := session.Ready(l.Identity); err != nil || !ready {
			t.Fatalf("legacy evidence log readiness = %v, %v; want ready", ready, err)
		}
	})
}

func TestInputDeliveryCorruptCurrentAndHistoryRefuse(t *testing.T) {
	t.Parallel()
	for _, archived := range []bool{false, true} {
		for _, mode := range []string{"raw bytes", "wrong hash", "unsupported capability", "missing record"} {
			t.Run(fmt.Sprintf("archived=%t/%s", archived, mode), func(t *testing.T) {
				f := newInputStore(t)
				f.save(t)
				f.a.Phase, f.a.BytesAttempted, f.a.EnterAttempted = "enter_attempted", len(f.a.Payload), true
				f.save(t)
				f.proof()
				f.g.ProofOnly = true
				f.save(t)
				id := f.a.RequestID
				f.g.ProofOnly = false
				if archived {
					f.a, _ = inputdelivery.NewAttempt(f.g.Identity, "next", nil)
					f.save(t)
				}
				db := f.raw(t)
				var err error
				switch mode {
				case "raw bytes":
					_, err = db.Exec(`UPDATE input_attempts SET proof_raw=? WHERE request_id=?`, []byte("changed"), id)
				case "wrong hash":
					_, err = db.Exec(`UPDATE input_attempts SET record=json_set(record,'$.proof.RawSHA256','wrong') WHERE request_id=?`, id)
				case "unsupported capability":
					_, err = db.Exec(`UPDATE input_launches SET record=json_set(record,'$.Capability.Version','future')`)
				case "missing record":
					_, err = db.Exec(`DELETE FROM input_attempts WHERE request_id=?`, id)
				}
				if err != nil {
					t.Fatal(err)
				}
				got, err := f.s.ReadInputAttempt(context.Background(), *f.l, id)
				if mode == "missing record" && archived {
					if got != nil || err != nil {
						t.Fatalf("missing history=%+v %v", got, err)
					}
					return
				}
				if err == nil || got != nil {
					t.Fatalf("corrupt record accepted: %+v %v", got, err)
				}
			})
		}
	}
}

// b.x9o: the response projection must finish before native proof persistence. An
// abandoned COMMIT still owns its connection and must not trap a later read.
func TestInputProofSharedReadDoesNotQueueBehindNativeCommit(t *testing.T) {
	if testing.Short() {
		t.Skip("native COMMIT abandonment bound")
	}
	for _, verb := range []string{"status", "get", "list", "find-missing"} {
		t.Run(verb, func(t *testing.T) {
			f := newInputStore(t)
			f.save(t)
			f.a.Phase, f.a.BytesAttempted = "text_attempted", len(f.a.Payload)
			f.save(t)
			f.a.Phase, f.a.EnterAttempted = "enter_attempted", true
			f.save(t)
			raw := f.proof()
			if err := os.WriteFile(f.rollout, append(append(append([]byte(nil), f.meta...), raw...), 10), 0600); err != nil {
				t.Fatal(err)
			}
			row, err := f.s.GetSpawn(f.g.Identity.InstanceID)
			if err != nil {
				t.Fatal(err)
			}
			if _, result, err := f.s.MarkMissingIfSameLife(row.InstanceID, row.Snapshot); err != nil || result != store.CondApplied {
				t.Fatalf("finish fixture: %v %v", result, err)
			}
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			unblock := func() { once.Do(func() { close(release) }) }
			defer unblock()
			store.ObserveDecisionBoundaryForTest(t, f.s, f.path, nil, func(context.Context) error {
				select {
				case <-entered:
				default:
					close(entered)
				}
				<-release
				return nil
			})
			done := make(chan error, 1)
			go func() {
				var err error
				switch verb {
				case "status":
					// b.svg: incidental API work borrows after the observer replaced the pool.
					_, err = api.Status(f.s.WithImmediateWorkBudgetForTest(30*time.Second), api.RelayView{}, row.InstanceID)
				case "get":
					// b.svg: incidental API work borrows after the observer replaced the pool.
					_, err = api.Get(f.s.WithImmediateWorkBudgetForTest(30*time.Second), api.RelayView{}, row.InstanceID)
				case "list":
					// b.svg: incidental API work borrows after the observer replaced the pool.
					_, err = api.List(f.s.WithImmediateWorkBudgetForTest(30*time.Second), api.RelayView{}, api.ListParams{})
				case "find-missing":
					// b.svg: incidental API work borrows after the observer replaced the pool.
					_, err = api.FindMissing(context.Background(), f.s.WithImmediateWorkBudgetForTest(30*time.Second), nil, nil, time.Minute, time.Second, time.Now, nil)
				}
				done <- err
			}()
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("native proof COMMIT not reached")
			}
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("response queued behind held native COMMIT")
			}
			// Inspect with an independent handle while the original remains held.
			observer, err := store.Open(f.path)
			if err != nil {
				t.Fatal(err)
			}
			defer observer.Close()
			l, err := observer.ReadInputLaunch(context.Background(), f.l.Identity.Token)
			if err != nil {
				t.Fatal(err)
			}
			a, err := observer.ReadInputAttempt(context.Background(), *l, f.a.RequestID)
			if err != nil || a == nil || a.Phase != "submitted" || a.Proof == nil || !bytes.Equal(a.Proof.Raw, raw) {
				t.Fatalf("independent exact proof=%+v err=%v", a, err)
			}
			unblock()
		})
	}
}
