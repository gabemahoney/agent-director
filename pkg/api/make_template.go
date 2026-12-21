package api

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/BurntSushi/toml"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/spawn"
	"github.com/gabemahoney/agent-director/internal/store"
)

// MakeTemplateParams is the typed parameter shape for the
// make-template verb. The Name + per-call spawn parameters subset is
// the SRD §10 surface; reserved per-invocation params (template,
// instance_id, tmux_session_name, reuse_finished) are intentionally
// absent. reuse_finished applies to one spawn call only, so no template
// records it.
type MakeTemplateParams struct {
	// Name is the template filename (without extension). Must be filename-safe:
	// no path separators, no leading dot, no "..". Required.
	Name string
	// CWD is an optional default working directory to bake into the template.
	// Per-call cwd overrides at spawn time.
	CWD string
	// Agent is the template's agent (case-sensitive), or ""
	// for none: no agent key is stored then. It is the agent the template's
	// agent_args belong to and the agent a spawn that names none takes (SR-1.2,
	// SR-2.1). An unrecognized value is refused with ErrTemplateMalformed.
	Agent string
	// RelayMode is an optional default relay mode: "on", "off", or "". Empty
	// leaves spawn to use off for pane-only agents or the config default for
	// others. Pane-only templates refuse on. Per-call relay_mode overrides.
	RelayMode string
	// AgentArgs is the default argument list. A non-nil per-call list
	// replaces it but keeps a matching pane-only Template's own settings
	// listed in docs/experimental.md.
	AgentArgs []string
	// ExtraEnv is an optional map of env-var overrides to bake in. Per-call
	// extra_env entries merge by key; per-call wins on collision. A key
	// spawn would refuse is refused here, by spawn's own check
	// (spawn.ValidateExtraEnv), with ErrReservedEnvKey, and nothing is
	// written: a reserved key (AGENT_DIRECTOR_*, or HOME with any value), or
	// a key that is not a valid env-var name (empty, or holding '=' or a NUL
	// byte; the description says which). To give the agent its own config,
	// set an absolute CLAUDE_CONFIG_DIR (Claude Code) or CODEX_HOME (Codex).
	ExtraEnv map[string]string
	// AgentDirectorLabels is an optional map of label k=v pairs to bake in.
	// Per-call label entries merge by key; per-call wins on collision.
	AgentDirectorLabels map[string]string
	// Permissions is an optional permission overlay. Nil means no permissions
	// baked in; a non-nil value with empty arrays serializes as explicit [].
	// Per-call allow/deny/ask entries CONCATENATE with the template's arrays.
	Permissions *MakeTemplatePermissions
	// Overwrite selects the write algorithm at the final file-write step.
	// When true, the encoded TOML body is written via an atomic
	// sibling-tempfile algorithm: os.CreateTemp in the templates directory,
	// write, close, then os.Rename(2) over the target path — replacing any
	// existing file. When false (the Go zero value), the existing
	// O_EXCL create-only path is used and a pre-existing target yields
	// ErrTemplateExists. All precondition checks (name safety, relay-mode
	// validation, extra_env validation, templates-dir creation, TOML encode)
	// run identically on both branches; Overwrite is consulted only at the
	// write step, so a refused template never replaces an existing one.
	Overwrite bool
	// Delivery selects busy_send or typed for Claude; required when Agent is
	// claude. An agent-less Template may omit it; nil stores no key.
	Delivery *string `json:"delivery,omitempty"`

	// SendMode (wait_turn or steer_turn) and ConfirmedDelivery are the Agent
	// Defaults to bake in, and ConfirmFromTranscripts SR-4.5's experimental
	// setting; nil stores no key, so a spawn uses its own or none. Any
	// supplied value, false and wait_turn included, is stored. They apply only
	// to a Covered Agent: a template whose Agent busy send does not cover is
	// refused with ErrCantSend, reason agent_not_covered, and one whose Agent
	// is not offered its SendMode with reason steer_unsupported, before
	// anything is written. Delivery typed refuses any of these settings,
	// including an explicit false and an agentless template. Otherwise a
	// template with no Agent stores them; the spawn
	// that uses it decides them for its resolved agent (SR-1.4, SR-9.2).
	// ConfirmFromTranscripts relies on agent internals with no published
	// contract and may change without notice. Changes to this setting or
	// its reports are not breaking changes.
	SendMode *string
	// ConfirmedDelivery is the Agent Default to store; nil stores no key.
	ConfirmedDelivery *bool
	// ConfirmFromTranscripts is the experimental setting to store; nil stores
	// no key.
	ConfirmFromTranscripts *bool
}

