// Command ts-helper is the Go-side fixture-seeding CLI that TypeScript smoke
// tests shell out to for store/template setup.  It is a normal Go program
// under test/smoke/ts-helper/ and requires no special build tags.
//
// Contract
//
//	SUCCESS: exactly one line of JSON on stdout, empty stderr, exit 0.
//	FAILURE: message on stderr, empty stdout, exit 1.
//
// Available subcommands (use `ts-helper json-schema` for machine-readable
// result shapes):
//
//	seed-spawn           Insert one spawn row at a requested state
//	                     (--no-pre-trust records the pre-trust opt-out;
//	                     --no-launch-identity seeds a row from before the
//	                     release, with no launch token, socket or identity;
//	                     --agent seeds a row's agent, claude by default;
//	                     --no-subagent-tracking disables record capture;
//	                     --launch-home records the home of the process that
//	                     launched the row, for Resume From).
//	seed-parent-child    Link an existing child spawn to an existing parent.
//	seed-permission-request  Insert an open permission request for a spawn
//	                     (--created-ago-seconds backdates it,
//	                     --hook-gone-ago-seconds records hook_gone_at).
//	seed-subagent        Insert one subagent record for an existing spawn
//	                     (--state, --close-reason, the four *-ms times, the
//	                     string fields and --confirmed pick its columns; a
//	                     column no flag names keeps apitest.SeedSubagent's
//	                     default; --subagent-id is generated if empty).
//	seed-template        Write a .toml template file.
//	seed-empty-store     Initialise a fresh SQLite store.
//	seed-codex-goal      Write the shared stand-in JSON goal response at --codex-home,
//	                     for --thread-id and camelCase --status (none means null);
//	                     pass its path through AD_CODEX_GOAL_FILE.
//	seed-row-session     Write a seeded row's own labelled session and pane
//	                     into test/fake-tmux's table for the row's socket
//	                     (--capture sets the pane's capture text;
//	                     --tables-dir defaults to $FAKE_TMUX_TABLES).
//	seed-read-surface-store  Create a store holding the fixed rows the
//	                     settle-off goldens pin status, get and list on
//	                     (apitest.SeedReadSurfaceStore; b.3ie).
//	set-settle           Write an existing row's settle columns: its settled
//	                     state and the time of its last raw state change
//	                     (apitest.SetSettle; b.3ie).
//	seed-pause-surface   Seed a covered Claude row in one conditional pause
//	                     shape and print its exact err_details
//	                     (apitest.SeedPauseSurface; t2.xis.8a.sv).
//	json-schema          Print the result shapes of every subcommand.
//	install-write-failure Install canonical failure SQL on an existing temp DB;
//	                     returns a handle, without opening/migrating a Store.
//	remove-write-failure  Remove exactly that handle on the same DB.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/codexfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/contextfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/droidfix"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

func main() {
	os.Exit(dispatch(os.Args[1:], os.Stdout, os.Stderr))
}

// availableSubcmds is the ordered list used for error messages and json-schema.
var availableSubcmds = []string{
	"seed-codex-goal",
	"seed-droid-guard",
	"seed-spawn",
	"seed-parent-child",
	"seed-permission-request",
	"seed-subagent",
	"seed-template",
	"seed-empty-store",
	"seed-row-session",
	"fake-pane-owner",
	"seed-read-surface-store",
	"seed-needs-intelligence-surface",
	"seed-idle-screen-surface",
	"set-settle",
	"seed-pause-surface",
	"install-write-failure",
	"remove-write-failure",
	"json-schema",
}

