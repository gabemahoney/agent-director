package spawn

import (
	"fmt"
	"path/filepath"

	"github.com/gabemahoney/agent-director/internal/layout"
)

// JsonlPath returns the absolute on-disk path of the JSONL transcript
// Claude Code maintains for a session under the DEFAULT config dir
// (~/.claude). Per SRD §8.2 the layout is:
//
//	~/.claude/projects/<slug(cwd)>/<session_id>.jsonl
//
// where `slug(cwd)` replaces every non-[A-Za-z0-9-] rune with `-`.
//
// This slug rule MUST stay byte-for-byte compatible with Claude Code's
// own algorithm. A "future cleanup" that unifies this with the tmux
// session-name sanitizer (SanitizeSessionName, which preserves `_`)
// would break resume — the on-disk JSONL path is determined by Claude
// Code itself, not by agent-director, so any divergence makes the
// resume pre-flight Stat fail. The asymmetry is intentional.
//
// JsonlPath does NOT touch the filesystem; it only composes the path.
// Resume's caller-side Stat is the I/O that verifies the file exists.
//
// JsonlPath is a thin wrapper over JsonlPathIn that resolves the config
// dir to $HOME/.claude. Spawns launched under a custom CLAUDE_CONFIG_DIR
// keep their transcripts under <CLAUDE_CONFIG_DIR>/projects/... — those
// callers must use JsonlPathIn with the config dir from the row's
// ExtraEnv (see resumeImpl's fallback in pkg/api/resume.go).
func JsonlPath(cwd, sessionID string) (string, error) {
	// Validate before resolving HOME so an empty sessionID reports against
	// JsonlPath (not JsonlPathIn) and needs no home lookup.
	if sessionID == "" {
		return "", fmt.Errorf("JsonlPath: sessionID is empty")
	}
	home, err := layout.HomeDir()
	if err != nil {
		return "", fmt.Errorf("JsonlPath: home dir: %w", err)
	}
	return JsonlPathIn(filepath.Join(home, ".claude"), cwd, sessionID)
}

// JsonlPathIn composes the JSONL transcript path under an explicit
// Claude Code config dir, i.e.:
//
//	<configDir>/projects/<slug(cwd)>/<session_id>.jsonl
//
// It is the config-dir-aware sibling of JsonlPath: when a Spawn ran
// under a custom CLAUDE_CONFIG_DIR (persisted in the row's ExtraEnv, an
// inherited one included),
// its transcript lives under <CLAUDE_CONFIG_DIR>/projects/... rather
// than ~/.claude/projects/..., so resume's fallback must compose the
// path from that config dir. The same byte-for-byte slug rule applies
// (see JsonlPath docs) — configDir only replaces the ~/.claude prefix.
//
// This layout is undocumented by Anthropic and experimental. If Claude changes
// it, the fallback can quietly miss: Resume From refuses Sources whose recorded
// path is unavailable with ErrJsonlMissing, or ErrJsonlNeverWritten when no path
// or visible history was recorded. Kept by horde_dev_pgm's 2026-12-20 decision
// under the User's "Stable provider interfaces" rule.
//
// JsonlPathIn does NOT touch the filesystem; it only composes the path.
func JsonlPathIn(configDir, cwd, sessionID string) (string, error) {
	if sessionID == "" {
		return "", fmt.Errorf("JsonlPathIn: sessionID is empty")
	}
	if configDir == "" {
		return "", fmt.Errorf("JsonlPathIn: configDir is empty")
	}
	return filepath.Join(configDir, "projects",
		slugifyCwd(cwd), sessionID+".jsonl"), nil
}

// slugifyCwd implements the Claude Code slug rule: every rune outside
// [A-Za-z0-9-] becomes '-'. Note this differs from
// SanitizeSessionName, which preserves '_' as well — keep them
// distinct on purpose (see JsonlPath docs).
func slugifyCwd(cwd string) string {
	out := make([]byte, 0, len(cwd))
	for _, r := range cwd {
		switch {
		case r >= 'A' && r <= 'Z',
			r >= 'a' && r <= 'z',
			r >= '0' && r <= '9',
			r == '-':
			out = append(out, byte(r))
		default:
			// Single-byte replacement for every other rune — including
			// '/', '.', '_', spaces, dots, and any multi-byte UTF-8.
			// Multi-byte runes collapse to ONE '-', not one per byte,
			// because the for-range over a string iterates by rune.
			out = append(out, '-')
		}
	}
	return string(out)
}
