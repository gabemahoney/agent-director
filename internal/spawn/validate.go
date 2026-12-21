package spawn

import (
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/cursorenv"
	"github.com/gabemahoney/agent-director/pkg/api/manifest"
	"golang.org/x/sys/unix"
)

// MaxTmuxSessionNameBytes caps caller-supplied tmux_session_name values
// at the UTF-8 byte length the validator accepts. 64 bytes fits any
// tmux status-bar width and leaves room above the 8-char id suffix the
// synthesized-name path appends; it is NOT a tmux-imposed limit
// (SR-2.2).
const MaxTmuxSessionNameBytes = 64

// deniedClaudeArgs is the set of flags agent-director must own end-to-end.
// --settings would race with our hook synthesis; --print/--output-format exit before any
// hook fires so the supervision model breaks (SRD §7.2 step 3).
//
// --setting-sources is intentionally not on this list: clean-slate Spawns
// (suppressing the user tier) are a supported configuration per SRD §19 Q5.
var deniedClaudeArgs = map[string]struct{}{
	"--settings":      {},
	"--print":         {},
	"--output-format": {},
}

// reservedEnvKeyPrefix names the env-var namespace agent-director owns.
// Any env-var name (envVarName) starting with this prefix would alias one of
// our routing vars (AGENT_DIRECTOR_INSTANCE_ID, AGENT_DIRECTOR_RELAY_MODE,
// AGENT_DIRECTOR_LABEL_*) so we reject it at validation time.
const reservedEnvKeyPrefix = "AGENT_DIRECTOR_"

// ReservedHomeEnvKey is HOME, the one exact env-var name outside
// reservedEnvKeyPrefix that extra_env may not set, whatever its value, an
// empty one included (bug b.nas). The agent's hooks run a bare
// `agent-director hook`, which resolves its config and store from the pane's
// HOME, so an extra_env HOME would send the agent's hook events to another
// agent-director store and leave the spawner's row pending until
// find-missing marks it missing. It is matched against the name tmux sets
// (envVarName), not the raw key, so a key such as "HOME=/x" is refused too
// (ReservedHomeKey). The extra_env check (ValidateExtraEnv) refuses it at
// spawn and at make-template, and resume refuses a row whose stored extra env
// has it (a row spawned before the refusal), all with ErrReservedEnvKey.
const ReservedHomeEnvKey = "HOME"

// ReservedHomeReason is why HOME is refused in extra_env, the one text
// spawn's, make-template's and resume's ErrReservedEnvKey descriptions share.
const ReservedHomeReason = "the agent's hook resolves agent-director's config and store from HOME, so its events would reach another agent-director store and the row would stay pending until find-missing marks it missing"

// ReservedHomeAlternative is what a caller who set HOME in extra_env sets
// instead, shared like ReservedHomeReason. It names the folder variable of the
// agent the call is for (SR-4.4): CLAUDE_CONFIG_DIR for claude, CODEX_HOME for
// codex; CURSOR_CONFIG_DIR and CURSOR_DATA_DIR for Cursor configuration/data.
// Claude/Codex variables are named when no agent is known (make-template
// with no agent).
func ReservedHomeAlternative(agent string) string {
	if IsPaneOnly(agent) {
		return "keep the invoking HOME"
	}
	switch agent {
	case config.AgentClaude:
		return "to give the agent its own Claude Code config, set an absolute CLAUDE_CONFIG_DIR in extra_env instead"
	case config.AgentCodex:
		return "to give the agent its own Codex config, set an absolute CODEX_HOME in extra_env instead"
	case config.AgentCursor:
		return "keep HOME unchanged; for Cursor configuration/data with the existing personal login, set absolute CURSOR_CONFIG_DIR and CURSOR_DATA_DIR in extra_env; these directories do not isolate account credentials"
	}
	return "to give the agent its own config, set an absolute CLAUDE_CONFIG_DIR (Claude Code) or CODEX_HOME (Codex) in extra_env instead"
}

