//go:build linux

package main_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/gabemahoney/agent-director/internal/spawn"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// b.ar9: the two SessionStart entries may run in either order. Only the async
// entry hands over Held work, including when G5 prevents a settings watch.
func TestHookCLIStartupRewake(t *testing.T) {
	for _, source := range []string{"startup", "resume"} {
		for _, path := range []string{"safe", "pipe", "newline", "HOME-edge-whitespace"} {
			for _, order := range []string{"async-first", "sync-first"} {
				t.Run(source+"/"+path+"/"+order, func(t *testing.T) {
					f := newStartupRewakeCLI(t, source, path)
					const first = "one \"quoted\" \\ </system-reminder>\tü 漢字 🙂\nline two"
					f.admit(t, first, "m1")
					f.admit(t, "two, unconfirmed", "")
					f.held(t, 2)
					payload := f.payload(t, "SessionStart", source)
					syncStart := func() {
						want := ""
						if path == "pipe" || path == "newline" {
							b, err := json.Marshal(map[string]any{"hookSpecificOutput": map[string]any{
								"hookEventName": "SessionStart", "watchPaths": []string{f.wake}}})
							if err != nil {
								t.Fatal(err)
							}
							want = string(b) + "\n"
						}
						f.run(t, payload, false, 0, want, "")
					}
					if order == "sync-first" {
						syncStart()
						f.held(t, 2)
					}
					before := f.h.row(t, f.id)
					want := "[agent-director: message 1 of 2]\n" + first + "\n\n[agent-director: message 2 of 2]\ntwo, unconfirmed"
					f.run(t, payload, true, 2, "", want)
					after := f.h.row(t, f.id)
					if after.State != store.StateWaiting || after.SessionID != f.session || after.RowVersion <= before.RowVersion {
						t.Errorf("SessionStart own write: state=%q session=%q version=%d; want waiting, %q and version > %d",
							after.State, after.SessionID, after.RowVersion, f.session, before.RowVersion)
					}
					f.held(t, 0)
					f.results(t, []string{"sent_unconfirmed|1|wait_turn_raced|0|", "sent_unconfirmed|1|wait_turn_raced|0|"})
					resultBefore, err := f.st.ReadBusySendResult(startupRewakeCaller, "m1")
					if err != nil || resultBefore.Result == nil {
						t.Fatalf("ReadBusySendResult = %+v, %v", resultBefore, err)
					}
					if order == "async-first" {
						syncStart()
					}
					// A repeated startup claim and a competing FileChanged cannot reissue.
					f.run(t, payload, true, 0, "", "")
					f.run(t, f.payload(t, "FileChanged", ""), false, 0, "", "")
					f.oneHandover(t)
					f.held(t, 0)
					resultAfter, err := f.st.ReadBusySendResult(startupRewakeCaller, "m1")
					if err != nil || !reflect.DeepEqual(resultAfter, resultBefore) {
						t.Errorf("later callbacks changed Result: before=%+v after=%+v err=%v", resultBefore, resultAfter, err)
					}
					// Later sends remain in accepted order behind the unsighted input.
					f.admit(t, "tail one", "m3")
					f.admit(t, "tail two", "m4")
					f.run(t, payload, true, 0, "", "")
					f.run(t, f.payload(t, "FileChanged", ""), false, 0, "", "")
					f.held(t, 2)
					facts, err := apitest.ReadBusySendFacts(stateDB(f.h.home), f.id)
					if err != nil || len(facts.Messages) != 4 {
						t.Fatalf("Messages = %+v, %v; want four", facts.Messages, err)
					}
					for i, text := range []string{"tail one", "tail two"} {
						m := facts.Messages[i+2]
						if m.Seq != int64(i+3) || string(m.Text) != text || m.Place != "held" {
							t.Errorf("later Message = %+v; want seq=%d text=%q place=held", m, i+3, text)
						}
					}
					f.oneHandover(t)
				})
			}
		}
	}
}

