package qualification

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"time"

	"github.com/gabemahoney/agent-director/test/claude-live/runner"
	"github.com/gabemahoney/agent-director/test/claude-live/signals"
)

const providerInternalReason = "transcript absent after owned Stop; empty agent_type, no SubagentStart or Agent/Task call, canonical or absent path, and every model request attributed"

func optionalActivityString(row runner.Row, key string) (string, bool) {
	v, exists := row[key]
	if !exists {
		return "", true
	}
	s, ok := v.(string)
	return s, ok
}

func childActivityPath(o runner.Owned, agent string) (string, error) {
	if agent == "" || o.Transcript == "" || o.SessionID == "" || filepath.Base(o.SessionID) != o.SessionID {
		return "", absent("missing child activity identity or owned transcript path")
	}
	for _, c := range agent {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return "", corrupt("invalid child activity identity")
		}
	}
	return filepath.Join(filepath.Dir(o.Transcript), o.SessionID, "subagents", "agent-"+agent+".jsonl"), nil
}

// providerInternalActivity is shared by collection and sealed replay. It never
// infers a missing file from a hook alone: callers must supply absence evidence.
func providerInternalActivity(c Capture, h HookFact) (Activity, error) {
	a := Activity{Origin: "subagent", Session: runner.Text(h.Payload, "session_id"), Agent: runner.Text(h.Payload, "agent_id"), Evidence: []string{h.Reference}, TranscriptAbsent: true}
	typ, typeOK := optionalActivityString(h.Payload, "agent_type")
	if c.Manifest.Phase != DeliverySwitchPhase || h.Receipt.Event != "SubagentStop" || !typeOK || typ != "" || h.Receipt.Received.IsZero() {
		return a, absent("missing child transcript is not a type-less SubagentStop")
	}
	var owner runner.Owned
	matches := 0
	for _, oe := range c.Owners {
		o := oe.Owner
		if (o.Agent == "" || o.Agent == "claude") && o.SessionID == a.Session && o.CWD == runner.Text(h.Payload, "cwd") && !h.Receipt.Received.Before(o.Started) && !o.StoppedAt.IsZero() && !h.Receipt.Received.After(o.StoppedAt) {
			owner = o
			matches++
		}
	}
	if matches != 1 {
		return a, absent("child activity lacks one owned parent launch at receipt time")
	}
	expected, err := childActivityPath(owner, a.Agent)
	if err != nil {
		return a, err
	}
	provided, pathOK := optionalActivityString(h.Payload, "agent_transcript_path")
	if !pathOK || (provided != "" && provided != expected) {
		return a, corrupt("foreign or malformed child transcript path")
	}
	var stopped, active time.Time
	for _, prior := range c.Hooks {
		if runner.Text(prior.Payload, "session_id") != a.Session || !prior.Receipt.Received.Before(h.Receipt.Received) {
			continue
		}
		if prior.Receipt.Event == "SubagentStart" && runner.Text(prior.Payload, "agent_id") == a.Agent {
			return a, absent("missing child transcript has a preceding SubagentStart")
		}
		if tool := runner.Text(prior.Payload, "tool_name"); tool == "Agent" || tool == "Task" {
			return a, absent("missing child transcript has a preceding Agent/Task call")
		}
		if runner.Text(prior.Payload, "agent_id") != "" || runner.Text(prior.Payload, "cwd") != owner.CWD || prior.Receipt.Received.Before(owner.Started) {
			continue
		}
		if prior.Receipt.Event == "Stop" && prior.Receipt.Received.After(stopped) {
			stopped = prior.Receipt.Received
			a.Evidence = append(a.Evidence, prior.Reference)
		}
		if (prior.Receipt.Event == "UserPromptSubmit" || prior.Receipt.Event == "PreToolUse") && prior.Receipt.Received.After(active) {
			active = prior.Receipt.Received
		}
	}
	if stopped.IsZero() || !stopped.After(active) {
		return a, absent("missing child transcript precedes its owned Stop")
	}
	for _, oe := range c.Owners {
		if oe.Owner.SessionID != a.Session {
			continue
		}
		for _, row := range oe.Transcript.Rows {
			if !row.Timestamp.IsZero() && !row.Timestamp.Before(h.Receipt.Received) {
				continue
			}
			// The selected Stop and child receipt bound this owned launch's
			// stopped interval. Physical conversation rows contradict it even
			// when their model request was already attributed before the Stop.
			if !row.Sidechain && row.SessionID == a.Session && (row.Type == "user" || row.Type == "assistant") && row.Timestamp.After(stopped) {
				return a, absent("parent conversation activity follows its owned Stop")
			}
			var blocks []struct{ Type, Name string }
			if row.Message.Role == "assistant" && json.Unmarshal(row.Message.Content, &blocks) == nil {
				for _, block := range blocks {
					if block.Type == "tool_use" && (block.Name == "Agent" || block.Name == "Task") {
						return a, absent("missing child transcript has a preceding Agent/Task transcript call")
					}
				}
			}
		}
	}
	if accounting := checkAccounting(c); accounting.Status != "pass" {
		return a, absent("provider-internal classification requires passing accounting: %s", accounting.Reason)
	}
	if err := attributeActivityRequests(c); err != nil {
		return a, err
	}
	a.Origin, a.Reason = "provider-internal", providerInternalReason
	return a, nil
}

