package spawn

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/layout"
)

// PreTrustOutcome is what one pre-trust step did for a launch (SR-22.6 "The
// field"). Its values are the words of the public pre_trust result field.
//
// For a claude agent the step writes the folder-trust entry into .claude.json
// (PreTrust). For a codex agent it writes nothing: the outcome is decided
// from the launch's inputs alone (CodexPreTrust) and the folder trust travels
// on the launch's command line.
// Cursor has no validated ACP trust grant: its composition carries failed,
// or skipped when opted out. This outcome never changes permission policy.
// Pane-only launches always report skipped regardless of NoPreTrust, with
// no trust grant or trust-file write.
type PreTrustOutcome string

const (
	// PreTrustOK: Claude Code's folder-trust entry was written, so it should
	// not show its folder-trust prompt for the directory; or, for Codex, the
	// launch carries the folder trust and the bypass of Codex's hook review
	// on its command line, so Codex should not stop at its folder-trust prompt.
	PreTrustOK PreTrustOutcome = "ok"
	// PreTrustSkipped: no pre-trust was attempted. Pane-only launches always
	// skip, regardless of NoPreTrust; no trust grant or trust-file write.
	// For other agents it records the launch's opt-out (the spawn caller's,
	// or the row's recorded choice on resume); for Codex the launch carries
	// neither the folder trust nor the bypass.
	PreTrustSkipped PreTrustOutcome = "skipped"
	// PreTrustFailed: pre-trust was attempted and did not take effect. For
	// Claude: the .claude.json file is missing, or could not be read, parsed
	// or written, its lock held by another process included, or the extra
	// env's CLAUDE_CONFIG_DIR is set but not usable (see ConfigDirUsable). For
	// Codex: the extra env's CODEX_HOME is set but not an absolute path (see
	// CodexPreTrust), and the launch carries neither the folder trust nor the
	// bypass. The launch proceeds; the agent may stop at the prompt.
	// Cursor: ACP pre-trust is unsupported; no trust grant was made.
	PreTrustFailed PreTrustOutcome = "failed"
)

// CodexPreTrust is the pre-trust step of a codex launch (SR-5.4, SR-4.4): a
// pure function of the launch's inputs that reads and writes no file and takes
// no lock, so a Codex launch leaves ~/.claude.json and every Codex folder as
// they were. off is whether pre-trust is off for the launch (the spawn
// caller's NoPreTrust, or for resume the row's recorded one).
//
//   - off: PreTrustSkipped.
//   - extraEnv sets CODEX_HOME to a value that is not absolute (an empty value
//     counts as unset): PreTrustFailed. Codex would resolve a relative value
//     against its pane's cwd, which agent-director cannot name for the caller.
//   - otherwise PreTrustOK.
//
// It prints nothing; the warning for a failed outcome is RunPreTrust's, printed
// only after the launch's composition succeeded.
func CodexPreTrust(extraEnv map[string]string, off bool) PreTrustOutcome {
	if off {
		return PreTrustSkipped
	}
	if dir := extraEnv[envCodexHome]; dir != "" && !filepath.IsAbs(dir) {
		return PreTrustFailed
	}
	return PreTrustOK
}

// envCodexHome is the variable that moves Codex's folder.
const envCodexHome = "CODEX_HOME"

// RunPreTrust is the pre-trust step of every launch (spawn, reuse, resume),
// run after the launch's composition succeeded. For a claude agent it is
// PreTrust. For a codex agent it does nothing but report carried, the outcome
// the composed launch carries (ComposedLaunch.PreTrust, ComposedRelaunch.PreTrust),
// so the outcome reported is exactly the one the composed argv was built for;
// for PreTrustFailed it prints one warning line to preTrustWarn naming
// CODEX_HOME and its value and saying the agent may stop at Codex's folder-trust
// prompt. It never returns an error and never fails a launch.
// For Cursor it reports carried without any trust I/O: failed prints the
// unsupported warning; skipped stays silent. Neither grants approval or trust.
// For pane-only launches it always returns PreTrustSkipped regardless of
// NoPreTrust, with no trust grant or trust-file write.
func RunPreTrust(agent string, carried PreTrustOutcome, cwd string, extraEnv map[string]string, off bool, cfg config.PreTrust) PreTrustOutcome {
	if IsPaneOnly(agent) {
		return PreTrustSkipped
	}
	if agent == config.AgentCursor {
		if carried == PreTrustFailed {
			fmt.Fprintln(preTrustWarn, "agent-director: Cursor ACP pre-trust is unsupported; no trust grant was made")
		}
		return carried
	}
	if agent != config.AgentCodex {
		return PreTrust(cwd, extraEnv, off, cfg)
	}
	if carried == PreTrustFailed {
		fmt.Fprintf(preTrustWarn, "agent-director: pre-trust failed (%s %q is not an absolute path); the agent may stop at Codex's folder-trust prompt\n", envCodexHome, extraEnv[envCodexHome])
	}
	return carried
}

