package api

import (
	"fmt"
	"time"

	"github.com/gabemahoney/agent-director/internal/store"
)

const (
	// Codex startup hooks lag accepted input: 953 false-unconfirmed sends on
	// 2026-11-18 through 2026-11-25 had p50 10.7s and p95 16s. Allow 20s,
	// leaving nominal transport headroom under the TS client's 60s default.
	codexLegacySubmissionTimeout = 20 * time.Second
	// Claude's first UserPromptSubmit waits for the user's SessionStart hooks.
	// Host trails on 2026-12-09..10 showed up to 7.85s from Enter to turn start;
	// a scheduler run with a 5s SessionStart hook took about 3.5s. Allow 10s.
	// Readiness plus Linux pacing and observation can approach 29s before overhead;
	// caller timeout headroom: docs/caller-contract.md, Manual input ownership.
	claudeLegacySubmissionTimeout = 10 * time.Second
)

// Compatibility delivery on a pending Codex row, ordinary fallback on a
// waiting Codex row, and delivery on a Claude row read as pending check hooks
// for the turn starting within the agent's allowance. Codex accepts an owned
// TurnStarts increase even after a fast Stop. It also keeps state evidence:
// older retained hook executables never count Codex starts, so requiring the
// counter alone would restore b.np2's false unconfirmed later sends.
// With those hooks, activity entirely between successful observations, or
// before the first one, can still leave submission unconfirmed. The nominal
// poll interval does not bound the gap between successful observations.
// Current hooks can also leave no count when a permission request recorded
// after Enter holds a start with no turn ID and nothing to clear
// (store.codexHeldTurnSQL); Stop before the first activity observation can
// then leave the same uncertainty.
// For Claude this follows
// waitTerminalRaw: the terminal takes raw input, SessionStart has made the same
// launch waiting, and claudeSessionStartSettle has passed since this call first
// saw waiting (b.qcf). It makes no exact native-proof claim, and never retries
// either text or Enter.
// A fresh waiting Claude row uses the same allowance but requires an increased
// owned TurnStarts counter, including a turn that has already stopped again.
func (r *sendKeysRun) confirmLegacySubmission(sent Spawn) error {
	timeout := codexLegacySubmissionTimeout
	agent := "Codex"
	if sent.Agent == store.AgentClaude {
		timeout = claudeLegacySubmissionTimeout
		agent = "Claude Code"
	}
	state := sent.State
	if r.terminal != nil {
		state = r.terminalState
	}
	deadline := r.j.now().Add(timeout)
	callerDeadline := false
	if r.env.Context != nil {
		if end, ok := r.env.Context.Deadline(); ok && end.Before(deadline) {
			deadline, callerDeadline = end, true
		}
	}
	cancelled := func() bool { return r.env.Context != nil && r.env.Context.Err() != nil }
	for attempt := 0; attempt <= int(timeout/submissionPollInterval); attempt++ {
		remaining := deadline.Sub(r.j.now())
		if remaining <= 0 || cancelled() {
			break
		}
		row, err := r.s.GetSpawnWithin(sent.InstanceID, remaining)
		if err != nil {
			return legacySubmissionUnconfirmed(sent.InstanceID, agent, state, fmt.Sprintf("could not read submission evidence: %v", err))
		}
		state = row.State
		if row.LifeNumber != sent.LifeNumber || row.Identity.Token != sent.Identity.Token {
			return legacySubmissionUnconfirmed(sent.InstanceID, agent, state, "the launch changed after the keys were sent")
		}
		if cancelled() {
			break
		}
		if (r.freshClaude || sent.Agent == store.AgentCodex && sent.SessionID != "") && row.SessionID != sent.SessionID {
			return legacySubmissionUnconfirmed(sent.InstanceID, agent, state, "the session changed after the keys were sent")
		}
		if (r.freshClaude || sent.Agent == store.AgentCodex) && row.TurnStarts > sent.TurnStarts && r.j.now().Before(deadline) {
			return nil
		}
		switch state {
		case store.StateWorking, store.StateAskUser, store.StateCheckPermission:
			if !r.freshClaude && r.j.now().Before(deadline) {
				return nil
			}
		case store.StateEnded, store.StateMissing:
			return legacySubmissionUnconfirmed(sent.InstanceID, agent, state, "the row finished before submission was observed")
		}
		remaining = deadline.Sub(r.j.now())
		if remaining <= 0 {
			break
		}
		if attempt < int(timeout/submissionPollInterval) {
			r.sleepInput(min(submissionPollInterval, remaining))
		}
	}
	reason := fmt.Sprintf("no turn activity was observed within %d seconds", timeout/time.Second)
	if r.freshClaude {
		reason = fmt.Sprintf("no owned turn start was observed within %d seconds", timeout/time.Second)
	}
	if cancelled() || callerDeadline && !r.j.now().Before(deadline) {
		reason = "the call was cancelled or reached its deadline before submission was observed"
	}
	return legacySubmissionUnconfirmed(sent.InstanceID, agent, state, reason)
}

func legacySubmissionUnconfirmed(id, agent, state, reason string) error {
	remedy := ""
	if agent == "Claude Code" {
		remedy = `; if read-pane still shows the whole text unsubmitted in Claude Code's input box and no dialog is open, one Enter-only send-keys (--text "") submits it`
	}
	return &DetailedError{
		Err: fmt.Errorf("%w: send-keys: %s: tmux accepted the keys and Enter, but %s submission could not be confirmed (%s); do not repeat the text or send another Enter automatically; check hook-derived get or status; if submission remains unknown, escalate to the caller or a human%s",
			ErrSubmissionUnconfirmed, id, agent, reason, remedy),
		Details: SubmissionUnconfirmedDetails{KeysSent: true, SubmissionConfirmed: false, RowState: state},
	}
}
