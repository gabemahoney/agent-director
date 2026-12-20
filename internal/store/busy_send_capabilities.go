package store

import (
	"bytes"
	"fmt"
	"math"
	"strings"
	"unicode/utf8"
)

// The published busy-send capability table (SR-1.6, SR-5.6): per provider, the
// Send Modes it offers, each mode's Message, prompt and text-kind limits, the
// per-agent held limits, its force admission, limits and force-state table
// (SR-4.4), and its Confirm From Transcripts capability (SR-4.5). It is the
// authoring definition for new Launch snapshots and this binary's route
// metadata. Admission and projection read the immutable snapshot. Packing
// retains its numerical limits; startup/resume select the captured hook
// executable's compiled wrapping for that invocation (ClaudeRewakeMode).
// New Launch admission limits may differ, but a covering table and route must
// keep every whole Message any earlier Launch in the retained conversation
// could accept deliverable at every applicable boundary, including Wait Turn
// and force after resume. Retained custody is never re-admitted or rewritten.
// Every value counts UTF-8 bytes: a byte count is never below the UTF-16 length
// Claude Code counts, so Claude's prompt limit stays under the 10,000-character
// point at which Claude may show a preview in place of hook text (O4). These
// are policy, not a measured maximum.

// BusySendTextKind is the text a mode accepts, a code get publishes.
type BusySendTextKind string

// BusySendTextUTF8TabLF is valid UTF-8 with no NUL and no C0 control
// character other than TAB and LF. A CR is refused, never stripped (SR-1.2).
const BusySendTextUTF8TabLF BusySendTextKind = "utf8_tab_lf"

// BusySendModeLimits are one offered Send Mode's published limits.
type BusySendModeLimits struct {
	Mode BusySendMode
	// MeasureKind fixes the stored arithmetic, including literal wrapping
	// with empty prefix/suffix/escapes. Empty is only for unpersisted callers.
	MeasureKind BusySendMeasureKind
	// MessageBytes is the most bytes of one Message's own text; separators and
	// wrappers do not count (SR-1.6).
	MessageBytes int64
	// PromptBytes is the most bytes of one complete rendered prompt: each
	// Message's separator, the gaps between Messages and the route's wrapper.
	PromptBytes int64
	// WrapperBytes is the budget for what the route's fixed wrapper adds to
	// one prompt: Wrapping's prefix and suffix stay within it, so a Message
	// at MessageBytes with no text the provider escapes always fits a prompt
	// alone. The wrapper_budget measure counts the body plus this budget;
	// literal_escapes uses Wrapping even when its literal fields are empty.
	WrapperBytes int64
	// Wrapping is the provider's exact transformation of a prompt body as the
	// agent receives it (Measure); zero for a mode with none recorded.
	Wrapping BusySendWrapping
	TextKind BusySendTextKind
}

// BusySendMeasureKind has permanent closed meanings in the core.
type BusySendMeasureKind string

const (
	BusySendMeasureWrapperBudget  BusySendMeasureKind = "wrapper_budget"
	BusySendMeasureLiteralEscapes BusySendMeasureKind = "literal_escapes"
)

// BusySendWrapping is the provider's exact transformation of one prompt body
// as the agent receives it: the fixed text around it and the substitutions
// inside it. Its measure is what the prompt limit counts (SR-1.6, SR-2.3);
// the route that delivers the body and the reader of the agent's own sighting
// of it (SR-3.5) use the same envelope and unrecoverable-escape definition.
// Claude's additional sighting-only body escapes are separate: recognizing
// them must not change a stored measure or admission limit.
type BusySendWrapping struct {
	Prefix, Suffix string
	Escapes        []BusySendEscape
}

