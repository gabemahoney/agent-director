package spawn

import (
	"maps"
	"os"
	"slices"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/inputdelivery"
	"github.com/gabemahoney/agent-director/internal/store"
)

// envInstanceID names the env var ParentIDFromEnv reads for the new launch's
// parent_id (SRD §7.5). When set, the caller is itself a Spawn whose agent
// shell is invoking us; the value becomes the row's parent.
const envInstanceID = "AGENT_DIRECTOR_INSTANCE_ID"

// ParentIDFromEnv returns the parent id a launch records: the caller's
// AGENT_DIRECTOR_INSTANCE_ID, unchanged ("" is stored as NULL). It is the one
// derivation of the parent id, used by a spawn's insert and a reuse's reset
// (through ComposeLaunch) and by resume's move to pending.
func ParentIDFromEnv() string {
	return os.Getenv(envInstanceID)
}

// ComposedLaunch is everything a launch of a resolved request needs before
// the write that begins it: the create request and the row's request fields.
//
// Create carries the session name, cwd, composed environment, argv
//
//	claude --settings <inline-json> [agent args]
//
// for a claude agent (claude is [launch] claude_path when set), or
//
//	codex [agent args before --] <per-launch settings> [-- and what follows]
//
// for a codex agent (codex is [launch] codex_path when set; codexlaunch.go),
// and instance id; its Socket, Token and StoreID are zero, for the caller
// to fill with the launch's socket, token and this store's id.
//
// Row carries the request fields the row records (instance id, cwd, session
// name, agent args, relay mode, labels, extra env with a claude launch's
// inherited CLAUDE_CONFIG_DIR added (launchExtraEnv), timeout override), the
// request's NoPreTrust (the choice the caller passes to RunPreTrust, so the
// row records what the launch did, SR-22.6), the parent id from the
// caller's AGENT_DIRECTOR_INSTANCE_ID ("" is stored as NULL), the Launch's
// coverage (LaunchCoverage, the same decision as the settings' hooks) and the
// Template the call named, as Resolve loaded it ("" is stored as NULL; SR-2.1).
// The Delivery Setting itself is not on it: a call's value is never saved. Its launch
// start, start time and Identity (token, socket) are zero, for the caller to
// fill from the launch.
//
// PreTrust is the pre-trust outcome a codex launch was composed for (the folder
// trust and the hook-review bypass are in its argv only on PreTrustOK), decided
// by CodexPreTrust before composition; "" for a claude launch, whose pre-trust
// is a file write that follows composition. The caller hands it to RunPreTrust,
// so the outcome reported is the one the argv carries.
// Cursor carries failed (no validated grant), or skipped for NoPreTrust.
// Pane-only agents always carry skipped and describe their generated Files.
type ComposedLaunch struct {
	Create   CreateRequest
	Row      store.Spawn
	PreTrust PreTrustOutcome
	// Files contains only nonsecret, AD-generated launch files.
	Files []LaunchFile
	// Directories are private, empty generated children of the Launch Directory.
	Directories []string
}