// MakeTemplatePermissions is the params-side mirror of the on-disk
// permissions table. Held separately so a nil pointer means "no
// permissions baked in"; an empty struct means "explicit empty
// arrays". The merge path at spawn time distinguishes the two.
type MakeTemplatePermissions struct {
	// Allow is the list of permission patterns to allow at spawn time.
	Allow []string
	// Deny is the list of permission patterns to deny at spawn time.
	Deny []string
	// Ask is the list of permission patterns to ask about at spawn time.
	Ask []string
}

// MakeTemplateResult is the typed return shape. Path is the absolute
// path of the written file, useful for tests and for CLI users who
// want to inspect the result.
type MakeTemplateResult struct {
	// Path is the absolute path of the written template TOML file.
	// Nondeterministic: reflects ~/.config/agent-director/templates/ on the host.
	Path string `json:"path"`
}

// MakeTemplate writes a new template to ~/.config/agent-director/templates/.
// Behavior (SRD §10):
//
//   - The effective config's experimental flag must enable a pane-only agent
//     (CheckExperimental), before even the name check.
//   - Name safety: validated via config.ValidateTemplateName.
//   - RelayMode (when non-empty) must be "on" or "off".
//   - Agent (when non-empty) must name a recognized agent, else
//     ErrTemplateMalformed; a non-empty AgentArgs with no Agent is
//     ErrTemplateAgentMissing. Pane-only templates then use
//     ValidatePaneOnlySettings with one optional split --model ID and any
//     Template settings listed in docs/experimental.md. Values are checked
//     now and model compatibility at launch. A relay_mode of on is
//     ErrAgentCapabilityUnsupported, and any allow, deny or ask entry is
//     ErrPermissionsUnsupported. Otherwise Cursor arguments are validated
//     with ErrSpawnDeniedFlag on refusal, and codex/cursor permission lists
//     are refused with ErrPermissionsUnsupported (SR-1.4). These agent checks
//     run after RelayMode and before ExtraEnv.
//   - ExtraEnv: spawn's whole extra_env check (spawn.ValidateExtraEnv, bug
//     b.66q), in spawn's order: the effective pane-only agent's forbidden
//     keys, then HOME, the AGENT_DIRECTOR_ prefix and malformed keys, then
//     Cursor's credential/directory checks for Cursor. All return
//     ErrReservedEnvKey, without values in pane-only diagnostics. The key is refused,
//     never rewritten, so no template is saved that every spawn using it
//     would refuse.
//   - SendMode (when set) must be wait_turn or steer_turn, else
//     ErrTemplateMalformed, after RelayMode. Last, a template that names its
//     Agent and sets an Agent Default or ConfirmFromTranscripts is decided
//     for that agent: busy send not covering it is ErrCantSend, reason
//     agent_not_covered (SR-9.2), and a SendMode the agent is not offered
//     ErrCantSend, reason steer_unsupported (SR-1.4). An agent-less template
//     stores them unless delivery is typed: then any Agent Default is
//     refused with reason agent_not_covered, even without an agent.
//   - Delivery, when supplied, must be busy_send or typed, otherwise
//     ErrTemplateMalformed beside the SendMode check. After ExtraEnv, a
//     named non-Claude agent with Delivery is ErrDeliveryUnsupported; leave
//     delivery off the call. A named Claude template without Delivery is
//     ErrDeliveryMissing: state delivery as busy_send or typed on the call.
//   - These checks run before the templates dir is created and before any
//     write, so a refused call creates, writes and replaces nothing,
//     whatever Overwrite is.
//   - Templates dir is lazy-created (mode 0700) if missing.
//   - Write step branches on params.Overwrite:
//   - Overwrite == true: the encoded body is written to a sibling
//     tempfile via os.CreateTemp, closed, then os.Rename'd over the
//     target path. The rename is atomic on POSIX, so a pre-existing
//     template is replaced in place and no half-written file is ever
//     observable at the target path. Any failure between CreateTemp
//     and Rename removes the tempfile before returning.
//   - Overwrite == false (zero value): the target is opened with
//     O_WRONLY|O_CREATE|O_EXCL; a pre-existing target yields
//     ErrTemplateExists with the absolute target path embedded.
//
// A required HOME path that cannot resolve returns ErrStoreOpen with
// ErrDetails reason no_home, without writing a template.
func MakeTemplate(params MakeTemplateParams) (_ MakeTemplateResult, err error) {
	defer func() { err = normalizeHomeError(err) }()
	cfg := config.Default()
	if spawn.IsPaneOnly(params.Agent) {
		var err error
		cfg, err = config.Load(defaultConfigPath)
		if err != nil {
			return MakeTemplateResult{}, err
		}
	}
	return makeTemplate(params, cfg)
}

