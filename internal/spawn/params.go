package spawn

import "github.com/gabemahoney/agent-director/internal/config"

// SpawnParams is the caller-supplied input to a `spawn` call. Field names
// map onto SRD §12 verb parameters (PascalCase here per Go convention; the
// CLI / MCP layers flatten to snake_case in their respective schemas).
type SpawnParams struct {
	// CWD is the directory the Spawn's agent will start in. Required.
	// Absolute or "~/"-prefixed; validation canonicalizes via EvalSymlinks.
	CWD string

	// Template names a stored template under ~/.config/agent-director/templates/.
	// Epic 3 leaves the template merge a no-op (the field is preserved so
	// Epic 7 can fold real template loading in without API churn).
	Template string

	// TmuxSessionName is an explicit override. Almost always empty so the
	// defaults pass synthesizes <sanitize(basename(cwd))>-<id[:8]>.
	TmuxSessionName string

	// TmuxSessionNameSupplied distinguishes "caller explicitly passed
	// tmux_session_name (possibly empty)" from "caller omitted it". The
	// CLI parser sets this via flag.FlagSet.Visit; the MCP
	// dispatcher sets it when tmux_session_name is present and not null
	// (b.7or). An explicit empty supplied value trips ErrTmuxSessionNameEmpty,
	// while a bare omission falls through to composeSessionName.
	// Templates never set this — templates cannot supply
	// tmux_session_name (SR-5.2).
	TmuxSessionNameSupplied bool

	// InstanceID is an explicit override. Almost always empty so the
	// defaults pass mints a UUID4. When supplied, it collides with any
	// existing row (ErrInstanceIdCollision) unless ReuseFinished is set, in
	// which case a finished row is reused and a live row, pending included,
	// still collides.
	InstanceID string

	// ExtraEnv injects KEY=VAL env vars on the tmux session. Keys whose
	// env-var name (the part before the first '=', the name tmux sets) is
	// reserved (AGENT_DIRECTOR_*, and HOME with any value) are rejected with
	// ErrReservedEnvKey; auth env vars (ANTHROPIC_API_KEY,
	// CLAUDE_CODE_OAUTH_TOKEN) are explicitly allowed. To give the agent its
	// own config, set an absolute CLAUDE_CONFIG_DIR (Claude Code) or CODEX_HOME
	// (Codex). Keys that are not valid env-var names (empty, or holding '=' or
	// a NUL byte) are rejected with ErrReservedEnvKey too, never rewritten.
	ExtraEnv map[string]string

	// AgentDirectorLabels are caller-owned tags. Each key is normalized to
	// env-var form (uppercase, non-alphanumeric → '_') and exposed as
	// AGENT_DIRECTOR_LABEL_<UPPER_KEY>=<VAL> on the session env. The
	// labels also persist into the spawns.labels JSON column.
	AgentDirectorLabels map[string]string

	// Notes is optional caller-supplied text for the row.
	// Plain text any caller and the agent can read: never store secrets.
	// See https://github.com/gabemahoney/agent-director/blob/main/docs/caller-contract.md#notes.
	Notes string

	// Agent is the agent the spawn is for, compared
	// case-sensitively; empty means not given. As the caller sets it, it is
	// the per-call agent; Resolve fills an empty one from the template's
	// agent, so after Resolve it is the resolved agent (SR-1.2) and empty
	// only when neither names one (Validate then gives ErrAgentMissing). No
	// config key or environment variable supplies it (SR-1.1).
	Agent string

	// AgentArgs supplies arguments for the launch. A verified
	// finished-agent switch drops existing-session selectors and owned values;
	// the launch and stored row both use the sanitized fresh arguments.
	// For claude they follow the supervisor's own flags and the denied-flag
	// check rejects supervisor-owned flags. For codex they precede
	// agent-director's per-launch settings block, which sits before the
	// first "--"; CheckCodexArgs refuses what would fight those settings.
	// Cursor extracts one initial prompt and explicit mode into the private
	// gateway; only validated model arguments reach the ACP executable.
	// Nil inherits the Template's list. A supplied list (even empty)
	// replaces it, keeping a matching pane-only Template's own settings
	// listed in docs/experimental.md. For pane-only launches, the call
	// can supply only a split --model ID.
	AgentArgs []string

	// Permissions is the per-Spawn permission overlay synthesized into
	// --settings. allow / deny / ask arrays concatenate with the user's
	// settings tier per Claude Code's merge semantics.
	Permissions *Permissions

	// RelayMode is "on" / "off" / "". Empty inherits the template's value,
	// then defaults to off for pane-only agents or the config default for
	// other agents. Pane-only agents refuse on. The resolved value is mirrored
	// into AGENT_DIRECTOR_RELAY_MODE on the session env for the hook.
	RelayMode string

	// NoPreTrust opts out of best-effort folder trust for Claude Code and
	// Codex. For Claude Code, PreTrust writes the folder-trust entry into
	// <CLAUDE_CONFIG_DIR>/.claude.json when the spawn's extra env sets
	// CLAUDE_CONFIG_DIR, otherwise when agent-director's own environment
	// does, and ~/.claude.json otherwise; a CLAUDE_CONFIG_DIR that is set
	// but not an absolute path (ConfigDirUsable) gets no pre-write at all,
	// and PreTrust reports it failed. A codex agent has no
	// file: its pre-trust puts the cwd's trust and the hook-trust bypass on
	// the launch's command line (CodexPreTrust), and a CODEX_HOME in the
	// extra env that is set but not absolute reports it failed. For both
	// agents the default (false) attempts pre-trust. Success marks the cwd
	// trusted so the agent skips its folder-trust prompt. True attempts no
	// pre-trust, so the prompt must be answered for an unseen cwd.
	// Cursor grants no trust: false reports failed (ACP pre-trust unsupported),
	// true reports skipped. Reporting and permission policy are independent.
	// Pane-only launches always report PreTrustSkipped, regardless of
	// NoPreTrust; no trust grant or trust-file write.
	// The row records the choice (no_pre_trust) until the next spawn or
	// reuse. Agents that support resume honor it on every resume (SR-22.6).
	// Pane-only rows cannot resume.
	NoPreTrust bool

	// ReuseFinished opts in to reusing an explicit InstanceID whose
	// row is finished (ended or missing); a live row, pending included,
	// still gives ErrInstanceIdCollision. It has no effect without an
	// explicit InstanceID (a minted id cannot collide) and applies to
	// this call only; templates and config never carry it. Default false
	// keeps the collision behaviour: any existing row gives
	// ErrInstanceIdCollision. With no dropped arguments, a successful spawn
	// does not say whether it created a fresh row or reset a finished one.
	// Nonempty DroppedArgs identifies reuse that switches a finished row's
	// agent; the CLI prints a notice when arguments are dropped. Same-agent
	// reuse starts a fresh conversation and retains session history and
	// subagent records.
	// Only an agent switch starts a new life; switching back also starts with
	// no memory of its earlier lives: resume, get and get-many never use or
	// show an earlier life's history. Resume continues only the latest session;
	// older sessions are listed for inspection only. Go callers link the
	// library, so the field exists at compile time; CLI, MCP and TypeScript
	// callers detect it by the binary's version (the manifest's
	// reuse_finished text gives each surface's source).
	ReuseFinished bool

	// IdleScreenTimeoutSeconds overrides [state] idle_screen_timeout_seconds
	// for this row, in whole seconds from 1 to
	// config.MaxIdleScreenTimeoutSeconds; 0 (omitted) gives no override, so
	// readers use their own configuration. A negative or larger value is
	// refused with ErrInvalidFlags before anything is written or launched. The
	// choice is recorded on the row: resume keeps it, and the next spawn or
	// reuse replaces it, clearing it when that call gives none. Cursor rows
	// keep it too, though idle_screen is unavailable for them. Templates never
	// carry it.
	IdleScreenTimeoutSeconds int

	// Delivery is busy_send or typed for Claude; nil takes the Template value.
	// A supplied value applies to this launch only and is never saved.
	Delivery *string `json:"delivery,omitempty"`

	// SendMode (wait_turn or steer_turn) and ConfirmedDelivery are the
	// Launch's Agent Defaults, and ConfirmFromTranscripts SR-4.5's
	// experimental setting. nil is not supplied, and Resolve then takes the
	// template's value; any supplied value, false and wait_turn included, is
	// set. They apply only to a Covered Agent: a launch that sets one for an
	// agent busy send does not cover is refused before anything is written
	// (SR-9.2). ConfirmFromTranscripts relies on agent internals with no
	// published contract and may change without notice. Changes to this
	// setting or its reports are not breaking changes.
	SendMode               *string
	ConfirmedDelivery      *bool
	ConfirmFromTranscripts *bool
}

