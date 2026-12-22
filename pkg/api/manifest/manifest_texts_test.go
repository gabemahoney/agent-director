package manifest_test

// manifest_texts_test.go pins what the manifest's agent-facing texts state,
// on the manifest source of truth (TestSurfaceJSONMirrorsManifest carries
// every check to surface.json), and the Go doc statements beside them.

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/pkg/api/apitest"
	"github.com/gabemahoney/agent-director/pkg/api/manifest"
)

// textCase is one manifest text, a verb's description or one param's or
// result field's (own: find-missing's description before the live-row
// pointer; beforeContext: subagent fields before context), and its text rules.
type textCase struct {
	verb, param, field string
	own                bool
	beforeContext      bool
	prefix, exact      string
	c                  apitest.DescCase
}

// tokens is a DescCase requiring each of phrases.
func tokens(name string, phrases ...string) apitest.DescCase {
	return apitest.DescCase{Name: name, Require: phrases}
}

// preTrustField is SR-22.6's pre_trust text, skippedWhy saying why pre-trust
// was off for the launch.
func preTrustField(skippedWhy string) apitest.DescCase {
	c := tokens("pre_trust values",
		"ok = the folder trust took effect (claude: the entry was written to .claude.json; codex: the launch carries the folder trust and the hook-trust bypass)",
		"skipped = pre-trust was off for this launch",
		skippedWhy, "nothing was attempted", "failed = pre-trust was attempted", "entry was not written", "launch still proceeds")
	c.Forbid = []string{"ok = the folder-trust entry was written"}
	return c
}