// ComposeLaunch composes the launch of r, a resolved, validated and
// defaulted request, for plain spawn's insert and for reuse's reset
// (SR-10.3, SR-22.2). It makes no store/file write, tmux call or network I/O.
// It reads Claude's selected settings to preserve native status-line commands
// and the process environment for the parent id, a claude launch's
// CLAUDE_CONFIG_DIR and a Droid session's PATH. So every
// composition failure (a settings synthesis error) comes before the write
// that begins the launch and writes nothing, and between that write and the
// create there is only in-process work (SR-13.4).
//
// A claude launch's extra env is launchExtraEnv's: an inherited
// CLAUDE_CONFIG_DIR is in the create's environment, the settings, the
// pre-trust the caller runs with Row.ExtraEnv and the row alike, so a resume
// runs under the spawn's folder, not its caller's. launchExtraEnv is the only
// reader that adds agent-director's own CLAUDE_CONFIG_DIR to a launch's extra
// env, and so to the row; composeContextStatuslines and inputdelivery.Prepare
// read it only when the extra env has no key. Resume's pre-trust and launch
// environment use only the row's extra env.
//
// The environment carries AGENT_DIRECTOR_INSTANCE_ID; the create's own -e
// entry carries it too and the client drops the environment's copy, so it
// reaches the create argv exactly once (tmux.NewSession).
//
// Claude and Codex argv start with the agent's launch path (claudeProgram,
// codexProgram). Cursor starts the owned gateway, passing its runtime path.
// A codex agent's composition also writes nothing in any Codex folder: its
// settings travel on the command line, and its pre-trust outcome is decided
// here (CodexPreTrust) because the folder trust is in the argv only on ok. An
// agent other than claude, codex, cursor, droid or opencode gets store.ErrRowAgentInvalid.
func ComposeLaunch(r Resolved, cfg config.Config) (ComposedLaunch, error) {
	if err := launchAgentError(r.Agent); err != nil {
		return ComposedLaunch{}, err
	}
	r.ExtraEnv = launchExtraEnv(r)
	if r.Agent == store.AgentCursor {
		if err := ValidateExtraEnv(r.ExtraEnv, r.Agent); err != nil {
			return ComposedLaunch{}, err
		}
	}
	var command []string
	var files []LaunchFile
	var directories []string
	var version *inputdelivery.ProgramVersion
	var carried PreTrustOutcome
	if p, ok := paneOnlyAgents[r.Agent]; ok {
		var err error
		command, files, err = p.compose(r, p.program(cfg))
		if err != nil {
			return ComposedLaunch{}, err
		}
		carried = PreTrustSkipped
	} else if r.Agent == store.AgentCursor {
		carried = PreTrustFailed
		if r.NoPreTrust {
			carried = PreTrustSkipped
		}
		var err error
		command, err = composeCursorCommand(r, cfg)
		if err != nil {
			return ComposedLaunch{}, err
		}
	} else if r.Agent == store.AgentCodex {
		carried = CodexPreTrust(r.ExtraEnv, r.NoPreTrust)
		var err error
		command, err = composeCodexCommand(r, carried, cfg)
		if err != nil {
			return ComposedLaunch{}, err
		}
		files, directories, err = codexReadinessFiles(r)
		if err != nil {
			return ComposedLaunch{}, err
		}
		if r.codexReadiness != nil {
			v := r.codexReadiness.version
			version = &v
		}
	} else {
		r.BusySendCovered = LaunchCoverage(r.Agent, r.Delivery) == store.BusySendCovered
		settings, err := synthesizeSettings(r, cfg)
		if err != nil {
			return ComposedLaunch{}, err
		}
		files, err = claudeWakeFiles(r)
		if err != nil {
			return ComposedLaunch{}, err
		}
		command = []string{claudeProgram(cfg), "--settings", settings}
		command = append(command, r.AgentArgs...)
	}

	env := composeEnv(r)
	codexReadinessEnv(r, env)
	return ComposedLaunch{
		PreTrust:    carried,
		Files:       files,
		Directories: directories,
		Create: CreateRequest{
			Agent:                 r.Agent,
			OrdinaryInputSafe:     !IsPaneOnly(r.Agent) && inputdelivery.SafeArgs(r.AgentArgs),
			ProgramVersion:        version,
			CodexReadinessWatched: r.codexReadiness != nil && r.codexReadiness.record.Watched,
			Name:                  r.TmuxSessionName,
			CWD:                   r.CWD,
			Env:                   env,
			ExcludeEnv:            PaneOnlyExcludedEnv(r.Agent),
			UnsetEnv:              slices.Clone(paneOnlyAgents[r.Agent].unsetEnv),
			ForwardEnv:            slices.Clone(paneOnlyAgents[r.Agent].forwardEnv),
			Command:               command,
			InstanceID:            r.InstanceID,
		},
		Row: store.Spawn{
			InstanceID:      r.InstanceID,
			ParentID:        ParentIDFromEnv(),
			CWD:             r.CWD,
			TmuxSessionName: r.TmuxSessionName,
			AgentArgs:       r.AgentArgs,
			RelayMode:       r.RelayMode,
			Labels:          r.AgentDirectorLabels,
			ExtraEnv:        r.ExtraEnv,
			NoPreTrust:      r.NoPreTrust,
			// The one place the row's agent is set, for spawn's insert
			// (insertPending) and reuse's reset (ResetForReuse) alike.
			Agent:                    r.Agent,
			IdleScreenTimeoutSeconds: r.IdleScreenTimeoutSeconds,
			BusySendDefaults:         busySendDefaultsChoice(r.SpawnParams),
			LaunchCoverage:           LaunchCoverage(r.Agent, r.Delivery),
			TemplateName:             r.Template,
		},
	}, nil
}

// LaunchCoverage is the busy-send coverage a spawn's or reuse's Launch of
// agent records, or a Claude resume's that has a Delivery Setting
// (RelaunchInput.BusySendCoverage), from the Delivery Setting delivery it uses
// (SR-4.1): typed is never covered, so a typed Claude Launch is uncovered; busy_send, or no
// setting (the path every Claude launch takes until the setting is
// required), keeps the agent's coverage (store.BusySendCoverageForAgent), so
// a Claude Launch is covered and every other agent's coverage is as before.
// ComposeLaunch gives a Launch its settings, hooks included, and its row's
// coverage from it, and the spawn and reuse Agent Default gate judges the
// call's and Template's Agent Defaults by it, so all three agree.
func LaunchCoverage(agent string, delivery *string) store.BusySendCoverage {
	if delivery != nil && *delivery == config.DeliveryTyped {
		return store.BusySendNotCovered
	}
	return store.BusySendCoverageForAgent(agent)
}

// busySendDefaultsChoice is the launch's Agent Default and
// confirm_from_transcripts choice, its template's folded in by Resolve, which
// the insert publishes and reuse's reset stages (store.Spawn.BusySendDefaults).
func busySendDefaultsChoice(p SpawnParams) store.BusySendDefaultsChoice {
	c := store.BusySendDefaultsChoice{Confirmed: p.ConfirmedDelivery, ConfirmFromTranscripts: p.ConfirmFromTranscripts}
	if p.SendMode != nil {
		mode := store.BusySendMode(*p.SendMode)
		c.SendMode = &mode
	}
	return c
}

// envClaudeConfigDir is the variable that moves Claude Code's config.
const envClaudeConfigDir = "CLAUDE_CONFIG_DIR"

// launchExtraEnv is the extra env a launch of r runs with and its row
// records. For a claude launch whose extra env has no CLAUDE_CONFIG_DIR key
// and whose agent-director environment sets it non-empty, it is a copy of
// r's with that value added (bug b.uzn; relative included, which pre-trust
// still refuses); otherwise r's, unchanged. A key present with an empty
// value means unset and is kept. The caller's map is never written.
func launchExtraEnv(r Resolved) map[string]string {
	if r.Agent != store.AgentClaude {
		return r.ExtraEnv
	}
	if _, ok := r.ExtraEnv[envClaudeConfigDir]; ok {
		return r.ExtraEnv
	}
	dir := os.Getenv(envClaudeConfigDir)
	if dir == "" {
		return r.ExtraEnv
	}
	out := make(map[string]string, len(r.ExtraEnv)+1)
	maps.Copy(out, r.ExtraEnv)
	out[envClaudeConfigDir] = dir
	return out
}
