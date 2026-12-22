package api_test

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/layout"
	"github.com/gabemahoney/agent-director/internal/resumedelegate"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/cwdfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/sqliteobserve"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
	"github.com/gabemahoney/agent-director/pkg/api/errnames"
	"github.com/google/uuid"
)

// The delivery guard is before binding/delegation, defaults and lifecycle work.
func TestDeliveryResumeBoundary(t *testing.T) {
	// Serial: delegateEnv captures scratch HOME and shared-trail observations.
	e := newDelegateEnv(t)
	e.covering(t)
	e.run(t, func(resumedelegate.Request) ([]byte, bool, error) {
		t.Fatal("unsupported delivery delegated")
		return nil, false, nil
	})
	storefix.SeedBusySendResult(t, e.dbPath, storefix.BusySendResultSeed{InstanceID: e.row.ID, Pair: busyPair("delivery-held"),
		Class: store.BusySendClassHeld, Reason: "turn_running", Wait: &store.BusySendWait{Reason: store.BusySendWaitTurnRunning, SinceMillis: e.clock.Now().UnixMilli()}})
	codex := e.row
	cursor := e.seedRow(t, resumableSpec{State: store.StateWorking, Opts: []apitest.SpawnOption{apitest.WithAgent("cursor"), apitest.WithExtraEnv(map[string]string{"HOME": "/bad"})}})
	checks := []func(){}
	for _, row := range []resumableRow{codex, cursor} {
		e.row = row
		check := e.untouched(t)
		checks = append(checks, func() { e.row = row; check() })
	}
	// This fault would win if a supplied delivery reached the binding read.
	bindingReads := 0
	stop, err := api.ObserveClientSQLiteForTest(e.c, func(d driver.Driver) driver.Driver {
		return sqliteobserve.Wrap(d, sqliteobserve.Hooks{Before: func(_ context.Context, q string) error {
			if strings.Contains(q, "LEFT JOIN busy_conversations") {
				bindingReads++
				return errors.New("delivery crossed binding boundary")
			}
			return nil
		}})
	})
	if err != nil {
		t.Fatal(err)
	}
	counts := storefix.ReadBusySendCounts(t, e.dbPath)
	for _, value := range []string{"", "later"} {
		_, err := e.c.Resume(api.ResumeParams{InstanceID: "missing-" + uuid.NewString()[:8], Delivery: ptr(value)})
		assertOneSentinel(t, err, api.ErrInvalidFlags)
	}
	for _, row := range []resumableRow{codex, cursor} {
		for _, value := range []string{"busy_send", "typed"} {
			_, err := e.c.Resume(api.ResumeParams{InstanceID: row.ID, Delivery: ptr(value), ConfirmedDelivery: ptr(false)})
			assertDeliveryUnsupported(t, err)
			apitest.AssertDescription(t, errText(err), apitest.DescResumeDeliveryUnsupported(), e.storeID, row.ID, row.Identity.Token)
		}
	}
	if err := stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if bindingReads != 0 || len(e.calls) != 0 {
		t.Errorf("binding reads=%d delegate calls=%d; want neither", bindingReads, len(e.calls))
	}
	for _, check := range checks {
		check()
	}
	if got := storefix.ReadBusySendCounts(t, e.dbPath); got != counts {
		t.Errorf("records after refusal = %+v; want %+v", got, counts)
	}
	// The store normalizes legacy NULL agents to the same empty string as an
	// explicit empty agent. The API must treat that representation as Claude.
	for _, agent := range []string{"claude", ""} {
		r := e.seedRow(t, resumableSpec{State: store.StateWorking, Opts: []apitest.SpawnOption{apitest.WithAgent(agent)}})
		_, missing := e.c.Resume(api.ResumeParams{InstanceID: r.ID, ConfirmedDelivery: ptr(false)})
		assertDeliveryMissing(t, missing, false)
		for _, value := range []string{"busy_send", "typed"} {
			_, err := e.c.Resume(api.ResumeParams{InstanceID: r.ID, Delivery: ptr(value)})
			assertOneSentinel(t, err, api.ErrSpawnNotResumable)
			apitest.AssertDescription(t, errText(err), apitest.DescResumeState(store.StateWorking), e.storeID, r.Identity.Token)
		}
	}
}