// b.ar9: the internal flag grants no delivery on another event, provider or
// source. Empty startup is silent as well (including the G5 path).
func TestHookCLIStartupRewakeNoop(t *testing.T) {
	for _, tc := range []struct {
		name, event, source, agent string
		held                       bool
	}{
		{"empty", "SessionStart", "startup", "", false},
		{"clear", "SessionStart", "clear", "", true},
		{"compact", "SessionStart", "compact", "", true},
		{"missing-source", "SessionStart", "", "", true},
		{"FileChanged", "FileChanged", "startup", "", true},
		{"PostToolBatch", "PostToolBatch", "startup", "", true},
		{"Codex", "SessionStart", "startup", "codex", true},
		{"Cursor", "SessionStart", "startup", "cursor", true},
	} {
		for _, path := range []string{"safe", "pipe"} {
			t.Run(tc.name+"/"+path, func(t *testing.T) {
				f := newStartupRewakeCLI(t, "startup", path)
				if tc.held {
					f.admit(t, "must stay Held", "m1")
				}
				before, err := f.st.ReadBusySendResult(startupRewakeCaller, "m1")
				if err != nil {
					t.Fatal(err)
				}
				var args []string
				if tc.agent != "" {
					args = []string{"--agent", tc.agent}
				}
				f.run(t, f.payload(t, tc.event, tc.source), true, 0, "", "", args...)
				wantHeld := int64(0)
				if tc.held {
					wantHeld = 1
				}
				f.held(t, wantHeld)
				after, err := f.st.ReadBusySendResult(startupRewakeCaller, "m1")
				if err != nil || !reflect.DeepEqual(before, after) {
					t.Errorf("no-op changed Result: before=%+v after=%+v err=%v", before, after, err)
				}
				if got := issuedPromptTransports(t, stateDB(f.h.home), f.id); len(got) != 0 {
					t.Errorf("no-op issued prompts: %q", got)
				}
			})
		}
	}
}

const startupRewakeCaller = "9c8b7a60-5d4e-4321-9abc-0123456789ab"

type startupRewakeCLI struct {
	h                 gateHome
	st                *store.Store
	id, session, wake string
}