// dispatch is the testable entry point.  It reads args, routes to the
// correct subcommand handler, and returns an OS exit code (0 = success).
// stdout and stderr are explicit io.Writer parameters so tests can capture
// them without spawning a subprocess.
func dispatch(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printError(stderr, fmt.Errorf("no subcommand given; available: %s",
			strings.Join(availableSubcmds, ", ")))
		return 1
	}

	switch args[0] {
	case "seed-codex-goal":
		return cmdSeedCodexGoal(args[1:], stdout, stderr)
	case "seed-droid-guard":
		return cmdSeedDroidGuard(args[1:], stdout, stderr)
	case "seed-spawn":
		return cmdSeedSpawn(args[1:], stdout, stderr)
	case "seed-parent-child":
		return cmdSeedParentChild(args[1:], stdout, stderr)
	case "seed-permission-request":
		return cmdSeedPermissionRequest(args[1:], stdout, stderr)
	case "seed-subagent":
		return cmdSeedSubagent(args[1:], stdout, stderr)
	case "seed-template":
		return cmdSeedTemplate(args[1:], stdout, stderr)
	case "seed-empty-store":
		return cmdSeedEmptyStore(args[1:], stdout, stderr)
	case "seed-row-session":
		return cmdSeedRowSession(args[1:], stdout, stderr)
	case "fake-pane-owner":
		return cmdFakePaneOwner(args[1:], stdout, stderr)
	case "seed-needs-intelligence-surface":
		return cmdSeedSurface(args[0], apitest.SeedNeedsIntelligenceSurface, args[1:], stdout, stderr)
	case "seed-idle-screen-surface":
		return cmdSeedSurface(args[0], apitest.SeedIdleScreenSurface, args[1:], stdout, stderr)
	case "seed-read-surface-store":
		return cmdSeedReadSurfaceStore(args[1:], stdout, stderr)
	case "set-settle":
		return cmdSetSettle(args[1:], stdout, stderr)
	case "seed-pause-surface":
		return cmdSeedPauseSurface(args[1:], stdout, stderr)
	case "install-write-failure", "remove-write-failure":
		return cmdWriteFailure(args[0], args[1:], stdout, stderr)
	case "write-family-transition":
		return cmdWriteFamilyTransition(args[1:], stdout, stderr)
	case "json-schema":
		return cmdJSONSchema(args[1:], stdout, stderr)
	default:
		printError(stderr, fmt.Errorf("unknown subcommand %q; available: %s",
			args[0], strings.Join(availableSubcmds, ", ")))
		return 1
	}
}

// ---- seed-spawn ------------------------------------------------------------