func TestResumeDelegationSelection(t *testing.T) {
	// Serial: effective HOME and trail observations.
	e := newDelegateEnv(t)
	probe := e.probeScript(acceptsAdoption)
	old := e.ready(t, "zzz-99", 1, []string{"claude", "codex"}, "", true, probe)
	want := e.ready(t, "aaa-1", 3, []string{"claude", "codex"}, "", true, probe)
	e.ready(t, "newer-uncovered", 4, []string{"claude"}, "", true, probe)
	e.ready(t, "incompatible", 5, []string{"claude", "codex"}, strings.Repeat("f", 64), true, probe)
	e.ready(t, "unfinished", 6, []string{"claude", "codex"}, "", false, probe)
	if err := os.MkdirAll(filepath.Join(e.root, layout.VersionsDir, ".staging-in-progress"), 0700); err != nil {
		t.Fatal(err)
	}
	// Reverse both lexical and timestamp order. Neither denotes newest installed.
	for path, stamp := range map[string]int64{old: 2000000000, want: 1000000000} {
		if err := os.Chtimes(filepath.Dir(path), time.Unix(stamp, 0), time.Unix(stamp, 0)); err != nil {
			t.Fatal(err)
		}
	}
	e.run(t, func(resumedelegate.Request) ([]byte, bool, error) { return delegateResult(e.row.ID), true, nil })
	for _, selected := range []string{"", "zzz-99", "absent-version", "aaa-1", "zzz-99"} {
		t.Run("current-"+selected, func(t *testing.T) {
			e.current(t, selected)
			check := e.untouched(t)
			prior := len(e.calls)
			res, err := e.c.Resume(api.ResumeParams{InstanceID: e.row.ID})
			if err != nil || res.InstanceID != e.row.ID || len(e.calls) != prior+1 || e.paths[len(e.paths)-1] != want {
				t.Fatalf("resume = %+v, %v; paths %v; want %s once", res, err, e.paths, want)
			}
			e.assertProbes(t)
			check()
		})
	}
	// The last current link points to old. Probe exactly the same immutable
	// winner and require its observation before entering the real-call seam.
	p := e.adoption(t)
	e.run(t, func(resumedelegate.Request) ([]byte, bool, error) {
		e.assertProbes(t, want)
		return delegateResult(p.InstanceID), true, nil
	})
	check := e.untouched(t, tmux.CallLookup)
	prior := len(e.paths)
	if _, err := e.c.Resume(p); err != nil || !reflect.DeepEqual(e.paths[prior:], []string{want}) {
		t.Fatalf("delegated adoption: %v, paths %v", err, e.paths[prior:])
	}
	e.assertProbes(t, want)
	check()
}

