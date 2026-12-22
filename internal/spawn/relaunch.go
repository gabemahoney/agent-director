package spawn

import (
	"fmt"
	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/inputdelivery"
	"github.com/gabemahoney/agent-director/internal/launchenv"
	"github.com/gabemahoney/agent-director/internal/store"
	"maps"
	"strings"
)

// RelaunchInput is what a resume launch is composed from (SR-8.1): the row
// resume read, the session to resume, and the launch's socket, token and
// store id.
//
// SessionID is the session_id the `claude --resume <session id>` (or `codex
// resume <session id>`) argv element names. Resume From selects the Source's
// current session while retaining the Target's launch settings.
// Socket is the launch's socket
// (ResolveRowLaunchSocket), Token the new launch token (NewLaunchToken) and
// StoreID this store's id ((*store.Store).StoreID(), read by the caller when
// the store opened; internal/spawn neither opens the store nor reads it).
type RelaunchInput struct {
	Row       store.Spawn
	SessionID string
	Socket    string
	Token     string
	StoreID   string
	// Allow contains only this call's Claude permission entries; never saved.
	Allow []string
	// BusySendCoverage is the coverage the resumed Launch records and its
	// store staging is given: a Claude resume's Delivery Setting's
	// (LaunchCoverage, b.7ff SR-4.2), else store.ResumeLaunchCoverage of the
	// published conversation's coverage and the row's agent; "" reads as not
	// covered.
	BusySendCoverage store.BusySendCoverage
	// Filled only by ResolveCodexResumeReadiness, before pure composition.
	codexReadiness *codexReadinessPreparation
}

// ComposedRelaunch is a composed resume launch: the create request Relaunch
// runs and the pre-trust outcome a codex launch was composed for (CodexPreTrust
// of the row's extra env and recorded opt-out; "" for a claude launch, whose
// pre-trust is a file write that follows composition). The caller hands it to
// RunPreTrust.
// Cursor carries failed, or skipped for the row's saved NoPreTrust choice;
// neither result represents a trust grant.
type ComposedRelaunch struct {
	Create   CreateRequest
	PreTrust PreTrustOutcome
	// Files and Directories follow ComposedLaunch's preparation contract.
	Files       []LaunchFile
	Directories []string
}

