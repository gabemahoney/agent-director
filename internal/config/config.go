// Package config implements TOML-backed configuration loading for
// agent-director, per SRD §11.
//
// Load returns resolved defaults for an absent file when required paths
// can be resolved, and a typed *ConfigError for a malformed file. A Config
// returned with an error is non-operational and may be zero if HOME is unusable.
// Path fields support leading "~/" expansion and relative-path resolution
// against "~/.config/agent-director/". Shell variables like $HOME are preserved
// literally.
//
// The [tmux] table (type Tmux, tmux.go) holds the nine timing settings of
// agent-director's use of tmux, with their defaults, safe minimums and the
// pending grace period's minimum rule (SR-4.1). A missing key or 0 gives the
// default, or for pending_grace_seconds the larger of its default and its
// derived minimum (b.9e1); Load refuses a negative value and a positive value
// below a key's safe minimum exactly as it refuses a malformed file.
//
// [defaults] expire_retention_days, expire's default window in whole days,
// follows the same rule (b.sgw): a missing key or 0 gives
// DefaultExpireRetentionDays, and Load refuses a negative value and one above
// MaxExpireRetentionDays the same way. So do [relay] timeout_seconds and
// [pause] timeout_seconds (b.8q2), with DefaultRelayTimeoutSeconds and
// MaxRelayTimeoutSeconds, and DefaultPauseTimeoutSeconds and
// MaxPauseTimeoutSeconds; [pre_trust] lock_wait_seconds (b.kr4), with
// DefaultPreTrustLockWaitSeconds and MaxPreTrustLockWaitSeconds, plus the
// lock_retry_first_delay_ms and lock_retry_max_delay_ms backoff settings with
// their DefaultPreTrustLockRetry*Ms and MaxPreTrustLockRetry*Ms constants; and [store]
// busy_timeout_ms (b.c7f), with DefaultStoreBusyTimeoutMs and
// MaxStoreBusyTimeoutMs. [get_many] id_cap defaults to 20 for a missing key
// or 0; Load refuses a negative value, with no maximum.
//
// [state] settle_ms (b.3ie), the settle time of the state status, get, get-many
// and list report, is refused the same way: a negative value and one above
// MaxStateSettleMs. Unlike those keys, 0 is a value of its own, not the
// default's stand-in: a missing key, or 0, turns the settle time off
// (DefaultStateSettleMs).
//
// Load also refuses a file that sets one key under names differing only in
// letter case ([Store] and [store] both setting db_path), whose value the
// decoder would otherwise pick at random (b.p8n); LoadTemplate refuses a
// spawn template of that shape the same way (b.2u1).
package config

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/BurntSushi/toml"

	"github.com/gabemahoney/agent-director/internal/layout"
	"github.com/gabemahoney/agent-director/internal/oldnames"
)

// Config is the top-level configuration tree. Field layout mirrors SRD §11.
type Config struct {
	Defaults     Defaults     `toml:"defaults"`
	Relay        Relay        `toml:"relay"`
	Pause        Pause        `toml:"pause"`
	GetMany      GetMany      `toml:"get_many"`
	PreTrust     PreTrust     `toml:"pre_trust"`
	Store        Store        `toml:"store"`
	State        State        `toml:"state"`
	Log          Log          `toml:"log"`
	Tmux         Tmux         `toml:"tmux"`
	Launch       Launch       `toml:"launch"`
	Experimental Experimental `toml:"experimental"`
}

// Defaults holds per-invocation default behavior toggles.
type Defaults struct {
	RelayMode string `toml:"relay_mode"`
	// ExpireRetentionDays is expire's default window, in whole days: the
	// file's value when the key is set (0 included), otherwise
	// DefaultExpireRetentionDays. Read it only through
	// EffectiveExpireRetentionDays, which gives the default for 0. Load
	// refuses a negative value and one above MaxExpireRetentionDays.
	ExpireRetentionDays int  `toml:"expire_retention_days"`
	DisableAskUser      bool `toml:"disable_ask_user"`
	// InjectHelpHook controls dynamic per-Spawn injection of a
	// SessionStart hook that runs `agent-director help`. Off by
	// default — operators opt in via install.sh (Q4=yes) so a Spawn's
	// inherited CLAUDE_CONFIG_DIR no longer has to carry the help hook
	// statically. See docs/settings.md and architecture.md "Spawn
	// launch" for the merge implications.
	InjectHelpHook bool `toml:"inject_help_hook,omitempty"`
	// DisableContextFullness turns off the experimental context-fullness
	// status-line wrapping on Claude launches, leaving Claude's own
	// statusLine and subagentStatusLine untouched and context unknown.
	// Codex and Cursor launches ignore it.
	DisableContextFullness bool `toml:"disable_context_fullness"`
}

// DefaultExpireRetentionDays is the default of expire_retention_days, in
// whole days (31). It is the value Default() seeds into
// Defaults.ExpireRetentionDays AND the fallback EffectiveExpireRetentionDays
// returns for a missing or 0 key, so the two never drift.
const DefaultExpireRetentionDays = 31

// MaxExpireRetentionDays is the largest whole number of days a time.Duration
// holds (106751): the upper limit of expire_retention_days, which Load
// refuses above it, and of older_than's day count, which pkg/api's
// ParseOlderThan refuses above it (b.sgw). A larger count would wrap expire's
// window, at worst to zero, which selects every finished row (pkg/api's
// Expire refuses a negative window, b.f4v).
const MaxExpireRetentionDays = int(math.MaxInt64 / int64(24*time.Hour))

// EffectiveExpireRetentionDays returns expire's default window in whole
// days (expire_retention_days): the configured value when positive,
// otherwise DefaultExpireRetentionDays (31). It never returns 0 or a
// negative count, so a default expire run never selects every finished row.
// It performs no maximum check; Load refuses a value above
// MaxExpireRetentionDays.
func (d Defaults) EffectiveExpireRetentionDays() int {
	if d.ExpireRetentionDays > 0 {
		return d.ExpireRetentionDays
	}
	return DefaultExpireRetentionDays
}

// refusals returns the description of each refused [defaults] value, in
// table order, or nil when every value loads. Only expire_retention_days is
// checked: a negative value and one above MaxExpireRetentionDays are refused,
// never replaced by the default or capped; 0 gives the default.
func (d Defaults) refusals() []string {
	if v := d.ExpireRetentionDays; v < 0 || v > MaxExpireRetentionDays {
		return []string{fmt.Sprintf("[defaults] expire_retention_days = %d, outside its range 1 to %d days",
			v, MaxExpireRetentionDays)}
	}
	return nil
}

// DefaultRelayTimeoutSeconds is the canonical relay window (24h). It is
// the value Default() seeds into Relay.TimeoutSeconds AND the fallback
// EffectiveTimeoutSeconds returns for a missing or 0 configured value, so
// the two never drift.
const DefaultRelayTimeoutSeconds = 86400

// MaxRelayTimeoutSeconds is the largest relay.timeout_seconds Load accepts
// (2147483): the largest per-hook `timeout` Claude Code honours. Claude Code
// arms a hook's timeout as a JavaScript setTimeout of timeout × 1000 ms, and
// the runtime replaces a delay above 2^31-1 ms (math.MaxInt32) with 1 ms, so a
// larger value would have Claude Code cancel the relay hooks about 1 ms after
// they start (b.8q2). The same value is the hook's poll deadline, decide's
// window and the send-keys guard window; at this size none of the window, the
// window plus or minus api.RelayKillSafetyMargin, or now plus the window can
// overflow a time.Duration or time.Time.
const MaxRelayTimeoutSeconds = math.MaxInt32 / 1000