// preTrustWarn is where PreTrust prints its one warning line for a failed
// attempt, for humans at the CLI. Held as a var so tests can capture it
// without touching os.Stderr (which the test harness drains for the JSON
// error envelope).
var preTrustWarn io.Writer = os.Stderr

// PreTrust is the one best-effort folder-trust pre-trust step every claude
// launch runs (SR-22.6; a codex launch's is CodexPreTrust, and RunPreTrust
// picks by agent): plain spawn (Launch) before its insert, spawn with reuse
// before its reset, and resume before its move to pending. off is whether
// pre-trust is off for this launch: the spawn caller's NoPreTrust, or for
// resume the row's recorded NoPreTrust. cfg is the loaded config's
// [pre_trust] table: its effective lock_wait_seconds
// (cfg.EffectiveLockWaitSeconds, 12 s by default; b.kr4) bounds the wait for
// Claude Code's lock on the file while another process holds it, so a launch
// that finds the lock held takes at most that much longer. Its effective
// lock_retry_first_delay_ms and lock_retry_max_delay_ms set the retry bases
// before jitter (25 ms and 500 ms by default).
//
// When off is true it attempts nothing, opens and creates no file, prints
// nothing and returns PreTrustSkipped. Otherwise it runs preTrustCwd for cwd,
// resolving the target .claude.json from extraEnv (claudeJSONFor: a usable
// CLAUDE_CONFIG_DIR first, then agent-director's own $HOME), and returns
// PreTrustOK when the entry was written. Any failure, a missing file or an
// unusable CLAUDE_CONFIG_DIR included, returns PreTrustFailed and prints
// exactly one line to preTrustWarn saying "pre-trust failed", naming the
// resolved file (when none could be resolved, only the reason: for an
// unusable CLAUDE_CONFIG_DIR, its name and quoted value) and saying the agent
// may stop at Claude Code's folder-trust prompt; it names no label, token or
// environment value other than the extra env's CLAUDE_CONFIG_DIR. PreTrust
// never returns an error and never fails a launch.
func PreTrust(cwd string, extraEnv map[string]string, off bool, cfg config.PreTrust) PreTrustOutcome {
	if off {
		return PreTrustSkipped
	}
	err := preTrustCwd(cwd, extraEnv, cfg)
	if err == nil {
		return PreTrustOK
	}
	reason := err.Error()
	if errors.Is(err, ErrClaudeJSONMissing) {
		reason = "file does not exist"
	}
	if path, perr := claudeJSONFor(extraEnv); perr == nil {
		fmt.Fprintf(preTrustWarn, "agent-director: pre-trust failed for %s (%s); the agent may stop at Claude Code's folder-trust prompt\n", path, reason)
	} else {
		fmt.Fprintf(preTrustWarn, "agent-director: pre-trust failed (%s); the agent may stop at Claude Code's folder-trust prompt\n", reason)
	}
	return PreTrustFailed
}

// claudeJSONPath returns the default $HOME/.claude.json path, $HOME being
// agent-director's own, resolved through layout.HomeDir. Held as a var so
// tests can substitute a temp file. claudeJSONFor uses this only when
// the launch's extra env does not set CLAUDE_CONFIG_DIR (absent or empty).
var claudeJSONPath = func() (string, error) {
	home, err := layout.HomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".claude.json"), nil
}

// ConfigDirUsable reports whether dir, the CLAUDE_CONFIG_DIR value of a
// launch's or row's extra env, can be used to find that launch's Claude Code
// files: only an absolute path can (bugs b.1ba, b.nje). Claude Code resolves
// a relative value against its pane's cwd, while agent-director would resolve
// it against its own caller's cwd, a different directory for each caller, so
// a non-absolute value (relative, `~`-prefixed or whitespace-only) is never
// used. An empty value is not absolute either; it means CLAUDE_CONFIG_DIR is
// not set.
//
// It is the one rule for every reader of the value. Pre-trust's .claude.json
// (claudeJSONFor) tells an empty value from a set but unusable one: empty
// targets agent-director's own $HOME/.claude.json, unusable is refused. The
// transcript paths resume and find-missing compose (pkg/api) treat both
// alike, falling back to ~/.claude.
func ConfigDirUsable(dir string) bool {
	return filepath.IsAbs(dir)
}

