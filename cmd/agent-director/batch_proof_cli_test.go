package main_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/hook"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/faketmuxfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// b.hb2: replay native Claude 2.1.335 allow/deny payloads through the real
// hook executable, then exercise plain input and proof projections over CLI/MCP.
// Captured in j20261211165633-91e2f7 (b.hb2 claude-batch-qualification);
// the fixture removes only the recorder's _recorded_at field.
func TestBatchProofCLIAndMCP(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: starts hook and MCP processes")
	}
	raw, err := os.ReadFile(filepath.Join("testdata", "batch-proof-claude-2.1.335.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixtures map[string][]json.RawMessage
	if err := json.Unmarshal(raw, &fixtures); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, decision string
		batch          bool
	}{
		{"allow", "allow", true},
		{"deny", "deny", true},
		{"post_tool_use_only", "allow", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			decision := tc.decision
			events := fixtures[decision]
			var first struct {
				SessionID string `json:"session_id"`
			}
			if len(events) < 2 {
				t.Fatal("missing native events")
			}
			if err := json.Unmarshal(events[0], &first); err != nil {
				t.Fatal(err)
			}
			h := newGateHome(t)
			socket := spawnSocket(t, h.home)
			id, err := apitest.SeedSpawn(stateDB(h.home), "", store.StateWorking, "", "on", first.SessionID, true,
				withTestProcessPane(t), apitest.WithTmuxSocket(socket), apitest.WithBusySendCapabilities(nil))
			if err != nil {
				t.Fatal(err)
			}
			s := openDBForRead(t, h.home)
			ctx, cancel := context.WithTimeout(context.Background(), gateHookDeadline)
			defer cancel()
			cmd := h.hookCmd(ctx, t, id, hook.RelayModeOn, string(events[0]))
			var stdout, stderr strings.Builder
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			var waitErr error
			go func() { waitErr = cmd.Wait(); close(done) }()
			t.Cleanup(func() { cancel(); <-done })
			// Observe the admission, rather than guessing when the relay is ready.
			ticker := time.NewTicker(10 * time.Millisecond)
			defer ticker.Stop()
			var token string
			for token == "" {
				reqs, err := s.PermissionRequestsForSpawn(id)
				if err != nil {
					t.Fatal(err)
				}
				if len(reqs) == 1 {
					token = reqs[0].RequestToken
					break
				}
				select {
				case <-done:
					t.Fatalf("relay exited before admission: %v, %s", waitErr, stderr.String())
				case <-ctx.Done():
					t.Fatal("relay admission timed out")
				case <-ticker.C:
				}
			}
			out, errout, code := runSpawnCLI(t, h.home, h.fakeDir, "decide", "--instance-id", id, "--request-token", token, "--decision", decision)
			if code != 0 {
				t.Fatalf("decide: code=%d stdout=%s stderr=%s", code, out, errout)
			}
			select {
			case <-done:
			case <-ctx.Done():
				t.Fatal("relay did not acknowledge decide")
			}
			reason := ""
			if decision == "deny" {
				reason = "operator"
			}
			if want := hook.EncodeDecision(hook.EventNamePermissionRequest, decision, reason) + "\n"; waitErr != nil || stdout.String() != want {
				t.Fatalf("relay: err=%v stdout=%q stderr=%q; want %q", waitErr, stdout.String(), stderr.String(), want)
			}
			// Allow has PostToolUse; native deny has no completion hook.
			for _, event := range events[1 : len(events)-1] {
				h.hook(t, id, "on", string(event))
			}
			out, errout, code = runSpawnCLI(t, h.home, h.fakeDir, "send-keys", "--instance-id", id, "--text", "before batch")
			assertOnlyEnvelope(t, out, errout, code, "ErrDialogMaybeOpen")
			t.Log("guard before PostToolBatch: ErrDialogMaybeOpen")
			if !tc.batch {
				assertUnproven(t, h.home, id, token)
				return
			}
			h.hook(t, id, "on", string(events[len(events)-1]))
			perm := cliJSON(t, h.home, "get-permission", "--request-token", token)
			if perm["proven_gone_how"] != "tool_batch_end" || perm["proven_gone_at"] == nil || perm["tool_use_id"] != nil || perm["unproven_since"] != nil {
				t.Errorf("get-permission: proven_gone_how=%v proven_gone_at=%v tool_use_id=%v unproven_since=%v; want tool_batch_end, set, null, null",
					perm["proven_gone_how"], perm["proven_gone_at"], perm["tool_use_id"], perm["unproven_since"])
			}
			if perm["decision"] != decision || perm["pane_answer"] != "none" || perm["hook_alive"] != false || perm["delivery"] != "delivered" {
				t.Errorf("batch changed decision/answer/delivery: %v", perm)
			}
			row := cliJSON(t, h.home, "get", "--instance-id", id)
			if reqs, ok := row["unproven_requests"].([]any); !ok || len(reqs) != 0 {
				t.Errorf("get unproven_requests=%v; want []", row["unproven_requests"])
			}
			if row["state"] != "working" {
				t.Errorf("get state=%v; want working before turn end", row["state"])
			}
			// The real process identities pass liveness; only tmux transport is fake.
			session := ownSession(t, h.home, id, "")
			session.Panes[0].PID = os.Getpid()
			faketmuxfix.Tables{}.Write(t, socket, fakeTable(session))
			server := startServe(t, h.home, fakeTmuxEnv(t, h.home, h.fakeDir)...)
			defer server.kill()
			server.initialize(t)
			for _, call := range []struct {
				verb, args string
				cli        map[string]any
			}{
				{"get-permission", `{"request_token":"` + token + `"}`, perm},
				{"get", `{"instance_id":"` + id + `"}`, row},
			} {
				var got map[string]any
				if err := json.Unmarshal([]byte(server.callToolOK(t, call.verb, call.args)), &got); err != nil {
					t.Fatal(err)
				}
				keys := []string{"proven_gone_how", "proven_gone_at", "tool_use_id", "unproven_since", "decision", "pane_answer"}
				if call.verb == "get" {
					keys = []string{"state", "unproven_requests"}
				}
				for _, key := range keys {
					if !reflect.DeepEqual(got[key], call.cli[key]) {
						t.Errorf("%s CLI/MCP %s mismatch: %v / %v", call.verb, key, call.cli[key], got[key])
					}
				}
			}
			out, errout, code = runSpawnCLI(t, h.home, h.fakeDir, "send-keys", "--instance-id", id, "--text", "after batch")
			if code != 0 {
				t.Errorf("plain send after PostToolBatch: exit=%d stdout=%q stderr=%q; want success while working", code, out, errout)
			}
			r := server.callTool(t, "send-keys", `{"instance_id":"`+id+`","text":"MCP after batch"}`)
			if r.Error != nil {
				t.Errorf("MCP send after PostToolBatch: %s; want success while working", r.Error.Data.ErrName)
			}
		})
	}
}