// BusySendEscape is one substitution the provider makes inside a body: every
// occurrence of Raw is shown as Escaped. Permanent literal measures require
// nonempty Raw with no ASCII digit or LF, and Escaped cannot be shorter.
// Digits and LF divide the rendered body into fragments that Raw cannot
// cross. Adding a Message changes only separator ordinal digits in existing
// fragments' boundaries; the fragments themselves and their occurrence
// counts stay unchanged. New fragments add only nonnegative expansion, and
// body bytes never decrease. This preserves the partitioner's monotone fit
// assumption even as separator ordinal widths grow. Prefix/suffix bytes are
// fixed and are not subject to escapes. See busySendLaunchEscapesDDL for the
// matching byte-level storage checks.
type BusySendEscape struct {
	Raw, Escaped string
}

func validBusySendEscape(e BusySendEscape) bool {
	return e.Raw != "" && !strings.ContainsAny(e.Raw, "0123456789\n") && len(e.Escaped) >= len(e.Raw)
}

// Measure is the byte length of body as the agent receives it: Prefix, the
// body with every occurrence of each escape's Raw counted as its Escaped,
// and Suffix.
func (w BusySendWrapping) Measure(body []byte) int64 {
	n := busySendAddBytes(int64(len(body)), int64(len(w.Prefix)))
	n = busySendAddBytes(n, int64(len(w.Suffix)))
	for _, e := range w.Escapes {
		if !validBusySendEscape(e) {
			return -1
		}
		count, delta := int64(bytes.Count(body, []byte(e.Raw))), int64(len(e.Escaped)-len(e.Raw))
		if delta != 0 && count > math.MaxInt64/delta {
			return -1
		}
		n = busySendAddBytes(n, count*delta)
	}
	return n
}

// -1 cannot be a valid size; admission and partitioning refuse it rather
// than letting overflow turn an oversized prompt into an admissible one.
func busySendAddBytes(a, b int64) int64 {
	if a < 0 || b < 0 || a > math.MaxInt64-b {
		return -1
	}
	return a + b
}

// zero reports whether no wrapping is recorded.
func (w BusySendWrapping) zero() bool {
	return w.Prefix == "" && w.Suffix == "" && len(w.Escapes) == 0
}

// Measure is the complete size of a prompt with body, using MeasureKind's
// permanent arithmetic. An empty kind retains the legacy inference only for
// unpersisted callers; stored snapshots always name their measure explicitly.
// It is a BusySendPromptMeasure, returning -1 for an unrepresentable size.
func (l BusySendModeLimits) Measure(body []byte) int64 {
	if l.MeasureKind == BusySendMeasureWrapperBudget || (l.MeasureKind == "" && l.Wrapping.zero()) {
		return busySendAddBytes(int64(len(body)), l.WrapperBytes)
	}
	if l.MeasureKind != "" && l.MeasureKind != BusySendMeasureLiteralEscapes {
		return -1
	}
	return l.Wrapping.Measure(body)
}

// BusySendCapabilities is one provider's row of the table.
type BusySendCapabilities struct {
	Provider string
	// HeldCount and HeldBytes are the per-agent held reservation limits: the
	// Messages, and their text bytes, of accepted custody that can still
	// return to Held (SR-1.6).
	HeldCount int64
	HeldBytes int64
	// Modes are the offered Send Modes, in published order.
	Modes []BusySendModeLimits
	// ForceAdmission is the route's qualified admission event for a force's
	// issued prompt (SR-4.3, SR-4.4), "" when the route has none: a force
	// whose issued prompt is unadmitted at its call's end is then failed
	// admission_unknown rather than pending, since no admission can arrive.
	ForceAdmission BusySendAdmissionKind
	// ForceLimits are the named limits of that admission evidence (SR-3.5)
	// and ForceStates the route's force-state table (SR-4.4), each in
	// published order; none without ForceAdmission. They describe measured
	// behaviour only: they grant no issue or admission authority, promise no
	// time and never stand for a force's recorded outcome and reason.
	ForceLimits []BusySendForceLimit
	ForceStates []BusySendForceStateOutcome
	// ConfirmFromTranscripts is what the experimental Confirm From
	// Transcripts setting can add to the provider's force evidence, whatever
	// the setting (SR-4.5), and ConfirmFromTranscriptsReason why ("" for
	// none recorded).
	ConfirmFromTranscripts       BusySendConfirmCapability
	ConfirmFromTranscriptsReason BusySendConfirmReason
}