// Permissions captures the three SRD §6.1 arrays. Nil entries are omitted
// from the synthesized --settings JSON; empty (non-nil) entries serialize
// as [].
type Permissions struct {
	Allow []string
	Deny  []string
	Ask   []string
}

// Resolved is the post-template input to validation, including the source
// facts validation and refusal advice need after merging.
//
// The split between SpawnParams and Resolved keeps the validation /
// defaults functions decoupled from the template loader so unit tests can
// exercise them against synthesized inputs without touching disk.
type Resolved struct {
	SpawnParams

	// Experimental is the configuration captured by Resolve for validation.
	Experimental config.Experimental
	// LaunchStoreID and LaunchToken are supplied by the launch owner before
	// composition; they identify generated files without writing them.
	LaunchStoreID string
	LaunchToken   string
	// codexReadiness is a completed pre-write observation, never caller input.
	codexReadiness *codexReadinessPreparation
	// BusySendCovered is whether the Launch is a covered Claude Launch, whose
	// settings carry busy send's owned wake (SR-3.4). Composition sets it from
	// the coverage the Launch records (ComposeLaunch, ComposeRelaunch); a
	// caller's value is replaced.
	BusySendCovered bool

	// Only a Droid launch through a Droid Template has droidTemplateArgs.
	// Resolve keeps that source separate even when a call replaces the model.
	// Validation alone fills droidSettings for composition.
	droidTemplateArgs []string
	droidSettings     droidSettings

	// DroidRules is a Droid launch's checked Rule Set, serialized once with its
	// per-launch rule IDs, which the overlay embeds as permissionRules
	// byte for byte; DroidProgram is the executable that checked it, which the
	// launch runs. ResolveDroidRules sets both from the operator's config, never
	// from caller input or a template; both are empty when no Rule Set is
	// configured.
	DroidRules   []byte
	DroidProgram string

	// droidGuard is set only by ResolveDroidGuard after both self-checks pass.
	// Its entries and command cannot come from a request or template.
	droidGuard *checkedDroidGuard

	// DropResumeArgs is set only from a successful finished reuse snapshot
	// whose raw stored agent differs exactly from the resolved agent.
	DropResumeArgs bool
	// DroppedArgs contains original removed tokens in argv order.
	DroppedArgs []string

	// InheritedArgsAgent is the agent of the template whose non-empty
	// agent_args list this spawn inherited, and "" for no inherited list (no
	// template, a template with no agent_args, or a call that supplied its
	// own list, an empty one included). Validate refuses a value that differs
	// from the resolved agent (ErrAgentArgsMismatch, SR-2.1). This field
	// tracks the list's owner independently of droidTemplateArgs.
	InheritedArgsAgent string

	// TemplateDeliverySupplied retains the Template source even when the call
	// overrides its value, so an unsupported-agent refusal names both sources.
	TemplateDeliverySupplied bool

	// TemplateSendMode, TemplateConfirmedDelivery and
	// TemplateConfirmFromTranscripts are the Agent Defaults the named Template
	// states, kept even when the call overrides them, so a refusal of the
	// launch's Agent Defaults can tell the caller to clear each from every
	// source that sets it: a value the call omits is inherited from the
	// Template. nil when the Template states none, or the call names none.
	TemplateSendMode                                          *string
	TemplateConfirmedDelivery, TemplateConfirmFromTranscripts *bool

	// DisableAskUser is cfg.Defaults.DisableAskUser as Resolve saw it: when
	// true, Codex's question tool is kept off, so Validate refuses a Codex
	// argument that would turn it back on (CheckCodexArgs). The Codex launch
	// composition adds the deny group and the tool-off setting from
	// cfg.Defaults.DisableAskUser; both values come from the same loaded
	// config. It has no effect on a Claude spawn.
	DisableAskUser bool
}