func TestResumeDelegationWholeCall(t *testing.T) {
	// Serial: captures HOME and caller environment, reads the shared trail.
	for _, state := range []string{store.StateEnded, store.StatePending, store.StateWorking} {
		for _, defaults := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/defaults-%t", state, defaults), func(t *testing.T) {
				e := newDelegateEnv(t)
				// This row cannot be resumed locally: no session, missing cwd and
				// transcript; defaults and trust work must also stay in the recipient.
				id := uuid.NewString()
				_, err := apitest.SeedSpawn(e.dbPath, id, state, filepath.Join(t.TempDir(), "gone"), "off", "", false,
					apitest.WithAgent("codex"), apitest.WithJsonlPath("/missing-transcript"))
				if err != nil {
					t.Fatal(err)
				}
				e.row.ID = id
				seedBusyCoveredConversation(t, e.dbPath, id) // uncovered Launch, covered conversation
				wantPath := e.ready(t, "old", 1, []string{"codex"}, "", true, e.probeScript("exit 91"))
				p := api.ResumeParams{InstanceID: id}
				// Exercise implicit zero, explicit empty and self on the existing
				// whole-call cases. A pre-Resume From receiver knows no selector.
				switch state {
				case store.StatePending:
					p.ResumeFrom = ""
					p.Allow = []string{}
				case store.StateWorking:
					p.ResumeFrom = id
					p.Allow = []string{"Read(/notes/team space/**)", "", "Read(/notes/team space/**)", " Read(./雪) "}
				}
				if defaults {
					p.SendMode, p.ConfirmedDelivery, p.ConfirmFromTranscripts = ptr("steer_turn"), ptr(false), ptr(false)
				}
				t.Setenv("AGENT_DIRECTOR_INSTANCE_ID", "parent-"+uuid.NewString())
				wantParent := os.Getenv("AGENT_DIRECTOR_INSTANCE_ID")
				e.run(t, func(req resumedelegate.Request) ([]byte, bool, error) {
					// Inspect the wire independently of ResumeParams' marshal tags.
					var fields map[string]json.RawMessage
					if err := json.Unmarshal(req.Params, &fields); err != nil {
						t.Fatal(err)
					}
					raw, present := fields["allow"]
					if len(p.Allow) == 0 {
						if present {
							t.Fatalf("empty allow key sent to older recipient: %s", raw)
						}
					} else {
						var got []string
						if err := json.Unmarshal(raw, &got); err != nil || !reflect.DeepEqual(got, p.Allow) {
							t.Fatalf("delegated allow %s, %v; want %q", raw, err, p.Allow)
						}
					}
					// The pre-field recipient supports the original complete params.
					var older struct {
						InstanceID             string  `json:"instance_id"`
						SendMode               *string `json:"send_mode"`
						ConfirmedDelivery      *bool   `json:"confirmed_delivery"`
						ConfirmFromTranscripts *bool   `json:"confirm_from_transcripts"`
					}
					decodeErr := resumedelegate.DecodeParams(req.Params, &older)
					if len(p.Allow) == 0 {
						if decodeErr != nil || older.InstanceID != id {
							t.Fatalf("older recipient: %+v, %v", older, decodeErr)
						}
					} else if decodeErr == nil || !strings.Contains(decodeErr.Error(), `unknown field "allow"`) {
						t.Fatalf("older recipient silently lost allow: %v", decodeErr)
					}
					// Independent format-1 layout immediately before Resume From.
					legacy := struct {
						ID                     string   `json:"instance_id"`
						Allow                  []string `json:"allow,omitempty"`
						Delivery               *string  `json:"delivery,omitempty"`
						SendMode               *string  `json:"send_mode,omitempty"`
						ConfirmedDelivery      *bool    `json:"confirmed_delivery,omitempty"`
						ConfirmFromTranscripts *bool    `json:"confirm_from_transcripts,omitempty"`
					}{id, p.Allow, nil, p.SendMode, p.ConfirmedDelivery, p.ConfirmFromTranscripts}
					wantParams := jsonOf(t, legacy)
					if string(req.Params) != wantParams || req.Home != e.home || req.StorePath != e.dbPath || req.StoreID != e.storeID ||
						req.ConfigPath != filepath.Join(filepath.Dir(e.dbPath), "config.toml") || req.DefaultConfig || req.TmuxCommand != "" ||
						req.Caller.ParentInstanceID != wantParent || req.Caller.PID != os.Getpid() || req.Caller.Process == "" {
						t.Errorf("wrong whole-call references: %+v, params %s; want %s", req, req.Params, wantParams)
					}
					return delegateResult(id), true, nil
				})
				before := resumeImage(t, e.dbPath)
				check := e.untouched(t)
				res, err := e.c.Resume(p)
				e.assertProbes(t)
				if err != nil || res.InstanceID != id || len(e.calls) != 1 || e.paths[0] != wantPath {
					t.Fatalf("resume = %+v, %v; calls %d paths %v", res, err, len(e.calls), e.paths)
				}
				assertResumeImage(t, e.dbPath, before)
				check()
			})
		}
	}
}

