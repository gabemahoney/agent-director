package spawn

import (
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"reflect"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/inputdelivery"
	"github.com/gabemahoney/agent-director/internal/testsupport/codexfix"
)

// b.xdb: the actual call-owned helper uses only the documented exchange;
// provider errors/config failures cannot masquerade as a clear goal.
func TestCodexGoalRPC(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, mode, status string
		allowed            bool
	}{
		{"no goal", "result", "none", true},
		{"active", "result", "active", true},
		{"budget limited", "result", "budgetLimited", true},
		{"complete", "result", "complete", true},
		{"paused", "result", "paused", false},
		{"blocked", "result", "blocked", false},
		{"usage limited", "result", "usageLimited", false},
		{"unknown status", "result", "future", false},
		{"error", "error", "none", false},
		{"thread not found", "thread-not-found", "none", false},
		{"managed goals disabled", "managed-disabled", "none", false},
		{"clear sounding RPC error", "clear-error", "none", false},
		{"RPC error without message", "message-free-error", "none", false},
		{"malformed", "malformed", "none", false},
		{"duplicate member", "duplicate", "none", false},
		{"wrong id", "wrong-id", "none", false},
		{"wrong thread", "wrong-thread", "none", false},
		{"missing goal", "missing-goal", "none", false},
		{"null result", "null-result", "none", false},
		{"invalid status type", "invalid-status", "none", false},
		{"unexpected request", "server-request", "none", false},
		{"bad initialization", "bad-initialize", "none", false},
		{"hang past exchange budget", "hang", "none", false},
		{"early exit", "exit", "none", false},
		{"config load failure", "config-error", "none", false},
		{"clean exit budget", "exit-hang", "none", false},
		{"stdout bound", "stdout-limit", "none", false},
		{"stderr bound", "stderr-limit", "none", false},
		{"additive fields and notification", "additive", "none", true},
		// b.xdb/R2-3: an accepted null remains provisional until stdout ends.
		{"trailing contradictory response", "trailing-duplicate", "none", false},
		{"trailing unexpected response", "trailing-unexpected-id", "none", false},
		{"trailing partial frame", "trailing-partial", "none", false},
		{"trailing malformed frame", "trailing-malformed", "none", false},
		{"trailing valid notification", "trailing-notification", "none", true},
		{"exited wrapper with redirected child", "redirected-child", "none", true},
		{"exited wrapper with inherited pipe", "inherited-child", "none", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := codexfix.NewGoalProgram(t, tc.mode, tc.status)
			root := t.TempDir()
			paneArgs := []string{"--disable=goals", "--config", "features.goals=false"}
			before := slices.Clone(paneArgs)
			in := CodexGoalInput{Program: p.Path, Args: paneArgs, CWD: root, SessionID: codexTestSession, Environment: map[string]string{"HOME": root, "PATH": "/usr/bin:/bin", "BASH_ENV": ""}}
			started := time.Now()
			got := CheckCodexResumeGoal(nil, in)
			elapsed := time.Since(started)
			wantReason := "resume_goal"
			if tc.allowed {
				wantReason = ""
			}
			if got.Fatal != nil || got.Reason != wantReason || !slices.Equal(paneArgs, before) {
				t.Fatalf("goal outcome differs (reason=%q cause=%q fatal_type=%T argv_unchanged=%t)", got.Reason, got.Cause, got.Fatal, slices.Equal(paneArgs, before))
			}
			if (tc.mode == "error" || tc.mode == "thread-not-found" || tc.mode == "managed-disabled" || tc.mode == "clear-error" || tc.mode == "message-free-error") && got.Cause != "rpc_get" {
				t.Fatal("RPC error did not retain the generic lookup exclusion")
			}
			if tc.mode == "hang" && elapsed < CodexGoalExchangeTimeout-time.Second {
				t.Fatalf("exchange ended before its budget: %v", elapsed)
			}
			if tc.mode == "exit-hang" && elapsed < CodexGoalExitTimeout-time.Second {
				t.Fatalf("clean-exit wait ended early: %v", elapsed)
			}
			if elapsed > CodexGoalTimeout+3*time.Second {
				t.Fatalf("helper exceeded total call budget: %v", elapsed)
			}
			observations := p.Observations(t)
			start := observations[0]
			if !slices.Equal(start.Args, []string{"--strict-config", "--config", "features.goals=false", "--enable", "goals", "app-server"}) || start.CWD != root {
				t.Fatal("helper argv/cwd differs (values withheld)")
			}
			// No post-return wait: every process in this helper's group must
			// already be gone, including inherited-pipe and wrapper children.
			if err := syscall.Kill(-start.PID, 0); !errors.Is(err, syscall.ESRCH) {
				t.Fatalf("helper group still exists at return: %v", err)
			}
			if tc.mode != "config-error" && tc.mode != "bad-initialize" {
				assertCodexGoalExchange(t, observations, codexTestSession)
			}
		})
	}
}