func makeTemplate(params MakeTemplateParams, cfg config.Config) (MakeTemplateResult, error) {
	if err := spawn.CheckExperimental(params.Agent, cfg.Experimental); err != nil {
		return MakeTemplateResult{}, err
	}
	if err := config.ValidateTemplateName(params.Name); err != nil {
		return MakeTemplateResult{}, err
	}
	if err := validateTemplateRelayMode(params.RelayMode); err != nil {
		return MakeTemplateResult{}, err
	}
	if params.SendMode != nil && !config.ValidSendMode(*params.SendMode) {
		return MakeTemplateResult{}, fmt.Errorf("%w: send_mode %q (want wait_turn/steer_turn)", config.ErrTemplateMalformed, *params.SendMode)
	}
	if params.Delivery != nil && !config.ValidDelivery(*params.Delivery) {
		return MakeTemplateResult{}, fmt.Errorf("%w: delivery %q (want busy_send/typed)", config.ErrTemplateMalformed, *params.Delivery)
	}
	if err := validateTemplateAgent(params, cfg.Experimental); err != nil {
		return MakeTemplateResult{}, withAgentSettingDetails(err)
	}
	if err := spawn.ValidateExtraEnv(params.ExtraEnv, params.Agent); err != nil {
		return MakeTemplateResult{}, err
	}
	if params.Agent == config.AgentClaude && params.Delivery == nil {
		return MakeTemplateResult{}, deliveryMissingError("make-template of agent claude", false)
	}
	if params.Delivery != nil && params.Agent != "" && params.Agent != config.AgentClaude {
		return MakeTemplateResult{}, deliveryUnsupportedError("make-template of agent "+params.Agent, true, "")
	}
	// A template that names its agent is decided for that agent now, from the
	// coverage a Launch of it would record and the Send Modes it offers; an
	// agent-less one defers unless typed explicitly makes it uncovered.
	// This preserves presence, including an explicit false (SR-9.2).
	typed := params.Delivery != nil && *params.Delivery == config.DeliveryTyped
	if params.Agent != "" || typed {
		coverage := store.BusySendCoverageForAgent(params.Agent)
		if typed {
			coverage = store.BusySendNotCovered
		}
		if err := busySendDefaultsGate("make-template of agent "+params.Agent, params.Agent, coverage,
			agentDefaultsNamed(params.SendMode, params.ConfirmedDelivery, params.ConfirmFromTranscripts), params.SendMode); err != nil {
			return MakeTemplateResult{}, err
		}
	}

	if _, err := config.EnsureTemplatesDir(); err != nil {
		return MakeTemplateResult{}, err
	}

	target, err := config.TemplatePath(params.Name)
	if err != nil {
		return MakeTemplateResult{}, err
	}

	file := config.TemplateFile{
		CWD:                 params.CWD,
		RelayMode:           params.RelayMode,
		Agent:               params.Agent,
		AgentArgs:           params.AgentArgs,
		ExtraEnv:            params.ExtraEnv,
		AgentDirectorLabels: params.AgentDirectorLabels,

		Delivery:               params.Delivery,
		SendMode:               params.SendMode,
		ConfirmedDelivery:      params.ConfirmedDelivery,
		ConfirmFromTranscripts: params.ConfirmFromTranscripts,
	}
	if params.Permissions != nil {
		file.Permissions = &config.TemplatePermissions{
			Allow: params.Permissions.Allow,
			Deny:  params.Permissions.Deny,
			Ask:   params.Permissions.Ask,
		}
	}

	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(file); err != nil {
		return MakeTemplateResult{}, fmt.Errorf("api: encode template TOML: %w", err)
	}

	if params.Overwrite {
		templatesDir := filepath.Dir(target)
		tmp, err := os.CreateTemp(templatesDir, "."+params.Name+".toml.tmp.*")
		if err != nil {
			return MakeTemplateResult{}, fmt.Errorf("api: create template tempfile: %w", err)
		}
		tempPath := tmp.Name()
		cleanup := func() {
			if rmErr := os.Remove(tempPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
				// best-effort cleanup; ignore non-ENOENT errors
				_ = rmErr
			}
		}
		if _, err := tmp.Write(buf.Bytes()); err != nil {
			_ = tmp.Close()
			cleanup()
			return MakeTemplateResult{}, fmt.Errorf("api: write template body: %w", err)
		}
		if err := tmp.Close(); err != nil {
			cleanup()
			return MakeTemplateResult{}, fmt.Errorf("api: close template: %w", err)
		}
		if err := os.Rename(tempPath, target); err != nil {
			cleanup()
			return MakeTemplateResult{}, fmt.Errorf("api: rename template into place: %w", err)
		}
		return MakeTemplateResult{Path: filepath.Clean(target)}, nil
	}

	f, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return MakeTemplateResult{}, fmt.Errorf("%w: %s", config.ErrTemplateExists, target)
		}
		return MakeTemplateResult{}, fmt.Errorf("api: create template: %w", err)
	}
	if _, err := f.Write(buf.Bytes()); err != nil {
		_ = f.Close()
		_ = os.Remove(target)
		return MakeTemplateResult{}, fmt.Errorf("api: write template body: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(target)
		return MakeTemplateResult{}, fmt.Errorf("api: close template: %w", err)
	}

	return MakeTemplateResult{Path: filepath.Clean(target)}, nil
}