func TestResumeDelegationGates(t *testing.T) {
	// Serial: scratch HOME; shared trail observations.
	e := newDelegateEnv(t)
	e.covering(t)
	e.run(t, func(resumedelegate.Request) ([]byte, bool, error) {
		t.Fatal("unexpected delegation")
		return nil, false, nil
	})
	check := e.untouched(t)
	_, err := e.c.Resume(api.ResumeParams{InstanceID: "absent", SendMode: ptr("invalid")})
	assertOneName(t, err, "ErrInvalidFlags")
	_, err = e.c.Resume(api.ResumeParams{InstanceID: "absent"})
	assertOneName(t, err, "ErrSpawnNotFound")
	// Reader failure is never interpreted as an uncovered binding/local fallback.
	bindingErr := errors.New("binding read failed")
	stop, err := api.ObserveClientSQLiteForTest(e.c, func(d driver.Driver) driver.Driver {
		return sqliteobserve.Wrap(d, sqliteobserve.Hooks{Before: func(_ context.Context, q string) error {
			if strings.Contains(q, "LEFT JOIN busy_conversations") {
				return bindingErr
			}
			return nil
		}})
	})
	if err != nil {
		t.Fatal(err)
	}
	_, got := e.c.Resume(api.ResumeParams{InstanceID: e.row.ID})
	if err := stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(got, bindingErr) {
		t.Fatalf("binding failure = %v", got)
	}
	check()
	// A supported or uncovered provider keeps the local state gate.
	for _, agent := range []string{"claude", "codex"} {
		id, err := apitest.SeedSpawn(e.dbPath, "", store.StateWorking, t.TempDir(), "off", "", false, apitest.WithAgent(agent))
		if err != nil {
			t.Fatal(err)
		}
		_, err = e.c.Resume(api.ResumeParams{InstanceID: id, Delivery: ordinaryDelivery(agent)})
		assertOneName(t, err, "ErrSpawnNotResumable")
		apitest.AssertDescription(t, errText(err), apitest.DescResumeState(store.StateWorking), e.storeID, e.row.ID, e.row.Identity.Token)
		if api.ErrDetails(err) != nil {
			t.Fatalf("local gate = %v, %+v", err, api.ErrDetails(err))
		}
	}
}

func TestResumeDelegationDefaultConfigReferences(t *testing.T) {
	// Serial: the effective HOME is captured at Client construction.
	e := newDelegateEnv(t)
	e.covering(t)
	command := filepath.Join(t.TempDir(), "configured-tmux")
	c, err := api.New(api.Options{StorePath: e.dbPath, TmuxCommand: command, TmuxClient: e.rec})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	api.SetResumeDelegateRunnerForTest(c, func(_ context.Context, _ string, req resumedelegate.Request, _ time.Duration) ([]byte, bool, error) {
		if req.Home != e.home || req.ConfigPath != layout.Join(e.home, layout.ConfigFile) || req.DefaultConfig || req.TmuxCommand != command || req.StorePath != e.dbPath || req.StoreID != e.storeID {
			t.Fatalf("default configuration references: %+v", req)
		}
		return delegateResult(e.row.ID), true, nil
	})
	t.Setenv("HOME", t.TempDir())
	check := e.untouched(t)
	if res, err := c.Resume(api.ResumeParams{InstanceID: e.row.ID}); err != nil || res.InstanceID != e.row.ID {
		t.Fatalf("captured HOME: %+v / %v", res, err)
	}
	check()
}