// BusySendForceLimit is a named limit of a route's force admission evidence
// (SR-3.5), a code get publishes: duplicate unresolved prompt texts bind to
// none, a text whose escaping cannot be undone exactly gives no evidence, and
// a user's own hook that blocks or rewrites the prompt after AD's sighting is
// not detected.
type BusySendForceLimit string

const (
	BusySendForceLimitDuplicateText         BusySendForceLimit = "duplicate_text"
	BusySendForceLimitUnrecoverableEscaping BusySendForceLimit = "unrecoverable_escaping"
	BusySendForceLimitUserHookAfterSighting BusySendForceLimit = "user_hook_after_sighting"
)

// BusySendForceState is the agent's state when a force is made, a code get
// publishes (SR-4.4).
type BusySendForceState string

const (
	BusySendForceStateIdle             BusySendForceState = "idle"
	BusySendForceStateToolRunning      BusySendForceState = "tool_running"
	BusySendForceStateBetweenTools     BusySendForceState = "between_tools"
	BusySendForceStatePermissionDialog BusySendForceState = "permission_dialog"
	BusySendForceStatePlanDialog       BusySendForceState = "plan_dialog"
	BusySendForceStateCompacting       BusySendForceState = "compacting"
	BusySendForceStateNotStarted       BusySendForceState = "not_started"
	BusySendForceStateEnded            BusySendForceState = "ended"
)

// BusySendForceStateOutcome is one row of a route's force-state table
// (SR-4.4): a force made in State, as measured, is handed_over at once,
// pending first (handed_over on the agent's later sighting) or refused with
// its Messages Held. Reason is an existing force reason: the outcome's own for
// handed_over and refused, the wait cause for pending. Any force whose
// sighting arrives after its call returns reports pending, whatever its row.
type BusySendForceStateOutcome struct {
	State   BusySendForceState
	Outcome BusySendForceOutcome
	Reason  BusySendForceReason
}

// BusySendConfirmCapability is whether Confirm From Transcripts can confirm
// a force for a provider (SR-4.5), a code get publishes.
type BusySendConfirmCapability string

const (
	BusySendConfirmCanConfirm    BusySendConfirmCapability = "can_confirm"
	BusySendConfirmNotNeeded     BusySendConfirmCapability = "not_needed"
	BusySendConfirmCannotConfirm BusySendConfirmCapability = "cannot_confirm"
)

// BusySendConfirmReason is why a provider's Confirm From Transcripts
// capability is what it is, a code get publishes. hook_sighting_first: AD's
// own UserPromptSubmit sighting preceded the native input record in every
// measured state, so a transcript match is never a force's last missing
// evidence (Research b.p8z / t1.p8z.9e, Claude Code 2.1.309).
type BusySendConfirmReason string

const BusySendConfirmHookSightingFirst BusySendConfirmReason = "hook_sighting_first"

// Claude Code's Wait Turn limits (E2 decision 4, 2026-11-14), with the
// complete-prompt limit raised to 9,600 bytes by Plan b.xis decision 12 as
// the MI updated it, so a valid Message at the text limit always fits a
// prompt alone (SR-1.6; claudeWaitTurn).
const (
	claudeWaitTurnMessageBytes = 8_000
	claudeWaitTurnPromptBytes  = 9_600
	claudeHeldCount            = 1_000
	claudeHeldBytes            = claudeHeldCount * claudeWaitTurnMessageBytes
)