// InvalidEnvKeyAlternative is what a caller whose extra_env key is not a valid
// env-var name (EnvKeyProblem) does instead, the one text spawn's,
// make-template's and resume's malformed-key ErrReservedEnvKey descriptions
// share (bug b.vpb).
const InvalidEnvKeyAlternative = "give each variable its own name as the key (not empty, with no '=' and no NUL byte) and its value as the value"

// Validate runs the SRD §7.2 checks in order and short-circuits on the
// first failure. No file or tmux side effects on any error. The Resolved
// value is updated in place when cwd canonicalization succeeds — callers
// that want to preserve the original input should save it before calling.
//
// Validation order (load-bearing — preserves error precedence the SRD
// pins):
//  1. cwd shape, existence, type, and that it can be entered
//     (CwdEnterError). Canonicalize via EvalSymlinks so two callers spawning
//     into /foo/bar and /foo/./bar end up with the same row.
//  2. relay_mode is "on" / "off" / "" if set.
//  3. The agent (SR-1.3 step 5): the resolved agent is claude, codex, cursor, droid or opencode,
//     else ErrAgentInvalid for a given value and ErrAgentMissing for none.
//  4. CheckExperimental requires the pane-only agent's experimental flag.
//  5. Argument ownership (SR-2.1): inherited template agent_args belong to
//     the resolved agent, else ErrAgentArgsMismatch.
//  6. Pane-only agents use ValidatePaneOnlySettings: validate the arguments
//     with the model required, then refuse relay_mode on and any allow,
//     deny or ask entry. For Droid, check forms and the required model,
//     then Template values, then the model's acceptance of any Effort.
//     Other agents' agent_args contain no denied flag (both --flag VALUE and
//     --flag=VALUE forms), except resume selectors removed on a verified
//     finished-agent switch. Claude print is checked on the full original
//     list, before removal. Claude uses deniedClaudeArgs and ClaudeResumeArgs; Codex uses
//     CheckCodexArgs (subcommands, --remote, and the hooks, paste-burst and
//     question-tool settings agent-director owns), which reads the
//     question-tool setting from r.DisableAskUser. Cursor uses CursorArgs.
//  7. A codex or cursor spawn carries no allow, deny or ask entry
//     (ErrPermissionsUnsupported).
//  8. ValidateExtraEnv first refuses the effective pane-only agent's forbidden
//     keys, then HOME, the AGENT_DIRECTOR_ namespace and malformed keys;
//     Cursor's credential and directory checks follow for Cursor only.
//  9. An explicitly supplied tmux session name passes validateTmuxSessionName.
//  10. The agent's forwarded host credentials must be present and nonempty.
//
// Labels normalization is a no-op here; the prefix guard in §7.2 step 5
// lands at env-composition time.
func Validate(r *Resolved) error {
	if err := validateCwd(r); err != nil {
		return err
	}
	if err := validateRelayMode(r.RelayMode); err != nil {
		return err
	}
	if err := validateAgent(r); err != nil {
		return err
	}
	if err := CheckExperimental(r.Agent, r.Experimental); err != nil {
		return err
	}
	if err := validateArgsOwnership(r); err != nil {
		return err
	}
	if err := validateSpawnArgs(r); err != nil {
		return err
	}
	if r.Agent == config.AgentCursor && r.Permissions != nil {
		if err := RefuseCursorPermissions(r.Permissions.Allow, r.Permissions.Deny, r.Permissions.Ask); err != nil {
			return err
		}
	}
	if r.Agent == config.AgentCodex && r.Permissions != nil {
		if err := RefuseCodexPermissions(r.Permissions.Allow, r.Permissions.Deny, r.Permissions.Ask); err != nil {
			return err
		}
	}
	if err := ValidateExtraEnv(r.ExtraEnv, r.Agent); err != nil {
		return err
	}
	if r.TmuxSessionNameSupplied {
		if err := validateTmuxSessionName(r.TmuxSessionName); err != nil {
			return err
		}
	}
	return validateHostCredentials(r.Agent)
}