// ComposeRelaunch composes a resume launch without any tmux call or store
// write, so resume can run it before its move to pending and a composition
// failure writes nothing (SR-8.1, SR-8.3). It returns the create request
// Relaunch runs: the row's recorded session name verbatim ($ and \ names
// included), its cwd, the environment, and the argv
//
//	claude --resume <session id> --settings <inline-json> [row agent_args options]
//
// for a claude row (claude is [launch] claude_path when set, from cfg), or
//
//	codex resume <session id> [row agent_args options] <per-launch settings>
//
// for a codex row (codex is [launch] codex_path when set, from cfg): nothing of
// agent-director's stands before `resume`, the replayed options follow the
// id, and the settings come last, so the config's question-tool setting wins
// over stored arguments. Resume never replays the saved initial prompt (b.kz9):
// operands and an unowned -- with everything after it are dropped from a copy,
// read for Claude from the stored list and for Codex and Cursor from the list
// once its selectors are removed. Option-owned values survive, even one that
// reads like a prompt or is --. An unknown option is read as taking no value,
// so a word after it is an operand and is dropped too.
// Parsed session selectors and their values are removed, as are Claude print and orphaned cloud controls;
// other arguments retain parsed ownership when Claude required values are present.
// Claude inputs missing a recognized required value get literal filtering only.
// Changed Claude short clusters are re-encoded only when removal would change
// their meaning; otherwise order/spelling survive. Stored AgentArgs is
// unchanged and no spawn validation runs.
// Cursor uses the current cursor_path through the actual AD cursor-host, with
// the row's latest session as a private load target and an empty initial
// prompt, so the loaded session waits for its first prompt.
// Parsed Cursor selectors are filtered from a copy, never persisted back.
// It writes nothing in any Codex folder. A row whose agent
// is neither claude, codex nor cursor gets store.ErrRowAgentInvalid.
//
// The create is on in.Socket, labelled with in.Token, the row's instance id and
// in.StoreID.
//
// The environment and the settings (the same hooks as a fresh spawn) are
// composed from the row; a Claude resume that in.BusySendCoverage covers also
// gets busy send's owned wake registration, whose endpoint its new Launch's
// record names and launch preparation creates before Claude starts. ExtraEnv is restored from the persisted
// row (in.Row.ExtraEnv, decoded by GetSpawn) so a resumed spawn keeps its
// original env, including CLAUDE_CONFIG_DIR (a claude spawn's inherited one
// too, which ComposeLaunch records), CODEX_HOME and any auth vars. This is the
// persist-all posture: those values may sit at rest in the DB, but the store
// file is already forced 0600 in a 0700 dir on every open, so restoring them
// here opens no new exposure tier. Permissions are not stored or reconstructed:
// only in.Allow supplies per-call entries through the shared settings composer.
// Omitted or empty Allow leaves Permissions nil; independently configured
// permissions still apply. The caller's shell env
// propagates auth via tmux's default behavior for anything not captured in
// ExtraEnv, except Cursor's explicit-only configuration/credential selectors.
// agent-director's own CLAUDE_CONFIG_DIR is never added here: a claude row
// without the key (its spawn inherited none, or predates recording it)
// resumes as before bug b.uzn.
// AGENT_DIRECTOR_INSTANCE_ID reaches the create argv exactly once,
// as for a plain spawn (the client drops the environment's copy).
func ComposeRelaunch(in RelaunchInput, cfg config.Config) (ComposedRelaunch, error) {
	if in.codexReadiness != nil && in.codexReadiness.err != nil {
		return ComposedRelaunch{}, in.codexReadiness.err
	}
	if err := launchAgentError(in.Row.Agent); err != nil {
		return ComposedRelaunch{}, err
	}
	if in.Row.Agent == store.AgentCursor {
		if err := ValidateCursorEnv(in.Row.ExtraEnv); err != nil {
			return ComposedRelaunch{}, err
		}
	}
	r := relaunchResolved(in)

	envs := composeEnv(r)
	pinned := r.codexReadiness != nil && r.codexReadiness.environment != nil
	adapter := ""
	if pinned {
		var err error
		adapter, err = launchenv.CaptureExecutable()
		if err != nil {
			return ComposedRelaunch{}, err
		}
		selected := maps.Clone(r.codexReadiness.environment)
		maps.Copy(selected, envs)
		envs = selected
	}
	codexReadinessEnv(r, envs)
	var command []string
	var files []LaunchFile
	var directories []string
	var version *inputdelivery.ProgramVersion
	var carried PreTrustOutcome
	if r.Agent == store.AgentCursor {
		if in.SessionID == "" || len(in.SessionID) > 512 || strings.TrimSpace(in.SessionID) != in.SessionID || strings.ContainsAny(in.SessionID, "\x00\r\n") || in.SessionID != in.Row.SessionID || in.Row.JSONLPath == "" {
			return ComposedRelaunch{}, fmt.Errorf("%w: Cursor latest conversation unavailable", ErrSpawnDeniedFlag)
		}
		r.AgentArgs = ExtractResumeArgs(r.Agent, r.AgentArgs).Args
		read := ReadCursorArgs(r.AgentArgs)
		r.AgentArgs = withoutOperands(r.AgentArgs, read.Positionals, read.DoubleDash)
		var err error
		command, err = composeCursorCommand(r, cfg)
		if err != nil {
			return ComposedRelaunch{}, err
		}
		command = append(command, "--load-session", in.SessionID)
		carried = PreTrustFailed
		if in.Row.NoPreTrust {
			carried = PreTrustSkipped
		}
	} else if r.Agent == store.AgentCodex {
		r.AgentArgs = CodexRelaunchArgs(r.AgentArgs)
		carried = CodexPreTrust(r.ExtraEnv, in.Row.NoPreTrust)
		var err error
		command, err = composeCodexResumeCommand(in.SessionID, r, carried, cfg)
		if err != nil {
			return ComposedRelaunch{}, err
		}
		files, directories, err = codexReadinessFiles(r)
		if err != nil {
			return ComposedRelaunch{}, err
		}
		if r.codexReadiness != nil {
			v := r.codexReadiness.version
			version = &v
		}
	} else {
		if len(in.Allow) > 0 {
			r.Permissions = &Permissions{Allow: in.Allow}
		}
		read := ReadClaudeArgs(in.Row.AgentArgs)
		r.AgentArgs = extractClaudeArgs(withoutOperands(in.Row.AgentArgs, read.Positionals, read.DoubleDash), true).Args
		r.BusySendCovered = in.BusySendCoverage == store.BusySendCovered
		settings, err := synthesizeSettings(r, cfg)
		if err != nil {
			return ComposedRelaunch{}, err
		}
		files, err = claudeWakeFiles(r)
		if err != nil {
			return ComposedRelaunch{}, err
		}
		command = []string{claudeProgram(cfg), "--resume", in.SessionID, "--settings", settings}
		command = append(command, r.AgentArgs...)
	}

	return ComposedRelaunch{
		Files:       files,
		Directories: directories,
		Create: CreateRequest{
			ProgramVersion:        version,
			CodexReadinessWatched: r.codexReadiness != nil && r.codexReadiness.record.Watched,
			PinnedEnvironment:     pinned,
			EnvironmentAdapter:    adapter,
			Agent:                 r.Agent,
			Socket:                in.Socket,
			Name:                  r.TmuxSessionName,
			CWD:                   r.CWD,
			Env:                   envs,
			Command:               command,
			Token:                 in.Token,
			InstanceID:            r.InstanceID,
			StoreID:               in.StoreID,
		},
		PreTrust: carried,
	}, nil
}