// Resolve folds template values into per-call params per SRD §7.1.
//
// Merge rules (template is the base; per-call layered on top):
//
//   - Scalars (CWD, RelayMode): per-call non-empty REPLACES the
//     template value. Per-call empty falls back to template.
//   - Top-level maps (ExtraEnv, AgentDirectorLabels): merge by key.
//     Template keys survive; per-call keys win on collision. Either
//     side may be nil — the result is nil only when both are nil.
//   - Permissions arrays (Allow, Deny, Ask): CONCAT. Template entries
//     come first, per-call entries appended. A nil per-call
//     Permissions field falls back to the template's value wholesale
//     (no concat happens because there's nothing to append).
//   - Agent: per-call non-empty REPLACES the template's; per-call empty
//     takes the template's (which may be empty). Resolve does not check the
//     value; Validate does (SR-1.3).
//   - AgentArgs: a supplied list (even empty) replaces the template's
//     list, except that a Droid launch keeps its Droid Template's settings.
//     Nil inherits the list, including any model.
//     Inherited non-empty template arguments are recorded in
//     Resolved.InheritedArgsAgent for the ownership check (SR-2.1).
//   - Delivery, SendMode, ConfirmedDelivery, ConfirmFromTranscripts: per-call non-nil
//     REPLACES the template's value, false included; nil takes the
//     template's, which may be nil too.
//
// When p.Template is empty (the common path for ad-hoc spawns) Resolve
// is a near no-op: it returns the params verbatim wrapped in Resolved.
// The function never mutates p.
func Resolve(p SpawnParams, cfg config.Config) (Resolved, error) {
	if p.Template == "" {
		return Resolved{SpawnParams: p, DisableAskUser: cfg.Defaults.DisableAskUser, Experimental: cfg.Experimental}, nil
	}

	tmpl, err := config.LoadTemplate(p.Template)
	if err != nil {
		return Resolved{}, err
	}

	merged := p
	var inheritedArgsAgent string

	// Scalars: per-call empty falls back to template.
	if merged.CWD == "" {
		merged.CWD = tmpl.CWD
	}
	if merged.RelayMode == "" {
		merged.RelayMode = tmpl.RelayMode
	}
	if merged.Agent == "" {
		merged.Agent = tmpl.Agent
	}
	if merged.Delivery == nil {
		merged.Delivery = tmpl.Delivery
	}
	if merged.SendMode == nil {
		merged.SendMode = tmpl.SendMode
	}
	if merged.ConfirmedDelivery == nil {
		merged.ConfirmedDelivery = tmpl.ConfirmedDelivery
	}
	if merged.ConfirmFromTranscripts == nil {
		merged.ConfirmFromTranscripts = tmpl.ConfirmFromTranscripts
	}

	// Maps: merge with per-call winning on collision.
	merged.ExtraEnv = mergeStringMap(tmpl.ExtraEnv, merged.ExtraEnv)
	merged.AgentDirectorLabels = mergeStringMap(tmpl.AgentDirectorLabels, merged.AgentDirectorLabels)

	// Keep the unparsed source for the pane-only validation step. A call's
	// own list must never gain the Template's authority to set directives.
	var droidTemplateArgs []string
	if merged.Agent == config.AgentDroid && tmpl.Agent == config.AgentDroid {
		droidTemplateArgs = tmpl.AgentArgs
	}
	if merged.AgentArgs == nil {
		// Defensive copy of the template slice so the caller can't
		// mutate the cached template state via the resolved struct.
		if tmpl.AgentArgs != nil {
			merged.AgentArgs = append([]string(nil), tmpl.AgentArgs...)
		}
		if len(tmpl.AgentArgs) > 0 {
			inheritedArgsAgent = tmpl.Agent
		}
	}

	// Permissions: concat each leaf array. Per-call nil → use template.
	switch {
	case merged.Permissions == nil && tmpl.Permissions == nil:
		// no permissions on either side; merged stays nil
	case merged.Permissions == nil:
		merged.Permissions = &Permissions{
			Allow: append([]string(nil), tmpl.Permissions.Allow...),
			Deny:  append([]string(nil), tmpl.Permissions.Deny...),
			Ask:   append([]string(nil), tmpl.Permissions.Ask...),
		}
	case tmpl.Permissions == nil:
		// per-call only; keep merged.Permissions as-is
	default:
		merged.Permissions = &Permissions{
			Allow: concatStrings(tmpl.Permissions.Allow, merged.Permissions.Allow),
			Deny:  concatStrings(tmpl.Permissions.Deny, merged.Permissions.Deny),
			Ask:   concatStrings(tmpl.Permissions.Ask, merged.Permissions.Ask),
		}
	}

	return Resolved{SpawnParams: merged, TemplateDeliverySupplied: tmpl.Delivery != nil,
		TemplateSendMode: tmpl.SendMode, TemplateConfirmedDelivery: tmpl.ConfirmedDelivery, TemplateConfirmFromTranscripts: tmpl.ConfirmFromTranscripts,
		InheritedArgsAgent: inheritedArgsAgent, droidTemplateArgs: droidTemplateArgs,
		DisableAskUser: cfg.Defaults.DisableAskUser, Experimental: cfg.Experimental}, nil
}

// mergeStringMap layers `over` on top of `base`. Per-call wins on
// collision. Returns nil iff both inputs are nil; otherwise allocates
// a fresh map so neither input is observably mutated.
func mergeStringMap(base, over map[string]string) map[string]string {
	if base == nil && over == nil {
		return nil
	}
	out := make(map[string]string, len(base)+len(over))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range over {
		out[k] = v
	}
	return out
}

// concatStrings returns a fresh slice with `base` first, then `over`.
// Either side may be nil. The result is nil only when both are nil.
func concatStrings(base, over []string) []string {
	if base == nil && over == nil {
		return nil
	}
	out := make([]string, 0, len(base)+len(over))
	out = append(out, base...)
	out = append(out, over...)
	return out
}