// ResumeAccountFolder resolves a recorded row's Account Folder for Resume
// From, as pre-trust resolved it for the row's launch: the row's recorded
// CLAUDE_CONFIG_DIR (Claude) or CODEX_HOME (Codex), else the agent's default
// folder under the home that home returns. home is called only for a row with
// no selector, and its error is returned as is. Resume From passes the home
// of the agent-director process that recorded the row's current Launch
// (store.LaunchHome), because rows launched under different homes can share
// one store; when no home is recorded (only a covered Claude Launch records
// one), it passes the resuming process's HOME, as ordinary resume and
// find-missing do when they compose a transcript path. Callers comparing rows
// must use this same absolute path for transcript fallback.
//
// "" with a nil error means the folder cannot be established and never
// matches: an agent with no Account Folder, an unusable selector, or, for a
// row with no selector, a home that is not absolute or an extra env that sets
// HOME (ReservedHomeKey), under which the agent's default folder was not the
// launching home's. Never
// inherit the caller's account selector or disclose the stored value.
func ResumeAccountFolder(agent string, extraEnv map[string]string, home func() (string, error)) (string, error) {
	key, folder := envClaudeConfigDir, ".claude"
	switch agent {
	case "", config.AgentClaude:
	case config.AgentCodex:
		key, folder = envCodexHome, ".codex"
	default:
		return "", nil
	}
	if dir := extraEnv[key]; dir != "" {
		if !ConfigDirUsable(dir) {
			return "", nil
		}
		return filepath.Clean(dir), nil
	}
	if _, sets := ReservedHomeKey(extraEnv); sets {
		return "", nil
	}
	h, err := home()
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(h) {
		return "", nil
	}
	return filepath.Join(h, folder), nil
}

// errConfigDirNotAbsolute is the condition behind a CLAUDE_CONFIG_DIR that is
// set but not usable (ConfigDirUsable). claudeJSONFor returns it wrapped with
// the quoted value, so pre-trust reads and writes nothing.
var errConfigDirNotAbsolute = errors.New("is not an absolute path")

// claudeJSONFor resolves the .claude.json file pre-trust targets for a launch
// with extraEnv: the file the launched Claude Code reads (bugs b.18k, b.nje).
// extraEnv is the row's: for a spawn or reuse it already holds the
// CLAUDE_CONFIG_DIR agent-director inherited (launchExtraEnv, bug b.uzn), and
// agent-director's own CLAUDE_CONFIG_DIR is never read here, so a resume
// follows what the row recorded:
//   - extraEnv["CLAUDE_CONFIG_DIR"] absent or empty → agent-director's own
//     $HOME/.claude.json (via claudeJSONPath, stubbed by tests).
//   - Usable (ConfigDirUsable) → <CLAUDE_CONFIG_DIR>/.claude.json.
//   - Set but not usable → an error matching errConfigDirNotAbsolute that
//     quotes the value. Falling back to $HOME/.claude.json instead would
//     write the entry into a file the launched Claude Code does not read.
//
// The extra env's HOME is never consulted: no launch carries one, since spawn
// validation refuses any extra_env key that sets HOME (ReservedHomeKey: HOME
// itself or a key such as "HOME=/x") and resume refuses a row whose stored
// extra env has one, both with ErrReservedEnvKey (bug b.nas). The exact-key
// lookup of CLAUDE_CONFIG_DIR sees the variable the launch sets: no launch
// carries a key such as "CLAUDE_CONFIG_DIR=/x", which tmux would read as
// CLAUDE_CONFIG_DIR, since spawn validation refuses a key that is not a valid
// env-var name (InvalidEnvKey) and resume refuses a row whose stored extra env
// has one, both with ErrReservedEnvKey too (bug b.vpb).
func claudeJSONFor(extraEnv map[string]string) (string, error) {
	if dir := extraEnv["CLAUDE_CONFIG_DIR"]; dir != "" {
		if !ConfigDirUsable(dir) {
			return "", fmt.Errorf("CLAUDE_CONFIG_DIR %q %w", dir, errConfigDirNotAbsolute)
		}
		return filepath.Join(dir, ".claude.json"), nil
	}
	path, err := claudeJSONPath()
	if err != nil {
		return "", fmt.Errorf("resolve home: %w", err)
	}
	return path, nil
}