// Relay holds polling and timeout knobs for the relay loop.
type Relay struct {
	PollBaseMs   int `toml:"poll_base_ms"`
	PollJitterMs int `toml:"poll_jitter_ms"`
	// TimeoutSeconds is the relay window, in whole seconds: the file's value
	// when the key is set (0 included), otherwise DefaultRelayTimeoutSeconds.
	// Read it only through EffectiveTimeoutSeconds, which gives the default
	// for 0. Load refuses a negative value and one above
	// MaxRelayTimeoutSeconds (b.8q2).
	TimeoutSeconds       int `toml:"timeout_seconds"`
	PermissionRequestCap int `toml:"permission_request_cap"`
}

// EffectiveTimeoutSeconds returns the relay window that the hook poll loop's
// deadline, decide's window, the send-keys guard window and the synthesized
// per-hook `timeout` must all use: the configured TimeoutSeconds when
// positive, capped at MaxRelayTimeoutSeconds, and DefaultRelayTimeoutSeconds
// (86400) otherwise. It is the single
// source of truth for the window so those boundaries can never disagree
// (SR-1.3), and it never returns a zero or negative window (b.p48). It
// caps Go-built values too; Load still refuses a negative value and one above
// MaxRelayTimeoutSeconds rather than clamping file input.
func (r Relay) EffectiveTimeoutSeconds() int {
	if r.TimeoutSeconds > 0 {
		return min(r.TimeoutSeconds, MaxRelayTimeoutSeconds)
	}
	return DefaultRelayTimeoutSeconds
}

// refusals returns the description of each refused [relay] value, in table
// order, or nil when every value loads. Only timeout_seconds is checked: a
// negative value and one above MaxRelayTimeoutSeconds are refused, never
// replaced by the default or capped; 0 gives the default (b.8q2).
func (r Relay) refusals() []string {
	if v := r.TimeoutSeconds; v < 0 || v > MaxRelayTimeoutSeconds {
		return []string{fmt.Sprintf("[relay] timeout_seconds = %d, outside its range 1 to %d seconds",
			v, MaxRelayTimeoutSeconds)}
	}
	return nil
}

// DefaultPauseTimeoutSeconds is the default pause wait, in whole seconds
// (30). It is the value Default() seeds into Pause.TimeoutSeconds AND the
// fallback Pause.EffectiveTimeoutSeconds returns for a missing or 0
// configured value, so the two never drift.
const DefaultPauseTimeoutSeconds = 30

// MaxPauseTimeoutSeconds is the largest whole number of seconds a
// time.Duration holds (9223372036): the upper limit of pause.timeout_seconds,
// which Load refuses above it (b.8q2). A larger count would wrap pause's
// wait, at worst to zero or below, which reports ErrPauseTimeout at once. It
// is an int64, not an int: the value does not fit a 32-bit int, and the
// package must build where int is 32 bits (GOARCH=386), where no int is above
// it.
const MaxPauseTimeoutSeconds = math.MaxInt64 / int64(time.Second)

// Pause holds the pause-verb timeout.
type Pause struct {
	// TimeoutSeconds is pause's wait for the row to reach ended, in whole
	// seconds: the file's value when the key is set (0 included), otherwise
	// DefaultPauseTimeoutSeconds. Read it only through
	// EffectiveTimeoutSeconds, which gives the default for 0. Load refuses a
	// negative value and one above MaxPauseTimeoutSeconds (b.8q2).
	TimeoutSeconds int `toml:"timeout_seconds"`
}

// EffectiveTimeoutSeconds returns pause's wait in whole seconds
// (pause.timeout_seconds): the configured value when positive, otherwise
// DefaultPauseTimeoutSeconds (30). It never returns 0 or a negative count, so
// a configured pause never times out before its first wait. It performs no
// maximum check; Load refuses a value above MaxPauseTimeoutSeconds.
func (p Pause) EffectiveTimeoutSeconds() int {
	if p.TimeoutSeconds > 0 {
		return p.TimeoutSeconds
	}
	return DefaultPauseTimeoutSeconds
}

// refusals returns the description of each refused [pause] value, in table
// order, or nil when every value loads. Only timeout_seconds is checked: a
// negative value and one above MaxPauseTimeoutSeconds are refused, never
// replaced by the default or capped; 0 gives the default (b.8q2).
func (p Pause) refusals() []string {
	if v := p.TimeoutSeconds; v < 0 || int64(v) > MaxPauseTimeoutSeconds {
		return []string{fmt.Sprintf("[pause] timeout_seconds = %d, outside its range 1 to %d seconds",
			v, MaxPauseTimeoutSeconds)}
	}
	return nil
}

// DefaultGetManyIdCap is the default number of ids a get-many call accepts.
// Default and GetMany.EffectiveIdCap share this value so they cannot drift.
const DefaultGetManyIdCap = 20

// GetMany holds the get-many verb's Id Cap.
type GetMany struct {
	// IdCap is the maximum number of ids per call. Read it only through
	// EffectiveIdCap: a missing key or 0 gives the default. Load refuses
	// a negative value; there is no maximum.
	IdCap int `toml:"id_cap"`
}

// EffectiveIdCap returns the configured positive Id Cap, otherwise
// DefaultGetManyIdCap (20).
func (g GetMany) EffectiveIdCap() int {
	if g.IdCap > 0 {
		return g.IdCap
	}
	return DefaultGetManyIdCap
}

// refusals returns the description of a negative [get_many] id_cap, or nil.
// Zero gives the default; every positive value is accepted.
func (g GetMany) refusals() []string {
	if g.IdCap < 0 {
		return []string{fmt.Sprintf("[get_many] id_cap = %d, outside its range 1 or more", g.IdCap)}
	}
	return nil
}

// DefaultPreTrustLockWaitSeconds is the default of pre_trust.lock_wait_seconds,
// in whole seconds (12): just above the 10 s stale limit of Claude Code's lock
// on .claude.json, so a lock dir left by a holder killed while holding it goes
// stale, and pre-trust breaks it and takes the lock, within the wait (b.kr4).
// It is the value Default() seeds into PreTrust.LockWaitSeconds AND the
// fallback EffectiveLockWaitSeconds returns for a missing or 0 key, so the two
// never drift.
const DefaultPreTrustLockWaitSeconds = 12

// MaxPreTrustLockWaitSeconds is the largest whole number of seconds a
// time.Duration holds (9223372036): the upper limit of
// pre_trust.lock_wait_seconds, which Load refuses above it (b.kr4). A larger
// count would wrap pre-trust's wait, at worst to zero or below, which gives up
// on a held lock at the first attempt. It is an int64 for the reason
// MaxPauseTimeoutSeconds is: the value does not fit a 32-bit int.
const MaxPreTrustLockWaitSeconds = math.MaxInt64 / int64(time.Second)

// DefaultPreTrustLockRetryFirstDelayMs and DefaultPreTrustLockRetryMaxDelayMs
// are the initial and maximum retry bases in milliseconds, before jitter.
const DefaultPreTrustLockRetryFirstDelayMs = 25
const DefaultPreTrustLockRetryMaxDelayMs = 500