// validateAgent applies SR-1.3 step 5 to r.Agent, the resolved agent (the
// call's own, else its template's; Resolve). A value other than claude,
// codex, cursor, droid or opencode, case-sensitively, is ErrAgentInvalid; none is ErrAgentMissing. A
// template's own bad agent never gets here: loading it is
// ErrTemplateMalformed (config.LoadTemplate).
func validateAgent(r *Resolved) error {
	switch {
	case r.Agent == "":
		return fmt.Errorf("%w: the call gives no agent and its template names none; pass agent %s (--agent on the CLI), or put agent in the template; for a Claude launch, also state delivery as busy_send or typed in the template or on the call",
			ErrAgentMissing, config.AgentChoices(r.Experimental))
	case !config.ValidAgent(r.Agent):
		return fmt.Errorf("%w: agent %q (want %s); for a Claude launch, also state delivery as busy_send or typed in the template or on the call", ErrAgentInvalid, r.Agent, config.AgentChoices(r.Experimental))
	}
	return nil
}

// validateArgsOwnership applies SR-2.1 (SR-1.3 step 6). Resolve records, in
// InheritedArgsAgent, the agent of a template whose non-empty agent_args the
// spawn would inherit; a different resolved agent is ErrAgentArgsMismatch
// rather than a silent drop or a pass-through to the wrong agent. A call that
// supplies its own agent_args, an explicit empty list included, replaces
// the argument list and is never refused here. Only a matching Droid
// Template can still supply settings at the next step.
func validateArgsOwnership(r *Resolved) error {
	if r.InheritedArgsAgent == "" || r.InheritedArgsAgent == r.Agent {
		return nil
	}
	return fmt.Errorf("%w: template %q's agent_args are for agent %s and this spawn's agent is %s, so they are not inherited; spawn agent %s, or pass this call's own non-empty agent_args, which replace the template's; for a Claude launch, also state delivery as busy_send or typed in the template or on the call",
		ErrAgentArgsMismatch, r.Template, r.InheritedArgsAgent, r.Agent, r.InheritedArgsAgent)
}

// RefuseCodexPermissions is the one refusal of allow, deny and ask entries for
// a codex agent (SR-5.5): ErrPermissionsUnsupported when any of the three
// lists holds an entry, nil otherwise (empty lists are not entries). Spawn
// (Validate, for the call's and the template's merged entries) and
// make-template (for a codex template) both call it, so a template is never
// saved that every spawn using it would refuse. The description points to the
// agent's own permission controls. The question-tool setting's own deny entry
// is never one of these entries.
func RefuseCodexPermissions(allow, deny, ask []string) error {
	if len(allow)+len(deny)+len(ask) == 0 {
		return nil
	}
	return fmt.Errorf("%w: a codex agent takes no allow, deny or ask entries; set permission rules in the rules/ folder of the group's Codex folder and use Codex's own permission controls",
		ErrPermissionsUnsupported)
}