// manifestTextCases lists the texts and their cases: find-missing (SR-18.9,
// SR-18.7, SR-3.8, SR-11.7, SR-18.3, SR-18.11); sweep's recovery coverage
// (SR-3.2) and current-state ErrProbeUnsupported wording (SR-7.4); kill (SR-18.9, SR-6.1,
// SR-1.7); spawn's launch rules (SR-18.1, SR-9.3, SR-9.4), ErrInternal
// triggers (AC-CAT-03), param rules (SR-9.2, SR-18.9, SR-18.10, SR-22.6);
// pre-trust (SR-22.6); Full Row launch_started_at (SR-22.2); list's Light Row
// contract; get's tmux socket (SR-3.3, SR-16.1); the pane verbs' tmux error
// classes (SR-18.1); missing is not proof of death (SR-18.2, AC-DOC-02: the
// full sentence, or the short form, decision-0930e); make-template naming
// spawn's per-call params by their manifest names, flag beside (b.c4u);
// spawn's permission arrays and agent_args texts read right on every surface,
// with no CLI-only spelling (b.ia3); and each integer count param stating that
// a negative value is refused (b.c4n).
func manifestTextCases() []textCase {
	agentArgsMustNot := []string{
		"Droid", "OpenCode", "effort", "reasoningEffort", "autonomy", "autonomy_level", "autonomyLevel",
		"overlay", "pass-through", "verbatim",
	}
	cases := []textCase{
		{verb: "sweep", own: true, c: apitest.DescFindMissingGrace()},
		{verb: "sweep", own: true, c: apitest.DescFindMissingManifest()},
		{verb: "find-missing", field: "ids", c: apitest.DescFindMissingField(apitest.FindMissingIDs)},
		{verb: "find-missing", field: "unverified_ids", c: apitest.DescFindMissingField(apitest.FindMissingUnverifiedIDs)},
		{verb: "sweep", own: true, c: apitest.DescCase{Name: "recovery coverage beyond liveness, current-state error wording",
			Require: []string{"One bounded snapshot of all agents: liveness, Codex readiness, Codex/Claude turn ends, " +
				"stale check_permission, display, provisional transcripts, late input proof.",
				"No input/answer/restart; only qualified Claude recovery may touch its covered wake.",
				"ErrProbeUnsupported: never returned."},
			MustNot: []string{"no longer returned"}}},
		{verb: "sweep", own: true, c: tokens("Codex end report, dead process",
			"A dead agent marks missing (Codex with an end report: ended, not in ids), without tmux.")},
		{verb: "find-missing", field: "count", c: tokens("Codex ended transitions and other repairs not counted",
			"Codex rows moved to `ended` and other repairs do not increment this count")},
		{verb: "find-missing", field: "ids", c: tokens("Codex row moved to ended not listed",
			"so is a Codex row the sweep moved to `ended` (its agent process gone and an end report held)")},
		{verb: "pause", c: tokens("Codex signal pause and end report",
			"Covered live/busy Codex: identity-checked SIGTERM, session kept; ErrSpawnNotPausable (cause, signal_sent).",
			"Codex end report + exit ends row before keys/in wait.")},
		{verb: "kill", c: apitest.DescKillManifest()},
		{verb: "spawn", c: apitest.DescSpawnLaunchTimeoutRule()},
		{verb: "spawn", c: apitest.DescSpawnScanRefusal()},
		{verb: "spawn", c: apitest.DescSpawnHeldName()},
		{verb: "spawn", c: tokens("tmux error classes", "ErrTmuxSessionCreate (LAUNCH FAILURE)", "ErrTmuxNotAvailable (ENVIRONMENT)")},
		{verb: "spawn", c: tokens("pre-check ErrInternal", "ErrInternal", "collision pre-check", "read the store")},
		{verb: "spawn", c: tokens("reuse ErrInternal triggers", "ErrInternal, nothing changed",
			"reuse's archive of the previous session or change failed", "busy store included")},
		{verb: "spawn", param: "tmux_session_name", c: apitest.DescSpawnSessionNameParam()},
		{verb: "spawn", param: "tmux_session_name", c: tokens("rejects dollar and backslash", `'$'`, `'\'`)},
		{verb: "spawn", param: "instance_id", c: tokens("rejects control characters", "control character", "ErrInvalidFlags")},
		{verb: "spawn", param: "instance_id", c: apitest.DescInstanceIDCollision(apitest.CollisionSite{})},
		{verb: "spawn", param: "no_pre_trust", c: tokens("recorded on the row until the next spawn or reuse",
			"The choice is recorded on the row until the next spawn or reuse; agents that support resume follow it, so no pre-trust is attempted over an opt-out.",
			"Pane-only rows cannot resume.")},
		{verb: "spawn", param: "no_pre_trust", c: tokens("For a claude agent, pre-trust pre-writes",
			"For a codex agent, it puts the cwd's trust and the hook-trust bypass on the launch's command line and writes no file",
			"Cursor grants no trust: failed by default (ACP pre-trust unsupported), skipped with no_pre_trust",
			"permission policy is independent and readiness is not guaranteed",
			"Pane-only agents always report skipped, with no trust grant or trust-file write, regardless of no_pre_trust.")},
		{verb: "spawn", param: "reuse_finished", c: apitest.DescReuseFinishedParam()},
		{verb: "resume", c: tokens("pre-trust", "best-effort pre-trust", "unless the row's latest spawn",
			"no_pre_trust", "pre-trust failure never fails the resume")},
		{verb: "spawn", field: "pre_trust", c: preTrustField("the caller passed no_pre_trust")},
		{verb: "resume", field: "pre_trust", c: preTrustField("the row's latest spawn turned it off with no_pre_trust")},
		{verb: "spawn", field: "pre_trust", c: tokens("codex failed", "for a claude agent, the .claude.json file is missing",
			"for a codex agent, extra_env sets CODEX_HOME to a path that is not absolute",
			"the launch carries neither the folder trust nor the hook-trust bypass", "(Claude Code's or Codex's)")},
		{verb: "resume", field: "pre_trust", c: tokens("codex failed", "for a claude agent, the .claude.json file is missing",
			"for a codex agent, the row's extra_env sets CODEX_HOME to a path that is not absolute",
			"the launch carries neither the folder trust nor the hook-trust bypass", "(Claude Code's or Codex's)")},
		// b.erq P35: pin the Transcript recovery pointer and reject the obsolete Codex recorded-path-only rule.
		{verb: "get", field: "jsonl_path", c: apitest.DescCase{Name: "resume recovery points to Transcript recovery",
			Require: []string{"Claude state reads and sweeps also try conventional-path recovery.",
				"For resume eligibility, current-session lookup and recovery, see [Transcript recovery](https://github.com/gabemahoney/agent-director/blob/main/docs/caller-contract.md#transcript-recovery)."},
			MustNot: []string{"uses only its recorded path", "resume never builds one for it"}}},
		{verb: "status", field: "launch_started_at", c: apitest.DescLaunchStartedAtField()},
		{verb: "get", field: "launch_started_at", c: apitest.DescLaunchStartedAtField()},
		// Dropped Field pins move to their Full Row field descriptions.
		{verb: "get", field: "confirmations", c: tokens("readiness evidence source", "agent_event, agent_log, caller_command")},
		{verb: "get", field: "liveness_note", c: tokens("readiness clears liveness note", "next hook or a Codex readiness move", "liveness_unverified_since")},
		{verb: "get", field: "liveness_unverified_since", c: tokens("liveness fields", "liveness_note")},
		// t3.hm7.xu.ux.1k: neither side of the readiness/Outstanding Prompts merge
		// may disappear from the nested row descriptions. The surface mirror
		// and generated-doc drift checks carry these pins to their consumers.
		{verb: "get-many", field: "spawns", c: tokens("full get rows with independent prompt reads",
			"in input order, exactly the row get returns, including outstanding_prompts and family_outstanding_prompts",
			"A busy Family read leaves that entry's Family field null and also its own outstanding_prompts null exactly for stored-relay-off Claude Code/Codex rows",
			"unknown, never an all-clear", "Earlier row/request fields and other entries stand",
			"read after the row's own requests and may differ if facts change",
			"element shapes, kinds, ordering and nullability", "recovery and tokenless answers", "Never null; [] when none are found")},
		{verb: "list", field: "spawns", c: tokens("readiness alongside whole-Family marker",
			"A hook, readiness move or command", "a hook-written state or readiness move",
			"Watched Codex Starts", "before First Input and SessionStart",
			"no session id, transcript or startup provenance", "Commands (send-keys, decide, pause, resume, kill, sweep/find-missing, expire, spawn) keep raw-state guards",
			"nullable prompt_marker object", "number of distinct outstanding relay-on and relay-off prompts in the whole stored Family",
			"each owner once ordered by its oldest counted prompt then instance_id", "{count: 0, owner_ids: []}",
			"A busy Family read leaves all markers null (unknown, never an all-clear)", "Earlier row facts stand; other errors fail the call",
			"Raw-live owners (neither ended nor missing) reach ancestors through retained ended/missing intermediates",
			"Filters and limit never narrow Family membership", "parent filtering returns direct children, each with its own marker",
			"Markers follow all rows' own request readings and may differ if facts change", "recovery and tokenless answers",
			"The marker changes no state filter or family_state")},
		{verb: "get", field: "tmux_socket", c: apitest.DescTmuxSocketField()},
		{verb: "get-permission", c: apitest.DescCase{Name: "undecided versus open",
			Require: []string{"Undecided: decision/decided_at null", "Decided may stay open until acked"},
			MustNot: []string{"null while open"}}},
		{verb: "get-permission", field: "decision_reason", c: apitest.DescCase{Name: "pane verdict reasons",
			Require: []string{"for deny rows operator / timeout / find_missing / ended",
				"pane (a pane answer through send-keys or a Cursor native choice)",
				"pane_outside (record-pane-answer) describe claims, not ACP delivery, receipt or execution proof",
				"tool_ran records tool execution evidence",
				"Initially null while undecided without an outside claim, and for an allow from decide",
				"Validated Cursor execution proof fills a missing reason with tool_ran while preserving any earlier verdict and non-null reason",
				"this grants no response authority"},
			MustNot: []string{"null for open and allow rows", "null while undecided and for allow rows decided by decide"}}},
		{verb: "get-permission", field: "pane_answer", c: tokens("pane claim versus execution proof",
			"sent: its key was sent or the Cursor gateway recorded its native choice (decision_reason pane)",
			"this does not establish ACP delivery, agent receipt or execution",
			"tool_ran: validated correlated Cursor execution output established its tool ran (in practice never on a Claude or Codex row, whose requests carry no tool_use_id)",
			"That close preserves any earlier verdict and non-null reason, inferring allow only when undecided and filling a missing reason with tool_ran",
			"These facts grant no response authority")},
		{verb: "get-permission", field: "pane_as", c: tokens("public claims and Cursor option matching",
			"Public send-keys and outside records store a claim without screen verification or proof",
			"Cursor additionally requires a sent claim to match the actual selected option verdict",
			"an outside record never authorizes an ACP answer")},
		{verb: "get", field: "unproven_requests", c: apitest.DescCase{Name: "finished-row projection is not exit proof",
			Require: []string{"in any state but ended and missing ([] on those)", "with [state] settle_ms set", "for up to settle_ms"},
			MustNot: []string{"the agent is gone"}}},
		{verb: "get", c: tokens("tmux socket", "tmux socket")},
		{verb: "sweep", c: apitest.DescMissingNotProof()},
		{verb: "find-missing", field: "ids", c: apitest.DescMissingNotProof()},
		{verb: "make-template", param: "relay_mode", c: tokens("per-call spelling", "Per-call relay_mode (--relay-mode on the CLI) overrides.")},
		{verb: "make-template", param: "extra_env", c: tokens("per-call spelling",
			"Per-call extra_env (--extra-env on the CLI) merges by key; per-call wins on collision.")},
		{verb: "spawn", param: "agent", c: tokens("agent rules", "claude (Claude Code)", "codex (Codex)", "cursor (Cursor fresh Linux ACP)", "case-sensitive",
			"ErrAgentMissing", "ErrAgentInvalid", "ErrAgentArgsMismatch", "ErrPermissionsUnsupported")},
		{verb: "make-template", param: "agent", c: tokens("agent rules", "claude (Claude Code)", "codex (Codex)", "cursor (Cursor fresh Linux ACP)", "case-sensitive",
			"ErrTemplateMalformed", "ErrTemplateAgentMissing", "ErrPermissionsUnsupported")},
		{verb: "spawn", param: "extra_env", c: tokens("config-dir variable per agent", "CLAUDE_CONFIG_DIR (Claude Code) or CODEX_HOME (Codex)")},
		{verb: "make-template", param: "extra_env", c: tokens("config-dir variable per agent", "CLAUDE_CONFIG_DIR (Claude Code) or CODEX_HOME (Codex)")},
		{verb: "spawn", c: tokens("launch-timeout retry names the row's agent", "then retry an explicit id with the reuse opt-in and the row's agent, which get shows")},
		{verb: "spawn", c: tokens("held-name retry names the row's agent",
			"spawn the id again with reuse_finished (--reuse-finished on the CLI) and the row's agent")},
		{verb: "kill", c: tokens("live-row step 6 names the row's agent, which get shows",
			"otherwise spawn with reuse_finished (--reuse-finished on the CLI) and the row's agent, which get shows; callers whose ids agent-director mints spawn fresh.")},
		{verb: "make-template", param: "agent_args", prefix: "Default launch arguments for the Template.",
			c: apitest.DescCase{Name: "Template defaults and per-call spelling",
				Require: []string{"Per-call agent_args (on the CLI, spawn's arguments after --) REPLACES"},
				MustNot: agentArgsMustNot,
				Forbid:  []string{"--agent-args", "--claude-args"}}},
		{verb: "spawn", param: "agent_args", prefix: "Launch arguments, one argument per array element.",
			c: apitest.DescCase{Name: "launch arguments and restrictions",
				Require: []string{"Claude refuses --settings, --output-format and print (-p/--print, clusters included)",
					"Session selectors/owned values are refused except on a finished-agent switch", "Exact denied long tokens owned as values always refuse"},
				MustNot: agentArgsMustNot,
				Forbid:  []string{"after the supervisor's own flags"}}},
		{verb: "spawn", param: "agent_args", c: tokens("codex refusals",
			"For a codex agent, refused (ErrSpawnDeniedFlag): a Codex subcommand in command position", "--remote, --remote-auth-token-env",
			"-c/--config keys at, above or under hooks, tui.disable_paste_burst, features.hooks or its alias features.codex_hooks",
			"and --disable hooks or codex_hooks",
			"with disable_ask_user on, also --enable default_mode_request_user_input and the question-tool keys")},
		{verb: "spawn", param: "agent_args", c: apitest.DescCase{Name: "no second flag added, repeats not dropped",
			Require: []string{"agent-director adds --no-alt-screen to run Codex inline. It adds no second --no-daemon, --no-alt-screen, --dangerously-bypass-hook-trust (pre-trust ok) or --enable write_stdin_approval when the arguments already carry one before any --; Codex rejects a flag the arguments themselves repeat."},
			Forbid:  []string{"is dropped", "A repeated --no-daemon"}}},
		{verb: "get", field: "agent_args", exact: "Recorded launch arguments. Pane-only Template settings may be delivered separately and omitted from this list.",
			c: apitest.DescCase{Name: "recorded arguments may omit separately delivered settings",
				MustNot: agentArgsMustNot,
				Forbid:  []string{"--settings", "after the supervisor's own flags"}}},
	}
	for _, p := range []string{"allow", "deny", "ask"} {
		cases = append(cases, textCase{verb: "spawn", param: p, c: apitest.DescCase{Name: "array, repeatable flag on the CLI",
			Require: []string{"permissions." + p + " entries, one per array element (on the CLI, a repeatable flag)"}, Forbid: []string{"Repeated"}}})
	}
	for _, verb := range []string{"spawn", "resume"} {
		cases = append(cases, textCase{verb: verb, c: tokens("names pre_trust", "Returns", "instance_id and pre_trust", "ok, skipped or failed")})
	}
	for _, s := range []struct{ verb, field string }{{"status", "state"}, {"get", "state"}, {"list", "spawns"}} {
		cases = append(cases, textCase{verb: s.verb, field: s.field, c: apitest.DescMissingNotProof()})
	}
	// b.zpv: a permission request never shows needs_intelligence, and list's
	// state filter matches state or displayed_state.
	for _, s := range []struct{ verb, field string }{{"status", "state"}, {"get", "state"}, {"list", "spawns"}} {
		cases = append(cases, textCase{verb: s.verb, field: s.field, c: apitest.DescCase{Name: "no permission timer",
			Require: []string{"A permission request never shows needs_intelligence. Find open prompts through Outstanding Prompts in docs/permissions.md."},
			Forbid:  []string{"its row reads check_permission however long it waits", "keeps its row check_permission however long it waits"}}})
	}
	cases = append(cases, textCase{verb: "list", param: "state", c: apitest.DescCase{Name: "state or displayed_state",
		Require: []string{"A row matches when its state or its displayed_state is one of the values", "Applied before limit."},
		Forbid:  []string{"does not match its raw state"}}})
	for _, verb := range []string{"kill", "resume", "pause", "expire"} {
		cases = append(cases, textCase{verb: verb, c: apitest.DescMissingNotProofShort()})
	}
	for _, s := range []struct{ verb, param string }{
		{"read-pane", "n_lines"}, {"list", "limit"}, {"trail-emit", "bytes_sent"}, {"trail-emit", "bytes_received"},
	} {
		cases = append(cases, textCase{verb: s.verb, param: s.param, c: tokens("negative refused", "A negative value is refused (ErrInvalidFlags).")})
	}
	for _, v := range []apitest.PaneVerb{apitest.PaneReadPane, apitest.PaneSendKeys, apitest.PanePause} {
		def, _ := manifest.Lookup(string(v)) // a missing verb fails at siteText
		cases = append(cases, textCase{verb: string(v), c: apitest.DescPaneManifest(v, def.ErrorNames)})
	}
	cases = append(cases, listLightRowTextCases()...)
	cases = append(cases, listSubagentsTextCases()...)
	return append(cases, busySendTextCases()...)
}