func newStartupRewakeCLI(t *testing.T, source, path string) startupRewakeCLI {
	t.Helper()
	h := newGateHome(t)
	suffix := map[string]string{"safe": "home", "pipe": "home|pipe", "newline": "home\nline", "HOME-edge-whitespace": " home "}[path]
	h.home = filepath.Join(h.home, suffix)
	if err := os.Mkdir(h.home, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", h.home)
	f := startupRewakeCLI{h: h, id: "startup-rewake", session: "12345678-1234-4321-9876-123456789abc"}
	state, session := store.StatePending, ""
	if source == "resume" {
		state, session = store.StateEnded, f.session
	}
	if _, err := apitest.SeedSpawn(stateDB(h.home), f.id, state, "", "off", session, true, withTestProcessPane(t)); err != nil {
		t.Fatal(err)
	}
	f.st = openDBForRead(t, h.home)
	row := h.row(t, f.id)
	if source == "resume" {
		// Real resume staging/publication, with the existing synthetic-exit fixture.
		token := "6eed0000000000a2"
		res, version, err := f.st.MoveToPendingWithLaunch(f.id, row.Snapshot, time.Now().UnixMilli(), token,
			apitest.TestSocket, "", store.LaunchOwner{}, store.BusySendResumeLaunch{Coverage: store.BusySendCovered},
			storefix.ExitEvidence(t, f.st, f.id))
		if err != nil || res != store.CondApplied {
			t.Fatalf("MoveToPendingWithLaunch = %v, %v", res, err)
		}
		if res, err := f.st.RecordLaunchIdentity(f.id, version, token, row.Identity); err != nil || res != store.CondApplied {
			t.Fatalf("RecordLaunchIdentity = %v, %v", res, err)
		}
		row = h.row(t, f.id)
	}
	var err error
	f.wake, err = spawn.PrepareBusySendWake(f.st.StoreID(), row.Identity.Token)
	if err != nil {
		t.Fatal(err)
	}
	if err := apitest.SeedBusySendRoute(stateDB(h.home), f.id, string(store.BusySendRouteClaudeHooks), f.wake); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f startupRewakeCLI) payload(t *testing.T, event, source string) string {
	t.Helper()
	b, err := json.Marshal(map[string]string{"hook_event_name": event, "source": source, "session_id": f.session,
		"transcript_path": "/x/" + f.session + ".jsonl", "cwd": "/x", "file_path": f.wake, "event": "change"})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func (f startupRewakeCLI) admit(t *testing.T, text, request string) {
	t.Helper()
	confirmed := request != ""
	req := store.BusySendAdmissionRequest{InstanceID: f.id, Text: []byte(text), Confirmed: &confirmed}
	if confirmed {
		req.CallerUUID, req.DeliveryRequestID = startupRewakeCaller, request
	}
	if _, err := f.st.AdmitBusySend(req); err != nil {
		t.Fatal(err)
	}
}

func (f startupRewakeCLI) held(t *testing.T, want int64) {
	t.Helper()
	o, err := f.st.ReadBusySendObservation(f.id, store.DefaultLockWait)
	if err != nil || o == nil || o.HeldCount != want {
		t.Errorf("busy-send observation = %+v, %v; want HeldCount=%d", o, err, want)
	}
}

func (f startupRewakeCLI) results(t *testing.T, want []string) {
	t.Helper()
	got := queryStrings(t, stateDB(f.h.home), `SELECT result_class || '|' || result_final || '|' || COALESCE(result_reason, '') || '|' || forced || '|' || COALESCE(evidence_kind, '')
	    FROM busy_send_messages WHERE instance_id = ? ORDER BY accepted_seq`, f.id)
	if !slices.Equal(got, want) {
		t.Errorf("Results = %q; want %q", got, want)
	}
}

func (f startupRewakeCLI) oneHandover(t *testing.T) {
	t.Helper()
	if got := queryStrings(t, stateDB(f.h.home), `SELECT CAST(COUNT(*) AS TEXT) FROM busy_send_handovers WHERE instance_id = ?`, f.id); !slices.Equal(got, []string{"1"}) {
		t.Errorf("hand-over count = %q; want [1]", got)
	}
	if got := issuedPromptTransports(t, stateDB(f.h.home), f.id); !slices.Equal(got, []string{"written"}) {
		t.Errorf("issued prompts = %q; want exactly [written]", got)
	}
}

// Use a real inherited stderr pipe, as Claude does, so deadline/SIGPIPE setup
// and the absence of diagnostic output are exercised through the real CLI.
func (f startupRewakeCLI) run(t *testing.T, payload string, async bool, code int, wantOut, wantErr string, extra ...string) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	fd := w.Fd()
	ctx, cancel := context.WithTimeout(context.Background(), gateHookDeadline)
	defer cancel()
	args := append([]string{}, extra...)
	if async {
		args = append(args, "--claude-startup-rewake")
	}
	cmd := f.h.hookCmd(ctx, t, f.id, "", payload, args...)
	var stdout strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, w
	err = cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("hook exceeded %s", gateHookDeadline)
	}
	flags, flagsErr := unix.FcntlInt(fd, unix.F_GETFL, 0)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	stderr, readErr := io.ReadAll(r)
	exitCode := 0
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			t.Fatal(err)
		}
		exitCode = exit.ExitCode()
	}
	if exitCode != code || stdout.String() != wantOut || string(stderr) != wantErr || readErr != nil {
		t.Errorf("hook exit=%d stdout=%q stderr=%q read=%v; want exit=%d stdout=%q stderr=%q", exitCode, stdout.String(), stderr, readErr, code, wantOut, wantErr)
	}
	if code == 2 && (flagsErr != nil || flags&unix.O_NONBLOCK == 0) {
		t.Errorf("stderr flags = %#x, %v; want O_NONBLOCK for the prompt write deadline", flags, flagsErr)
	}
	assertNoTmuxCall(t, f.h.home)
}
