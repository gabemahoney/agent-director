package api_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"testing"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/cursorfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/cwdfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
	"github.com/gabemahoney/agent-director/pkg/api/errnames"
	"github.com/google/uuid"
)

func bmazResumeBadHome(t *testing.T, home string) {
	t.Helper()
	t.Setenv("HOME", home)
	if home == "unset" {
		unsetenvIfSet(t, "HOME")
	}
}

// b.maz: both Template loads and each later HOME-dependent resume composer
// must return the public HOME refusal without changing the saved conversation.
func TestBmazResumeUnusableHome(t *testing.T) {
	// Serial: it changes process HOME and cwd.
	for _, path := range []string{"template-delivery", "template-switch-defaults", "claude-jsonl", "claude-wake", "claude-help", "codex-help", "codex-readiness", "cursor-gateway"} {
		for _, home := range []string{"unset", "", "home-rel"} {
			t.Run(path+"/"+home, func(t *testing.T) {
				if path == "cursor-gateway" && runtime.GOOS != "linux" {
					t.Skip("protected Cursor transcripts require Linux")
				}
				t.Setenv("HOME", t.TempDir())
				goodHome := os.Getenv("HOME")
				e := newResumeEnv(t)
				opts := []apitest.SpawnOption{apitest.WithNoPreTrust()}
				p := api.ResumeParams{Delivery: ptr("typed")}
				injectHelp := path == "claude-help" || path == "codex-help"
				switch path {
				case "template-delivery", "template-switch-defaults":
					opts = append(opts, apitest.WithTemplateName("home-contract"))
					if path == "template-delivery" {
						p.Delivery = nil
					} else {
						p.Delivery = ptr("busy_send")
					}
				case "claude-jsonl":
					opts = append(opts, apitest.WithJsonlPath(""))
				case "claude-wake":
					p.Delivery = ptr("busy_send")
				case "codex-help", "codex-readiness":
					opts = append(opts, codexRowOpts()...)
					p.Delivery = nil
				case "cursor-gateway":
					h := cursorfix.NewGatewayHistory(t, uuid.NewString(), resumableLife, "latest", "older")
					opts = append(opts, apitest.WithAgent("cursor"), apitest.WithJsonlPath(h.Latest))
					p.Delivery = nil
				}
				r := e.seedResumable(t, store.StateEnded, opts...)
				if path == "template-switch-defaults" {
					if err := apitest.SeedBusySendCoverage(e.dbPath, r.ID, store.BusySendNotCovered, store.BusySendNotCovered); err != nil {
						t.Fatal(err)
					}
				}
				// Missing Codex deliberately avoids an installed provider dependency;
				// even an unwatched Start needs a home-rooted readiness record.
				cfg := filepath.Join(t.TempDir(), "config.toml")
				writeConfig(t, cfg, fmt.Sprintf("[defaults]\ninject_help_hook = %t\n[launch]\ncodex_path = %q\n", injectHelp, filepath.Join(t.TempDir(), "missing-codex")))
				c, err := api.New(api.Options{ConfigPath: cfg, StorePath: e.dbPath, TmuxClient: e.rec, Logger: e.lg})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = c.Close() })
				api.SetClockForTest(c, e.clock.Now)
				api.SetProcCheckerForTest(c, e.pc)
				cwd := cwdfix.Temp(t)
				for _, base := range []string{cwd, filepath.Join(cwd, "home-rel")} {
					if _, err := apitest.SeedTemplate(filepath.Join(base, ".config", "agent-director", "templates"), "home-contract",
						apitest.TemplateBody(apitest.TemplateFields{Agent: "claude", Delivery: ptr("busy_send")})); err != nil {
						t.Fatal(err)
					}
				}
				before := readReuseRowState(t, e.dbPath, r.ID)
				facts := busyFacts(t, e.dbPath, r.ID)
				cwdBefore, homeBefore := snapTree(t, cwd), snapTree(t, goodHome)
				if path == "cursor-gateway" {
					// Let the protected transcript preflight pass first, then fail
					// the gateway's own required HOME path during composition.
					e.rec.AfterCall(tmux.CallLookup, func(tmuxfix.SocketCall, error) { bmazResumeBadHome(t, home) })
				} else {
					bmazResumeBadHome(t, home)
				}
				p.InstanceID = r.ID
				_, err = c.Resume(p)
				assertRequiredHomeRefusal(t, err)
				if got := readReuseRowState(t, e.dbPath, r.ID); !reflect.DeepEqual(got, before) {
					t.Errorf("HOME refusal changed row/history/permissions: got %+v; want %+v", got, before)
				}
				if got := busyFacts(t, e.dbPath, r.ID); !reflect.DeepEqual(got, facts) {
					t.Errorf("HOME refusal changed busy-send facts: got %+v; want %+v", got, facts)
				}
				if !reflect.DeepEqual(snapTree(t, cwd), cwdBefore) || !reflect.DeepEqual(snapTree(t, goodHome), homeBefore) {
					t.Error("HOME refusal changed cwd/bait or the original HOME tree")
				}
				if path == "template-delivery" || path == "template-switch-defaults" || path == "claude-jsonl" {
					assertNoTmuxCalls(t, e.rec)
				} else if len(e.rec.Calls()) != 0 || !slices.Equal(callKinds(e.rec), []tmux.Call{tmux.CallLookup}) {
					t.Errorf("composition refusal tmux calls = %+v / %+v; want only pre-launch lookup", e.rec.Calls(), e.rec.SocketCalls())
				}
			})
		}
	}
}