// listLightRowTextCases pins the complete inventory and conditional presence,
// while leaving Full Row descriptions available on get and get-many.
func listLightRowTextCases() []textCase {
	row := tokens("Light Row fields and presence",
		"Matching Light Rows; empty array when none match (never null).",
		"Every row carries exactly instance_id (string, stable row id), state (string, as status: pending, waiting, working, ask_user, check_permission, ended or missing), labels (object of caller-supplied string key/value pairs), agent (string, the agent it runs), family_state (string: working or waiting), state_changed_at (timestamp) and prompt_marker (object or null).",
		"parent_id (string) is omitted for a root row",
		"displayed_state (string: idle_screen or needs_intelligence) is present only while a Displayed State shows",
		"integration_mode (string: pane_only) is present only on Droid and OpenCode rows.",
		"Read any other field with get-many (or get).",
		"State filtering occurs before limit; checks retain the selected IDs even if their state changes.")
	// last_seen_at remains a valid comparison in state_changed_at's advice;
	// it must never become a declared list field again.
	light := []string{"instance_id", "state", "displayed_state", "parent_id", "labels", "agent", "family_state", "state_changed_at", "integration_mode", "prompt_marker"}
	get, _ := manifest.Lookup("get")
	for _, f := range get.ResultFields {
		if !slices.Contains(light, f.Name) {
			if f.Name == "last_seen_at" || f.Name == "since" {
				row.Forbid = append(row.Forbid, f.Name+" (", "carries "+f.Name)
			} else {
				row.Forbid = append(row.Forbid, f.Name)
			}
		}
	}
	return []textCase{
		{verb: "list", c: tokens("Light Row summary and selection", "Light rows; other fields: get-many.", "Filters AND then limit; check fixed IDs. Unordered.")},
		{verb: "list", field: "spawns", c: row},
		{verb: "list", field: "spawns", c: tokens("required nullable Family marker",
			"Each row carries an always-present nullable prompt_marker object: count (int), the number of distinct outstanding relay-on and relay-off prompts in the whole stored Family",
			"owner_ids ([]string), each owner once ordered by its oldest counted prompt then instance_id",
			"The empty marker is {count: 0, owner_ids: []}.",
			"A busy Family read leaves all markers null (unknown, never an all-clear); read again.",
			"Earlier row facts stand; other errors fail the call.",
			"Raw-live owners (neither ended nor missing) reach ancestors through retained ended/missing intermediates.",
			"Filters and limit never narrow Family membership; parent filtering returns direct children, each with its own marker.",
			"Markers follow all rows' own request readings and may differ if facts change.",
			"The marker changes no state filter or family_state.")},
	}
}

