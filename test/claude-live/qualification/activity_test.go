package qualification_test

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	q "github.com/gabemahoney/agent-director/test/claude-live/qualification"
	"github.com/gabemahoney/agent-director/test/claude-live/runner"
)

// t2.xci.bi.po: run g's missing child is an explicitly retained provider event,
// only under the MI's complete boundary. These are synthetic sealed captures.
func TestProviderInternalActivity(t *testing.T) {
	for _, tc := range []struct {
		kind, status, reason string
	}{
		{"canonical", "pass", ""},
		{"absent-path", "pass", ""},
		{"open-turn-multiple", "pass", ""},
		{"historical-resume", "pass", ""},
		{"startup-after-stop", "pass", ""},
		{"response-before-latest-stop", "pass", ""},
		{"before-stop", "not_completed", "missing child transcript precedes its owned Stop"},
		{"no-stop", "not_completed", "missing child transcript precedes its owned Stop"},
		{"prior-launch-stop", "not_completed", "missing child transcript precedes its owned Stop"},
		{"typed-agent", "not_completed", "missing child transcript is not a type-less SubagentStop"},
		{"bad-type", "not_completed", "missing child transcript is not a type-less SubagentStop"},
		{"start", "not_completed", "missing child transcript has a preceding SubagentStart"},
		{"start-after-stop", "not_completed", "missing child transcript has a preceding SubagentStart"},
		{"Agent", "not_completed", "missing child transcript has a preceding Agent/Task call"},
		{"Task", "not_completed", "missing child transcript has a preceding Agent/Task call"},
		{"transcript-call", "not_completed", "missing child transcript has a preceding Agent/Task transcript call"},
		{"foreign-path", "fail", "foreign or malformed child transcript path"},
		{"bad-path", "fail", "foreign or malformed child transcript path"},
		{"unattributed", "not_completed", "unattributed model request: unattributed-request"},
		{"request-after-stop", "not_completed", "model request is outside an open charged parent turn: request-after-stop"},
		{"assistant-after-stop", "not_completed", "parent conversation activity follows its owned Stop"},
		{"user-after-stop", "not_completed", "parent conversation activity follows its owned Stop"},
		{"non-main-request", "not_completed", "unattributed non-main model request in owned transcript"},
		{"sidechain-alias", "not_completed", "unattributed non-main model request in owned transcript"},
		{"foreign-sidechain-alias", "not_completed", "unattributed non-main model request in owned transcript"},
		{"foreign-session", "fail", "hook input belongs to an unrelated parent"},
		{"independent-error", "pass", ""},
	} {
		kind := tc.kind
		t.Run(kind, func(t *testing.T) {
			u := newDeliveryUnit(t)
			u.c.Manifest.ObservedTurns = 5
			u.c.Manifest.RecordingHook.Events = append(u.c.Manifest.RecordingHook.Events, "SubagentStart", "SubagentStop", "Stop")
			u.f.Manifest.RecordingHook.Events = u.c.Manifest.RecordingHook.Events
			o := u.c.Owners[4].Owner
			path := filepath.Join(filepath.Dir(o.Transcript), o.SessionID, "subagents", "agent-internal.jsonl")
			payload := runner.Row{"agent_id": "internal", "agent_type": "", "agent_transcript_path": path}
			stopAt := int64(160)
			if kind == "before-stop" {
				stopAt = 175
			}
			if kind == "prior-launch-stop" {
				// The resumed session has a Stop only in its preceding launch.
				stopAt = 120
			}
			if kind != "no-stop" {
				u.c.Hooks = append(u.c.Hooks, unitHook(t, u.f, o, "Stop", evidenceTime(stopAt), nil))
			}
			switch kind {
			case "absent-path":
				delete(payload, "agent_transcript_path")
			case "typed-agent":
				payload["agent_type"] = "Explore"
			case "bad-type":
				payload["agent_type"] = 1
			case "start", "start-after-stop":
				at := int64(155)
				if kind == "start-after-stop" {
					at = 165
				}
				u.c.Hooks = append(u.c.Hooks, unitHook(t, u.f, o, "SubagentStart", evidenceTime(at), runner.Row{"agent_id": "internal"}))
			case "Agent", "Task":
				u.c.Hooks = append(u.c.Hooks, unitHook(t, u.f, o, "PreToolUse", evidenceTime(155), runner.Row{"tool_name": kind, "tool_use_id": "delegation"}))
			case "transcript-call":
				u.toolRows(4, runner.Row{"type": "assistant", "timestamp": evidenceTime(155), "message": runner.Row{"role": "assistant", "content": []runner.Row{{"type": "tool_use", "id": "delegation", "name": "Agent", "input": runner.Row{}}}}})
			case "foreign-path":
				payload["agent_transcript_path"] = "/foreign/child.jsonl"
			case "bad-path":
				payload["agent_transcript_path"] = 1
			case "foreign-session":
				payload["session_id"] = "foreign"
			case "non-main-request":
				u.toolRows(4, runner.Row{"type": "api-request", "id": "unattributed-background", "querySource": "background", "timestamp": evidenceTime(165)})
			case "request-after-stop":
				// TR1: a valid, ledger-listed request with no new parent start.
				u.toolRows(4, runner.Row{"type": "api-request", "id": kind, "querySource": "repl_main_thread", "timestamp": evidenceTime(165), "keep": 0, "tail": []string{}})
			case "assistant-after-stop", "response-before-latest-stop":
				// TR1: the response is physical activity even though its request
				// was already attributed before the Stop; no new request is added.
				request := u.c.Owners[4].Transcript.Requests[len(u.c.Owners[4].Transcript.Requests)-1]
				u.toolRows(4, runner.Row{"type": "assistant", "uuid": "late-response", "timestamp": evidenceTime(165), "requestRef": request.ID, "apiBlockIndex": 0,
					"message": runner.Row{"id": "late-message", "role": "assistant", "content": []runner.Row{{"type": "text", "text": "parent response"}}}})
				if kind == "response-before-latest-stop" {
					u.c.Hooks = append(u.c.Hooks, unitHook(t, u.f, o, "Stop", evidenceTime(168), nil))
				}
			case "user-after-stop":
				u.toolRows(4, runner.Row{"type": "user", "uuid": "late-user", "timestamp": evidenceTime(165), "message": runner.Row{"role": "user", "content": "parent input"}})
			case "startup-after-stop":
				u.toolRows(4, runner.Row{"type": "system", "subtype": "init", "timestamp": evidenceTime(165)})
			case "open-turn-multiple":
				for _, at := range []int64{150, 155} {
					u.toolRows(4, runner.Row{"type": "api-request", "id": evidenceTime(at).String(), "querySource": "repl_main_thread", "timestamp": evidenceTime(at), "keep": 0, "tail": []string{}})
				}
			case "historical-resume":
				// The final journal retains requests whose original turns closed
				// in prior launches. A later launch cannot move those boundaries.
				for i, at := range []int64{60, 88, 122} {
					prior := u.c.Owners[i+1].Owner
					u.c.Hooks = append(u.c.Hooks, unitHook(t, u.f, prior, "Stop", evidenceTime(at), nil))
				}
				// A retained physical row from the previous launch is history,
				// even when it followed that launch's own Stop.
				u.toolRows(4, runner.Row{"type": "user", "uuid": "historical-user", "timestamp": evidenceTime(124), "message": runner.Row{"role": "user", "content": "retained historical input"}})
			case "sidechain-alias", "foreign-sidechain-alias":
				// TR2: the parser skips this row, even with a known parent ID.
				request := u.c.Owners[4].Transcript.Requests[0]
				row := runner.Row{"type": "api-request", "id": request.ID, "querySource": "repl_main_thread", "timestamp": evidenceTime(165), "isSidechain": true, "keep": 0, "tail": []string{}}
				if kind == "foreign-sidechain-alias" {
					row["session_id"] = "foreign"
				}
				u.toolRows(4, row)
			}
			h := unitHook(t, u.f, o, "SubagentStop", evidenceTime(170), payload)
			u.c.Hooks = append(u.c.Hooks, h)
			for _, owner := range u.c.Owners {
				for _, request := range owner.Transcript.Requests {
					if !slices.Contains(u.c.After.APIRequests, request.ID) {
						u.c.After.APIRequests = append(u.c.After.APIRequests, request.ID)
					}
				}
			}
			if kind == "unattributed" {
				u.c.After.APIRequests = append(u.c.After.APIRequests, "unattributed-request")
			}
			u.c.After.Activities = []q.Activity{{Origin: "subagent", Session: o.SessionID, Agent: "internal", Evidence: []string{h.Reference}, TranscriptAbsent: true, Reason: "child transcript does not exist"}}
			reason := "lstat " + path + ": no such file or directory"
			u.c.Manifest.Problems = nil
			if kind == "canonical" || kind == "absent-path" || kind == "independent-error" {
				u.c.After.Activities[0].TranscriptAbsent = false
				u.c.Manifest.Problems = []runner.Result{{SignalID: "activity-evidence", Status: "not_completed", Reason: reason, Expected: "completed without error", Observed: reason, Evidence: []string{"commands.jsonl"}}}
			}
			independent := runner.Result{SignalID: "activity-evidence", Status: "not_completed", Reason: "independent unreadable child"}
			if kind == "independent-error" {
				u.c.Manifest.Problems = append(u.c.Manifest.Problems, independent)
			}
			sealUnitCapture(t, u.f, u.c)
			_, loadErr := q.LoadCapture(u.f.Root)
			if kind == "foreign-session" {
				if loadErr == nil || loadErr.Error() != tc.reason {
					t.Fatalf("expected foreign-session loader rejection %q, got %v", tc.reason, loadErr)
				}
				v := q.AnalyzePhase(u.f.Root)
				evidence := namedResult(t, v.Results, "evidence")
				if evidence.Status != tc.status || evidence.Reason != tc.reason {
					t.Fatalf("foreign-session loader verdict: %+v", evidence)
				}
				return
			}
			if loadErr != nil {
				t.Fatalf("parseable case must reach the activity classifier: %v", loadErr)
			}
			v := q.AnalyzePhase(u.f.Root)
			// The shared unit fixture spans synthetic times; its cleanup check
			// is unrelated. Assert the activity judgment itself, so an unrelated
			// failure cannot make any negative control pass.
			var activities []runner.Result
			for _, row := range v.Results {
				if row.SignalID == "evidence" {
					t.Fatalf("unexpected loader verdict after successful load: %+v", row)
				}
				if row.SignalID == "activity-evidence" {
					activities = append(activities, row)
				}
			}
			if kind == "independent-error" {
				if len(activities) != 2 || !reflect.DeepEqual(activities[1], independent) {
					t.Fatalf("independent problem not retained unchanged: %+v", activities)
				}
			} else if len(activities) != 1 {
				t.Fatalf("expected one activity judgment: %+v", activities)
			}
			activity := activities[0]
			if activity.Status != tc.status || (tc.reason != "" && activity.Reason != tc.reason) {
				t.Fatalf("activity = %s %q, want %s %q", activity.Status, activity.Reason, tc.status, tc.reason)
			}
			if tc.status != "pass" {
				return
			}
			if !slices.Contains(activity.Evidence, h.Reference) {
				t.Fatalf("classification lost its hook: %+v", activity)
			}
			b, err := json.Marshal(activity.Observed)
			if err != nil {
				t.Fatal(err)
			}
			var records []runner.Row
			if err := json.Unmarshal(b, &records); err != nil || len(records) != 1 || records[0]["origin"] != "provider-internal" || runner.Text(records[0], "reason") == "" || records[0]["agent"] != "internal" {
				t.Fatalf("provider event/reason not retained: %s (%v)", b, err)
			}
		})
	}
}