func assertCodexGoalExchange(t *testing.T, observations []codexfix.GoalObservation, thread string) {
	t.Helper()
	var requests []*codexfix.GoalRequest
	for _, item := range observations {
		if item.Request != nil {
			requests = append(requests, item.Request)
		}
	}
	wantMethods := []string{"initialize", "initialized", "thread/goal/get"}
	if len(requests) != len(wantMethods) {
		t.Fatalf("request count=%d; want exactly %v", len(requests), wantMethods)
	}
	wantIDs := []int{1, 0, 2}
	wantParams := []map[string]any{{"clientInfo": map[string]any{"name": "agent_director", "version": "1"}}, {}, {"threadId": thread}}
	for index, request := range requests {
		var params map[string]any
		if err := json.Unmarshal(request.Params, &params); err != nil {
			t.Fatal(err)
		}
		id := 0
		if request.ID != nil {
			id = *request.ID
		}
		if request.Method != wantMethods[index] || id != wantIDs[index] || !reflect.DeepEqual(params, wantParams[index]) {
			t.Fatalf("request %d differs (values withheld)", index)
		}
		if index == 1 && request.ID != nil {
			t.Fatal("initialized must be a notification")
		}
	}
}

// b.xdb: the outer invocation reserves exchange, clean-exit and forced reap.
func TestCodexGoalBudgetCoversCleanup(t *testing.T) {
	t.Parallel()
	if CodexGoalExchangeTimeout+CodexGoalExitTimeout+inputdelivery.ProbeCleanupTimeout > CodexGoalTimeout {
		t.Fatal("total goal budget does not cover exchange, clean exit and forced cleanup")
	}
}

// b.xdb/B4: an unverified helper cleanup must discard even a private error.
// The runner seam starts no process; cancellation still joins the dialogue.
func TestCodexGoalCleanupRefusal(t *testing.T) {
	t.Parallel()
	calls := 0
	got := runCodexGoalWithRunner("/synthetic-private-provider", nil, t.TempDir(), map[string]string{"SELECTED_ACCOUNT": "synthetic-private-account"}, codexTestSession, func(command *exec.Cmd) (error, error) {
		calls++
		if stdin, ok := command.Stdin.(io.Closer); ok {
			if err := stdin.Close(); err != nil {
				t.Errorf("close synthetic helper stdin failed (%T)", err)
			}
		}
		return errors.New("synthetic-private-run-error"), errors.New("synthetic-private-cleanup-error")
	})
	var cleanup *CodexGoalCleanupError
	if calls != 1 || !errors.As(got.Fatal, &cleanup) || got.Reason != "" || got.Cause != "" || got.Fatal.Error() != "Codex goal helper cleanup could not be verified; nothing was launched" {
		t.Fatalf("cleanup refusal differs (calls=%d fatal_type=%T; values withheld)", calls, got.Fatal)
	}
}