// busySendTextCases are busy send's texts (SR-8.1): each option says it
// applies to Covered Agents only and names the refusal other agents get, and
// that its own out-of-box value (wait_turn or false; caller_uuid has none)
// still counts; confirm_from_transcripts says it is experimental; standalone
// force-delivery names its refused success; the lookups read durable facts
// only and say unknown and retention_expired are no permission to resend and
// a store failure is an error.
func busySendTextCases() []textCase {
	cantSend := func(value string) apitest.DescCase {
		c := tokens("Covered Agents only, else ErrCantSend", "Covered Agents only", "ErrCantSend, reason agent_not_covered")
		if value == "" {
			c.MustNot = []string{"included"}
		} else {
			c.Require = append(c.Require, "("+value+" included)")
		}
		return c
	}
	var cases []textCase
	for _, p := range []struct{ name, value string }{{"send_mode", "wait_turn"}, {"confirmed_delivery", "false"}, {"caller_uuid", ""}, {"force", "false"}} {
		cases = append(cases, textCase{verb: "send-keys", param: p.name, c: cantSend(p.value)})
	}
	for _, verb := range []string{"spawn", "resume", "make-template"} {
		for _, p := range []struct{ name, value string }{{"send_mode", "wait_turn"}, {"confirmed_delivery", "false"}, {"confirm_from_transcripts", "false"}} {
			cases = append(cases, textCase{verb: verb, param: p.name, c: cantSend(p.value)})
		}
		cases = append(cases, textCase{verb: verb, param: "confirm_from_transcripts", c: tokens("experimental", "Experimental")})
	}
	// b.7ff: switching delivery can replace or drop the saved Agent Defaults.
	for _, p := range []string{"send_mode", "confirmed_delivery", "confirm_from_transcripts"} {
		cases = append(cases, textCase{verb: "resume", param: p, c: apitest.DescCase{
			Name:    "saved defaults only without a delivery switch",
			Require: []string{"only without a delivery switch", "docs/caller-contract.md#launch-end-resume-and-reuse"},
			Forbid:  []string{"Omitted keeps the conversation's."},
		}})
	}
	cases = append(cases,
		textCase{verb: "pause", param: "only_if_waiting", c: tokens("Covered Agents only, else not pausable",
			"Covered Agents only", "ErrSpawnNotPausable, err_details cause agent_not_covered", "nothing is ended", "false or omitted: today's pause")},
		textCase{verb: "force-delivery", c: tokens("refused success", "success, force_result refused, agent_not_covered")},
		textCase{verb: "force-delivery", field: "force_result", c: tokens("stored per call", "stored before the call returns", "each call stores its own")})
	for _, verb := range []string{"get-force", "get-delivery"} {
		cases = append(cases,
			textCase{verb: verb, c: tokens("durable facts only", "Durable facts only; starts no work.")},
			textCase{verb: verb, field: "lookup", c: tokens("not permission to resend, store failure an error",
				"unknown and retention_expired are not permission to resend", "a store failure is an error, never unknown")})
	}
	return cases
}