// MaxPreTrustLockRetryFirstDelayMs and MaxPreTrustLockRetryMaxDelayMs are the
// largest whole millisecond counts a time.Duration holds. Load refuses larger
// values before conversion. Like MaxPreTrustLockWaitSeconds, these int64
// constants need not fit a 32-bit int.
const MaxPreTrustLockRetryFirstDelayMs = math.MaxInt64 / int64(time.Millisecond)
const MaxPreTrustLockRetryMaxDelayMs = math.MaxInt64 / int64(time.Millisecond)

// PreTrust holds the settings of the folder-trust pre-trust every launch runs
// (spawn.PreTrust).
type PreTrust struct {
	// LockWaitSeconds is pre-trust's total wait for Claude Code's lock on
	// .claude.json while another process holds it and it is not stale, in
	// whole seconds: the file's value when the key is set (0 included),
	// otherwise DefaultPreTrustLockWaitSeconds. Read it only through
	// EffectiveLockWaitSeconds, which gives the default for 0. Load refuses a
	// negative value and one above MaxPreTrustLockWaitSeconds (b.kr4).
	LockWaitSeconds int `toml:"lock_wait_seconds"`
	// LockRetryFirstDelayMs and LockRetryMaxDelayMs are retry bases before
	// jitter. The max caps the first delay too. Read only through their
	// Effective accessors; Load refuses negatives and values above their Max
	// constants. Missing keys and 0 give their Default constants.
	LockRetryFirstDelayMs int `toml:"lock_retry_first_delay_ms"`
	LockRetryMaxDelayMs   int `toml:"lock_retry_max_delay_ms"`
}

// EffectiveLockRetryFirstDelayMs returns the configured positive initial retry
// base in milliseconds, else 25. Load enforces its maximum.
func (p PreTrust) EffectiveLockRetryFirstDelayMs() int {
	if p.LockRetryFirstDelayMs > 0 {
		return p.LockRetryFirstDelayMs
	}
	return DefaultPreTrustLockRetryFirstDelayMs
}

// EffectiveLockRetryMaxDelayMs returns the configured positive retry base cap
// in milliseconds, else 500. Load enforces its maximum.
func (p PreTrust) EffectiveLockRetryMaxDelayMs() int {
	if p.LockRetryMaxDelayMs > 0 {
		return p.LockRetryMaxDelayMs
	}
	return DefaultPreTrustLockRetryMaxDelayMs
}

// EffectiveLockWaitSeconds returns pre-trust's wait for a held lock in whole
// seconds (pre_trust.lock_wait_seconds): the configured value when positive,
// otherwise DefaultPreTrustLockWaitSeconds (12). It never returns 0 or a
// negative count, so pre-trust never gives up on a held lock without waiting.
// It performs no maximum check; Load refuses a value above
// MaxPreTrustLockWaitSeconds.
func (p PreTrust) EffectiveLockWaitSeconds() int {
	if p.LockWaitSeconds > 0 {
		return p.LockWaitSeconds
	}
	return DefaultPreTrustLockWaitSeconds
}

// refusals returns the description of each refused [pre_trust] value, in
// table order, or nil when every value loads. Negative values and values above
// each key's Max constant are refused; 0 gives the default.
func (p PreTrust) refusals() []string {
	var out []string
	if v := p.LockWaitSeconds; v < 0 || int64(v) > MaxPreTrustLockWaitSeconds {
		out = append(out, fmt.Sprintf("[pre_trust] lock_wait_seconds = %d, outside its range 1 to %d seconds",
			v, MaxPreTrustLockWaitSeconds))
	}
	for _, k := range []struct {
		name  string
		value int
		max   int64
	}{
		{"lock_retry_first_delay_ms", p.LockRetryFirstDelayMs, MaxPreTrustLockRetryFirstDelayMs},
		{"lock_retry_max_delay_ms", p.LockRetryMaxDelayMs, MaxPreTrustLockRetryMaxDelayMs},
	} {
		if k.value < 0 || int64(k.value) > k.max {
			out = append(out, fmt.Sprintf("[pre_trust] %s = %d, outside its range 1 to %d milliseconds", k.name, k.value, k.max))
		}
	}
	return out
}

// Store holds the store database's settings.
type Store struct {
	// DbPath is the store database, as Load resolved it: the file's value
	// when the key is set ("" for an empty db_path), otherwise
	// DefaultDbPath. Read it only through EffectiveDbPath, which gives the
	// default for "".
	DbPath string `toml:"db_path"`
	// DbPathSet is true when the config file itself sets [store] db_path
	// (to any value, the default and "" included), false for a missing
	// file or key. It is never read from the file. The old-layout refusal
	// (store.ErrOldLayout) applies only to the default store, so only when
	// it is false.
	DbPathSet bool `toml:"-"`
	// BusyTimeoutMs is how long a store connection waits for a lock another
	// connection holds before its statement fails (SQLite's busy timeout),
	// in whole milliseconds: the file's value when the key is set (0
	// included), otherwise DefaultStoreBusyTimeoutMs. Read it only through
	// EffectiveBusyTimeoutMs, which gives the default for 0. Load refuses a
	// negative value and one above MaxStoreBusyTimeoutMs (b.c7f).
	//
	// Raising it couples with fixed limits nothing adjusts to it. Each store
	// write can wait up to this long for the lock on a contended store, and
	// a SessionStart hook's writes outside its bounded wait (up to four) must
	// fit in the 60 s between internal/hook's sessionStartWaitCap (540 s) and
	// Claude Code's 600 s hook timeout: that holds at the default (at most
	// 40 s) but not from about 15 s, when Claude Code can kill the hook. And
	// the TS client ends a call after its callTimeoutMs (60 s by default), so
	// a verb whose statements wait that long in total, one at 60 s or more
	// or several shorter ones, is cut off before SQLite gives up. The
	// Cursor gateway retries a busy tool-proof write for this long, but an
	// interrupt, rotation, /exit or pause waits a fixed 3 s for it
	// (internal/cursorhost's cancelWait): above 3 s, the default included,
	// contention that outlasts it fails the gateway on an interrupt or
	// rotation (refusing the rotation) and ends the row missing on /exit or
	// pause. The exit flush itself is not cut off, so above [pause]
	// timeout_seconds (30 s by default) it can outlast pause's wait.
	// Nothing caps this key against any of these limits.
	BusyTimeoutMs int `toml:"busy_timeout_ms"`
}

// DefaultStoreBusyTimeoutMs is the default of [store] busy_timeout_ms, in
// whole milliseconds (10000). It is the value Default() seeds into
// Store.BusyTimeoutMs AND the fallback EffectiveBusyTimeoutMs returns for a
// missing or 0 key, so the two never drift.
const DefaultStoreBusyTimeoutMs = 10000

// MaxStoreBusyTimeoutMs is the largest [store] busy_timeout_ms Load accepts
// (2147483647, math.MaxInt32): the largest busy timeout SQLite holds. SQLite
// reads PRAGMA busy_timeout's value as a 32-bit int and takes a larger one as
// 0, and the sqlite3 shell's .timeout truncates one to 32 bits, so a larger
// value would turn the wait off and a locked store would fail at once
// (b.c7f).
const MaxStoreBusyTimeoutMs = math.MaxInt32