// validateTmuxSessionName applies SR-2.1, SR-2.2, SR-2.3. The function
// is only invoked when the caller explicitly supplied a value
// (gated upstream via SpawnParams.TmuxSessionNameSupplied). The
// validator rejects empty, byte length > MaxTmuxSessionNameBytes,
// non-UTF-8, '#', ':', '.', '$', '\', and ASCII control characters
// (\x00-\x1f / \x7f). '$' and '\' are rejected because tmux cannot
// match such a name exactly: a target such as "=$7:" reads as the
// session id $7, and a backslash goes through tmux's escaping (SR-9.2).
// It does NOT silently rewrite — callers must pick a name they want
// byte-for-byte (contrast with SanitizeSessionName, which is a
// defaulting concern). The empty refusal names the param in its one
// spelling, manifest.TmuxSessionNameSpelling (b.ro3), since MCP and the
// TypeScript client reach it too.
func validateTmuxSessionName(name string) error {
	if name == "" {
		return fmt.Errorf("%w: %s was supplied with an empty value", ErrTmuxSessionNameEmpty, manifest.TmuxSessionNameSpelling)
	}
	if len(name) > MaxTmuxSessionNameBytes {
		return fmt.Errorf("%w: %d bytes (max %d)", ErrTmuxSessionNameTooLong, len(name), MaxTmuxSessionNameBytes)
	}
	if !utf8.ValidString(name) {
		return fmt.Errorf("%w: not valid UTF-8", ErrTmuxSessionNameInvalid)
	}
	for i := 0; i < len(name); i++ {
		b := name[i]
		switch {
		case b == '#', b == ':', b == '.', b == '$', b == '\\':
			return fmt.Errorf("%w: contains reserved character %q", ErrTmuxSessionNameInvalid, b)
		case b <= 0x1f, b == 0x7f:
			return fmt.Errorf("%w: contains ASCII control byte 0x%02x", ErrTmuxSessionNameInvalid, b)
		}
	}
	return nil
}

// validateCwd applies SRD §7.2 step 1 and overwrites r.CWD with the
// canonical path so the launch INSERT records the canonical form.
func validateCwd(r *Resolved) error {
	if r.CWD == "" {
		return fmt.Errorf("%w: cwd is required", ErrCwdMissing)
	}
	// Reject obvious URL shapes — they would canonicalize to nothing useful.
	if strings.Contains(r.CWD, "://") {
		return fmt.Errorf("%w: %q is not a path", ErrCwdNotAPath, r.CWD)
	}
	path := r.CWD
	if strings.HasPrefix(path, "~/") || path == "~" {
		u, err := user.Current()
		if err != nil {
			return fmt.Errorf("%w: resolve home: %v", ErrCwdNotAPath, err)
		}
		if path == "~" {
			path = u.HomeDir
		} else {
			path = filepath.Join(u.HomeDir, strings.TrimPrefix(path, "~/"))
		}
	}
	if !filepath.IsAbs(path) {
		return fmt.Errorf("%w: %q is not absolute", ErrCwdNotAPath, r.CWD)
	}
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		// EvalSymlinks distinguishes the "no such file" path from other
		// I/O failures via os.IsNotExist on the unwrapped error.
		if os.IsNotExist(err) {
			return fmt.Errorf("%w: %q", ErrCwdNotFound, r.CWD)
		}
		return fmt.Errorf("%w: %v", ErrCwdNotFound, err)
	}
	info, err := os.Stat(canonical)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("%w: %q", ErrCwdNotFound, r.CWD)
		}
		return fmt.Errorf("%w: stat %q: %v", ErrCwdNotFound, canonical, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("%w: %q is not a directory", ErrCwdNotADirectory, r.CWD)
	}
	if err := CwdEnterError(canonical); err != nil {
		return fmt.Errorf("%w: %q cannot be entered (no search permission: %v)", ErrCwdNotFound, r.CWD, err)
	}
	r.CWD = canonical
	return nil
}

// CwdEnterError returns nil when this process may enter the directory dir,
// else access(2)'s error for search permission on it (bug b.qwo). stat needs
// search permission only on dir's parents, so a directory whose own mode
// denies search (mode 000) passes the stat and IsDir checks; tmux, unable to
// enter it, would start the agent in another directory and report success.
// access(2) is used rather than chdir, which would change the working
// directory of the whole process while pkg/api serves concurrent callers.
// Spawn (validateCwd) and resume (pkg/api savedCwdError) both call it after
// their IsDir check and refuse a failure with ErrCwdNotFound.
func CwdEnterError(dir string) error {
	return unix.Access(dir, unix.X_OK)
}