// b.maz: New may succeed with absolute paths while HOME is already unusable;
// delegation must normalize that cached HOME error before discovery or launch.
func TestBmazResumeDelegationCachedNoHome(t *testing.T) {
	// Serial: it changes process HOME and cwd before constructing the Client.
	for _, home := range []string{"unset", "", "home-rel"} {
		t.Run(home, func(t *testing.T) {
			e := newDelegateEnv(t)
			e.covering(t)
			cfg := filepath.Join(t.TempDir(), "config.toml")
			writeConfig(t, cfg, "")
			cwd := cwdfix.Temp(t)
			writeConfig(t, filepath.Join(cwd, "home-rel", ".config", "agent-director", "bait"), "unchanged")
			before := readReuseRowState(t, e.dbPath, e.row.ID)
			facts := busyFacts(t, e.dbPath, e.row.ID)
			cwdBefore, homeBefore := snapTree(t, cwd), snapTree(t, e.home)
			bmazResumeBadHome(t, home)
			c, err := api.New(api.Options{ConfigPath: cfg, StorePath: e.dbPath, TmuxClient: e.rec})
			if err != nil {
				t.Fatalf("absolute-path New with unusable HOME: %v", err)
			}
			t.Cleanup(func() { _ = c.Close() })
			api.SetResumeDelegateRunnerForTest(c, func(context.Context, string, resumedelegate.Request, time.Duration) ([]byte, bool, error) {
				t.Fatal("cached HOME refusal started a delegate")
				return nil, false, nil
			})
			_, err = c.Resume(api.ResumeParams{InstanceID: e.row.ID})
			assertRequiredHomeRefusal(t, err)
			e.assertDescription(t, err, apitest.DescResumeDelegationHome(), e.home, cfg)
			assertNoTmuxCalls(t, e.rec)
			if !reflect.DeepEqual(readReuseRowState(t, e.dbPath, e.row.ID), before) || !reflect.DeepEqual(busyFacts(t, e.dbPath, e.row.ID), facts) {
				t.Error("cached HOME refusal changed the row/history or busy-send facts")
			}
			if !reflect.DeepEqual(snapTree(t, cwd), cwdBefore) || !reflect.DeepEqual(snapTree(t, e.home), homeBefore) {
				t.Error("cached HOME refusal changed cwd/bait or the retained runtime tree")
			}
		})
	}
}

