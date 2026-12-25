package apitest

// descriptions_dialog.go holds the shared description helper's cases of the
// proof texts of b.146 step 2c as they read on a Codex row (b.ssz Epic 4):
// ErrDialogMaybeOpen's description names what would prove the request gone,
// and that is the agent's own signal. Neither a Claude nor a Codex request
// carries a tool_use_id, so no PostToolUse proves one (b.wbs): a Claude row's
// text names the main agent's turn end and the asking subagent's SubagentStop
// (DescDialogMaybeOpenClaude), a Codex row's the main agent's Stop or
// Interrupt (DescDialogMaybeOpenCodex). The manifest's proven_gone_how text
// says the same of the field (DescProvenGoneHow).

// DescDialogMaybeOpenClaude is ErrDialogMaybeOpen's description on a Claude
// row: a qualified matching main batch, the end of the main agent's turn, the asking subagent's SubagentStop
// (b.wbs) and the end of the agent are the proofs, the other requests it
// counts are those that still hold the dialog, and it says nothing was sent.
// It never names an Interrupt or a PostToolUse. Check it with
// AssertDescription.
func DescDialogMaybeOpenClaude() DescCase {
	return DescCase{
		Name: "ErrDialogMaybeOpen on a Claude row",
		Require: []string{
			"is not proven gone (no qualified matching PostToolBatch of the main agent after admission for a request with no agent_id, no end of the main agent's turn after it for a request with no agent_id, no SubagentStop of its subagent after it for a request with one, and no end of its agent is recorded)",
			"so its permission dialog may still be on the pane",
			"other request(s) of the spawn still hold the dialog (err_details)",
			"nothing was sent",
		},
		MustNot: []string{"Interrupt", "PostToolUse", "are not proven gone"},
	}
}

// DescDialogMaybeOpenCodex is ErrDialogMaybeOpen's description on a Codex row:
// the proofs are the main agent's Stop or Interrupt after the request (for a
// request with no agent_id) and the end of the agent, the other requests it
// counts are those that still hold the dialog, and it never names a
// PostToolUse or a tool_use_id, which prove nothing on Codex. Check it with
// AssertDescription.
func DescDialogMaybeOpenCodex() DescCase {
	return DescCase{
		Name: "ErrDialogMaybeOpen on a Codex row",
		Require: []string{
			"is not proven gone (no Stop or Interrupt of the main agent after it for a request with no agent_id, and no end of its agent is recorded)",
			"so its permission dialog may still be on the pane",
			"other request(s) of the spawn still hold the dialog (err_details)",
			"nothing was sent",
		},
		MustNot: []string{"PostToolUse", "tool_use_id", "are not proven gone"},
	}
}

// DescProvenGoneHow is the manifest's text of the proven_gone_how field on a
// permission request's delivery facts: tool_ran is validated exact-invocation
// Cursor proof, in practice never on a Claude or Codex row, whose requests
// carry no tool_use_id (b.wbs). turn_end is the main Stop or idle-prompt
// Notification, Codex Interrupt or verified Cursor main Stop/Interrupt only
// for durable eligible origin, a Claude subagent's SubagentStop for that
// subagent's requests (b.wbs), or the Cursor gateway at the end of the turn
// that asked a request, answered or not, with no pending execution proof
// (b.gwj, b.7qb). Check it with AssertAgentTextCase.
func DescProvenGoneHow() DescCase {
	return DescCase{
		Name: "proven_gone_how field",
		Require: []string{
			"tool_ran: validated correlated Cursor invocation output proved that exact request's dialog is gone; a captured failed MCP invocation proves closure only, not execution or success (in practice never on a Claude or Codex row, whose requests carry no tool_use_id)",
			"tool_batch_end: a qualified main Claude PostToolBatch proved matching main-agent requests of its launch and life gone, including denied calls; requires exact parsed tool input, a gone relay hook, the entry request-id ceiling and admission strictly before the hook start in milliseconds",
			"turn_end: the turn of the agent that asked ended after it was written",
			"the main agent's Stop, StopFailure or idle-prompt Notification, a Codex main agent's Interrupt (Esc), or a verified Cursor main Stop/Interrupt",
			"proves only a durably main-turn-eligible request recorded before the hook began",
			"a Claude subagent's SubagentStop proves only that subagent's requests recorded before that hook began",
			"Legacy non-Cursor main requests retain eligibility",
			"Cursor unknown-origin and child requests are ineligible even without a child id",
			"Decisions, delivery acknowledgements and pane-answer claims do not grant eligibility",
			"Every Cursor request of a prompt turn not otherwise proven or closed is instead proven turn_end by its gateway when that turn completes; one with a pending execution proof keeps it",
			"agent_gone: its non-Cursor spawn was marked missing, ended or resumed",
		},
	}
}