// validateRelayMode applies SRD §7.2 step 2. Empty is OK: the defaults pass
// fills it with off for pane-only agents or the config default for others.
func validateRelayMode(m string) error {
	switch m {
	case "", "on", "off":
		return nil
	default:
		return fmt.Errorf("%w: %q (want on/off)", ErrRelayModeInvalid, m)
	}
}

// validateSpawnArgs inspects original ownership before extraction. Exact denied
// long tokens owned as values are always refused; dropping them would change
// the option's value. Claude print is checked before any selector is removed.
func validateSpawnArgs(r *Resolved) error {
	if IsPaneOnly(r.Agent) {
		return ValidatePaneOnlySettings(r, true)
	}
	original := r.AgentArgs
	if r.Agent == config.AgentCursor {
		args := original
		var extracted ExtractedArgs
		if r.DropResumeArgs {
			extracted = ExtractResumeArgs(r.Agent, original)
			args = extracted.Args
		}
		if _, _, err := CursorArgs(args); err != nil {
			return err
		}
		if r.DropResumeArgs {
			r.AgentArgs = args
			r.DroppedArgs = extracted.Dropped
		}
		return nil
	}
	if r.Agent == config.AgentClaude {
		if err := refuseClaudePrint(original); err != nil {
			return err
		}
	}
	// Preserve Codex's first-argument refusal order on ordinary paths.
	if r.Agent == config.AgentCodex && !r.DropResumeArgs {
		return CheckCodexArgs(original, r.DisableAskUser)
	}
	extracted := ExtractResumeArgs(r.Agent, original)
	removed := make(map[int]ArgOption, len(extracted.Removed))
	for _, o := range extracted.Removed {
		if _, exists := removed[o.Index]; !exists {
			removed[o.Index] = o
		}
	}
	for i, token := range original {
		key, _, _ := strings.Cut(token, "=")
		deniedLong := false
		switch r.Agent {
		case config.AgentClaude:
			_, deniedLong = deniedClaudeArgs[key]
			deniedLong = deniedLong || ClaudeResumeArgs[key]
		case config.AgentCodex:
			deniedLong = key == codexOptRemote || key == codexOptRemoteAuthTokenEnv || CodexResumeArgs[key] && strings.HasPrefix(key, "--")
		}
		o, drops := removed[i]
		if deniedLong && !(r.DropResumeArgs && drops && o.Canonical == key) {
			return fmt.Errorf("%w: %s", ErrSpawnDeniedFlag, key)
		}
		if drops && !r.DropResumeArgs {
			return fmt.Errorf("%w: %s", ErrSpawnDeniedFlag, o.Name)
		}
	}
	args := original
	if r.DropResumeArgs {
		args = extracted.Args
	}
	if r.Agent == config.AgentCodex {
		if err := CheckCodexArgs(args, r.DisableAskUser); err != nil {
			return err
		}
	}
	if r.DropResumeArgs {
		r.AgentArgs = args
		r.DroppedArgs = extracted.Dropped
	}
	return nil
}

// refuseClaudePrint checks the full original list, including exact long
// tokens owned as values, before selector extraction can alter a cluster.
func refuseClaudePrint(args []string) error {
	parsed := make(map[int]string)
	for _, o := range ReadClaudeArgs(args).Options {
		if o.Canonical == "--print" {
			parsed[o.Index] = o.Name
		}
	}
	for i, token := range args {
		key, _, _ := strings.Cut(token, "=")
		if key == "--print" {
			return fmt.Errorf("%w: %s", ErrSpawnDeniedFlag, key)
		}
		if name, print := parsed[i]; print {
			return fmt.Errorf("%w: %s", ErrSpawnDeniedFlag, name)
		}
	}
	return nil
}