// subagentRecordKeys are the keys of each element of list-subagents'
// subagents array, with the type and nullability its text states for each
// (SR-11.4): a "?" marks a key that is null when its value is unknown.
var subagentRecordKeys = []string{
	"subagent_id (string)", "instance_id (string)", "session_id (string?)", "subagent_type (string?)",
	"description (string?)", "model (string?)", "parent_type (string?)", "parent_id (string?)",
	"tool_use_id (string?)", "run_mode (string?)", "first_started_at (timestamp?)", "started_at (timestamp?)",
	"stopped_at (timestamp?)", "lost_at (timestamp?)", "state (string)", "close_reason (string?)",
}

// subagentsTimestampFormat is the sentence naming the format of every
// timestamp in the subagents text, which the text states once.
const subagentsTimestampFormat = "Each timestamp is RFC3339 UTC with millisecond precision (trailing zeros dropped, no fraction on a whole second)."

// listSubagentsTextCases are list-subagents' own texts: tracked's two values,
// and the subagents text's every key with its type and nullability, the value
// sets of state, close_reason, parent_type and run_mode with their meanings,
// the order, the empty array, the description never being prompt text, and the
// timestamp format (SR-11.1, SR-11.4, SR-11.5). Record fields before context
// are agent neutral; context documents agent-specific qualification.
func listSubagentsTextCases() []textCase {
	neutral := apitest.DescCase{Name: "agent neutral", MustNot: []string{
		"Claude", "Claude Code", "Codex", "SubagentStart", "SubagentStop", "agent_id", "agent_type", "transcript_path", "hook_event_name",
	}}
	cases := []textCase{
		{verb: "list-subagents", c: neutral},
		{verb: "list-subagents", param: "instance_id", c: neutral},
		{verb: "list-subagents", field: "tracked", c: neutral},
		{verb: "list-subagents", field: "subagents", beforeContext: true, c: neutral},
		{verb: "list-subagents", field: "tracked", c: tokens("tracked values",
			"false for a row launched before subagent tracking existed, which has no records",
			"false for a row whose launch registers no subagent events", "true for any other row")},
		{verb: "list-subagents", field: "subagents", c: tokens("every record key with type and nullability", subagentRecordKeys...)},
		{verb: "list-subagents", field: "subagents", c: apitest.DescCase{Name: "current-life scope and identity",
			Require: []string{"Every subagent record of the row's current life, across every launch of it", "unique among the records shown for its row"},
			MustNot: []string{"every launch and life", "unique within its row"}}},
		{verb: "list-subagents", field: "subagents", c: tokens("never null, even with no records",
			"Empty array when it has none (never null)", "a field with no known value null")},
		{verb: "list-subagents", field: "subagents", c: tokens("order",
			"Ordered by first_started_at ascending (records with a null first_started_at last), then subagent_id")},
		{verb: "list-subagents", field: "subagents", c: tokens("state values",
			"running (started, neither stopped nor judged lost)", "stopped (its agent reported it finished)",
			"lost (judged gone without a stop report)")},
		{verb: "list-subagents", field: "subagents", c: tokens("close_reason values",
			"null exactly while state is running", "stop_event (its agent reported it finished)",
			"absent_from_snapshot (a snapshot of the agent's running background tasks did not list it)",
			"agent_gone (its agent ended, went missing or began a new launch)")},
		{verb: "list-subagents", field: "subagents", c: tokens("parent_type values",
			"agent (the row's own agent, so parent_id is the row's instance_id)",
			"subagent (another subagent, so parent_id is that subagent's subagent_id)")},
		{verb: "list-subagents", field: "subagents", c: tokens("run_mode values", "background or foreground")},
		{verb: "list-subagents", field: "subagents", c: tokens("description is never prompt text", "never the prompt text")},
		{verb: "list-subagents", field: "subagents", c: tokens("timestamp format", subagentsTimestampFormat)},
	}
	return cases
}