func cmdSeedSpawn(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("seed-spawn", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var (
		storePath          = fs.String("store", "", "path to SQLite store file (required)")
		state              = fs.String("state", "waiting", "spawn state (waiting|working|ended|check_permission|…)")
		cwd                = fs.String("cwd", "/tmp", "working directory for the spawn row")
		id                 = fs.String("id", "", "instance_id (UUID); auto-generated if empty")
		relayMode          = fs.String("relay-mode", "off", "relay_mode value (on|off); defaults to off")
		sessionID          = fs.String("session-id", "", "session_id; non-empty enables resume pre-flight")
		labels             = fs.String("labels", "{}", "fixture labels as a JSON object (apitest.WithRawLabels)")
		notes              = fs.String("notes", "", "Notes spawn input (apitest.WithNotes)")
		readinessFixture   = fs.String("readiness-fixture", "", "prepare readiness through the shared stand-in: mismatch, failed, watched, prompt, resume-goal or resume-watched")
		codexErroredTurn   = fs.Bool("codex-errored-turn", false, "seed the captured errored Codex turn's agent, session and rollout")
		contextFixture     = fs.String("context-fixture", "", "named sanitized context fixture; seeds its agent, session and transcript")
		contextWriterPID   = fs.Int("context-writer-pid", 0, "live test-owned process retained by the caller for fresh Codex context")
		writerPID          = fs.Int("writer-pid", 0, "live caller process for ordinary read-surface fixtures")
		writerKeepPane     = fs.Bool("writer-keep-pane", false, "retain the owned pane fixture with --writer-pid for command/read composition")
		createStore        = fs.Bool("create-store", false, "create the store if it does not exist")
		socket             = fs.String("socket", "", "recorded tmux socket; defaults to apitest.TestSocket (a resume needs its directory to exist)")
		noPreTrust         = fs.Bool("no-pre-trust", false, "record the pre-trust opt-out on the row (apitest.WithNoPreTrust); default records pre-trust allowed")
		agent              = fs.String("agent", "", "the row's agent (claude|codex|cursor|droid); empty keeps SeedSpawn's claude (apitest.WithAgent)")
		noSubagentTracking = fs.Bool("no-subagent-tracking", false, "disable subagent tracking on the row (apitest.WithNoSubagentTracking); default keeps tracking enabled")
		wakePath           = fs.String("busy-send-wake", "", "seed a Claude hook route and wake endpoint for busy-send tests")
		launchHome         = fs.String("launch-home", "", "record the row's covered Claude Launch as an agent-director process under this home records it, which Resume From compares (apitest.SeedClaudeLaunchRoute)")
		noIdentity         = fs.Bool("no-launch-identity", false, "seed a row from before the release: no launch token, socket or identity (apitest.WithNoLaunchToken); not with --socket")
	)

	if err := fs.Parse(args); err != nil {
		// flag.ContinueOnError already wrote the usage line to stderr.
		return 1
	}
	if *storePath == "" {
		printError(stderr, errors.New("--store is required"))
		return 1
	}
	if *noIdentity && *socket != "" {
		printError(stderr, errors.New("--socket and --no-launch-identity cannot be combined"))
		return 1
	}
	if *launchHome != "" && *wakePath != "" {
		printError(stderr, errors.New("--launch-home and --busy-send-wake cannot be combined"))
		return 1
	}
	if *codexErroredTurn && *contextFixture != "" {
		printError(stderr, errors.New("--codex-errored-turn and --context-fixture cannot be combined"))
		return 1
	}
	if *id == "" {
		*id = uuid.NewString()
	}
	opts := []apitest.SpawnOption{apitest.WithNotes(*notes), apitest.WithRawLabels(*labels)}
	if *writerPID > 0 {
		live, err := apitest.ReadSurfaceProcessOptions(*writerPID)
		if err != nil {
			printError(stderr, err)
			return 1
		}
		opts = append(opts, live...)
		if *writerKeepPane {
			identity, err := apitest.ContextWriter(*writerPID)
			if err != nil {
				printError(stderr, err)
				return 1
			}
			opts = append(opts, apitest.WithLaunchIdentity(identity))
		} else {
			opts = append(opts, apitest.WithNoPane())
		}
	}
	if *socket != "" {
		opts = append(opts, apitest.WithTmuxSocket(*socket))
	}
	if *noIdentity {
		opts = append(opts, apitest.WithNoLaunchToken())
	}
	if *noPreTrust {
		opts = append(opts, apitest.WithNoPreTrust())
	}
	if *agent != "" {
		opts = append(opts, apitest.WithAgent(*agent))
	}

	if *noSubagentTracking {
		opts = append(opts, apitest.WithNoSubagentTracking())
	}

	var startupSession, startupPath string
	var claudeSample *contextfix.Sample
	if *contextFixture != "" {
		sample, err := contextfix.Load(*contextFixture)
		if err != nil {
			printError(stderr, err)
			return 1
		}
		*sessionID = sample.SessionID
		opts = append(opts, apitest.WithAgent(sample.Agent))
		transcript := filepath.Join(filepath.Dir(*storePath), "context-"+*id+".jsonl")
		if sample.Agent == store.AgentClaude {
			transcript = filepath.Join(filepath.Dir(*storePath), "context-"+*id, sample.SessionID+".jsonl")
		}
		if err := os.MkdirAll(filepath.Dir(transcript), 0700); err != nil {
			printError(stderr, err)
			return 1
		}
		if err := os.WriteFile(transcript, sample.Transcript, 0600); err != nil {
			printError(stderr, err)
			return 1
		}
		opts = append(opts, apitest.WithJsonlPath(transcript))
		if sample.Agent == store.AgentClaude && len(sample.Callback) > 0 && *contextWriterPID > 0 {
			identity, err := apitest.ContextWriter(*contextWriterPID)
			if err != nil {
				printError(stderr, err)
				return 1
			}
			*state = store.StateWaiting
			opts = append(opts, apitest.WithLaunchIdentity(identity), apitest.WithPID(identity.PanePID), apitest.WithProcStarttime(identity.PaneStarttime))
			claudeSample = &sample
		}
		if sample.Agent == store.AgentCodex && *contextWriterPID > 0 {
			identity, err := apitest.ContextWriter(*contextWriterPID)
			if err != nil {
				printError(stderr, err)
				return 1
			}
			startupSession, startupPath = sample.SessionID, transcript
			*sessionID, *state = "", store.StatePending
			opts = append(opts, apitest.WithLaunchIdentity(identity))
		}
	}
	// b.cqr: reuse the sanitized captured turn for TS-to-CLI boundary tests.
	if *codexErroredTurn {
		turn := codexfix.ErroredTurn
		*sessionID = turn.SessionID
		rollout := filepath.Join(filepath.Dir(*storePath), "rollout-"+*id+"-"+turn.SessionID+".jsonl")
		if err := os.MkdirAll(filepath.Dir(rollout), 0o700); err != nil {
			printError(stderr, err)
			return 1
		}
		if err := os.WriteFile(rollout, turn.Ended(), 0o600); err != nil {
			printError(stderr, err)
			return 1
		}
		opts = append(opts, apitest.WithAgent(store.AgentCodex), apitest.WithNoSubagentTracking(), apitest.WithJsonlPath(rollout))
	}
	instanceID, err := apitest.SeedSpawn(*storePath, *id, *state, *cwd, *relayMode, *sessionID, *createStore, opts...)
	if err != nil {
		printError(stderr, err)
		return 1
	}
	if *readinessFixture != "" {
		if _, err := apitest.PrepareCodexReadiness(*storePath, instanceID, *readinessFixture); err != nil {
			printError(stderr, err)
			return 1
		}
	}
	if *wakePath != "" {
		if err := apitest.SeedBusySendRoute(*storePath, instanceID, "claude_hooks", *wakePath); err != nil {
			printError(stderr, err)
			return 1
		}
	}
	if *launchHome != "" {
		if err := apitest.SeedClaudeLaunchRoute(*storePath, instanceID, *launchHome); err != nil {
			printError(stderr, err)
			return 1
		}
	}
	if startupSession != "" {
		if err := apitest.AdmitContextStartup(*storePath, instanceID, startupSession, startupPath, *contextWriterPID); err != nil {
			printError(stderr, err)
			return 1
		}
	}
	if claudeSample != nil {
		if err := apitest.AdmitClaudeCapacity(*storePath, instanceID, *claudeSample); err != nil {
			printError(stderr, err)
			return 1
		}
	}

	if err := printResult(stdout, map[string]string{
		"instance_id": instanceID,
	}); err != nil {
		printError(stderr, err)
		return 1
	}
	return 0
}

// ---- seed-parent-child -----------------------------------------------------

func cmdSeedParentChild(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("seed-parent-child", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var (
		storePath = fs.String("store", "", "path to SQLite store file (required)")
		parentID  = fs.String("parent-id", "", "instance_id of the parent spawn (required)")
		childID   = fs.String("child-id", "", "instance_id of the child spawn (required)")
	)

	if err := fs.Parse(args); err != nil {
		return 1
	}
	var missing []string
	if *storePath == "" {
		missing = append(missing, "--store")
	}
	if *parentID == "" {
		missing = append(missing, "--parent-id")
	}
	if *childID == "" {
		missing = append(missing, "--child-id")
	}
	if len(missing) > 0 {
		printError(stderr, fmt.Errorf("%s: required", strings.Join(missing, ", ")))
		return 1
	}

	if err := apitest.SeedParentChild(*storePath, *parentID, *childID); err != nil {
		printError(stderr, err)
		return 1
	}

	if err := printResult(stdout, map[string]string{
		"parent_id": *parentID,
		"child_id":  *childID,
	}); err != nil {
		printError(stderr, err)
		return 1
	}
	return 0
}

// ---- seed-permission-request -----------------------------------------------

func cmdSeedPermissionRequest(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("seed-permission-request", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var (
		storePath  = fs.String("store", "", "path to SQLite store file (required)")
		spawnID    = fs.String("spawn-id", "", "instance_id of an existing spawn (required)")
		toolName   = fs.String("tool", "", "tool name for the permission request (required)")
		createdAgo = fs.Int("created-ago-seconds", 0, "backdate the request's created_at this many seconds (0: now); "+
			"past the relay window it has fallen back (b.146)")
		goneAgo = fs.Int("hook-gone-ago-seconds", 0, "record hook_gone_at this many seconds ago (0: none), "+
			"as a reader that found the relay hook gone then would")
	)

	if err := fs.Parse(args); err != nil {
		return 1
	}
	var missing []string
	if *storePath == "" {
		missing = append(missing, "--store")
	}
	if *spawnID == "" {
		missing = append(missing, "--spawn-id")
	}
	if *toolName == "" {
		missing = append(missing, "--tool")
	}
	if len(missing) > 0 {
		printError(stderr, fmt.Errorf("%s: required", strings.Join(missing, ", ")))
		return 1
	}

	seed, err := apitest.SeedPermissionRequest(*storePath, *spawnID, *toolName)
	if err != nil {
		printError(stderr, err)
		return 1
	}
	if err := apitest.AgePermissionRequest(*storePath, seed.RequestID, time.Duration(*createdAgo)*time.Second,
		time.Duration(*goneAgo)*time.Second); err != nil {
		printError(stderr, err)
		return 1
	}

	if err := printResult(stdout, map[string]any{
		"request_id":    seed.RequestID,
		"request_token": seed.RequestToken,
	}); err != nil {
		printError(stderr, err)
		return 1
	}
	return 0
}

// ---- seed-subagent ---------------------------------------------------------

func cmdSeedSubagent(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("seed-subagent", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var (
		contextFixture = fs.String("context-fixture", "", "named captured child context")
		storePath      = fs.String("store", "", "path to SQLite store file (required)")
		instanceID     = fs.String("instance-id", "", "instance_id of an existing spawn (required)")
		subagentID     = fs.String("subagent-id", "", "subagent_id; auto-generated if empty")
		state          = fs.String("state", "", "state (running|stopped|lost); empty keeps SeedSubagent's running")
		closeReason    = fs.String("close-reason", "", "close_reason (stop_event|absent_from_snapshot|agent_gone); empty leaves it NULL")
		sessionID      = fs.String("session-id", "", "session_id; empty leaves it NULL")
		subagentType   = fs.String("type", "", "subagent_type; empty leaves it NULL")
		description    = fs.String("description", "", "description; empty leaves it NULL")
		model          = fs.String("model", "", "model; empty leaves it NULL")
		parentType     = fs.String("parent-type", "", "parent_type (agent|subagent); needs --parent-id")
		parentID       = fs.String("parent-id", "", "parent_id; needs --parent-type")
		toolUseID      = fs.String("tool-use-id", "", "tool_use_id; empty leaves it NULL")
		runMode        = fs.String("run-mode", "", "run_mode (background|foreground); empty leaves it NULL")
		firstStarted   = fs.Int64("first-started-at-ms", 0, "first_started_at, Unix milliseconds; unset leaves it NULL")
		startedAt      = fs.Int64("started-at-ms", 0, "started_at, Unix milliseconds; unset leaves it NULL")
		stoppedAt      = fs.Int64("stopped-at-ms", 0, "stopped_at, Unix milliseconds; unset leaves it NULL")
		lostAt         = fs.Int64("lost-at-ms", 0, "lost_at, Unix milliseconds; unset leaves it NULL")
		confirmed      = fs.Bool("confirmed", true, "true stores a record, false an unconfirmed observation (list-subagents never returns one)")
	)

	if err := fs.Parse(args); err != nil {
		return 1
	}
	var missing []string
	if *storePath == "" {
		missing = append(missing, "--store")
	}
	if *instanceID == "" {
		missing = append(missing, "--instance-id")
	}
	if len(missing) > 0 {
		printError(stderr, fmt.Errorf("%s: required", strings.Join(missing, ", ")))
		return 1
	}
	if (*parentType == "") != (*parentID == "") {
		printError(stderr, errors.New("--parent-type and --parent-id go together"))
		return 1
	}
	if *subagentID == "" {
		*subagentID = uuid.NewString()
	}

	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })

	opts := []apitest.SubagentOption{apitest.WithSubagentConfirmed(*confirmed)}
	strOpts := []struct {
		val string
		opt func(string) apitest.SubagentOption
	}{
		{*state, apitest.WithSubagentState},
		{*closeReason, apitest.WithSubagentCloseReason},
		{*sessionID, apitest.WithSubagentSessionID},
		{*subagentType, apitest.WithSubagentType},
		{*description, apitest.WithSubagentDescription},
		{*model, apitest.WithSubagentModel},
		{*toolUseID, apitest.WithSubagentToolUseID},
		{*runMode, apitest.WithSubagentRunMode},
	}
	for _, so := range strOpts {
		if so.val != "" {
			opts = append(opts, so.opt(so.val))
		}
	}
	if *parentType != "" {
		opts = append(opts, apitest.WithSubagentParent(*parentType, *parentID))
	}
	msOpts := []struct {
		flagName string
		val      int64
		opt      func(int64) apitest.SubagentOption
	}{
		{"first-started-at-ms", *firstStarted, apitest.WithSubagentFirstStartedAt},
		{"started-at-ms", *startedAt, apitest.WithSubagentStartedAt},
		{"stopped-at-ms", *stoppedAt, apitest.WithSubagentStoppedAt},
		{"lost-at-ms", *lostAt, apitest.WithSubagentLostAt},
	}
	for _, mo := range msOpts {
		if given[mo.flagName] {
			opts = append(opts, mo.opt(mo.val))
		}
	}

	if *contextFixture != "" {
		sample, err := contextfix.Load(*contextFixture)
		if err != nil {
			printError(stderr, err)
			return 1
		}
		*subagentID = sample.ChildID
		if _, err = apitest.AdmitClaudeChild(*storePath, *instanceID, sample, opts...); err != nil {
			printError(stderr, err)
			return 1
		}
	} else if err := apitest.SeedSubagent(*storePath, *instanceID, *subagentID, opts...); err != nil {
		printError(stderr, err)
		return 1
	}

	if err := printResult(stdout, map[string]string{
		"instance_id": *instanceID,
		"subagent_id": *subagentID,
	}); err != nil {
		printError(stderr, err)
		return 1
	}
	return 0
}

// ---- seed-template ---------------------------------------------------------

func cmdSeedTemplate(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("seed-template", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var (
		templatesDir = fs.String("templates-dir", "", "directory to write the template into (required)")
		name         = fs.String("name", "", "template name without extension (required)")
		body         = fs.String("body", "", "TOML content for the template file (required)")
	)

	if err := fs.Parse(args); err != nil {
		return 1
	}
	var missing []string
	if *templatesDir == "" {
		missing = append(missing, "--templates-dir")
	}
	if *name == "" {
		missing = append(missing, "--name")
	}
	if *body == "" {
		missing = append(missing, "--body")
	}
	if len(missing) > 0 {
		printError(stderr, fmt.Errorf("%s: required", strings.Join(missing, ", ")))
		return 1
	}

	outPath, err := apitest.SeedTemplate(*templatesDir, *name, *body)
	if err != nil {
		printError(stderr, err)
		return 1
	}

	if err := printResult(stdout, map[string]string{
		"path": outPath,
	}); err != nil {
		printError(stderr, err)
		return 1
	}
	return 0
}

// ---- seed-empty-store ------------------------------------------------------

func cmdSeedEmptyStore(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("seed-empty-store", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var storePath = fs.String("store", "", "path for the new SQLite store file (required)")

	if err := fs.Parse(args); err != nil {
		return 1
	}
	if *storePath == "" {
		printError(stderr, errors.New("--store is required"))
		return 1
	}

	path, err := apitest.InitStore(*storePath)
	if err != nil {
		printError(stderr, err)
		return 1
	}

	if err := printResult(stdout, map[string]string{
		"path": path,
	}); err != nil {
		printError(stderr, err)
		return 1
	}
	return 0
}

// ---- json-schema -----------------------------------------------------------

// resultSchemas maps each subcommand name to a description of its success
// result fields and their JSON types.  This is intentionally a simple
// observability aid rather than a full JSON Schema document.
var resultSchemas = map[string]map[string]string{
	"seed-codex-goal":       {"path": "string"}, // shared stand-in JSON response, not a Codex store
	"seed-droid-guard":      {"list": "string", "config": "string"},
	"install-write-failure": {"handle": "string"},
	"remove-write-failure":  {"handle": "string"},
	"fake-pane-owner":       {"pid": "number", "start": "string"},
	"seed-spawn": {
		"instance_id": "string",
	},
	"seed-parent-child": {
		"parent_id": "string",
		"child_id":  "string",
	},
	"seed-permission-request": {
		"request_id":    "number",
		"request_token": "string",
	},
	"seed-subagent": {
		"instance_id": "string",
		"subagent_id": "string",
	},
	"seed-template": {
		"path": "string",
	},
	"seed-empty-store": {
		"path": "string",
	},
	"seed-row-session": {
		"socket":     "string",
		"session_id": "string",
		"pane_id":    "string",
		"table":      "string",
	},
	"seed-needs-intelligence-surface": {"seeded": "boolean"},
	"seed-idle-screen-surface":        {"seeded": "boolean"},
	"seed-read-surface-store": {
		"ids":                   "array",
		"settled":               "object",
		"settled_confirmations": "object",
	},
	"set-settle": {
		"instance_id": "string",
	},
	"seed-pause-surface": {"instance_id": "string", "err_details": "object"},
}

func cmdJSONSchema(_ []string, stdout, stderr io.Writer) int {
	if err := printResult(stdout, resultSchemas); err != nil {
		printError(stderr, err)
		return 1
	}
	return 0
}

// cmdSeedDroidGuard reuses the Go launch fixture for real-CLI smoke calls.
func cmdSeedDroidGuard(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("seed-droid-guard", flag.ContinueOnError)
	fs.SetOutput(stderr)
	root := fs.String("root", "", "fixture directory in the test home")
	if err := fs.Parse(args); err != nil {
		return 1
	}
	if *root == "" {
		printError(stderr, errors.New("--root is required"))
		return 1
	}
	g, err := droidfix.CreateGuard(*root)
	if err != nil {
		printError(stderr, err)
		return 1
	}
	if err := printResult(stdout, map[string]string{"list": g.List, "config": g.ConfigLine()}); err != nil {
		return 1
	}
	return 0
}