// No model request may be explained merely by calling a missing transcript an
// internal provider task. Check the retained journal against the ledger in both
// directions, including non-main requests the intake parser deliberately skips.
func attributeActivityRequests(c Capture) error {
	known := map[string]string{}
	for _, oe := range c.Owners {
		if oe.TranscriptError != nil {
			return oe.TranscriptError
		}
		for _, request := range oe.Transcript.Requests {
			if prior, ok := known[request.ID]; ok && prior != oe.Owner.SessionID {
				return corrupt("model request belongs to multiple sessions")
			}
			known[request.ID] = oe.Owner.SessionID
			if !slices.Contains(c.After.APIRequests, request.ID) {
				return absent("model request is missing from accounting: %s", request.ID)
			}
			// A resumed transcript can retain earlier requests; bind each to
			// its original launch and still-open reconciled parent turn there.
			bound := false
			for _, h := range c.Hooks {
				if h.Receipt.Event != "UserPromptSubmit" || runner.Text(h.Payload, "agent_id") != "" || runner.Text(h.Payload, "session_id") != oe.Owner.SessionID || h.Receipt.Received.After(request.Time) {
					continue
				}
				for _, launch := range c.Owners {
					o := launch.Owner
					if o.SessionID != oe.Owner.SessionID || runner.Text(h.Payload, "cwd") != o.CWD || h.Receipt.Received.Before(o.Started) || request.Time.Before(o.Started) || request.Time.After(o.StoppedAt) {
						continue
					}
					closed := slices.ContainsFunc(c.Hooks, func(end HookFact) bool {
						if runner.Text(end.Payload, "session_id") != o.SessionID || runner.Text(end.Payload, "cwd") != o.CWD || runner.Text(end.Payload, "agent_id") != "" || end.Receipt.Received.Before(h.Receipt.Received) || end.Receipt.Received.After(request.Time) {
							return false
						}
						// A Stop closes this turn, even if the process remains
						// alive. A newer submit cannot borrow this turn's charge.
						return end.Receipt.Event == "Stop" || (end.Receipt.Event == "UserPromptSubmit" && end.Reference != h.Reference)
					})
					if closed {
						continue
					}
					for _, charge := range c.After.Charges {
						if charge.Launch == o.LaunchToken && charge.Reconciled && charge.Actual == 1 && charge.Prompt == runner.Text(h.Payload, "prompt_id")+"@"+h.Reference {
							bound = true
						}
					}
				}
			}
			if !bound {
				return absent("model request is outside an open charged parent turn: %s", request.ID)
			}
		}
	}
	for _, id := range c.After.APIRequests {
		if _, ok := known[id]; !ok {
			return absent("unattributed model request: %s", id)
		}
	}
	for _, oe := range c.Owners {
		data, err := c.read(oe.TranscriptRef)
		if err != nil {
			return err
		}
		// Match the occurrence in this particular journal, not an ID seen
		// somewhere in the resumed conversation. The parser skips sidechains.
		parentRequests := map[int]signals.Request{}
		for _, request := range oe.Transcript.Requests {
			parentRequests[request.Line] = request
		}
		scan := bufio.NewScanner(bytes.NewReader(data))
		scan.Buffer(make([]byte, 4096), runner.MaxArtifactBytes)
		line := 0
		for scan.Scan() {
			line++
			var row signals.TranscriptRow
			if err = json.Unmarshal(scan.Bytes(), &row); err != nil {
				return err
			}
			if row.Type != "api-request" {
				continue
			}
			parent, parsed := parentRequests[line]
			if row.Sidechain || row.QuerySource != "repl_main_thread" || row.SessionID != oe.Owner.SessionID || (row.OtherSessionID != "" && row.OtherSessionID != oe.Owner.SessionID) || !parsed || row.ID != parent.ID || !row.Timestamp.Equal(parent.Time) {
				return absent("unattributed non-main model request in owned transcript")
			}
		}
		if err = scan.Err(); err != nil {
			return err
		}
	}
	return nil
}