func TestResumeDelegationDiscoveryFailure(t *testing.T) {
	// Serial: effective HOME and trail observations.
	for _, kind := range []string{"missing", "empty", "root-is-file", "malformed-ready"} {
		t.Run(kind, func(t *testing.T) {
			e := newDelegateEnv(t)
			switch kind {
			case "empty":
				if err := os.MkdirAll(e.root, 0700); err != nil {
					t.Fatal(err)
				}
			case "root-is-file":
				if err := os.MkdirAll(filepath.Dir(e.root), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(e.root, []byte("not a directory"), 0600); err != nil {
					t.Fatal(err)
				}
			case "malformed-ready":
				path := e.covering(t)
				if err := os.WriteFile(filepath.Join(filepath.Dir(path), layout.VersionRecord), []byte("{"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			e.run(t, func(resumedelegate.Request) ([]byte, bool, error) {
				t.Fatal("unexpected delegate")
				return nil, false, nil
			})
			check := e.untouched(t)
			_, err := e.c.Resume(api.ResumeParams{InstanceID: e.row.ID})
			if kind == "missing" || kind == "empty" {
				assertOneName(t, err, "ErrSpawnNotResumable")
				want := api.NotResumableDetails{Cause: "covering_version_unavailable", Provider: "codex"}
				if !reflect.DeepEqual(api.ErrDetails(err), want) {
					t.Fatalf("details %+v, want %+v", api.ErrDetails(err), want)
				}
			} else {
				assertOneName(t, err, "ErrInternal")
				e.assertDescription(t, err, apitest.DescResumeDelegationDiscovery())
				if api.ErrDetails(err) != nil {
					t.Fatalf("diagnostic %v / %+v", err, api.ErrDetails(err))
				}
			}
			check()
		})
	}
}

func TestResumeDelegationOutcomes(t *testing.T) {
	// Serial: effective HOME and trail observations.
	for _, tc := range []struct {
		name, reply string
		started     bool
		runErr      error
		want        string
	}{
		{"success", `{"response_format":1,"result":{"instance_id":"remote","pre_trust":"skipped","future":false,"nullable":null,"large":9007199254740993}}`, true, nil, "success"},
		{"valid-despite-exit", `{"response_format":1,"result":{"instance_id":"remote","pre_trust":"skipped"}}`, true, errors.New("exit 1"), "success"},
		{"exec", "", false, os.ErrPermission, "not-started"},
		{"lost", "", true, errors.New("lost pipe"), "unknown"},
		{"truncated", `{"response_format":1,"result":`, true, nil, "unknown"},
		{"malformed", `not JSON`, true, nil, "unknown"},
		{"format", `{"response_format":2,"result":{}}`, true, nil, "unknown"},
		{"terminated", "", true, errors.New("signal: killed"), "unknown"},
		{"deadline", "", true, context.DeadlineExceeded, "unknown"},
		{"bad-result", `{"response_format":1,"result":{"instance_id":false}}`, true, nil, "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newDelegateEnv(t)
			probe := e.probeScript(acceptsAdoption)
			e.ready(t, "fallback", 1, []string{"claude", "codex"}, "", true, probe)
			path := e.ready(t, "selected", 2, []string{"claude", "codex"}, "", true, probe)
			p := api.ResumeParams{InstanceID: e.row.ID}
			var allowed []tmux.Call
			var probes []string
			switch tc.name {
			case "success", "lost", "malformed", "deadline":
				p = e.adoption(t)
				allowed, probes = []tmux.Call{tmux.CallLookup}, []string{path}
			}
			idJSON, err := json.Marshal(e.row.ID)
			if err != nil {
				t.Fatal(err)
			}
			reply := strings.ReplaceAll(tc.reply, `"remote"`, string(idJSON))
			e.run(t, func(resumedelegate.Request) ([]byte, bool, error) { return []byte(reply), tc.started, tc.runErr })
			check := e.untouched(t, allowed...)
			res, err := e.c.Resume(p)
			e.assertProbes(t, probes...)
			if !reflect.DeepEqual(e.paths, []string{path}) {
				t.Fatalf("expected one dispatch to %s, got %v", path, e.paths)
			}
			switch tc.want {
			case "success":
				if err != nil || res.InstanceID != e.row.ID || res.PreTrust != "skipped" {
					t.Fatalf("result %+v / %v", res, err)
				}
				var wire resumedelegate.Response
				if err := json.Unmarshal([]byte(reply), &wire); err != nil {
					t.Fatal(err)
				}
				b, _ := json.Marshal(res)
				if string(b) != string(wire.Result) {
					t.Fatalf("result lost fields: %s, want %s", b, wire.Result)
				}
			case "not-started":
				assertOneName(t, err, "ErrInternal")
				e.assertDescription(t, err, apitest.DescResumeNoDelegateStarted(), e.home, path)
			case "unknown":
				assertOneName(t, err, "ErrInternal")
				e.assertDescription(t, err, apitest.DescResumeOutcomeUnknown(), e.home, path, reply)
				if api.ErrDetails(err) != nil {
					t.Fatalf("unknown result %v / %+v", err, api.ErrDetails(err))
				}
			}
			check()
		})
	}
	for _, tc := range []struct {
		name, details string
		sentinel      error
	}{
		{"ErrSpawnNotResumable", `{"cause":"remote-refusal","extra":false,"large":9007199254740993}`, api.ErrSpawnNotResumable},
		{"ErrResumeFromMismatch", `{"resume_from":"source","differs":["agent","account_folder"],"future":false,"large":9007199254740993,"nullable":null}`, api.ErrResumeFromMismatch},
		{"ErrCantSend", `null`, api.ErrCantSend},
		{"ErrFutureResume", `{"future":null}`, nil},
		{"ErrInternal", "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newDelegateEnv(t)
			p := api.ResumeParams{InstanceID: e.row.ID}
			var allowed []tmux.Call
			var probes []string
			if tc.sentinel == api.ErrResumeFromMismatch {
				p = e.adoption(t)
				tc.details = strings.Replace(tc.details, `"source"`, jsonOf(t, p.ResumeFrom), 1)
				allowed = []tmux.Call{tmux.CallLookup}
				probes = []string{e.ready(t, "support", 1, []string{"codex"}, "", true, e.probeScript(acceptsAdoption))}
			} else {
				e.covering(t)
			}
			e.run(t, func(resumedelegate.Request) ([]byte, bool, error) {
				b, err := json.Marshal(resumedelegate.Response{ResponseFormat: 1, Error: &resumedelegate.Error{Name: tc.name, Description: "unchanged recipient advice", Details: json.RawMessage(tc.details)}})
				if err != nil {
					t.Fatal(err)
				}
				return b, true, errors.New("exit 1")
			})
			check := e.untouched(t, allowed...)
			_, err := e.c.Resume(p)
			e.assertProbes(t, probes...)
			name, _ := errnames.Classify(err)
			if err == nil || err.Error() != "unchanged recipient advice" || name != tc.name || tc.sentinel != nil && !errors.Is(err, tc.sentinel) {
				t.Fatalf("remote error %v / %s, want %s", err, name, tc.name)
			}
			details := api.ErrDetails(err)
			if tc.details == "" {
				if details != nil {
					t.Fatalf("invented details: %+v", details)
				}
			} else if b, _ := json.Marshal(details); string(b) != tc.details {
				t.Fatalf("details %s, want %s", b, tc.details)
			}
			if len(e.calls) != 1 {
				t.Fatalf("calls %d", len(e.calls))
			}
			check()
		})
	}
}

func TestResumeDelegationOriginalDeadlineAndCaller(t *testing.T) {
	// Serial: caller environment changes after capture are deliberate.
	e := newDelegateEnv(t)
	// seedBusyCoveredConversation leaves the Target's Launch uncovered, so it
	// records no home; adoption gives the Source this Target's named folder.
	e.row = e.seedResumable(t, store.StateEnded, apitest.WithNoPreTrust(), apitest.WithNoPID(), withNamedFolder(t.TempDir()))
	seedBusyCoveredConversation(t, e.dbPath, e.row.ID)
	p := e.adoption(t)
	p.Allow, p.Delivery = []string{"Read(./雪)", "Read(/team space/**)"}, ptr("busy_send")
	p.SendMode, p.ConfirmedDelivery, p.ConfirmFromTranscripts = ptr("wait_turn"), ptr(false), ptr(false)
	path := e.ready(t, "support", 1, []string{"claude", "codex"}, "", true, e.probeScript(acceptsAdoption))
	t.Setenv("AGENT_DIRECTOR_INSTANCE_ID", "original-parent")
	who := ptCaller()
	deadline := time.Now().Add(5 * time.Second)
	resume := api.CapturedResumeDelegateForTest(e.c, deadline)
	t.Setenv("AGENT_DIRECTOR_INSTANCE_ID", "changed-parent")
	e.run(t, func(req resumedelegate.Request) ([]byte, bool, error) {
		e.assertProbes(t, path)
		want := fmt.Sprintf(`{"instance_id":%q,"resume_from":%q,"allow":["Read(./雪)","Read(/team space/**)"],"delivery":"busy_send","send_mode":"wait_turn","confirmed_delivery":false,"confirm_from_transcripts":false}`, p.InstanceID, p.ResumeFrom)
		if string(req.Params) != want || req.RequestFormat != 1 || req.ResponseFormat != 1 ||
			req.Home != e.home || req.StoreID != e.storeID || req.StorePath != e.dbPath ||
			req.ConfigPath != filepath.Join(filepath.Dir(e.dbPath), "config.toml") || req.DefaultConfig || req.TmuxCommand != "" ||
			!req.Deadline.Equal(deadline) || req.Caller.ParentInstanceID != "original-parent" ||
			req.Caller.PID != os.Getpid() || req.Caller.Process != who["caller_process"] ||
			req.Caller.Hostname != who["caller_hostname"] || req.Caller.User != who["caller_user"] {
			t.Fatalf("changed call at dispatch: %+v, params %s, want %s", req, req.Params, want)
		}
		return nil, true, context.DeadlineExceeded
	})
	check := e.untouched(t)
	_, err := resume(p, "claude")
	assertOneName(t, err, "ErrInternal")
	e.assertDescription(t, err, apitest.DescResumeOutcomeUnknown(), e.home, path, "original-parent", "changed-parent")
	if len(e.calls) != 1 {
		t.Fatalf("calls %d", len(e.calls))
	}
	// No production timeout is slept out: inject an already-spent allowance.
	expired := api.CapturedResumeDelegateForTest(e.c, time.Now().Add(-time.Second))
	_, err = expired(p, "claude")
	e.assertProbes(t, path)
	e.assertDescription(t, err, apitest.DescResumeNoDelegateStarted(), e.home, path, "original-parent", "changed-parent")
	if !errors.Is(err, context.DeadlineExceeded) || len(e.calls) != 1 {
		t.Fatalf("expired call restarted: %v; calls %d", err, len(e.calls))
	}
	check()
}
