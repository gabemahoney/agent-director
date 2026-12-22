// Package spawn implements the parameter-resolution → validation → defaults
// → launch pipeline for a new Spawn. It is the single owner of "how does a
// Spawn get born". Hook handling is internal/hook; SQL is internal/store;
// tmux is internal/tmux. Spawn coordinates the three.
package spawn

import "errors"

// Typed errors per SRD §13.1. The names below are the canonical ones the
// CLI / MCP surfaces emit verbatim; tests match via errors.Is.

// ErrCwdMissing is returned when the caller did not provide a cwd. spawn
// requires cwd because the JSONL path (and so resume) is derived from it.
var ErrCwdMissing = errors.New("ErrCwdMissing")

// ErrCwdNotAPath is returned for cwd values that are not absolute and not a
// "~/" form. URLs ("://"), bare relative paths, and non-path-looking values
// all collapse to this one error — the contract is "give me something
// EvalSymlinks can canonicalize."
var ErrCwdNotAPath = errors.New("ErrCwdNotAPath")

// ErrCwdNotFound is returned when cwd resolved to a path that does not
// exist on disk at validation time, or that cannot be accessed or entered
// (no search permission on it or a parent; bug b.qwo).
var ErrCwdNotFound = errors.New("ErrCwdNotFound")

// ErrCwdNotADirectory is returned when cwd resolved to a regular file (or
// other non-directory inode). Spawning into a file would confuse Claude.
var ErrCwdNotADirectory = errors.New("ErrCwdNotADirectory")

// ErrRelayModeInvalid is returned when relay_mode was supplied as something
// other than "on" / "off" / "" (empty falls back to the config default).
var ErrRelayModeInvalid = errors.New("ErrRelayModeInvalid")

// ErrSpawnDeniedFlag is returned when the agent_args of a spawn contain an
// argument the supervisor must own. Claude's print (-p/--print and parsed
// clusters), --settings and --output-format are always refused, as are exact
// denied long names owned as option values. Existing-session selectors and
// their owned values are refused except on a verified finished-agent switch,
// where they are dropped and the agent starts fresh. --setting-sources is not
// on the refused list (SRD §19 Q5). For a codex spawn (CheckCodexArgs): a Codex subcommand in
// command position, --remote, --remote-auth-token-env, a -c/--config key at,
// above or under hooks, tui.disable_paste_burst, features.hooks or its alias
// features.codex_hooks, and --disable hooks or codex_hooks; while
// disable_ask_user is on, also --enable default_mode_request_user_input and a
// -c/--config key at, above or under features.default_mode_request_user_input
// or tools.experimental_request_user_input.
var ErrSpawnDeniedFlag = errors.New("ErrSpawnDeniedFlag")

// ErrReservedEnvKey is returned when extra_env contains a key whose env-var
// name, the part before the first '=' (the name tmux sets), matches the
// AGENT_DIRECTOR_* prefix (case-sensitive) or is exactly HOME
// (ReservedHomeEnvKey, so "HOME" and "HOME=/x" alike; ReservedHomeKey) with
// any value, an empty one included (bug b.nas): an extra_env HOME would move
// the agent's hook to another agent-director store, and CLAUDE_CONFIG_DIR is
// the supported way to give an agent its own Claude Code config. The message
// quotes the key as given. Spawn returns it at validation, before anything is
// written or launched; make-template returns it for the template's extra_env
// (the same check, ValidateExtraEnv; bug b.66q), before any template file is
// written or replaced; resume returns it, wrapped, for a row whose stored
// extra env has a key that sets HOME (spawned before the refusal), also
// before anything is written or launched. Auth env vars (ANTHROPIC_API_KEY,
// CLAUDE_CODE_OAUTH_TOKEN) are explicitly allowed.
//
// It is also returned, after the reserved-name checks, for a key that is not a
// valid env-var name: it is empty, or it contains '=' or a NUL byte
// (InvalidEnvKey, EnvKeyProblem; bug b.vpb). tmux is given each entry as
// KEY=VALUE and splits it at the first '=', so such a key would set a
// different variable than the one asked for, and than the one pre-trust and
// resume read by its exact key (the key "CLAUDE_CONFIG_DIR=/x" sets
// CLAUDE_CONFIG_DIR to "/x=<value>"). The key is refused, never rewritten; the
// message quotes it (%q), says it is not a valid env-var name and says which
// of the three it is. A key that is both reserved and malformed, such as
// "HOME=/x", gets the reserved-name message. Spawn returns it at validation;
// make-template returns it for the template's extra_env (the same check,
// ValidateExtraEnv; bug b.66q), before any template file is written or
// replaced; resume returns it, wrapped, for a row whose stored extra env has
// such a key (spawned before the refusal); spawn and resume before anything
// is written or launched. One error name covers every refused extra_env key,
// so callers match one name. Effective Cursor selection additionally returns
// it for any explicit CURSOR_API_KEY or AGENT_CLI_CREDENTIAL_STORE (including
// empty values), and for invalid explicit configuration/data directory paths.
// Those diagnostics name the selector without disclosing its value.
var ErrReservedEnvKey = errors.New("ErrReservedEnvKey")

