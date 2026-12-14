package config

// TemplateFile is the on-disk TOML shape of a spawn template
// (SRD §10.2). Fields mirror the per-call spawn params with four
// deliberate omissions:
//
//   - template            — recursion would be ill-defined.
//   - instance_id  — must be per-invocation (uniqueness).
//   - tmux_session_name   — must be per-invocation (derived from id).
//   - reuse_finished      — applies to one spawn call only (SR-18.10).
//
// Agent (claude, codex, cursor, droid or opencode, case-sensitive) is the agent the template's
// agent_args belong to and the one a spawn that names none takes (SR-1.2,
// SR-2.1); a template that names none supplies none.
//
// All fields are optional in the file; absent fields fall back to the
// per-call value (which itself may fall back to config defaults). The
// TOML library represents an absent map as nil and an empty `[...]`
// as a zero-length slice — Merge distinguishes them by nil-ness, so
// the file's emptiness is faithfully preserved through the round-trip.
//
// SendMode, ConfirmedDelivery and ConfirmFromTranscripts are busy send's
// Agent Defaults and SR-4.5's experimental setting: nil when the file has no
// such key, so an absent key never reads as an explicit false or wait_turn.
type TemplateFile struct {
	CWD                 string               `toml:"cwd,omitempty"`
	RelayMode           string               `toml:"relay_mode,omitempty"`
	Agent               string               `toml:"agent,omitempty"`
	AgentArgs           []string             `toml:"agent_args,omitempty"`
	ExtraEnv            map[string]string    `toml:"extra_env,omitempty"`
	AgentDirectorLabels map[string]string    `toml:"labels,omitempty"`
	Permissions         *TemplatePermissions `toml:"permissions,omitempty"`
	// Delivery selects busy_send or typed for a Claude launch; nil inherits.
	Delivery               *string `toml:"delivery,omitempty"`
	SendMode               *string `toml:"send_mode,omitempty"`
	ConfirmedDelivery      *bool   `toml:"confirmed_delivery,omitempty"`
	ConfirmFromTranscripts *bool   `toml:"confirm_from_transcripts,omitempty"`
}

// templateMapTables names TemplateFile's tables that decode into a Go map:
// the decoder keeps the names of their keys as written, so LoadTemplate's
// caseVariantRefusal leaves those names' letter case alone (FOO and foo under
// [extra_env] are two environment variables). Keep it in step with the map
// fields above.
var templateMapTables = []string{"extra_env", "labels"}

// TemplatePermissions mirrors the SRD §6.1 three-arrays surface. Each
// slice survives the TOML round-trip and feeds Merge's leaf-array
// concat path.
type TemplatePermissions struct {
	Allow []string `toml:"allow,omitempty"`
	Deny  []string `toml:"deny,omitempty"`
	Ask   []string `toml:"ask,omitempty"`
}

// The agents a template, a spawn call or a row can name. The values are
// the store's row agent constants;
// config cannot import the store, so it holds its own copy for validating
// template and call input.
const (
	AgentClaude   = "claude"
	AgentCodex    = "codex"
	AgentCursor   = "cursor"
	AgentDroid    = "droid"
	AgentOpenCode = "opencode"
)

// agentCapabilities owns agent membership and fixed terminal capabilities.
// Keep this dependency-free so hooks can use it without launch, tmux or probe
// machinery; internal/spawn supplies each lane agent's launch adapter.
var agentCapabilities = map[string]struct {
	paneOnly       bool
	typedEnterCSIu bool
}{
	// b.sk9: CSI-u keeps the submit key separate from preceding literal text
	// even when Claude reads both terminal writes together.
	AgentClaude:   {typedEnterCSIu: true},
	AgentCodex:    {},
	AgentCursor:   {},
	AgentDroid:    {paneOnly: true},
	AgentOpenCode: {paneOnly: true},
}

// ValidAgent reports whether a is exactly claude, codex, cursor, droid or opencode. The match is
// case-sensitive and the empty string is not an agent (it means none given).
func ValidAgent(a string) bool {
	_, ok := agentCapabilities[a]
	return ok
}

// AgentChoices lists agents for refusal advice, including experimental agents
// only when enabled for this install. ValidAgent still recognizes disabled agents
// so their requests reach the experimental gate instead of an invalid-agent error.
func AgentChoices(e Experimental) string {
	if e.Droid && e.OpenCode {
		return "claude, codex, cursor, droid or opencode"
	}
	if e.Droid {
		return "claude, codex, cursor or droid"
	}
	if e.OpenCode {
		return "claude, codex, cursor or opencode"
	}
	return "claude, codex or cursor"
}

// ValidSendMode reports whether m is a Send Mode (SR-1.4): exactly wait_turn
// or steer_turn. config cannot import the store, which holds the same codes.
func ValidSendMode(m string) bool { return m == "wait_turn" || m == "steer_turn" }

// The Delivery Setting's two values: busy_send (Covered Delivery) and typed
// (Typed Delivery). No other value, the empty string included, is valid.
const (
	DeliveryBusySend = "busy_send"
	DeliveryTyped    = "typed"
)

// ValidDelivery reports whether d is exactly busy_send or typed.
func ValidDelivery(d string) bool { return d == DeliveryBusySend || d == DeliveryTyped }

// IsPaneOnly identifies the fixed, supervised pane-only capability contract.
func IsPaneOnly(agent string) bool { return agentCapabilities[agent].paneOnly }

// TypedEnterUsesCSIu selects the submit encoding after nonempty typed text.
// Empty input, explicit keys, native input and paste retain their own encoding.
func TypedEnterUsesCSIu(agent string) bool { return agentCapabilities[agent].typedEnterCSIu }