// TestListSubagentsVerbDescription pins list-subagents' Description to one
// sentence of at most 67 bytes (its help entry's whole size, SR-11.1), naming
// both what it returns and the tracked flag.
func TestListSubagentsVerbDescription(t *testing.T) {
	desc := siteText(t, "list-subagents", "", "")
	if len(desc) > 67 {
		t.Errorf("list-subagents Description is %d bytes, want at most 67: %q", len(desc), desc)
	}
	if !strings.HasSuffix(desc, ".") || strings.Contains(strings.TrimSuffix(desc, "."), ".") {
		t.Errorf("list-subagents Description is not exactly one sentence: %q", desc)
	}
	apitest.AssertAgentTextCase(t, "list-subagents description", desc, tokens("what it returns", "subagent records", "tracked"))
}

// TestListSubagentsTimestampFormatOnce pins that the subagents text states the
// timestamp format once, for every timestamp field, not once per field.
func TestListSubagentsTimestampFormatOnce(t *testing.T) {
	text := strings.Split(siteText(t, "list-subagents", "", "subagents"), " context (object)")[0]
	if n := strings.Count(text, "RFC3339"); n != 1 {
		t.Errorf("subagents text names RFC3339 %d times, want once: %q", n, text)
	}
	if n := strings.Count(text, "millisecond precision"); n != 1 {
		t.Errorf("subagents text states millisecond precision %d times, want once: %q", n, text)
	}
}