// b.maz: Cursor's protected-transcript refusal keeps its established name,
// even when HOME is the reason verification cannot run.
func TestBmazResumeCursorNoHomeKeepsJsonlMissing(t *testing.T) {
	// Serial: it changes process HOME and cwd.
	for _, home := range []string{"unset", "", "home-rel"} {
		t.Run(home, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			e := newResumeEnv(t)
			h := cursorfix.NewGatewayHistory(t, uuid.NewString(), resumableLife, "latest", "older")
			r := e.seedResumable(t, store.StateEnded, apitest.WithAgent("cursor"), apitest.WithJsonlPath(h.Latest))
			before := readReuseRowState(t, e.dbPath, r.ID)
			cwd := cwdfix.Temp(t)
			cwdBefore, homeBefore := snapTree(t, cwd), snapTree(t, os.Getenv("HOME"))
			goodHome := os.Getenv("HOME")
			bmazResumeBadHome(t, home)
			_, err := e.c.Resume(api.ResumeParams{InstanceID: r.ID})
			assertOneSentinel(t, err, api.ErrJsonlMissing)
			if name, _ := errnames.Classify(err); name != "ErrJsonlMissing" || api.ErrDetails(err) != nil {
				t.Errorf("Cursor refusal = %s / %+v; want ErrJsonlMissing without details", name, api.ErrDetails(err))
			}
			assertNoTmuxCalls(t, e.rec)
			if !reflect.DeepEqual(readReuseRowState(t, e.dbPath, r.ID), before) || !reflect.DeepEqual(snapTree(t, cwd), cwdBefore) || !reflect.DeepEqual(snapTree(t, goodHome), homeBefore) {
				t.Error("protected-transcript refusal changed the row/history or files")
			}
		})
	}
}

// A typed Source with no account selector resolves its default Account Folder
// under this process's HOME. With HOME unset, empty or relative, Client.Resume
// returns the public HOME refusal (ErrStoreOpen, reason no_home), never
// ErrResumeFromMismatch, and writes and launches nothing.
func TestResumeFromUnusableHome(t *testing.T) {
	// Serial: it changes process HOME.
	for _, home := range []string{"unset", "", "home-rel"} {
		t.Run(home, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			e := newResumeEnv(t)
			target := e.seedResumable(t, store.StateEnded, apitest.WithNoPreTrust())
			source := e.seedRow(t, resumableSpec{CWD: target.CWD, Opts: []apitest.SpawnOption{apitest.WithNoPreTrust()}})
			e.launchedHere(t, target.ID)
			if err := apitest.SeedBusySendCoverage(e.dbPath, source.ID, store.BusySendNotCovered, store.BusySendNotCovered); err != nil {
				t.Fatal(err)
			}
			before := resumeImage(t, e.dbPath)
			bmazResumeBadHome(t, home)
			_, err := e.c.Resume(api.ResumeParams{InstanceID: target.ID, ResumeFrom: source.ID, Delivery: ptr("busy_send")})
			assertRequiredHomeRefusal(t, err)
			if errors.Is(err, api.ErrResumeFromMismatch) {
				t.Errorf("HOME refusal also matches ErrResumeFromMismatch: %v", err)
			}
			assertResumeImage(t, e.dbPath, before)
			if len(e.rec.SocketCallsOf(tmux.CallCreate)) != 0 {
				t.Error("HOME refusal reached create")
			}
		})
	}
}