// validateTemplateAgent is make-template's agent checks, in SR-1.4's order
// (steps 3 to 5): a value other than claude, codex, cursor, droid or opencode is ErrTemplateMalformed,
// as a bad relay_mode is; a non-empty AgentArgs with no Agent is
// ErrTemplateAgentMissing. A pane-only template then uses
// spawn.ValidatePaneOnlySettings with the model optional, refusing unsupported
// arguments, relay_mode on and permission lists in that order. Check the
// Template's setting values now, leaving model compatibility to launch.
// Permission lists give ErrPermissionsUnsupported.
// For other agents, Cursor argument validation follows, then codex/cursor
// permission lists give ErrPermissionsUnsupported (spawn.RefuseCodexPermissions
// or spawn.RefuseCursorPermissions).
// All run before the templates directory is created, so a refused call
// writes nothing.
func validateTemplateAgent(params MakeTemplateParams, experimental config.Experimental) error {
	if params.Agent != "" && !config.ValidAgent(params.Agent) {
		return fmt.Errorf("%w: agent %q (want %s); for a template naming claude, also state delivery as busy_send or typed on the call", config.ErrTemplateMalformed,
			params.Agent, config.AgentChoices(experimental))
	}
	if params.Agent == "" && len(params.AgentArgs) > 0 {
		return fmt.Errorf("%w: agent_args are set but no agent is given; pass agent %s, or remove agent_args; for a template naming claude, also state delivery as busy_send or typed on the call",
			config.ErrTemplateAgentMissing, config.AgentChoices(experimental))
	}
	if spawn.IsPaneOnly(params.Agent) {
		var permissions *spawn.Permissions
		if params.Permissions != nil {
			permissions = &spawn.Permissions{Allow: params.Permissions.Allow, Deny: params.Permissions.Deny, Ask: params.Permissions.Ask}
		}
		r := spawn.Resolved{SpawnParams: spawn.SpawnParams{
			Agent: params.Agent, AgentArgs: params.AgentArgs, RelayMode: params.RelayMode, Permissions: permissions,
		}}
		return spawn.ValidatePaneOnlySettings(&r, false)
	}
	if params.Agent == config.AgentCursor {
		if _, _, err := spawn.CursorArgs(params.AgentArgs); err != nil {
			return err
		}
		if params.Permissions != nil {
			return spawn.RefuseCursorPermissions(params.Permissions.Allow, params.Permissions.Deny, params.Permissions.Ask)
		}
	}
	if params.Agent == config.AgentCodex && params.Permissions != nil {
		return spawn.RefuseCodexPermissions(params.Permissions.Allow, params.Permissions.Deny, params.Permissions.Ask)
	}
	return nil
}

// validateTemplateRelayMode rejects an unrecognized relay_mode at write
// time so the file never lands with a value LoadTemplate would later
// reject as ErrTemplateMalformed.
func validateTemplateRelayMode(m string) error {
	switch m {
	case "", "on", "off":
		return nil
	}
	return fmt.Errorf("%w: relay_mode %q (want on/off)", config.ErrTemplateMalformed, m)
}