// EffectiveBusyTimeoutMs returns the busy timeout every store connection
// uses, in whole milliseconds (store.busy_timeout_ms): the configured value
// when positive, otherwise DefaultStoreBusyTimeoutMs (10000). It never
// returns 0 or a negative count, which would turn SQLite's wait for a lock
// off. It performs no maximum check; Load refuses a value above
// MaxStoreBusyTimeoutMs.
func (s Store) EffectiveBusyTimeoutMs() int {
	if s.BusyTimeoutMs > 0 {
		return s.BusyTimeoutMs
	}
	return DefaultStoreBusyTimeoutMs
}

// refusals returns the description of each refused [store] value, in table
// order, or nil when every value loads. Only busy_timeout_ms is checked: a
// negative value and one above MaxStoreBusyTimeoutMs are refused, never
// replaced by the default or capped; 0 gives the default (b.c7f).
func (s Store) refusals() []string {
	if v := s.BusyTimeoutMs; v < 0 || v > MaxStoreBusyTimeoutMs {
		return []string{fmt.Sprintf("[store] busy_timeout_ms = %d, outside its range 1 to %d milliseconds",
			v, MaxStoreBusyTimeoutMs)}
	}
	return nil
}

// DefaultNeedsIntelligenceTimeoutSeconds is the value Default() seeds into
// State.NeedsIntelligenceTimeoutSeconds, a key with no effect.
const DefaultNeedsIntelligenceTimeoutSeconds = 30

// MaxNeedsIntelligenceTimeoutSeconds is the whole-second duration ceiling.
const MaxNeedsIntelligenceTimeoutSeconds = MaxPauseTimeoutSeconds

// DefaultIdleScreenTimeoutSeconds is the unchanged-pane period (20 minutes)
// before a working Claude or Codex row becomes an idle_screen candidate.
const DefaultIdleScreenTimeoutSeconds = 1200

// MaxIdleScreenTimeoutSeconds is the whole-second duration ceiling, for the
// configuration and the per-spawn override alike.
const MaxIdleScreenTimeoutSeconds = MaxPauseTimeoutSeconds

// State holds configuration for the reported row state and the eligibility
// of the Displayed State idle_screen.
type State struct {
	// NeedsIntelligenceTimeoutSeconds has no effect: a permission request
	// never shows needs_intelligence. Load still accepts and range-checks it,
	// so existing config files keep loading.
	NeedsIntelligenceTimeoutSeconds int `toml:"needs_intelligence_timeout_seconds"`

	// IdleScreenTimeoutSeconds is how long sampled pane fingerprints must stay
	// identical before a working row becomes a report-only idle_screen
	// candidate, for rows spawned without their own override. Zero uses the
	// default.
	IdleScreenTimeoutSeconds int `toml:"idle_screen_timeout_seconds"`

	// SettleMs is the settle time, in whole milliseconds: with a positive
	// value, the state status, get, get-many and list report (and list --state filters
	// on) moves to a new value only once a hook-written raw state has held
	// that long, and reads the last settled value until then; terminal states
	// and command-written states report at once. 0, or a missing key, turns
	// it off: the reported state is the raw state, as before b.3ie. Read it
	// only through EffectiveSettleMs. Load refuses a negative value and one
	// above MaxStateSettleMs, never clamps it.
	//
	// Each process reads it once, when it loads its config: a hook process
	// for its write, a verb's Client for its reads (an MCP serve keeps the
	// value it started with). The setting covers every caller on the host.
	SettleMs int `toml:"settle_ms"`
}

// DefaultStateSettleMs is the default of [state] settle_ms, in whole
// milliseconds (0: off). It is the value Default() seeds into State.SettleMs
// AND the value EffectiveSettleMs returns for a missing key, 0 or a negative
// value, so the two never drift.
const DefaultStateSettleMs = 0

// MaxStateSettleMs is the largest [state] settle_ms Load accepts, in whole
// milliseconds (60000, one minute): far above the recommended 1 to 2 s. A
// longer settle time would hide whole turns of an agent from every polling
// caller on the host.
const MaxStateSettleMs = 60000

// EffectiveSettleMs returns the settle time every reader and hook writer uses,
// in whole milliseconds ([state] settle_ms): the configured value when
// positive, otherwise DefaultStateSettleMs (0, off). It never returns a
// negative value. It performs no maximum check; Load refuses a value above
// MaxStateSettleMs.
func (s State) EffectiveSettleMs() int {
	if s.SettleMs > 0 {
		return s.SettleMs
	}
	return DefaultStateSettleMs
}

// EffectiveIdleScreenTimeoutSeconds returns the configured positive timeout,
// or twenty minutes for an omitted/zero value. Load owns validation.
func (s State) EffectiveIdleScreenTimeoutSeconds() int {
	if s.IdleScreenTimeoutSeconds > 0 {
		return s.IdleScreenTimeoutSeconds
	}
	return DefaultIdleScreenTimeoutSeconds
}

// refusals reports out-of-range state controls without clamping.
func (s State) refusals() []string {
	var out []string
	if v := s.NeedsIntelligenceTimeoutSeconds; v < 0 || int64(v) > MaxNeedsIntelligenceTimeoutSeconds {
		out = append(out, fmt.Sprintf("[state] needs_intelligence_timeout_seconds = %d, outside its range 1 to %d seconds", v, MaxNeedsIntelligenceTimeoutSeconds))
	}
	if v := s.IdleScreenTimeoutSeconds; v < 0 || int64(v) > MaxIdleScreenTimeoutSeconds {
		out = append(out, fmt.Sprintf("[state] idle_screen_timeout_seconds = %d, outside its range 1 to %d seconds", v, MaxIdleScreenTimeoutSeconds))
	}
	if v := s.SettleMs; v < 0 || v > MaxStateSettleMs {
		out = append(out, fmt.Sprintf("[state] settle_ms = %d, outside its range 0 to %d milliseconds",
			v, MaxStateSettleMs))
	}
	return out
}

// DefaultDbPath is the default of [store] db_path. It is the value Default()
// seeds into Store.DbPath AND the fallback EffectiveDbPath returns for an
// empty db_path, so the two never drift.
const DefaultDbPath = layout.DisplayStorePath

// EffectiveDbPath returns the store database every opener uses: the verbs
// (pkg/api.New, tiers 2 and 3 of its StorePath precedence) and the hook
// handler, so the two always open the same store (b.8up). It is DbPath when
// non-empty, otherwise DefaultDbPath with "~/" joined onto $HOME. It never
// returns "", which the SQLite driver would take as a file name in the cwd.
// The default requires layout.HomeDir: unset, empty or relative HOME is
// refused with an error, never resolved against another home.
func (s Store) EffectiveDbPath() (string, error) {
	if s.DbPath != "" {
		return s.DbPath, nil
	}
	home, err := layout.HomeDir()
	if err != nil {
		return "", fmt.Errorf("expand tilde: %w", err)
	}
	return expandTilde(DefaultDbPath, home), nil
}

// Experimental holds independent, default-off agent opt-ins.
type Experimental struct {
	Droid    bool `toml:"droid"`
	OpenCode bool `toml:"opencode"`
}