// ValidateExtraEnv is the whole extra_env check, SRD §7.2 step 4. Spawn
// validation (Validate) and make-template (pkg/api MakeTemplate, bug b.66q)
// both call it, so make-template refuses a template's extra_env with the same
// error spawn would give for it, instead of saving a template every spawn that
// uses it is refused for. Reserved-key rules apply to
// each key's env-var name (envVarName), the name tmux actually sets, not the
// raw key. The checks are case-sensitive (POSIX env vars are case-sensitive)
// and permit auth env vars without the reserved prefix unless the effective
// agent's environment policy refuses them.
//
// The effective pane-only agent's forbidden keys are checked first, even
// with empty values; Droid also refuses PATH and every LD_ name there.
// HOME follows (ReservedHomeKey, bug b.nas): a key whose
// name is HOME, whatever its value, an empty one included, is refused.
// For native agents the message quotes the key as given and says it sets
// HOME, why that is refused
// (ReservedHomeReason) and what to set instead (ReservedHomeAlternative,
// which names the folder variables of agent, or both Claude/Codex variables
// when no agent is known).
// Then a key whose name has the AGENT_DIRECTOR_ prefix is refused, quoted
// for native agents. Last among the generic checks, a key that is not a
// valid env-var name (InvalidEnvKey, bug b.vpb:
// empty, or holding '=' or a NUL byte) is refused, also with
// ErrReservedEnvKey, the native-agent message quoting the key as given, saying it is not a
// valid env-var name and what is wrong with it (EnvKeyProblem) and what to do
// instead (InvalidEnvKeyAlternative). Such a key is refused, never rewritten:
// tmux would set a different variable than the one pre-trust and resume read
// by its exact key. A key that is both reserved and malformed, such as
// "HOME=/x", gets the reserved-name message.
// Each rule names the first matching key in sorted order, so the error is
// stable. At spawn, env is the merged extra env (a template's keys included),
// so a template that sets HOME, or has a malformed key (one saved before
// make-template checked its keys), is refused too. make-template passes the
// template's own extra_env, before it creates the templates directory or
// writes anything, so a refused template leaves no file, new or replaced.
// For effective Cursor only, explicit credential-profile selectors and invalid
// directory selections are then refused, without values in the error. Generic
// templates defer Cursor and pane-only checks until their effective agent is resolved.
// Pane-only refusals also omit malformed key text: it can embed a value.
func ValidateExtraEnv(env map[string]string, agent string) error {
	if err := validatePaneOnlyEnv(agent, env); err != nil {
		return err
	}
	if k, ok := ReservedHomeKey(env); ok {
		if IsPaneOnly(agent) {
			return fmt.Errorf("%w: extra_env sets reserved HOME; remove that entry and %s", ErrReservedEnvKey, ReservedHomeAlternative(agent))
		}
		return fmt.Errorf("%w: extra_env key %q sets %s, which is reserved: %s; remove %q from extra_env, and %s",
			ErrReservedEnvKey, k, ReservedHomeEnvKey, ReservedHomeReason, k, ReservedHomeAlternative(agent))
	}
	if k, ok := firstEnvKey(env, func(key string) bool { return strings.HasPrefix(envVarName(key), reservedEnvKeyPrefix) }); ok {
		if IsPaneOnly(agent) {
			return fmt.Errorf("%w: extra_env uses the reserved AGENT_DIRECTOR_ namespace; remove that entry", ErrReservedEnvKey)
		}
		return fmt.Errorf("%w: %q", ErrReservedEnvKey, k)
	}
	if k, ok := InvalidEnvKey(env); ok {
		if IsPaneOnly(agent) {
			return fmt.Errorf("%w: extra_env has an invalid key: %s; %s", ErrReservedEnvKey, EnvKeyProblem(k), InvalidEnvKeyAlternative)
		}
		return fmt.Errorf("%w: extra_env key %q is not a valid env-var name: %s; remove %q from extra_env, and %s",
			ErrReservedEnvKey, k, EnvKeyProblem(k), k, InvalidEnvKeyAlternative)
	}
	if agent == config.AgentCursor {
		return ValidateCursorEnv(env)
	}
	return nil
}