// ErrClaudeJSONMissing is the sentinel preTrustCwd returns, wrapped with the
// resolved path, when the .claude.json file does not exist (a fresh Claude
// Code install or a fresh CLAUDE_CONFIG_DIR). It is intentionally NOT in the
// §13.1 error catalog: PreTrust reports it as PreTrustFailed with a
// "pre-trust failed" warning line and the launch proceeds, since the agent
// can still answer the folder-trust prompt.
var ErrClaudeJSONMissing = errors.New("ErrClaudeJSONMissing")

// preTrustCwd flips the spawn's .claude.json projects[<cwd>].hasTrustDialogAccepted
// to true so the spawned Claude Code skips its workspace-trust dialog.
//
// It is the write behind PreTrust, which turns any error it returns into
// PreTrustFailed; it never runs when pre-trust is off for the launch.
//
// The target file is resolved from extraEnv by claudeJSONFor (bugs b.18k,
// b.nje):
//   - If extraEnv["CLAUDE_CONFIG_DIR"] is absolute → <CLAUDE_CONFIG_DIR>/.claude.json
//   - If it is absent or empty → agent-director's own $HOME/.claude.json (via
//     claudeJSONPath, stubbed by tests)
//   - If it is set but not absolute (ConfigDirUsable) → an error before any
//     file I/O: no file is stat'd, read or written and no lock dir is made.
//
// Behavior (per bugs b.f75, b.zjm and b.6rh):
//
//   - The read-modify-write runs under Claude Code's own lock on the file
//     (lockConfig, configlock.go): take the lock, read the entire file
//     under it, mutate the projects map, write the entire file via
//     temp+rename (writeFileAtomic), release the lock. Claude Code saves
//     the same file under that lock and re-reads it under the lock before
//     each save, so neither side's update is lost to the other, and
//     concurrent agent-director pre-trusts of one file run one at a time.
//     The wait is bounded by cfg's effective lock_wait_seconds, with retries
//     shaped by lock_retry_first_delay_ms and lock_retry_max_delay_ms.
//     When the wait runs out, or
//     the lock cannot be taken at all, nothing is written and the error
//     makes PreTrust report failed. The same holds when, just before the
//     write, lock.checkHold finds the lock held too long or taken over
//     by another process.
//   - If the file is a symlink (a dotfile-managed link, say), the write
//     goes through it, as Claude Code's own save does: writeFileAtomic
//     replaces the file the link resolves to, through a chain of links,
//     and leaves the link in place. The lock stays the literal
//     <path>.lock of the path claudeJSONFor resolved, with no symlink
//     resolved, matching Claude Code's lock (b.zjm).
//   - If the file does not exist (truly-fresh Claude Code install, or a
//     fresh CLAUDE_CONFIG_DIR), return ErrClaudeJSONMissing wrapped with
//     the path, before taking the lock, so neither the file nor the lock
//     dir is created; PreTrust reports that as failed and the launch
//     proceeds, so the agent may stop at the folder-trust prompt. Not our
//     problem to materialize the file out of thin air.
//   - Only the single key hasTrustDialogAccepted is set. We don't touch
//     hasCompletedProjectOnboarding or any other workspace-init keys
//     because those have semantics beyond trust.
//   - cwd must be the canonical absolute path the spawn will be
//     launched in — i.e. r.CWD after Validate's EvalSymlinks.
//
// The function preserves unknown top-level keys and unknown per-project
// keys verbatim via the json.RawMessage typed map. A future Claude Code
// release adding a new key under .projects.<path> will round-trip safely.
func preTrustCwd(cwd string, extraEnv map[string]string, cfg config.PreTrust) error {
	path, err := claudeJSONFor(extraEnv)
	if err != nil {
		return fmt.Errorf("pre-trust: %w", err)
	}

	if _, err := os.Stat(path); err != nil {
		return claudeJSONReadError(path, err)
	}
	// Bound Go-built seconds too; Load already refuses values above the maxima.
	lock, err := lockConfig(path, config.BoundedSeconds(int64(cfg.EffectiveLockWaitSeconds()), config.MaxPreTrustLockWaitSeconds),
		time.Duration(cfg.EffectiveLockRetryFirstDelayMs())*time.Millisecond,
		time.Duration(cfg.EffectiveLockRetryMaxDelayMs())*time.Millisecond)
	if err != nil {
		return fmt.Errorf("pre-trust: %w", err)
	}
	defer lock.unlock()

	raw, err := os.ReadFile(path)
	if err != nil {
		return claudeJSONReadError(path, err)
	}
	out, err := withTrustedCwd(raw, cwd, path)
	if err != nil {
		return err
	}
	preTrustBeforeCommit()
	if err := lock.checkHold(); err != nil {
		return fmt.Errorf("pre-trust: %w", err)
	}
	return writeFileAtomic(path, out, 0o600)
}