// Launch holds the optional executable selection for each agent (SR-5.0),
// used by spawn, reuse_finished and, for agents that support it, resume, and
// the optional paths of Droid's Rule Set File and Path List File.
// A key that is unset or empty selects the program by its name: claude,
// codex, agent (Cursor), droid or opencode, found on the PATH of the pane's environment.
// Droid's pane gets agent-director's own PATH explicitly; OpenCode keeps the
// tmux server's PATH unless the caller supplies one.
//
// A value is an absolute path, or "~/" followed by a path, which Load joins
// onto HOME (as [store] db_path's "~/" is). DroidPath and OpenCodePath also accept a bare
// executable name, resolved on the pane's PATH. Load refuses other relative
// paths, whitespace-only values, "~" alone, "~user/...", and a "~/" value
// while HOME is unset, empty or relative, with ErrConfigMalformed's description naming
// the key (launchRefusals). It does not check whether the executable exists;
// a missing program fails when launched. Nothing is stored on the row; each
// launch reads the config in force. Unknown keys under [launch] are ignored,
// as under any table.
type Launch struct {
	// ClaudePath is the program Claude launches run, as Load resolved it
	// ("" when unset).
	ClaudePath string `toml:"claude_path"`
	// CodexPath is the program Codex launches run, as Load resolved it ("" when
	// unset). A Codex launch runs it in place of codex.
	CodexPath  string `toml:"codex_path"`
	CursorPath string `toml:"cursor_path"`
	// DroidPath accepts an executable name, absolute path, or ~/ path.
	DroidPath string `toml:"droid_path"`
	// OpenCodePath accepts an executable name, absolute path, or ~/ path.
	OpenCodePath string `toml:"opencode_path"`
	// DroidRulesPath is the operator's Rule Set File for Droid launches, as
	// Load resolved it ("" when unset: no Rule Set). Like ClaudePath it takes
	// only an absolute or "~/" path. Load never opens it: each Droid spawn and
	// finished-ID reuse reads and checks the file afresh (spawn.ResolveDroidRules).
	DroidRulesPath string `toml:"droid_rules_path"`
	// DroidSecretPathsFile is the operator's Path List File for Droid launches,
	// as Load resolved it ("" when unset: no Path List). Like DroidRulesPath it
	// takes only an absolute or "~/" path. Load never opens it: each Droid
	// spawn and finished-ID reuse checks its contents (spawn.ResolveDroidGuard).
	DroidSecretPathsFile string `toml:"droid_secret_paths_file"`
}

// launchRefusals returns the description of each refused [launch] value, in
// key order (claude_path, codex_path, cursor_path, droid_path, opencode_path,
// droid_rules_path, droid_secret_paths_file), or nil when every value loads. home is
// the absolute HOME resolved through layout.HomeDir, or "" when unresolved.
// A "~/" value requires a resolved home.
func (l Launch) launchRefusals(home string) []string {
	var out []string
	for _, k := range []struct{ name, value string }{
		{"claude_path", l.ClaudePath},
		{"codex_path", l.CodexPath},
		{"cursor_path", l.CursorPath},
		{"droid_path", l.DroidPath},
		{"opencode_path", l.OpenCodePath},
		{"droid_rules_path", l.DroidRulesPath},
		{"droid_secret_paths_file", l.DroidSecretPathsFile},
	} {
		allowed := "an absolute path or start with \"~/\""
		withoutHome := "an absolute path"
		if k.name == "droid_path" || k.name == "opencode_path" {
			allowed = "a bare executable name, an absolute path or start with \"~/\""
			withoutHome = "a bare executable name or an absolute path"
		}
		switch {
		case k.value == "", filepath.IsAbs(k.value):
		case (k.name == "droid_path" || k.name == "opencode_path") && !strings.ContainsAny(k.value, "/\\~ \t\r\n\x00") && !strings.HasPrefix(k.value, "-") && k.value != "." && k.value != "..":
			// Pane-only agents also accept a bare executable name, resolved by the pane PATH.
		case strings.HasPrefix(k.value, "~/"):
			if home == "" {
				out = append(out, fmt.Sprintf("%s = %q, which must be %s, but HOME is unset, empty or not absolute so \"~/\" cannot be resolved; use %s",
					k.name, k.value, allowed, withoutHome))
			}
		default:
			out = append(out, fmt.Sprintf("%s = %q, which must be %s", k.name, k.value, allowed))
		}
	}
	return out
}

// launchRefusal is Load's [launch] check: nil when every value loads, else an
// error whose description names each refused key (launchRefusals).
func launchRefusal(cfg Config, home string) error {
	refused := cfg.Launch.launchRefusals(home)
	if len(refused) == 0 {
		return nil
	}
	return errors.New("refused [launch] values: " + strings.Join(refused, "; ") + ". An empty value counts as unset.")
}

// Log holds logging paths.
type Log struct {
	ErrorLogPath string `toml:"error_log_path"`
}

// Default returns the canonical SRD §11 defaults. Its Tmux.PendingGraceSeconds
// is pre-filled with DefaultPendingGraceSeconds (60), and nothing but Load
// checks it against the derived minimum, so a Go caller that raises
// Tmux.CreateTimeoutMs or Tmux.PipeCloseWaitMs on Default() should set
// PendingGraceSeconds to 0 to get the larger of 60 and the derived minimum
// (b.9e1).
func Default() Config {
	return Config{
		Defaults: Defaults{
			RelayMode:              "off",
			ExpireRetentionDays:    DefaultExpireRetentionDays,
			DisableAskUser:         false,
			InjectHelpHook:         false,
			DisableContextFullness: false,
		},
		Relay: Relay{
			PollBaseMs:           100,
			PollJitterMs:         100,
			TimeoutSeconds:       DefaultRelayTimeoutSeconds,
			PermissionRequestCap: 1000,
		},
		Pause: Pause{
			TimeoutSeconds: DefaultPauseTimeoutSeconds,
		},
		GetMany: GetMany{
			IdCap: DefaultGetManyIdCap,
		},
		PreTrust: PreTrust{
			LockWaitSeconds:       DefaultPreTrustLockWaitSeconds,
			LockRetryFirstDelayMs: DefaultPreTrustLockRetryFirstDelayMs,
			LockRetryMaxDelayMs:   DefaultPreTrustLockRetryMaxDelayMs,
		},
		Store: Store{
			DbPath:        DefaultDbPath,
			BusyTimeoutMs: DefaultStoreBusyTimeoutMs,
		},
		State: State{
			NeedsIntelligenceTimeoutSeconds: DefaultNeedsIntelligenceTimeoutSeconds,
			IdleScreenTimeoutSeconds:        DefaultIdleScreenTimeoutSeconds,
			SettleMs:                        DefaultStateSettleMs,
		},
		Log: Log{
			ErrorLogPath: layout.DisplayErrorLogPath,
		},
		Tmux: Tmux{
			StartingSessionSeconds: DefaultStartingSessionSeconds,
			StoppingWindowSeconds:  DefaultStoppingWindowSeconds,
			PendingGraceSeconds:    DefaultPendingGraceSeconds,
			QueryTimeoutMs:         DefaultQueryTimeoutMs,
			ActionTimeoutMs:        DefaultActionTimeoutMs,
			CreateTimeoutMs:        DefaultCreateTimeoutMs,
			PipeCloseWaitMs:        DefaultPipeCloseWaitMs,
			SweepBudgetSeconds:     DefaultSweepBudgetSeconds,
			KillExitWaitMs:         DefaultKillExitWaitMs,
		},
	}
}