// claudeWakeWrapping is how Claude Code shows a Wait Turn prompt that route A
// hands over as an asyncRewake FileChanged hook's exit-2 text (Main Agent
// decisions 10 and 12): the measured prefix naming the hook by its event, the
// measured suffix, and its escaping of two reserved closing tags (Research
// b.p8z / t1.p8z.9e, Claude Code 2.1.309). Each escape's result may also be
// literal input, so a body that shows one cannot be undone exactly.
var claudeWakeWrapping = BusySendWrapping{
	Prefix: "<task-notification>\n<summary>Stop hook feedback</summary>\n</task-notification>\n<system-reminder>\n" +
		`Stop hook blocking error from command "FileChanged": `,
	Suffix: "\n</system-reminder>",
	Escapes: []BusySendEscape{
		{Raw: "</system-reminder>", Escaped: "&lt;/system-reminder>"},
		{Raw: "</task-notification>", Escaped: `<\/task-notification>`},
	},
}

// claudeWakeSightingTagRule names a lowercase ASCII tag and its escaped opening
// and closing prefixes, excluding the name. Matching ignores ASCII case. An
// empty prefix leaves that form raw. These rules never measure prompt size.
type claudeWakeSightingTagRule struct {
	name, open, close string
}

// Experimental, User-approved exception (U7, rule applied 2026-12-19):
// Claude Code 2.1.352's undocumented wake renderer escapes these reserved tags
// (job j20261219213646-b5b2a4, FileChanged and SessionStart). The 2.1.345
// transcripts agree on their observed subset; keep the list-of-sets shape for
// other versions' measurements.
// Keep them separate from BusySendWrapping.Escapes: they must change neither
// stored size measures nor admission/packing. Each set renders a whole body;
// alternatives must never be combined into per-tag choices or partial mixtures.
var claudeWakeSightingRuleSets = [][]claudeWakeSightingTagRule{{
	{name: "summary", open: `<\`, close: `<\/`},
	{name: "status", open: `<\`, close: `<\/`},
	{name: "task-id", open: `<\`, close: `<\/`},
	{name: "tool-use-id", open: `<\`, close: `<\/`},
	{name: "task-type", open: `<\`, close: `<\/`},
	{name: "output-file", open: `<\`, close: `<\/`},
	{name: "task-notification", open: `<\`, close: `<\/`},
	{name: "system-reminder", open: "&lt;", close: "&lt;/"},
	{name: "local-command-stdout", open: `<\`, close: `<\/`},
	{name: "local-command-stderr", open: `<\`, close: `<\/`},
	{name: "local-command-caveat", open: `<\`, close: `<\/`},
	{name: "bash-input", open: `<\`, close: `<\/`},
	{name: "command-name", open: `<\`, close: `<\/`},
	{name: "command-message", open: `<\`, close: `<\/`},
	{name: "tick", open: `<\`, close: `<\/`},
	{name: "fork-boilerplate", open: `<\`, close: `<\/`},
	{name: "mcp-polling-update", open: `<\`, close: `<\/`},
}}

// renderClaudeWakeSighting makes one left-to-right pass over the original
// body. Names retain their case; openings allow JavaScript whitespace before
// the name, closings allow none. Both retain the byte after the name. Emitted
// output is never scanned, so look-escaped tags remain unchanged.
func renderClaudeWakeSighting(body []byte, rules []claudeWakeSightingTagRule) []byte {
	rendered := make([]byte, 0, len(body))
	for i := 0; i < len(body); {
		if body[i] == '<' {
			nameStart := i + 1
			closing := nameStart < len(body) && body[nameStart] == '/'
			if closing {
				nameStart++
			} else {
				for nameStart < len(body) {
					r, size := utf8.DecodeRune(body[nameStart:])
					if !claudeWakeSightingOpeningSpace(r) {
						break
					}
					nameStart += size
				}
			}
			matched := false
			for _, rule := range rules {
				end := nameStart + len(rule.name)
				if end > len(body) || !claudeWakeSightingNameMatches(body[nameStart:end], rule.name) ||
					!claudeWakeSightingNameBoundary(body[end:]) {
					continue
				}
				prefix := rule.open
				if closing {
					prefix = rule.close
				}
				if prefix == "" {
					continue
				}
				rendered = append(rendered, prefix...)
				if !closing {
					rendered = append(rendered, body[i+1:nameStart]...)
				}
				rendered = append(rendered, body[nameStart:end]...)
				i, matched = end, true
				break
			}
			if matched {
				continue
			}
		}
		rendered = append(rendered, body[i])
		i++
	}
	return rendered
}

// claudeWakeSightingNameMatches folds only ASCII case against a lowercase rule.
func claudeWakeSightingNameMatches(name []byte, want string) bool {
	if len(name) != len(want) {
		return false
	}
	for i, b := range name {
		if b >= 'A' && b <= 'Z' {
			b += 'a' - 'A'
		}
		if b != want[i] {
			return false
		}
	}
	return true
}

// claudeWakeSightingNameBoundary excludes ASCII name bytes; end of body matches.
func claudeWakeSightingNameBoundary(tail []byte) bool {
	if len(tail) == 0 {
		return true
	}
	b := tail[0]
	return !(b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z' || b >= '0' && b <= '9' || b == '_' || b == '-')
}

// claudeWakeSightingOpeningSpace matches JavaScript's \s, including its Unicode
// space/line terminators and BOM, not Go's different Unicode space set.
func claudeWakeSightingOpeningSpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', '\u00a0', '\u1680',
		'\u2028', '\u2029', '\u202f', '\u205f', '\u3000', '\ufeff':
		return true
	default:
		return r >= '\u2000' && r <= '\u200a'
	}
}

// claudeWakeSightingMatches compares a retained candidate with the observed
// body after the hook's exact envelope and unrecoverable-escape checks. The
// raw body and each rule set's fully escaped form count as one candidate;
// partial mixtures match none. RecordBusySendSighting must compare every
// awaiting candidate before admitting one, because a literal escaped form can
// collide with a different candidate's rendering.
func claudeWakeSightingMatches(body, observed []byte) bool {
	if bytes.Equal(body, observed) {
		return true
	}
	for _, rules := range claudeWakeSightingRuleSets {
		if bytes.Equal(renderClaudeWakeSighting(body, rules), observed) {
			return true
		}
	}
	return false
}

// ClaudeRewakeMode keeps a Launch's limits but selects its callback's rendering.
// b.ar9: 2.1.332 job j20261210023757-a95e86 measured the SessionStart prefixes
// below. Equal escapes are an inference from the shared exit-2 renderer,
// checked by the real-provider regression. Only the owned hook packs/sights
// startup work: its immutable captured executable also composed that Launch's
// settings (installversion.CaptureExecutable), so that image is this wrapping's
// snapshot. No later binary's table replaces the stored ordinary mode measure;
// no schema or per-Launch wrapping records are added.
func ClaudeRewakeMode(limits BusySendModeLimits, source BusySendClaimSource) (BusySendModeLimits, bool) {
	if source == "" {
		return limits, true
	}
	if limits.Mode != BusySendWaitTurn {
		return BusySendModeLimits{}, false
	}
	var event string
	switch source {
	case BusySendClaimClaudeStartup:
		event = "SessionStart:startup"
	case BusySendClaimClaudeResume:
		event = "SessionStart:resume"
	default:
		return BusySendModeLimits{}, false
	}
	limits.MeasureKind = BusySendMeasureLiteralEscapes
	limits.Wrapping = BusySendWrapping{
		Prefix: "<task-notification>\n<summary>Stop hook feedback</summary>\n</task-notification>\n<system-reminder>\n" +
			`Stop hook blocking error from command "` + event + `": `,
		Suffix:  claudeWakeWrapping.Suffix,
		Escapes: append([]BusySendEscape(nil), claudeWakeWrapping.Escapes...),
	}
	return limits, true
}

// claudeWaitTurn is Claude Code's Wait Turn. Its wrapper budget is what a
// Message at the text limit leaves of the prompt after its own separator;
// claudeWakeWrapping's fixed text and its escaping are counted exactly. A
// valid Message at the text limit always fits a prompt alone: its worst case,
// text made entirely of </system-reminder>, renders to 8,000 + 33 separator +
// 169 wrapper + 1,332 escaping = 9,534 bytes, under the 9,600-byte limit.
// Admission's prompt_size refusal stays as a guard against a later change to
// this table; under these figures no valid single Message reaches it.
var claudeWaitTurn = BusySendModeLimits{
	Mode:         BusySendWaitTurn,
	MeasureKind:  BusySendMeasureLiteralEscapes,
	MessageBytes: claudeWaitTurnMessageBytes,
	PromptBytes:  claudeWaitTurnPromptBytes,
	WrapperBytes: claudeWaitTurnPromptBytes - claudeWaitTurnMessageBytes - int64(len(BusySendSeparator(1, 1))),
	Wrapping:     claudeWakeWrapping,
	TextKind:     BusySendTextUTF8TabLF,
}

// claudeSteerWrapping is how Claude Code shows a Steer Turn prompt that a
// parent PostToolBatch hook returns as its additionalContext (SR-1.6): no
// fixed text around the body, and its escaping of the two reserved
// system-reminder tags, each shown as &lt;... (Research b.87a / t1.87a.12 P6:
// on the 1,900-byte multiline Unicode and tag corpus both tags were escaped
// and the delivered context grew 1,700 to 1,706 bytes). AD emits the body
// unchanged; this counts what Claude makes of it. These are measured
// transformations under O4's qualification, not a guarantee of Claude's: a
// later change E8 measures changes this table only. The JSON quoting of the
// hook's output is not part of what the agent receives, so it is not counted.
var claudeSteerWrapping = BusySendWrapping{
	Escapes: []BusySendEscape{
		{Raw: "<system-reminder>", Escaped: "&lt;system-reminder>"},
		{Raw: "</system-reminder>", Escaped: "&lt;/system-reminder>"},
	},
}

// claudeSteerTurn is Claude Code's Steer Turn, handed over at a parent tool
// boundary as PostToolBatch additionalContext. Its Message limit is Wait
// Turn's, so changing a Message's mode never changes what a caller may send,
// and its prompt limit is too: Claude shows additionalContext over 10,000
// characters as a preview instead (P6: exact through 10,000, nothing at
// 10,001), and a byte count is never below that character count. Its wrapper
// budget is Wait Turn's, of which this route's fixed text uses none. A valid
// Message at the text limit always fits a prompt alone: the escapes add 3
// bytes per tag, at most for text made of the shorter tag, 470 of
// <system-reminder> in 8,000 bytes, which renders to 8,000 + 33 separator +
// 1,410 escaping = 9,443 bytes, under 9,600. A Steer Turn Message still Held
// at turn end goes in a Wait Turn prompt, which it fits alone as any Message
// at the same text limit does (claudeWaitTurn).
var claudeSteerTurn = BusySendModeLimits{
	Mode:         BusySendSteerTurn,
	MeasureKind:  BusySendMeasureLiteralEscapes,
	MessageBytes: claudeWaitTurnMessageBytes,
	PromptBytes:  claudeWaitTurnPromptBytes,
	WrapperBytes: claudeWaitTurn.WrapperBytes,
	Wrapping:     claudeSteerWrapping,
	TextKind:     BusySendTextUTF8TabLF,
}

// claudeForceStates is Claude Code's force-state table (E5 Main Agent
// decision 4): its keyless forced wake reaches the next input boundary in a
// busy, Dialog or compaction state without answering the Dialog, and AD's
// own UserPromptSubmit sighting of the prompt, delayed behind the turn, the
// Dialog or the compaction, admits it (SR-4.4; Research b.p8z / t1.p8z.9e,
// Claude Code 2.1.309). A Launch not yet started or ended refuses.
var claudeForceStates = []BusySendForceStateOutcome{
	{BusySendForceStateIdle, BusySendForceHandedOver, BusySendForceAdmitted},
	{BusySendForceStateToolRunning, BusySendForcePending, BusySendForceTurnRunning},
	{BusySendForceStateBetweenTools, BusySendForcePending, BusySendForceTurnRunning},
	{BusySendForceStatePermissionDialog, BusySendForcePending, BusySendForceDialog},
	{BusySendForceStatePlanDialog, BusySendForcePending, BusySendForceDialog},
	{BusySendForceStateCompacting, BusySendForcePending, BusySendForceCompaction},
	{BusySendForceStateNotStarted, BusySendForceRefused, BusySendForceAgentStarting},
	{BusySendForceStateEnded, BusySendForceRefused, BusySendForceLaunchEnded},
}

// claudeForceLimits are the named limits of Claude's sighting (SR-3.5).
var claudeForceLimits = []BusySendForceLimit{BusySendForceLimitDuplicateText, BusySendForceLimitUnrecoverableEscaping,
	BusySendForceLimitUserHookAfterSighting}

var busySendCapabilityTable = []BusySendCapabilities{{
	Provider:                     AgentClaude,
	HeldCount:                    claudeHeldCount,
	HeldBytes:                    claudeHeldBytes,
	Modes:                        []BusySendModeLimits{claudeWaitTurn, claudeSteerTurn},
	ForceAdmission:               BusySendAdmissionPromptSighting,
	ForceLimits:                  claudeForceLimits,
	ForceStates:                  claudeForceStates,
	ConfirmFromTranscripts:       BusySendConfirmNotNeeded,
	ConfirmFromTranscriptsReason: BusySendConfirmHookSightingFirst,
}}

// BusySendCapabilitiesFor returns this binary's authoring/route table row.
// A provider without a local row has no modes or limits and cannot confirm
// from transcripts. That absence says nothing about an existing Launch's
// admission capabilities: runtime admission and projection read its snapshot.
// The caller gets its own copy, including all literal escapes.
func BusySendCapabilitiesFor(provider string) BusySendCapabilities {
	c := BusySendCapabilities{ConfirmFromTranscripts: BusySendConfirmCannotConfirm}
	for _, row := range busySendCapabilityTable {
		if row.Provider == provider {
			c = row
		}
	}
	c.Provider = provider
	c.Modes = append([]BusySendModeLimits(nil), c.Modes...)
	for i := range c.Modes {
		c.Modes[i].Wrapping.Escapes = append([]BusySendEscape(nil), c.Modes[i].Wrapping.Escapes...)
	}
	c.ForceLimits = append([]BusySendForceLimit(nil), c.ForceLimits...)
	c.ForceStates = append([]BusySendForceStateOutcome(nil), c.ForceStates...)
	return c
}

// Mode returns mode's limits, and false when the provider does not offer it.
func (c BusySendCapabilities) Mode(mode BusySendMode) (BusySendModeLimits, bool) {
	for _, m := range c.Modes {
		if m.Mode == mode {
			return m, true
		}
	}
	return BusySendModeLimits{}, false
}

// BusySendSeparator is the line AD writes before the nth of a prompt's m
// Messages (SR-2.3); two LF bytes separate one Message from the next.
func BusySendSeparator(n, m int) string {
	return fmt.Sprintf("[agent-director: message %d of %d]\n", n, m)
}

// SinglePromptBytes is the complete size of a prompt carrying text alone: its
// separator and text, measured as the mode's route delivers them (Measure).
func (l BusySendModeLimits) SinglePromptBytes(text []byte) int64 {
	return l.Measure(RenderBusySendPromptBody([][]byte{text}))
}

// Accepts reports whether text is of the mode's text kind. An unknown kind
// accepts nothing.
func (l BusySendModeLimits) Accepts(text []byte) bool {
	if l.TextKind != BusySendTextUTF8TabLF || !utf8.Valid(text) {
		return false
	}
	for _, b := range text {
		if b < 0x20 && b != '\t' && b != '\n' {
			return false
		}
	}
	return true
}