// ValidateCursorEnv is also used for saved rows after resume's historical
// HOME/malformed-key guards. It intentionally does not revalidate saved AD keys.
func ValidateCursorEnv(env map[string]string) error {
	if err := cursorenv.Validate(env); err != nil {
		return fmt.Errorf("%w: %v", ErrReservedEnvKey, err)
	}
	return nil
}

// ReservedHomeKey returns the first key of env, in sorted order, whose
// env-var name (envVarName: the part before the first '=') is HOME
// (ReservedHomeEnvKey), and true; "" and false when no key sets HOME. The
// exact key HOME matches, and so does any key such as "HOME=/x", which tmux
// would launch with HOME set to "/x=<value>". It is the one HOME rule for
// the extra_env check (ValidateExtraEnv: spawn validation and make-template)
// and resume's refusal of a stored row (pkg/api), so all refuse the same keys
// and name the same one.
func ReservedHomeKey(env map[string]string) (string, bool) {
	return firstEnvKey(env, func(key string) bool { return envVarName(key) == ReservedHomeEnvKey })
}

// InvalidEnvKey returns the first key of env, in sorted order, that is not a
// valid env-var name (EnvKeyProblem: it is empty, or it holds '=' or a NUL
// byte), and true; "" and false when every key is valid (bug b.vpb). tmux is
// given each entry as key+"="+value and splits it at the first '=', so such a
// key would set a different variable than the one pre-trust and resume look
// up by its exact key (the key "CLAUDE_CONFIG_DIR=/x" sets CLAUDE_CONFIG_DIR
// to "/x=<value>", which neither sees). It is the one malformed-key rule for
// the extra_env check (ValidateExtraEnv: spawn validation and make-template)
// and resume's refusal of a stored row (pkg/api), so all refuse the same keys
// and name the same one.
func InvalidEnvKey(env map[string]string) (string, bool) {
	return firstEnvKey(env, func(key string) bool { return EnvKeyProblem(key) != "" })
}

// EnvKeyProblem says why key is not a valid env-var name for extra_env, or
// returns "" when it is: it is empty, it contains '=', or it contains a NUL
// byte. Nothing else is checked. It is the reason spawn's, make-template's and
// resume's malformed-key ErrReservedEnvKey descriptions share (InvalidEnvKey).
func EnvKeyProblem(key string) string {
	switch {
	case key == "":
		return "it is empty, so tmux would be given \"=<value>\", which names no variable"
	case strings.IndexByte(key, '=') >= 0:
		return "it contains '=', and tmux splits each KEY=VALUE entry at its first '=', so it would set a different variable"
	case strings.IndexByte(key, 0) >= 0:
		return "it contains a NUL byte, which no env-var name can hold and no tmux argument can carry"
	}
	return ""
}

// envVarName returns the name of the env var tmux sets for an extra_env key:
// the part before the first '=', or the whole key when it has none. tmux is
// given each entry as key+"="+value (internal/tmux sortedEnvFlags) and splits
// it at the first '=', so the key "HOME=/x" sets HOME, not "HOME=/x".
func envVarName(key string) string {
	if i := strings.IndexByte(key, '='); i >= 0 {
		return key[:i]
	}
	return key
}

// firstEnvKey returns the smallest key of env (the first in sorted order)
// that satisfies match, and true; "" and false when none does. match is given
// the key as stored; a reserved-name rule applies envVarName itself. Taking
// the smallest, not the first in map order, keeps the key a refusal names
// stable across runs.
func firstEnvKey(env map[string]string, match func(key string) bool) (string, bool) {
	first, found := "", false
	for k := range env {
		if match(k) && (!found || k < first) {
			first, found = k, true
		}
	}
	return first, found
}