// ConfigError wraps a config file read or parse failure with the path that
// produced it. Callers in this module can recover both via errors.As;
// external callers can recognize the outcome through ErrorName.
type ConfigError struct {
	Path string
	Err  error
}

// Error implements the error interface.
func (e *ConfigError) Error() string {
	return fmt.Sprintf("config %s: %v", e.Path, e.Err)
}

// ErrorName identifies a refused config without exposing its concrete type.
func (*ConfigError) ErrorName() string { return "ErrConfigMalformed" }

// Unwrap exposes the underlying error for errors.Is / errors.As.
func (e *ConfigError) Unwrap() error {
	return e.Err
}

// Load reads a TOML config file from path and returns a Config with any
// values from the file applied over Default(). A missing file succeeds with
// resolved defaults only when required paths can be resolved. Other read or
// parse failures return *ConfigError. The accompanying Config is non-operational:
// it contains resolved defaults when HOME is usable and may otherwise be zero.
// HOME-dependent paths refuse unset, empty or relative HOME through layout.HomeDir;
// absolute paths do not require HOME.
//
// After a successful typed decode, Load refuses a file that sets an old key
// ([defaults] disable_askuserquestion, in any letter case and form: oldKeyRefusal,
// SR-4.3), naming the key that replaced it. It then refuses a file that sets one key under two
// or more names differing only in letter case, such as db_path under both
// [Store] and [store] (caseVariantRefusal, b.p8n): the decoder matches names
// regardless of letter case, and which of the values it keeps changes from
// one load to the next. A single spelling ([Store] alone), and two spellings
// of a table setting different keys, load as before. This refusal comes
// alone, before value validation. If typed decoding fails, Load reparses
// into a map and checks the destination's TOML field names for the same
// duplicates: the refusal wins even when either spelling has the wrong type.
// Without a duplicate, the original decode error is kept, including syntax
// errors, so the refusal text never depends on which value the decoder visited.
//
// Load also refuses a [launch] claude_path, codex_path or cursor_path that is neither
// empty, an absolute path nor "~/..." with absolute HOME (launchRefusal, SR-5.0),
// and joins a "~/" value onto HOME (resolvePaths). The same rules apply to
// droid_path and opencode_path, which additionally accept bare executable names,
// and to droid_rules_path and droid_secret_paths_file, which Load resolves
// without opening either file.
//
// Load then validates the [tmux] table (SR-4.1): a negative value of any key,
// and a positive value below its key's safe minimum, are refused, never
// raised to the minimum or replaced by the default. A missing key, or 0, is
// never refused: it takes its default or its safe minimum, whichever is
// larger, which only pending_grace_seconds' derived minimum can be (b.9e1);
// Load writes that value into the field of each key the file does not set
// (resolveUnsetTmux), and the accessors give it for 0. A key is checked
// whatever the letter case of its name and its table's ([Tmux]
// STOPPING_WINDOW_SECONDS, b.g7h), as the decoder reads it in any. It validates
// [defaults] expire_retention_days the same way (b.sgw), [relay]
// timeout_seconds and [pause] timeout_seconds too (b.8q2), [pre_trust]
// lock_wait_seconds and lock_retry_first_delay_ms/lock_retry_max_delay_ms,
// [store] busy_timeout_ms (b.c7f) and [state]
// settle_ms (b.3ie): a negative value and one above the key's maximum
// (MaxExpireRetentionDays, MaxRelayTimeoutSeconds, MaxPauseTimeoutSeconds,
// MaxPreTrustLockWaitSeconds, MaxPreTrustLockRetryFirstDelayMs,
// MaxPreTrustLockRetryMaxDelayMs, MaxStoreBusyTimeoutMs, MaxStateSettleMs) are
// refused, never replaced by the default or capped. [get_many] id_cap is
// refused only when negative; it has no maximum. A refusal behaves exactly
// like a malformed file: Load returns a
// *ConfigError for the file whose Err describes every refused key
// (validate). A value that is not a TOML integer already fails the parse.
// The Config returned alongside any *ConfigError exists only to mirror the
// parse-failure contract pinned by TestLoadMalformedReturnsTypedError; no
// caller may run with it.
//
// Path fields (Store.DbPath, Log.ErrorLogPath) are post-processed:
//   - A leading "~/" is expanded to the current user's home directory.
//   - A relative path (neither absolute nor "~/"-prefixed) is resolved
//     against "~/.config/agent-director/", since the hook handler runs in
//     Claude's CWD rather than the director's own directory.
//   - "$VAR" patterns are left literal — no shell expansion.
func Load(path string) (Config, error) {
	return load(path, false, false)
}

// LoadForClient skips an overridden store default. Its diagnostic log default
// is best-effort: resolve it when HOME is usable, otherwise leave it disabled.
// Explicit config fields are still validated.
func LoadForClient(path string, storeOverride bool) (Config, error) {
	return load(path, storeOverride, true)
}

func load(path string, skipStoreDefault, optionalLogDefault bool) (Config, error) {
	var home string
	var homeErr error
	homeRead := false
	resolveHome := func() (string, error) {
		if !homeRead {
			home, homeErr = layout.HomeDir()
			homeRead = true
		}
		return home, homeErr
	}
	if strings.HasPrefix(path, "~/") {
		if _, err := resolveHome(); err != nil {
			return Config{}, fmt.Errorf("config path: %w", err)
		}
		path = expandTilde(path, home)
	}
	cfg := Default()
	var meta toml.MetaData
	failure := func(cause error) (Config, error) {
		fallback := Config{}
		if _, err := resolveHome(); err == nil {
			fallback = resolvePaths(Default(), home)
		}
		return fallback, &ConfigError{Path: path, Err: cause}
	}

	data, err := os.ReadFile(path)
	switch {
	case err == nil:
		meta, err = toml.Decode(string(data), &cfg)
		if err != nil {
			if refusal := caseVariantDecodeRefusal(string(data), cfg); refusal != nil {
				return failure(refusal)
			}
			return failure(err)
		}
		if err := oldKeyRefusal(meta); err != nil {
			return failure(err)
		}
		if err := caseVariantRefusal(meta); err != nil {
			return failure(err)
		}
		if err := validate(cfg, meta); err != nil {
			return failure(err)
		}
		// Absolute and bare executable selectors never consult HOME. A
		// tilde selector retains the config refusal and its exact advice;
		// its HOME cause remains available through Unwrap, not added text.
		for _, value := range []string{cfg.Launch.ClaudePath, cfg.Launch.CodexPath, cfg.Launch.CursorPath, cfg.Launch.DroidPath, cfg.Launch.OpenCodePath, cfg.Launch.DroidRulesPath, cfg.Launch.DroidSecretPathsFile} {
			if strings.HasPrefix(value, "~/") {
				_, homeErr = resolveHome()
				break
			}
		}
		if err := launchRefusal(cfg, home); err != nil {
			if homeErr != nil {
				return failure(&homeRefusal{description: err.Error(), cause: homeErr})
			}
			return failure(err)
		}
		cfg.Tmux = resolveUnsetTmux(cfg.Tmux, meta)
		cfg.Store.DbPathSet = isDefined(meta, "store", "db_path")
	case errors.Is(err, os.ErrNotExist):
		// Defaults are resolved below only when this consumer uses them.
	default:
		return failure(err)
	}

	// A library Client can override the store and supplies its verb logger.
	// Store diagnostics use the log default independently, without turning an
	// unavailable HOME into a new startup refusal. Explicit paths still apply.
	if skipStoreDefault && !isDefined(meta, "store", "db_path") {
		cfg.Store.DbPath = ""
	}
	if optionalLogDefault && !isDefined(meta, "log", "error_log_path") {
		if _, err := resolveHome(); err != nil {
			cfg.Log.ErrorLogPath = ""
		}
	}
	for _, field := range []struct{ name, value string }{
		{"[store] db_path", cfg.Store.DbPath},
		{"[log] error_log_path", cfg.Log.ErrorLogPath},
	} {
		if field.value != "" && !filepath.IsAbs(field.value) {
			if _, err := resolveHome(); err != nil {
				return Config{}, fmt.Errorf("resolve %s: %w", field.name, err)
			}
		}
	}
	return resolvePaths(cfg, home), nil
}