// TestManifestTextCases runs every manifestTextCases case.
func TestManifestTextCases(t *testing.T) {
	for _, tc := range manifestTextCases() {
		site := strings.TrimSpace(tc.verb + " " + tc.param + tc.field)
		t.Run(site+": "+tc.c.Name, func(t *testing.T) {
			text := siteText(t, tc.verb, tc.param, tc.field)
			if tc.own {
				text = apitest.FindMissingOwnText(text)
			}
			if tc.beforeContext {
				text = strings.Split(text, " context (object)")[0]
			}
			if tc.prefix != "" && !strings.HasPrefix(text, tc.prefix) {
				t.Errorf("%s = %q, want prefix %q", site, text, tc.prefix)
			}
			if tc.exact != "" && text != tc.exact {
				t.Errorf("%s = %q, want %q", site, text, tc.exact)
			}
			apitest.AssertAgentTextCase(t, site, text, tc.c)
		})
	}
}

// claudeOnlyPhrases is Appendix A's list of Claude-only wording, and the old
// Claude-named spellings, that no manifest text may carry (SR-4.4, SR-4.2):
// each verb, param and result field says "the agent", or names its agent where
// only one does something. The old names are refused, never described.
var claudeOnlyPhrases = []string{
	"Launch a tracked Claude Code agent",
	"(Claude Code's SessionStart)",
	"Claude Code tool that triggered the permission request",
	"Pass-through argv to `claude`",
	"via `claude --resume`",
	"Claude Code session UUID, extracted from SessionStart hook's transcript_path",
	"Bake default Claude argv",
	"Claude Code hook payload",
	"claude_instance_id. Required.",
	"claude_instance_id", "claude_args", "claude_session_id",
	"--claude-instance-id", "--claude-args",
}

// TestManifestTextsHaveNoClaudeOnlyPhrases runs claudeOnlyPhrases as MustNot
// over every verb, param and result-field text, the hook's and trail-emit's
// included (SR-4.4).
func TestManifestTextsHaveNoClaudeOnlyPhrases(t *testing.T) {
	c := apitest.DescCase{Name: "no Claude-only wording", MustNot: claudeOnlyPhrases}
	for _, name := range []string{"hook", "trail-emit"} {
		verbOf(t, name) // a missing verb would let the loop below pass vacuously for it
	}
	for _, v := range manifest.Verbs {
		apitest.AssertAgentTextCase(t, v.Name+" description", v.Description, c)
		for _, p := range v.Params {
			apitest.AssertAgentTextCase(t, v.Name+" param "+p.Name, p.Description, c)
		}
		for _, f := range v.ResultFields {
			apitest.AssertAgentTextCase(t, v.Name+" result field "+f.Name, f.Description, c)
		}
	}
}

// recordingTB records that a check failed, instead of failing the test.
type recordingTB struct {
	testing.TB
	failed bool
}

func (r *recordingTB) Helper()               {}
func (r *recordingTB) Errorf(string, ...any) { r.failed = true }

// TestClaudeOnlyPhrasesMatch keeps the check above from passing vacuously: the
// phrase list flags a text that carries one of its phrases.
func TestClaudeOnlyPhrasesMatch(t *testing.T) {
	probe := &recordingTB{}
	apitest.AssertAgentTextCase(probe, "probe", "Launch a tracked Claude Code agent in a new tmux session.",
		apitest.DescCase{Name: "probe", MustNot: claudeOnlyPhrases})
	if !probe.failed {
		t.Error("claudeOnlyPhrases did not flag \"Launch a tracked Claude Code agent\"; the MustNot check would pass vacuously")
	}
}