// Rejudge only a proven missing-file observation. Legacy captures retained the
// exact lstat failure instead of structured absence; all unrelated problems stay.
func activityEvidence(c Capture) (runner.Manifest, []runner.Result) {
	m := c.Manifest
	m.Problems = slices.Clone(m.Problems)
	var classified []Activity
	var refs []string
	for _, activity := range c.After.Activities {
		if _, present := c.Manifest.Artifacts["raw/activity-"+activity.Agent+".jsonl"]; present || len(activity.Requests) != 0 {
			continue
		}
		var hook HookFact
		for _, h := range c.Hooks {
			if slices.Contains(activity.Evidence, h.Reference) && runner.Text(h.Payload, "agent_id") == activity.Agent && runner.Text(h.Payload, "session_id") == activity.Session {
				hook = h
				break
			}
		}
		legacy := -1
		for _, owner := range c.Owners {
			if owner.Owner.SessionID != activity.Session {
				continue
			}
			path, err := childActivityPath(owner.Owner, activity.Agent)
			if err != nil {
				continue
			}
			reason := "lstat " + path + ": no such file or directory"
			for i, p := range m.Problems {
				if p.SignalID == "activity-evidence" && p.Status == "not_completed" && p.Reason == reason && p.Observed == reason && p.Expected == "completed without error" && slices.Equal(p.Evidence, []string{"commands.jsonl"}) {
					legacy = i
				}
			}
		}
		if !activity.TranscriptAbsent && legacy < 0 {
			continue
		}
		accepted, err := providerInternalActivity(c, hook)
		if err != nil {
			if legacy < 0 {
				m.Problems = append(m.Problems, errorResult("activity-evidence", err))
			}
			continue
		}
		if legacy >= 0 {
			m.Problems = slices.Delete(m.Problems, legacy, legacy+1)
		}
		classified = append(classified, accepted)
		refs = append(refs, accepted.Evidence...)
	}
	if len(classified) == 0 {
		return m, nil
	}
	return m, []runner.Result{result("activity-evidence", "pass", providerInternalReason, "retained provider-internal activity", classified, refs...)}
}

func (e *Exercise) classifyCollectedActivities(l *Ledger, facts []HookFact) {
	if !slices.ContainsFunc(l.Activities, func(a Activity) bool { return a.TranscriptAbsent }) {
		return
	}
	c := Capture{Root: e.Run.Evidence.Root, Manifest: e.Run.Manifest, Before: *l, After: *l, Hooks: facts}
	var err error
	c.Manifest.Artifacts, err = e.Run.Evidence.Index()
	if err == nil {
		for _, o := range c.Manifest.Owned {
			ref := "raw/" + e.Run.OwnedPrefix(o) + "-transcript.jsonl"
			data, er := c.read(ref)
			var transcript signals.Transcript
			if er == nil {
				transcript, er = signals.ParseSessionTranscript(data, o.SessionID)
			}
			c.Owners = append(c.Owners, OwnerEvidence{Owner: o, Transcript: transcript, TranscriptRef: ref, TranscriptError: er})
		}
	}
	for i, a := range l.Activities {
		if !a.TranscriptAbsent {
			continue
		}
		problem := err
		var accepted Activity
		if problem == nil {
			problem = fmt.Errorf("missing child hook reference")
			for _, h := range facts {
				if slices.Contains(a.Evidence, h.Reference) {
					accepted, problem = providerInternalActivity(c, h)
					break
				}
			}
		}
		if problem == nil {
			l.Activities[i] = accepted
		} else {
			e.Run.Problem("activity-evidence", "not_completed", problem)
		}
	}
}