// relaunchResolved shares the saved intent and prepared readiness between
// observation and composition. Permissions is nil because it is not persisted.
func relaunchResolved(in RelaunchInput) Resolved {
	return Resolved{SpawnParams: SpawnParams{
		InstanceID:          in.Row.InstanceID,
		Agent:               in.Row.Agent,
		CWD:                 in.Row.CWD,
		TmuxSessionName:     in.Row.TmuxSessionName,
		RelayMode:           in.Row.RelayMode,
		AgentArgs:           in.Row.AgentArgs,
		AgentDirectorLabels: in.Row.Labels,
		ExtraEnv:            in.Row.ExtraEnv,
	}, LaunchStoreID: in.StoreID, LaunchToken: in.Token, codexReadiness: in.codexReadiness}
}

// CodexRelaunchArgs returns the options ComposeRelaunch actually replays, with
// selectors and startup operands removed from a copy. Resume preflights must
// reuse it so they inspect the same arguments that will reach Codex.
func CodexRelaunchArgs(args []string) []string {
	args = ExtractResumeArgs(store.AgentCodex, args).Args
	read := ReadCodexArgs(args)
	return withoutOperands(args, read.Positionals, read.DoubleDash)
}

// withoutOperands is a copy of args without the operands a reader found: its
// positionals, and an unowned -- with everything after it. Option-owned values
// are not operands, so they survive, even a value that is --.
func withoutOperands(args []string, positionals []int, doubleDash int) []string {
	drop := make(map[int]bool, len(positionals)+1)
	for _, p := range positionals {
		drop[p] = true
	}
	if doubleDash >= 0 {
		drop[doubleDash] = true
	}
	return removeArgOptions(args, nil, drop).Args
}

// Relaunch is resume's session-creating step (SR-3.5, SR-8.1 step 6): the
// shared create-and-label step (CreateAndLabel) for a request ComposeRelaunch
// built, so the session is labelled at creation with the five-field
// "ad1 <token> <session id> <instance id> <store id>" label on the row's
// socket, a $ or \ name is labelled by id, and a failed label step is
// relabelled once by id or the session is killed by id. It returns the typed
// outcome unchanged: resume maps it to its errors, with the restore's result,
// in pkg/api. On CreateLabelled the caller makes the identity write
// (RecordLaunchIdentity) with the move's version and token.
//
// Relaunch does not wait for Claude to come up. The caller (resume) has
// moved the row to pending before the create, writing the parent id; the row
// can reach waiting on a watched Codex Start's log evidence before its first
// SessionStart; otherwise it waits for the agent to report in. A loaded Cursor session
// stays pending until its first verified prompt, without a synthetic SessionStart.
func Relaunch(t LaunchTmux, req CreateRequest) CreateOutcome {
	return CreateAndLabel(t, req)
}