// homeRefusal preserves config advice while retaining its shared HOME cause.
// It is not a new error category or wire field.
type homeRefusal struct {
	description string
	cause       error
}

func (e *homeRefusal) Error() string { return e.description }
func (e *homeRefusal) Unwrap() error { return e.cause }

// oldKeyRefusal refuses a file, whose metadata is meta, that sets a key
// internal/oldnames lists as an old [defaults] key (disable_askuserquestion),
// whatever the letter case of its table's name or its own, as the decoder
// matches them, and however the file writes it: under a [defaults] table, in
// an inline table or as a dotted key. The error names the key that replaced
// it. Keys the table does not list stay ignored, as the decoder ignores any
// key it does not read.
func oldKeyRefusal(meta toml.MetaData) error {
	for _, k := range meta.Keys() {
		if len(k) != 2 || !strings.EqualFold(k[0], "defaults") {
			continue
		}
		if e, ok := oldnames.Find(oldnames.Config, k[1]); ok {
			return errors.New("refused key " + e.ConfigText())
		}
	}
	return nil
}

// caseVariantRefusal refuses a file, whose metadata is meta, that sets one key
// under two or more names differing only in letter case: db_path under both
// [Store] and [store] in config.toml (Load, b.p8n), say, DB_PATH and db_path
// under [store], or RELAY_MODE and relay_mode in a template (LoadTemplate,
// b.2u1). TOML reads them as different keys, but the decoder matches each name
// to a field regardless of letter case (strings.EqualFold), so all of them land
// on one field, in Go's random map order. Only keys holding a value that the
// decoder read count: tables do not, so [Store] and [store] setting different
// keys load, and neither do keys agent-director does not read.
//
// maps names the top-level tables, if any, that decode into a Go map, such as
// a template's [extra_env] and [labels]. The decoder matches such a table's
// own name regardless of letter case but keeps the names of its keys as
// written, so FOO and foo under [extra_env] are two keys, both loaded, and are
// not refused; FOO under both [extra_env] and [EXTRA_ENV] is (decoderKey).
//
// It returns nil when no key is set twice, otherwise an error listing each
// such key's names (keyName, in file order, by nameList), keys in the order of
// their first name, then the change that loads. MetaData records no line
// numbers, so the names stand in for them.
func caseVariantRefusal(meta toml.MetaData, maps ...string) error {
	undecoded := make(map[string]bool)
	for _, k := range meta.Undecoded() {
		undecoded[k.String()] = true
	}
	return caseVariantRefusalMatching(meta, func(k toml.Key) bool {
		// Tables are containers after a successful typed decode.
		t := meta.Type(k...)
		return !undecoded[k.String()] && t != "Hash" && t != "ArrayHash"
	}, maps...)
}

// caseVariantDecodeRefusal is the failed typed decode's duplicate check.
// Load and LoadTemplate must use it before returning a decode error. A map
// reparse supplies complete metadata even when decoding stopped at a type
// error; the destination's fields and parsed input limit the check to keys
// the decoder can reach.
// Syntax errors and files without such duplicates keep their original error.
func caseVariantDecodeRefusal(data string, destination any, maps ...string) error {
	var values map[string]any
	meta, err := toml.Decode(data, &values)
	if err != nil {
		return nil
	}
	typ := reflect.TypeOf(destination)
	seen := make(map[string]bool)
	return caseVariantRefusalMatching(meta, func(k toml.Key) bool {
		// Array-of-table entries can repeat one path without introducing
		// another spelling of it.
		if seen[k.String()] {
			return false
		}
		seen[k.String()] = true
		return decoderReadsKey(typ, values, k)
	}, maps...)
}

// decoderReadsKey follows Config and TemplateFile's named TOML fields,
// including pointer fields, alongside the parsed input. It descends only
// through tables consumed by struct/map fields, prefers exact field names
// then case-insensitive matches, and ignores skipped/unexported fields.
// A mismatched value itself still counts; its unreachable children do not.
func decoderReadsKey(typ reflect.Type, value any, key toml.Key) bool {
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	table, isTable := value.(map[string]any)
	if len(key) == 0 {
		return !isTable || (typ.Kind() != reflect.Struct && typ.Kind() != reflect.Map)
	}
	if !isTable {
		return false
	}
	child, exists := table[key[0]]
	if !exists {
		return false
	}
	if typ.Kind() == reflect.Map {
		return decoderReadsKey(typ.Elem(), child, key[1:])
	}
	if typ.Kind() != reflect.Struct {
		return false
	}
	var fieldType reflect.Type
	for i := range typ.NumField() {
		field := typ.Field(i)
		name, _, _ := strings.Cut(field.Tag.Get("toml"), ",")
		if !field.IsExported() || name == "-" {
			continue
		}
		if name == "" {
			name = field.Name
		}
		if name == key[0] {
			fieldType = field.Type
			break
		}
		if fieldType == nil && strings.EqualFold(name, key[0]) {
			fieldType = field.Type
		}
	}
	return fieldType != nil && decoderReadsKey(fieldType, child, key[1:])
}

// caseVariantRefusalMatching shares the refusal's ordering and text between
// successful decodes (metadata says which keys were read) and failed ones
// (the destination type says which keys would be read).
func caseVariantRefusalMatching(meta toml.MetaData, reads func(toml.Key) bool, maps ...string) error {
	var order []string                 // each key, by decoderKey, in the order of its first name
	names := make(map[string][]string) // each such key's names, in file order
	for _, k := range meta.Keys() {
		if !reads(k) {
			continue
		}
		f := decoderKey(k, maps)
		if names[f] == nil {
			order = append(order, f)
		}
		names[f] = append(names[f], keyName(k))
	}
	var refused []string
	for _, f := range order {
		if len(names[f]) > 1 {
			refused = append(refused, nameList(names[f]))
		}
	}
	if len(refused) == 0 {
		return nil
	}
	matched := "table and key names regardless of letter case"
	if len(maps) > 0 {
		tables := make([]string, len(maps))
		for i, m := range maps {
			tables[i] = "[" + m + "]"
		}
		matched += ", except the names of keys in " + nameList(tables)
	}
	return errors.New("refused keys set more than once, under names that differ only in letter case: " +
		strings.Join(refused, "; ") + ". agent-director matches " + matched + "," +
		" so for each key it would read one of its values at random on each load." +
		" Set each key once, removing all but one of the names listed for it.")
}