// preTrustBeforeCommit runs in preTrustCwd under the lock, after the new
// content is built and just before lock.checkHold. It does nothing; tests
// swap it to stand in for another process breaking or taking over the lock
// at that point.
var preTrustBeforeCommit = func() {}

// claudeJSONReadError is preTrustCwd's error for a failed stat or read of the
// .claude.json file at path: ErrClaudeJSONMissing wrapped with the path when
// the file does not exist, else the read error with context.
func claudeJSONReadError(path string, err error) error {
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: %s", ErrClaudeJSONMissing, path)
	}
	return fmt.Errorf("pre-trust: read %s: %w", path, err)
}

// withTrustedCwd returns the .claude.json content raw (read from path, named
// in errors) with projects[cwd].hasTrustDialogAccepted set to true and every
// other key kept. Empty content is treated as an empty object.
func withTrustedCwd(raw []byte, cwd, path string) ([]byte, error) {
	// Decode into a permissive shape: top-level keys are kept as
	// json.RawMessage so we don't have to enumerate Claude Code's full
	// schema. projects is the only key we actually mutate.
	top := map[string]json.RawMessage{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &top); err != nil {
			return nil, fmt.Errorf("pre-trust: parse %s: %w", path, err)
		}
	}

	projects := map[string]map[string]json.RawMessage{}
	if pj, ok := top["projects"]; ok && len(pj) > 0 {
		if err := json.Unmarshal(pj, &projects); err != nil {
			return nil, fmt.Errorf("pre-trust: parse projects: %w", err)
		}
	}

	entry := projects[cwd]
	if entry == nil {
		entry = map[string]json.RawMessage{}
	}
	entry["hasTrustDialogAccepted"] = json.RawMessage("true")
	projects[cwd] = entry

	pjOut, err := json.Marshal(projects)
	if err != nil {
		return nil, fmt.Errorf("pre-trust: marshal projects: %w", err)
	}
	top["projects"] = pjOut

	out, err := json.MarshalIndent(top, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("pre-trust: marshal top: %w", err)
	}
	return out, nil
}

// writeFileAtomic writes data to path via a temp file and os.Rename over the
// file atomicWriteTarget picks: when path is a symlink, the file the link
// resolves to, so the write goes through the link and leaves the link in
// place, as Claude Code's own save does (bug b.6rh); otherwise path itself.
// Renaming over the link instead would replace it with a regular file and
// leave its target stale, splitting a dotfile-managed .claude.json from its
// copy.
//
// The temp file is created in the replaced file's directory, so the rename
// stays within one filesystem even when a link points to another one. It
// is created with O_EXCL and a random suffix so concurrent writers don't
// clobber each other's temp files; on Linux rename(2) is atomic within a
// filesystem, so a reader either sees the old contents or the new contents
// but never a torn write.
//
// On error the temp file is removed best-effort. Mode is the
// permissions of the temp file *before* rename — since we read+rewrite
// an operator-owned file, 0o600 is a sane default that matches Claude
// Code's own permissions on ~/.claude.json (per inspection on the
// smoke-test VM).
func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	target, err := atomicWriteTarget(path)
	if err != nil {
		return err
	}
	dir := filepath.Dir(target)
	tmp, err := os.CreateTemp(dir, filepath.Base(target)+".tmp-*")
	if err != nil {
		return fmt.Errorf("create temp: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpPath) }

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("write temp: %w", err)
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("chmod temp: %w", err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return fmt.Errorf("close temp: %w", err)
	}
	if err := os.Rename(tmpPath, target); err != nil {
		cleanup()
		return fmt.Errorf("rename: %w", err)
	}
	return nil
}

// atomicWriteTarget returns the file writeFileAtomic replaces to write path
// (bug b.6rh). When path is a symlink it is the file the link resolves to
// (filepath.EvalSymlinks): through every link of a chain, each link's target
// taken relative to that link's directory when it is not absolute. A link
// that does not resolve (dangling, or a loop) returns an error, so nothing
// is written and the link is never replaced. Any other path is returned as
// is, a path that does not exist included, so a file removed since it was
// read is written again at path.
func atomicWriteTarget(path string) (string, error) {
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return path, nil
	case err != nil:
		return "", fmt.Errorf("check symlink: %w", err)
	case info.Mode()&os.ModeSymlink == 0:
		return path, nil
	}
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("resolve symlink %s: %w", path, err)
	}
	return target, nil
}