// b.hb2: a batch proof must not bypass the independent unanswered-fallback guard.
func TestBatchProofUnansweredFallbackGuard(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: starts hook and MCP processes")
	}
	raw, err := os.ReadFile(filepath.Join("testdata", "batch-proof-claude-2.1.335.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixtures map[string][]json.RawMessage
	if err := json.Unmarshal(raw, &fixtures); err != nil {
		t.Fatal(err)
	}
	events := fixtures["allow"]
	if len(events) != 3 {
		t.Fatal("missing native allow events")
	}
	var permission struct {
		SessionID string          `json:"session_id"`
		ToolName  string          `json:"tool_name"`
		ToolInput json.RawMessage `json:"tool_input"`
	}
	if err := json.Unmarshal(events[0], &permission); err != nil {
		t.Fatal(err)
	}
	h := newGateHome(t)
	socket := spawnSocket(t, h.home)
	id, err := apitest.SeedSpawn(stateDB(h.home), "", store.StateWorking, "", "on", permission.SessionID, true,
		withTestProcessPane(t), apitest.WithTmuxSocket(socket), apitest.WithBusySendCapabilities(nil))
	if err != nil {
		t.Fatal(err)
	}
	s := openDBForRead(t, h.home)
	storefix.RegisterStorePath(t, s, stateDB(h.home))
	child, gone := startChild(t, "sleep", "30")
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = child.Wait()
	const token = storefix.TestRequestTokenA
	storefix.SeedRelayRequest(t, s, id, store.RelayRequest{
		RequestToken: token, ToolName: permission.ToolName, ToolInput: string(permission.ToolInput),
		Hook: gone, SettledAt: time.Now().Add(-time.Hour),
	})
	perm := cliJSON(t, h.home, "get-permission", "--request-token", token)
	if perm["delivery"] != "fallen_back" || perm["hook_alive"] != false {
		t.Fatalf("fixture must be fallen back with a dead hook: %v", perm)
	}
	before, err := s.GetPermissionRequest(id, token)
	if err != nil {
		t.Fatal(err)
	}
	if !before.AwaitsAnswer() || before.ProvenGone() {
		t.Fatalf("fixture must be unanswered and unproven: %+v", before)
	}
	h.hook(t, id, "on", string(events[len(events)-1]))
	after, err := s.GetPermissionRequest(id, token)
	if err != nil {
		t.Fatal(err)
	}
	if after.ProvenGoneHow != "tool_batch_end" || !after.ProvenGone() {
		t.Fatalf("matching batch must prove the fallen-back request gone: %+v", after)
	}
	if !after.AwaitsAnswer() || after.Closed() || after.Decision != "" || after.PaneAnswer != "none" {
		t.Fatalf("batch invented an answer or closure: %+v", after)
	}
	unchanged := after
	unchanged.ProvenGoneAt, unchanged.ProvenGoneHow = before.ProvenGoneAt, before.ProvenGoneHow
	if !reflect.DeepEqual(unchanged, before) {
		t.Fatalf("batch changed request facts beyond its proof:\nbefore=%+v\nafter=%+v", before, after)
	}
	// Give a broken guard a usable transport, so another refusal cannot hide it.
	session := ownSession(t, h.home, id, "")
	session.Panes[0].PID = os.Getpid()
	faketmuxfix.Tables{}.Write(t, socket, fakeTable(session))
	server := startServe(t, h.home, fakeTmuxEnv(t, h.home, h.fakeDir)...)
	defer server.kill()
	server.initialize(t)
	mark := len(fakeTmuxInvocations(t, h.home))
	out, stderr, code := runSpawnCLI(t, h.home, h.fakeDir, "send-keys", "--instance-id", id, "--text", "note")
	var envelope struct {
		ErrName string `json:"err_name"`
	}
	if code != 1 || out != "" || json.Unmarshal([]byte(stderr), &envelope) != nil || envelope.ErrName != "ErrRelayFallenBack" {
		t.Errorf("CLI send after unanswered batch proof: exit=%d stdout=%q stderr=%q; want ErrRelayFallenBack", code, out, stderr)
	}
	r := server.callTool(t, "send-keys", `{"instance_id":"`+id+`","text":"MCP note"}`)
	if r.Error == nil || r.Error.Data.ErrName != "ErrRelayFallenBack" {
		t.Errorf("MCP send after unanswered batch proof: error=%+v; want ErrRelayFallenBack", r.Error)
	}
	for _, argv := range fakeTmuxInvocations(t, h.home)[mark:] {
		if slices.Contains(argv, "send-keys") {
			t.Errorf("unanswered batch-proven fallback sent keys: %q", argv)
		}
	}
}
