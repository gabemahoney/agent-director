package main_test

// kill through the built CLI (SR-6.1, SR-6.8). Its refusals, trail and the
// finished-row no-op are pkg/api's kill_*_test.go; pause's CLI surface is
// test/envelope-diff's pause rows.

import (
	"encoding/json"
	"reflect"
	"regexp"
	"slices"
	"testing"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/faketmuxfix"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// TestKillCLIHappyPath: the row's own labelled session is killed by pane id
// and session id on the row's socket, never by name; stdout is exactly
// {"kill_sent":true} and the row is unchanged.
func TestKillCLIHappyPath(t *testing.T) {
	home, id, socket := seedRowOnSocket(t, store.StateWaiting)
	sess := ownSession(t, home, id, "")
	faketmuxfix.Tables{}.Write(t, socket, fakeTable(sess))

	stdout, stderr, code := runSpawnCLI(t, home, buildFakeTmux(t), "kill", "--instance-id", id)

	if code != 0 || stderr != "" || stdout != "{\"kill_sent\":true}\n" {
		t.Fatalf("kill exit = %d, stdout = %q, stderr = %q; want 0, {\"kill_sent\":true} and empty", code, stdout, stderr)
	}
	invs := assertInvocationKinds(t, home, "list-sessions", "list-panes", "kill-pane", "kill-session")
	for i, want := range [][]string{
		{"-u", "-S", socket, "kill-pane", "-t", apitest.TestPaneID},
		{"-u", "-S", socket, "kill-session", "-t", sess.ID},
	} {
		if !slices.Equal(invs[2+i], want) {
			t.Errorf("kill invocation %d = %q; want %q", i, invs[2+i], want)
		}
	}
	for _, argv := range invs {
		if slices.Contains(argv, sess.Name) {
			t.Errorf("invocation %q names the session %q; want ids only", argv, sess.Name)
		}
	}
	if left := (faketmuxfix.Tables{}).Read(t, socket).Sessions; len(left) != 0 {
		t.Errorf("sessions after kill = %+v; want none", left)
	}
	if st := rowColumns(t, home, id).State; st != store.StateWaiting {
		t.Errorf("row state after kill = %v; want %s unchanged", st, store.StateWaiting)
	}
}

// TestKillIncludeFinishedIsUnknownFlag: kill takes no finished-row opt-in
// (SR-6.8, b.vqr), so the former finished-row opt-in, in any form, is
// ErrInvalidFlags with no usage text, no tmux call and no ad.kill.called
// line, leaving a finished row and its own session as they were (ending it is
// agent-director-admin kill-finished's alone).
func TestKillIncludeFinishedIsUnknownFlag(t *testing.T) {
	usageRe := regexp.MustCompile(`(?i)usage|-instance-id`)
	for _, flag := range []string{"--include-finished", "--include-finished=false"} {
		t.Run(flag, func(t *testing.T) {
			home, id, socket := seedRowOnSocket(t, store.StateEnded)
			faketmuxfix.Tables{}.Write(t, socket, fakeTable(ownSession(t, home, id, "")))
			before := rowColumns(t, home, id)

			stdout, stderr, code := runSpawnCLI(t, home, buildFakeTmux(t), "kill", "--instance-id", id, flag)

			env := assertOnlyEnvelope(t, stdout, stderr, code, "ErrInvalidFlags")
			if usageRe.MatchString(env.ErrDescription) {
				t.Errorf("SR-6.8: kill %s prints usage text: %q", flag, env.ErrDescription)
			}
			assertKillCLIDidNotRun(t, home, id, socket, before)
		})
	}
}

// b.bza: kill -h returns manifest help without exposing operator actions or running kill.
func TestKillHelpDoesNotRun(t *testing.T) {
	home, id, socket := seedRowOnSocket(t, store.StateEnded)
	sessions := fakeTable(ownSession(t, home, id, ""))
	faketmuxfix.Tables{}.Write(t, socket, sessions)
	before := rowColumns(t, home, id)

	stdout, stderr, code := runSpawnCLI(t, home, buildFakeTmux(t), "kill", "--instance-id", id, "-h")

	assertVerbHelp(t, "kill", stdout, stderr, code)
	var help api.VerbHelp
	if err := json.Unmarshal([]byte(stdout), &help); err != nil {
		t.Fatal(err)
	}
	params := make(map[string]bool, len(help.Params))
	for _, p := range help.Params {
		params[p.Name] = p.Required
	}
	if help.Name != "kill" || len(help.Params) != 2 || !reflect.DeepEqual(params, map[string]bool{"instance_id": true, "if_row_version": false}) {
		t.Errorf("kill help = %+v; want instance_id and optional if_row_version (b.rho)", help)
	}
	if apitest.OperatorActionNames.MatchString(stdout) {
		t.Errorf("SR-6.8: kill help names an operator action: %s", stdout)
	}
	apitest.AssertAgentText(t, "kill help", stdout)
	assertKillCLIDidNotRun(t, home, id, socket, before)
	if after := (faketmuxfix.Tables{}).Read(t, socket).Sessions; !reflect.DeepEqual(after, sessions.Sessions) {
		t.Errorf("sessions after help = %+v; want unchanged %+v", after, sessions.Sessions)
	}
}

// assertKillCLIDidNotRun checks the shared refusal/help side-effect boundary.
func assertKillCLIDidNotRun(t *testing.T, home, id, socket string, before apitest.SpawnColumns) {
	t.Helper()
	assertInvocationKinds(t, home)
	if left := (faketmuxfix.Tables{}).Read(t, socket).Sessions; len(left) != 1 {
		t.Errorf("sessions after kill = %+v; want the row's own session untouched", left)
	}
	if after := rowColumns(t, home, id); !reflect.DeepEqual(after, before) {
		t.Errorf("row after kill = %+v; want unchanged %+v", after, before)
	}
	if kc := eventsOf(trailOrNil(t, home), "ad.kill.called"); len(kc) != 0 {
		t.Errorf("kill wrote ad.kill.called %v; want none (kill did not run)", kc)
	}
}

// b.rho: finished-row no-op remains conditional when the caller supplied a
// version. Omission and matching zero still succeed; stale zero must refuse.
func TestKillCLIRowVersion(t *testing.T) {
	for _, tc := range []struct {
		name    string
		version int64
		args    []string
		stale   bool
	}{
		{"omitted", 37, nil, false}, {"zero matches", 0, []string{"--if-row-version", "0"}, false},
		{"positive matches", 37, []string{"--if-row-version", "37"}, false}, {"zero stale", 37, []string{"--if-row-version", "0"}, true},
		{"positive stale", 38, []string{"--if-row-version", "37"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, id, _ := seedRowOnSocket(t, store.StateEnded, apitest.WithRowVersion(tc.version))
			before := rowColumns(t, home, id)
			stdout, stderr, code := runSpawnCLI(t, home, buildFakeTmux(t), append([]string{"kill", "--instance-id", id}, tc.args...)...)
			if tc.stale {
				assertOnlyEnvelope(t, stdout, stderr, code, "ErrRowChanged")
				var envelope struct {
					Details map[string]any `json:"err_details"`
				}
				if err := json.Unmarshal([]byte(stderr), &envelope); err != nil || !reflect.DeepEqual(envelope.Details, map[string]any{"row_version": float64(tc.version), "state": store.StateEnded}) {
					t.Errorf("details = %v, decode %v", envelope.Details, err)
				}
			} else if code != 0 || stderr != "" || stdout != "{\"kill_sent\":false}\n" {
				t.Fatalf("kill: exit %d stdout %q stderr %q", code, stdout, stderr)
			}
			assertInvocationKinds(t, home)
			if after := rowColumns(t, home, id); !reflect.DeepEqual(after, before) {
				t.Error("guarded finished-row kill changed the row")
			}
		})
	}
}