// ErrAgentMissing is returned by spawn when it resolves no agent: the call
// gives no agent and its template, if any, names none. No config key,
// environment variable or default supplies one (SR-1.1), so the caller names
// the agent, claude, codex, cursor, droid or opencode, in the call (agent; --agent on the CLI) or in
// its template. For a Claude launch, also state delivery as busy_send or
// typed in the template or on the call. It comes after the cwd and relay_mode
// checks and before every check that depends on the agent, extra_env included; nothing was
// written or launched.
var ErrAgentMissing = errors.New("ErrAgentMissing")

// ErrAgentInvalid is returned by spawn when the call's agent is not
// claude, codex, cursor, droid or opencode. The match is case-sensitive ("Claude" is refused) and the
// empty string counts as no agent given (ErrAgentMissing, when the template
// names none either). The message quotes the value and names all accepted
// values; nothing was written or launched. A bad agent in a template is
// ErrTemplateMalformed, whatever agent the call gives. When correcting
// the launch to Claude, also state delivery as busy_send or typed in the
// template or on the call.
var ErrAgentInvalid = errors.New("ErrAgentInvalid")

// ErrAgentArgsMismatch is returned by spawn when it would inherit a non-empty
// agent_args from a template whose agent differs from the spawn's resolved
// agent (SR-2.1): the arguments are one agent's, so they are not passed to
// the other, and are not dropped silently either. The message names the
// template's agent, the spawn's agent and the ways out: spawn the template's
// agent, or pass this call's own non-empty agent_args, which replace the
// template's wholesale and leave nothing to inherit. The advice says non-empty
// because the CLI and the TS client count an empty list as none supplied; Go
// and MCP callers that supply an explicit empty list also inherit nothing and
// are not refused. For a Claude launch by either recovery route, also state
// delivery as busy_send or typed in the template or on the call.
// Nothing was written or launched.
var ErrAgentArgsMismatch = errors.New("ErrAgentArgsMismatch")

// ErrPermissionsUnsupported is returned when a codex agent is given
// allow, deny or ask entries: spawn refuses one from the call or from its
// template, and make-template refuses a codex template that holds one (SR-5.5).
// Codex has no counterpart of Claude Code's permission lists for AD to pass,
// so the entries are refused instead of dropped. The message points to the
// agent's own permission controls: the rules/ folder of the group's Codex
// folder and Codex's own permission settings. Nothing was written, replaced
// or launched. The question-tool setting's own deny entry is not one of these
// entries.
var ErrPermissionsUnsupported = errors.New("ErrPermissionsUnsupported")