// TestManifestTextsNameNoSessionEndingCommand runs the helper's forbidden-only
// check over every verb, param and result-field description (SR-1.4, SR-6.8).
func TestManifestTextsNameNoSessionEndingCommand(t *testing.T) {
	for _, v := range manifest.Verbs {
		apitest.AssertAgentText(t, v.Name+" description", v.Description)
		for _, p := range v.Params {
			apitest.AssertAgentText(t, v.Name+" param "+p.Name, p.Description)
		}
		for _, f := range v.ResultFields {
			apitest.AssertAgentText(t, v.Name+" result field "+f.Name, f.Description)
		}
	}
}

// liveRowWants lists the verbs whose description states SR-18.6's live-row
// sequence or points to it (decision-0930b Q6), and the case it passes;
// every other verb carries neither.
var liveRowWants = map[string]struct {
	sequences, pointers int
	desc                func() apitest.DescCase
}{
	"kill":  {sequences: 1, desc: apitest.DescLiveRowSequence},
	"sweep": {pointers: 1, desc: apitest.DescLiveRowPointer},
	"spawn": {pointers: 1, desc: apitest.DescLiveRowPointer},
}

// TestLiveRowSequencePerVerb pins SR-18.6 (AC-DOC-05) on every verb: only kill
// states the short form, and find-missing and spawn only point to it.
func TestLiveRowSequencePerVerb(t *testing.T) {
	for verb := range liveRowWants {
		verbOf(t, verb)
	}
	for _, v := range manifest.Verbs {
		want := liveRowWants[v.Name]
		if n := apitest.LiveRowSequenceCount(v.Description); n != want.sequences {
			t.Errorf("%s description states the live-row sequence %d times; want %d", v.Name, n, want.sequences)
		}
		if n := apitest.LiveRowPointerCount(v.Description); n != want.pointers {
			t.Errorf("%s description carries the live-row pointer %d times; want %d", v.Name, n, want.pointers)
		}
		if want.desc != nil {
			apitest.AssertAgentTextCase(t, v.Name+" description", v.Description, want.desc())
		}
	}
}

// TestSweepKeepsErrProbeUnsupported: although sweep's Description says it is
// never returned, ErrProbeUnsupported stays in sweep's and find-missing's
// ErrorNames, which client error mapping relies on (b.x9o F11).
func TestSweepKeepsErrProbeUnsupported(t *testing.T) {
	for _, verb := range []string{"sweep", "find-missing"} {
		if !slices.Contains(verbOf(t, verb).ErrorNames, "ErrProbeUnsupported") {
			t.Errorf("%s.ErrorNames lacks ErrProbeUnsupported", verb)
		}
	}
}

// TestReuseReservedLists: make-template's Description and docs/settings.md's
// reserved section name the reuse opt-in by its manifest name (SR-18.16).
func TestReuseReservedLists(t *testing.T) {
	const name = "reuse_finished"
	if desc := siteText(t, "make-template", "", ""); !strings.Contains(desc, name) {
		t.Errorf("make-template description does not reserve %s: %q", name, desc)
	}
	_, thisFile, _, _ := runtime.Caller(0)
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(thisFile), "..", "..", "..", "docs", "settings.md"))
	if err != nil {
		t.Fatalf("read docs/settings.md: %v", err)
	}
	_, rest, ok := strings.Cut(string(raw), "\n### Reserved per-invocation params\n")
	if !ok {
		t.Fatal("docs/settings.md has no \"Reserved per-invocation params\" section")
	}
	if section, _, _ := strings.Cut(rest, "\n#"); !strings.Contains(section, "`"+name+"`") {
		t.Errorf("docs/settings.md reserved per-invocation params do not list `%s`: %q", name, section)
	}
}

// TestGoDocStatements pins Client Go doc prose: Kill's unusable-name ErrInternal
// trigger (SR-1.7) and repeated-Kill limitation (decision-0930b Q5); missing is
// not proof of death on FindMissing, Expire, Kill and Resume (SR-18.2); and
// Spawn's ErrInstanceIdCollision bullet's full collision text (SR-18.9).
func TestGoDocStatements(t *testing.T) {
	apitest.AssertDescription(t, clientGoDocProse(t, "Kill"), apitest.DescKillInternalTrigger())
	apitest.AssertDescription(t, clientGoDocProse(t, "Kill"), apitest.DescKillRepeatedAfterLastSession("Kill"))
	for _, method := range []string{"FindMissing", "Expire", "Kill", "Resume"} {
		doc := strings.Join(strings.Fields(clientMethodDoc(t, method)), " ")
		apitest.AssertAgentTextCase(t, "Go doc of (*Client)."+method, doc, apitest.DescMissingNotProof())
	}
	apitest.AssertAgentTextCase(t, "(*Client).Spawn Errors: ErrInstanceIdCollision", goDocErrorBulletText(t, "Spawn", "ErrInstanceIdCollision"),
		apitest.DescInstanceIDCollision(apitest.CollisionSite{Full: true}))
}