// MakeTemplate writes a reusable spawn preset to
// ~/.config/agent-director/templates/<name>.toml. The file is created exclusively
// (O_EXCL); overwriting an existing template returns [ErrTemplateExists].
// Use the template name with SpawnParams.Template to apply it at spawn time.
//
// CLI: agent-director make-template
//
// Errors:
//   - ErrStoreOpen: the templates directory cannot resolve because HOME is
//     unset, empty or relative; ErrDetails carries reason no_home. Nothing
//     was written or replaced.
//   - ErrTemplateNameUnsafe: Name contains path-unsafe characters (path
//     separators, leading dot, or "..").
//   - ErrTemplateExists: a template with that name already exists.
//   - ErrTemplateMalformed: RelayMode is not "on", "off", or "", SendMode is
//     set to neither wait_turn nor steer_turn, Delivery is set to neither
//     busy_send nor typed, or Agent is non-empty and
//     unrecognized (the message quotes the value). When correcting the agent
//     to claude, also state delivery as busy_send or typed on the call.
//   - ErrDeliveryMissing: Agent is claude without Delivery. State delivery
//     as busy_send or typed on the call; nothing is written or replaced.
//   - ErrDeliveryUnsupported: a named non-Claude Agent with Delivery
//     (busy_send or typed); leave delivery off the call. Nothing is written.
//   - ErrCantSend: SendMode, ConfirmedDelivery or ConfirmFromTranscripts is
//     set and Delivery is typed (an agentless template included), or busy
//     send does not cover Agent: reason agent_not_covered; or
//     SendMode is one the covered Agent is not offered: reason
//     steer_unsupported ([CantSendDetails]); nothing is written or replaced.
//   - ErrTemplateAgentMissing: AgentArgs is non-empty and Agent is empty;
//     nothing is written. Give the template's agent or drop AgentArgs.
//     For a template naming claude, also state delivery as busy_send or typed
//     on the call.
//   - ErrExperimentalAgentDisabled: the template's experimental agent is
//     disabled; enable its [experimental] flag before creating the template.
//   - ErrAgentCapabilityUnsupported: a pane-only template requests RelayMode
//     "on"; omit that capability. Nothing is written.
//   - ErrAgentSettingRefused: [AgentSettingRefusedDetails] gives the setting
//     and reason unknown_value. Fix the Template before retrying. An unchanged
//     retry is refused again. Nothing is written or replaced.
//   - ErrSpawnDeniedFlag: a Cursor template has unsupported or malformed
//     agent arguments. Remove the named argument and any owned value, then
//     retry. Pane-only Templates accept one optional split --model with a
//     nonempty subscription or provider-qualified ID as the agent requires,
//     and the Template settings listed in docs/experimental.md. Malformed or
//     duplicate options, --model=ID, custom-model IDs, a wrong or missing
//     provider and all other arguments (including task text) are refused
//     without echoing rejected values.
//     A pane-only template may omit the model; the resolved spawn must supply it.
//     Nothing is written.
//   - ErrPermissionsUnsupported: Agent is "codex", "cursor" or pane-only and
//     Permissions holds an allow, deny or ask entry. Empty lists are allowed;
//     no template is written on refusal.
//   - ErrReservedEnvKey: ExtraEnv contains a key whose name before the
//     first '=' (the name tmux sets) is reserved: it starts with
//     AGENT_DIRECTOR_, or it is HOME (the key HOME, or one such as
//     "HOME=/x") with any value, an empty one included. Also returned for a
//     malformed key: empty, or containing '=' or a NUL byte. Such keys are
//     refused, never rewritten; a reserved and malformed key gets the
//     reserved-name refusal. For Claude/Codex/Cursor or an agent-independent
//     template, these messages quote the key. Claude can use absolute
//     CLAUDE_CONFIG_DIR and Codex absolute CODEX_HOME for its own config;
//     the HOME refusal names both when Agent is empty. Cursor uses absolute
//     CURSOR_CONFIG_DIR and CURSOR_DATA_DIR with its existing personal login,
//     without account isolation. Effective Cursor templates also refuse
//     explicit credential-profile selectors and invalid directory paths.
//     Pane-only templates additionally refuse their credential, configuration and home
//     selectors, even with empty values. The name before the first '=' is checked, so malformed variants
//     cannot bypass the refusal. Pane-only agents keep the invoking HOME. Pane-only diagnostics omit values and raw
//     malformed key text. Agent-independent templates defer agent-specific
//     environment checks until resolution. Nothing is written or replaced.
//
// Nondeterminism: .path — the absolute path reflects the host's templates
// directory (~/.config/agent-director/templates/) and varies across environments.
func (c *Client) MakeTemplate(params MakeTemplateParams) (_ MakeTemplateResult, err error) {
	defer func() { err = normalizeHomeError(err) }()
	if err := c.checkClosed(); err != nil {
		return MakeTemplateResult{}, err
	}
	return makeTemplate(params, c.cfg)
}
