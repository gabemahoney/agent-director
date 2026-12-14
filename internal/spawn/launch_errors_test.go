package spawn

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/internal/inputdelivery"
	"github.com/gabemahoney/agent-director/internal/layout"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/cwdfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/google/uuid"
)

// b.maz: native preparation must survive the create outcome and error mapper.
func TestBmazNativeCreateNoHome(t *testing.T) {
	// Serial: newLaunchEnv and this table change process HOME and cwd.
	for _, home := range []string{"unset", "", "home-rel"} {
		t.Run(home, func(t *testing.T) {
			e := newLaunchEnv(t)
			cwd := cwdfix.Temp(t)
			if err := os.Mkdir(filepath.Join(cwd, "home-rel"), 0700); err != nil {
				t.Fatal(err)
			}
			id, token := uuid.NewString(), "fedcba9876543210"
			req := CreateRequest{Input: e.s, Agent: store.AgentClaude, OrdinaryInputSafe: true,
				ProgramVersion: &inputdelivery.ProgramVersion{Program: "/synthetic/claude", Output: "2.1.280 (Claude Code)"},
				Socket:         e.socket, Name: "cd-" + id, CWD: cwd, Command: []string{"/synthetic/claude"},
				Token: token, InstanceID: id, StoreID: e.s.StoreID()}
			if err := e.s.InsertPending(store.Spawn{InstanceID: id, Agent: req.Agent, CWD: cwd,
				TmuxSessionName: req.Name, RelayMode: "off", LaunchCoverage: store.BusySendNotCovered,
				Identity: store.LaunchIdentity{Token: token, Socket: e.socket}}); err != nil {
				t.Fatal(err)
			}
			beforeRow, beforeTree := e.row(id), runtimeHomeTree(t, cwd)
			t.Setenv("HOME", home)
			if home == "unset" {
				if err := os.Unsetenv("HOME"); err != nil {
					t.Fatal(err)
				}
			}
			out := CreateAndLabel(e.rec, req)
			if out.Kind != CreateFailed || !out.BeforeCreate {
				t.Errorf("native refusal outcome = %+v; want CreateFailed before create", out)
			}
			err := plainSpawnCreateError(out, req, 1000, false, req.Agent)
			if !errors.Is(err, layout.ErrNoHome) || errors.Is(err, tmux.ErrTmuxSessionCreate) {
				t.Errorf("native create error = %v; want layout.ErrNoHome without ErrTmuxSessionCreate", err)
			}
			if err == nil || !strings.HasSuffix(err.Error(), "; "+RowStaysPending) {
				t.Errorf("native refusal lost pending-row consequence: %v", err)
			}
			if calls := e.rec.SocketCalls(); len(calls) != 0 {
				t.Errorf("native refusal called tmux: %+v", calls)
			}
			if after := e.row(id); !reflect.DeepEqual(after, beforeRow) {
				t.Errorf("native refusal changed pending row: before=%+v after=%+v", beforeRow, after)
			}
			if launch, err := e.s.ReadInputLaunch(context.Background(), token); err != nil || launch != nil {
				t.Errorf("native refusal persisted input launch: %+v, %v", launch, err)
			}
			if after := runtimeHomeTree(t, cwd); !reflect.DeepEqual(after, beforeTree) {
				t.Errorf("native refusal changed cwd/bait: before=%v after=%v", beforeTree, after)
			}
		})
	}
}

// TestLaunchTimeoutRetrySentence pins plain spawn's launch-timeout ending by
// minted (b.1qq): a caller-supplied id's names the opted-in retry, a minted id's does not.
func TestLaunchTimeoutRetrySentence(t *testing.T) {
	const rule = "; the session may have been created; the row stays pending; do not retry until get shows the row ended or missing"
	failures := []struct {
		name   string
		script tmuxfix.Script
	}{
		{"timeout", tmuxfix.Script{Failure: tmux.FailTimeout}},
		{"unrecognised reply", tmuxfix.Script{Failure: tmux.FailUnrecognized, FirstLine: "odd", ExitStatus: 1, HadStdout: true}},
	}
	ids := []struct {
		name   string
		minted bool
		ending string
	}{
		{"caller-supplied id", false, rule + "; then a retry with this id uses the reuse opt-in reuse_finished " +
			"(--reuse-finished on the CLI) and agent claude (--agent claude on the CLI) and delivery busy_send or typed in the Template or on the call, since a plain spawn of the id now collides"},
		{"minted id", true, rule},
	}
	for _, f := range failures {
		for _, id := range ids {
			t.Run(f.name+"/"+id.name, func(t *testing.T) {
				e := newLaunchEnv(t)
				e.minted = id.minted
				e.rec.Script(tmuxfix.AnySocket, f.script, tmux.CallCreate)

				_, _, err := e.launch()

				if !errors.Is(err, tmux.ErrTmuxUnresponsive) {
					t.Fatalf("Launch err = %v; want ErrTmuxUnresponsive", err)
				}
				const lead = "tmux: unresponsive: spawn of instance id-launch-1: tmux session creation failed: "
				if msg := err.Error(); !strings.HasPrefix(msg, lead) || !strings.HasSuffix(msg, id.ending) {
					t.Errorf("err = %q\nwant %q ... %q", msg, lead, id.ending)
				}
				if id.minted && strings.Contains(err.Error(), "reuse opt-in") {
					t.Errorf("err = %q; a minted id's retry mints a new one, so no reuse opt-in", err.Error())
				}
			})
		}
	}
}

// TestInstanceCreateFailedError pins plain spawn's vanished-holder text
// (b.1qq): CreateFailedError's, led by "instance <id>: " after the sentinel.
func TestInstanceCreateFailedError(t *testing.T) {
	ce := &tmux.CallError{Call: tmux.CallCreate, Failure: tmux.FailDuplicate}
	const tail = `tmux session "bot-1": tmux session creation failed: duplicate session; the new row was ended; RETRY`

	err := InstanceCreateFailedError(ce, "id-1", "bot-1", "the new row was ended; RETRY")

	if want := "tmux: new-session failed: instance id-1: " + tail; err.Error() != want {
		t.Errorf("InstanceCreateFailedError = %q\nwant %q", err.Error(), want)
	}
	if plain := CreateFailedError(ce, "bot-1", "the new row was ended; RETRY").Error(); plain != "tmux: new-session failed: "+tail {
		t.Errorf("CreateFailedError = %q\nwant the same tail %q with no instance lead", plain, tail)
	}
	for _, s := range catalogued {
		if errors.Is(err, s) != (s == tmux.ErrTmuxSessionCreate) {
			t.Errorf("errors.Is(err, %v) = %v; want only ErrTmuxSessionCreate", s, errors.Is(err, s))
		}
	}
}