// foldCase maps each letter of name to the smallest letter of its Unicode
// case-folding orbit, so two names are equal after foldCase exactly when
// strings.EqualFold, which the decoder matches names with, holds them equal:
// s, S and ſ (U+017F) all give S.
func foldCase(name string) string {
	return strings.Map(func(r rune) rune {
		least := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			least = min(least, f)
		}
		return least
	}, name)
}

// foldKey returns key k, each of its names folded by foldCase, as a string:
// two keys give the same string exactly when they have as many names and each
// pair of names is equal under strings.EqualFold, as the decoder matches them.
func foldKey(k toml.Key) string {
	folded := make(toml.Key, len(k))
	for i, part := range k {
		folded[i] = foldCase(part)
	}
	return folded.String()
}

// decoderKey returns key k as caseVariantRefusal compares it: foldKey's form,
// except that the names below a top-level table named in maps, the keys of a
// Go map, stay as written, as the decoder keeps them. Two keys give the same
// string exactly when the decoder reads them into one field or map entry.
func decoderKey(k toml.Key, maps []string) string {
	if len(k) > 1 && slices.ContainsFunc(maps, func(m string) bool { return strings.EqualFold(m, k[0]) }) {
		return append(toml.Key{foldCase(k[0])}, k[1:]...).String()
	}
	return foldKey(k)
}

// isDefined reports whether the file whose metadata is meta sets key, given as
// for meta.IsDefined (the table's name, then the key's own), matching each
// name regardless of letter case as the decoder does (foldKey): [Tmux]
// STOPPING_WINDOW_SECONDS sets [tmux] stopping_window_seconds. meta.IsDefined
// compares names exactly, so it misses a key the decoder still read into its
// field (b.g7h); every "is this key set" check in this package asks isDefined
// instead.
func isDefined(meta toml.MetaData, key ...string) bool {
	want := foldKey(key)
	for _, k := range meta.Keys() {
		if foldKey(k) == want {
			return true
		}
	}
	return false
}

// keyName names key k as caseVariantRefusal lists it, as written in the file:
// its table in brackets, then its own name ("[Store] db_path"), each part
// quoted when TOML needs it ("[\"ſtore\"] db_path").
func keyName(k toml.Key) string {
	name := toml.Key{k[len(k)-1]}.String()
	if len(k) == 1 {
		return name
	}
	return "[" + k[:len(k)-1].String() + "] " + name
}

// validate applies Load's refusal rules to cfg, decoded from a file whose
// metadata meta says which keys it sets. It returns nil when every value
// loads, otherwise an error whose text names the tables with a refused value
// as a list (nameList: "refused [tmux] values: ", "refused [defaults] and
// [tmux] values: ", "refused [defaults], [relay] and [tmux] values: "), then
// every refused key's description, tables in the order [defaults], [relay],
// [pause], [get_many], [pre_trust], [store], [state], [tmux] and each table
// in its own order, then
// missingKeyAdvice. A file refused only for [tmux] values gets the SR-4.1
// description unchanged. Values are never changed.
//
// A missing key, or 0, is never refused (b.9e1): for [tmux]
// pending_grace_seconds it takes the larger of its default and its derived
// minimum (Tmux.unsetValue), so a raised create_timeout_ms alone never
// refuses a key the operator did not set. No refused key's description
// contains "; ", the separator between them.
func validate(cfg Config, meta toml.MetaData) error {
	tmuxRefused, raised := tmuxRefusals(cfg.Tmux, meta)
	var tables, refused []string
	for _, t := range []struct {
		name     string
		refusals []string
	}{
		{"[defaults]", cfg.Defaults.refusals()},
		{"[relay]", cfg.Relay.refusals()},
		{"[pause]", cfg.Pause.refusals()},
		{"[get_many]", cfg.GetMany.refusals()},
		{"[pre_trust]", cfg.PreTrust.refusals()},
		{"[store]", cfg.Store.refusals()},
		{"[state]", cfg.State.refusals()},
		{"[tmux]", tmuxRefused},
	} {
		if len(t.refusals) > 0 {
			tables, refused = append(tables, t.name), append(refused, t.refusals...)
		}
	}
	if len(refused) == 0 {
		return nil
	}
	return errors.New("refused " + nameList(tables) + " values: " + strings.Join(refused, "; ") + "." +
		missingKeyAdvice(raised))
}

// missingKeyAdvice is the refusal's closing sentence, with its leading space,
// true for every refused key: a missing key, or 0, always loads (b.9e1).
// raised names the refused keys for which it gives their safe minimum, as it
// is above their default (tmuxRefusals); only [tmux] pending_grace_seconds'
// derived minimum can be. With none, the sentence is the plain "A missing
// key, or 0, gives the default."; otherwise it adds that those keys take
// their safe minimum when that is larger.
func missingKeyAdvice(raised []string) string {
	if len(raised) == 0 {
		return " A missing key, or 0, gives the default."
	}
	return " A missing key, or 0, gives the default, or for " + nameList(raised) +
		" its safe minimum when that is larger."
}

// nameList joins names as a refusal lists them, the refused tables in
// validate and a key's names in caseVariantRefusal: one name alone, two
// joined by " and ", more separated by ", " with " and " before the last
// ("[defaults], [relay] and [tmux]").
func nameList(names []string) string {
	if len(names) <= 2 {
		return strings.Join(names, " and ")
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

// resolvePaths applies the SRD §11 path rules to every filesystem-bearing
// field in cfg after HOME-dependent values have been checked. Unused Client
// defaults are omitted before this step; operational paths are fully resolved.
func resolvePaths(cfg Config, home string) Config {
	cfg.Store.DbPath = resolvePathField(cfg.Store.DbPath, home)
	cfg.Log.ErrorLogPath = resolvePathField(cfg.Log.ErrorLogPath, home)
	// A [launch] value is already checked (launchRefusal): an absolute path
	// stays as written and a "~/" value is joined onto HOME. Unlike a path
	// field, a launch path is never joined onto the agent-director directory.
	cfg.Launch.ClaudePath = expandTilde(cfg.Launch.ClaudePath, home)
	cfg.Launch.CodexPath = expandTilde(cfg.Launch.CodexPath, home)
	cfg.Launch.CursorPath = expandTilde(cfg.Launch.CursorPath, home)
	cfg.Launch.DroidPath = expandTilde(cfg.Launch.DroidPath, home)
	cfg.Launch.OpenCodePath = expandTilde(cfg.Launch.OpenCodePath, home)
	cfg.Launch.DroidRulesPath = expandTilde(cfg.Launch.DroidRulesPath, home)
	cfg.Launch.DroidSecretPathsFile = expandTilde(cfg.Launch.DroidSecretPathsFile, home)
	return cfg
}

// expandTilde replaces a leading "~/" with a validated home. Callers reject
// HOME-dependent fields before using an unavailable home.
func expandTilde(p, home string) string {
	if home == "" || !strings.HasPrefix(p, "~/") {
		return p
	}
	return filepath.Join(home, p[2:])
}

// resolvePathField applies the SRD §11 path rules to a single config field:
// tilde-expand, leave absolute paths alone, and join relative paths against
// the validated home's config directory. "$VAR" sequences stay literal.
func resolvePathField(p, home string) string {
	if p == "" {
		return p
	}
	if strings.HasPrefix(p, "~/") {
		return expandTilde(p, home)
	}
	if filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(layout.Dir(home), p)
}