// ErrInstanceIdCollision is returned when the caller supplied an explicit
// instance_id that already has a row. Without the reuse opt-in
// (ReuseFinished) any existing row collides, finished or live: the
// collision pre-check refuses it before anything is written, and SQLite's
// PRIMARY KEY at INSERT refuses a row inserted after the pre-check's read,
// so the pair keeps the check race-safe. With the opt-in it means a live
// row (pending included), or a row that changed or was removed after this
// spawn examined it (a lost race); nothing was changed.
// A pre-check that cannot read the store is ErrInternal, never this error.
var ErrInstanceIdCollision = errors.New("ErrInstanceIdCollision")

// ErrTmuxSessionNameEmpty is returned when the caller explicitly supplied
// tmux_session_name (--tmux-session-name on the CLI) with an empty value.
// Omitting it entirely is NOT equivalent (that path falls through to
// composeSessionName).
var ErrTmuxSessionNameEmpty = errors.New("ErrTmuxSessionNameEmpty")

// ErrTmuxSessionNameInvalid is returned when the caller-supplied
// tmux_session_name contains any of '#', ':', '.', '$', '\', an ASCII
// control character (\x00-\x1f / \x7f), or is not valid UTF-8. The validator
// does NOT silently rewrite — callers must pick a name they want
// byte-for-byte.
var ErrTmuxSessionNameInvalid = errors.New("ErrTmuxSessionNameInvalid")

// ErrTmuxSessionNameTooLong is returned when the caller-supplied
// tmux_session_name exceeds MaxTmuxSessionNameBytes UTF-8 bytes.
// The cap is an app-layer convenience (operator readability + room for
// the defaulted-name's 8-char id suffix), not a tmux-imposed limit.
var ErrTmuxSessionNameTooLong = errors.New("ErrTmuxSessionNameTooLong")

// ErrExperimentalAgentDisabled means the requested experimental agent is disabled.
var ErrExperimentalAgentDisabled = errors.New("ErrExperimentalAgentDisabled")

// ErrAgentCapabilityUnsupported means the pane-only agent does not support the requested capability.
var ErrAgentCapabilityUnsupported = errors.New("ErrAgentCapabilityUnsupported")

// ErrModelMissing means the pane-only launch has no explicit model.
var ErrModelMissing = errors.New("ErrModelMissing")

// ErrAgentSettingRefused means a Template setting is unknown or the launch
// model is not known to accept it.
var ErrAgentSettingRefused = errors.New("ErrAgentSettingRefused")

// AgentSettingError carries only the two fixed labels for a refusal. Never
// retain the rejected value, model or Template in the error chain.
type AgentSettingError struct {
	Setting string
	Reason  string
}

func (e *AgentSettingError) Error() string {
	advice := "Fix the setting in the Template."
	if e.Reason != "unknown_value" {
		advice = "Choose a model known to accept the setting or change the Template."
	}
	return e.Setting + " refused (" + e.Reason + "). " + advice + " Retrying without a change gives the same result."
}

func (e *AgentSettingError) Unwrap() error { return ErrAgentSettingRefused }

// ErrHostCredentialMissing means a required host credential is unset or empty
// in agent-director's own environment. The launch refuses before mutation.
var ErrHostCredentialMissing = errors.New("ErrHostCredentialMissing")

// ErrPermissionRulesRefused means the operator's configured permission rules
// for the launch were refused: their file could not be read, failed
// agent-director's checks, or failed the agent's own check (ResolveDroidRules).
// It is a configuration error: a retry without an operator change to the
// configuration or the file gives the same result. The description names the
// problem kind and, where known, the rule's position as rules[N], never rule
// text, file content or the agent's output. Refusal writes none of
// agent-director's launch resources: no row, session, trust entry or launch file.
var ErrPermissionRulesRefused = errors.New("ErrPermissionRulesRefused")

// ErrLaunchGuardRefused means the launch's required guard could not be checked.
// It is a configuration error: retrying without an operator change gives the
// same result. The description names only a problem kind and, where known, a
// source line number, never file content, paths or child output. No row,
// session, trust entry or launch file was written and nothing launched.
var ErrLaunchGuardRefused = errors.New("ErrLaunchGuardRefused")
