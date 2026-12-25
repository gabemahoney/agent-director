// Package manifest is the single source of truth for the agent-director
// CLI/MCP verb surface.
//
// Each VerbDef entry records a verb's name, description, parameters, result
// fields, and the set of error names it may emit. The CLI dispatch table, the
// MCP tool schema (Epic 11), and the generated reference docs
// (docs/cli-reference.md, docs/mcp-reference.md — Task 6 of Epic 1) all
// derive from Verbs. Adding a verb in any other way drifts from the manifest
// and is caught by the CI doc-drift gate.
//
// This package is deliberately minimal: types, a Verbs slice, and lookup /
// filter helpers. It does not import internal/store, internal/config, or
// cmd/ — dependencies flow downward toward internal/store, never sideways
// or up.
package manifest

//go:generate go run github.com/gabemahoney/agent-director/tools/gen-docs

// VerbDef describes one CLI/MCP verb exposed by agent-director.
type VerbDef struct {
	Name        string
	Description string

	// Callable is true when the verb is exposed as a synchronous method on
	// pkg/api.Client. help (informational/CLI-side), serve (long-running MCP
	// server), and internal CLI plumbing (hook, trail-emit, cursor-host and
	// tool-guard) are Callable: false.
	Callable bool

	// HandleFree is true when the verb can be invoked without a Client handle
	// (no *store.Store / *tmux.Client / config needed). Only version qualifies
	// today — it returns compiled-in build metadata.
	HandleFree bool

	Params       []ParamDef
	ResultFields []FieldDef
	ErrorNames   []string
}

// ParamDef describes one input parameter of a verb.
type ParamDef struct {
	Name        string
	Type        string
	Description string
	Required    bool

	// Nullable, AllowEmpty, AllowedValues are field-level markers for use by
	// envelope-diff harnesses (Epic 3), smoke tests (Epic 4), and cross-language
	// bindings (Epic 5). Every ParamDef must declare Nullable and AllowEmpty
	// explicitly; AllowedValues is nil when the param has no enum constraint.
	Nullable      bool
	AllowEmpty    bool
	AllowedValues []string // nil if not an enum
}

// FieldDef describes one field of a verb's result object.
type FieldDef struct {
	Name        string
	Type        string
	Description string

	// Nullable, AllowEmpty, AllowedValues follow the same semantics as in
	// ParamDef. Every FieldDef must declare Nullable and AllowEmpty explicitly.
	Nullable      bool
	AllowEmpty    bool
	AllowedValues []string // nil if not an enum
}

// Family state is a separate binary report, independent of own-state settling.
const familyStateText = "Complete stored family (self and live descendants at every depth, including through retained ended/missing intermediates). A live member contributes working while its raw state is not waiting or it shows displayed_state idle_screen; a retained display keeps that contribution until its exit commits. With no working contributors, including no live members, the aggregate is waiting. With [state] settle_ms, both directions settle once from the aggregate change, independently of ordinary own-state settling and depth. New/upgraded families start raw; later timing survives reopening. List filters and limits do not restrict family membership. Reporting never waits; waiting does not establish readiness, action safety or task success. Permissions remain per agent."

var familyStateField = FieldDef{Name: "family_state", Type: "string", Description: familyStateText, AllowedValues: []string{"working", "waiting"}}

// processLivenessText and confirmationsText describe the main-field evidence
// every status, get and get-many agent result carries (SR-4.1, SR-4.5).
const processLivenessText = "The recorded agent process at its recorded start identity: alive, exited or unknown. A Helper, tmux session or descendant never makes it alive, and an unreadable start identity, no recorded identity or a protected pending launch leaves it unknown or unconfirmed. Cursor reports unknown (reason unsupported): only its Helper's gateway is probed. Its evidence is confirmations.process_liveness; a live process never confirms or refreshes state."
const confirmationsText = "Exactly three records, state, process_liveness and displayed_state, each with exactly status (confirmed, not_confirmed, unknown or pending), confirmed_at (RFC3339 UTC with millisecond precision, or null: the first confirmation of this exact returned value and owner in its current stay; later same-value evidence advances only checked_at), source (agent_event, agent_log, caller_command, process, tmux, pane, transcript or store; null exactly when confirmed_at is), checked_at (the latest attempt, an unsuccessful one included, or null; reading stored facts never advances it) and reason (null when confirmed; otherwise no_evidence, unreadable, busy, stale_observation, deadline, operation_pending, pending_grace, unsupported or commit_unconfirmed). Every key is present and nulls are explicit. confirmed means the returned value has supporting evidence with no later unresolved failed attempt; it does not mean continuous truth since confirmed_at; not_confirmed records a failed latest attempt with its reason, keeping an older applicable confirmed_at or null when none exists; unknown with reason no_evidence has no applicable evidence or attempt; pending means a still-owned operation or pending-launch protection prevented the attempt and promises no retry. agent_log is the agent's own log. store confirms a durable agent-director record or intent, never provider receipt. Settling and the passage of time create no confirmation; state's record follows the settled value shown. displayed_state's record is for the display returned, a Displayed State or none (displayed_state omitted): only a successful sample of the row's own pane confirms it (source pane), a failed sample is its latest attempt, and the display shown while an entry or exit settles keeps its own record; no applicable display evidence or attempt is unknown (reason no_evidence), while a failed latest attempt without an earlier confirmation is not_confirmed with its reason and null confirmed_at/source; For Cursor and pane-only agents it is always unknown (reason unsupported). family_state has no record: its freshness is unconfirmed. Freshness never authorizes a command."

var processLivenessField = FieldDef{Name: "process_liveness", Type: "string", Description: processLivenessText, Nullable: false, AllowEmpty: false, AllowedValues: []string{"alive", "exited", "unknown"}}
var confirmationsField = FieldDef{Name: "confirmations", Type: "object", Description: confirmationsText, Nullable: false, AllowEmpty: false, AllowedValues: nil}

var failureReasonField = FieldDef{Name: "failure_reason", Type: "string?", Description: "Sanitized failure recorded by the Cursor gateway for the reported state's current interval: waiting means a failed turn, missing a failed session. Always present; null when no applicable reason is recorded. Only agent cursor records reasons; Claude Code, Codex and other agents return null regardless of their outcome. Follows state settling, survives reads, and clears when the next prompt or lifecycle transition replaces that state's evidence, including rotation or a new launch. Raw runtime message and data are never included. Not a confirmations.state.reason value or permission to replay input.", Nullable: true, AllowEmpty: false, AllowedValues: nil}

const lastTurnErroredText = "Live observation of the current Codex session's latest rollout task boundary: true for task_complete with payload.error present (its value is never read), false for a clean completion or the next task_started. Always present on get and get-many rows; null for other agents or unavailable bounded rollout evidence. Independent of state settling; input or a menu answer alone does not clear it. Not menu detection, composer readiness or permission to replay input."

var lastTurnErroredField = FieldDef{Name: "last_turn_errored", Type: "bool?", Description: lastTurnErroredText, Nullable: true, AllowEmpty: false, AllowedValues: nil}

// stateEnum is the exhaustive set of valid spawn state strings (SRD §6): the
// lifecycle states a state field reports. Inlined into AllowedValues where
// state fields appear.
var stateEnum = []string{
	"pending", "waiting", "working", "ask_user", "check_permission",
	"ended", "missing",
}

// displayedStateEnum is the set of Displayed States displayed_state reports
// beside state, never in place of it.
var displayedStateEnum = []string{"needs_intelligence", "idle_screen"}

// needsIntelligenceText describes the needs_intelligence Displayed State and
// what both Displayed States share, for all caller surfaces.
const needsIntelligenceText = "displayed_state carries a report-only Displayed State beside state, never in place of it, and is omitted while none shows. needs_intelligence means an unknown prompt inferred on the agent's screen, one that is not a permission request agent-director knows about; nothing infers it yet, so no row shows it. A permission request never shows needs_intelligence. Find open prompts through Outstanding Prompts in docs/permissions.md. [state] needs_intelligence_timeout_seconds is still accepted and range-checked (1 to 9223372036) but has no effect. since is the successful check that committed entry into the Displayed State, in RFC3339 UTC with exactly millisecond precision. Clearing retains displayed_state and its detail through settlement. Observation writes never wait and skipped samples retain the committed display. Displayed States are report-only: raw command guards and dialog holds remain authoritative; a waiting live member contributes working to family_state only while it shows idle_screen. No background observation is added."

// idleScreenText describes the idle_screen Displayed State and its
// availability on Full Rows; list carries only displayed_state.
const idleScreenText = "displayed_state idle_screen marks a working Claude or Codex row (its state stays working) whose own pane fingerprint (read-pane's default pane_sha256) stayed identical across successful samples for the row's spawn idle_screen_timeout_seconds, else [state] idle_screen_timeout_seconds (whole seconds, default/zero 1200, range 1 to 9223372036), followed by ordinary settling detected on checks: the agent may be hung or working quietly, so look before acting. Panes are sampled by eligible status, get, get-many, list and sweep/find-missing checks, never in the background. Identical samples are a hint, not proof of inactivity (healthy quiet work can qualify). The first successful sample starts the baseline, a changed fingerprint restarts it and clears the condition, and a failed or untrusted capture resets it; an earlier turn or launch supplies no evidence. check_permission and ask_user never qualify. Cursor and pane-only agents report idle_screen_availability unavailable and never this state."

// displayedStateField is displayed_state on every status, get, get-many and list row.
var displayedStateField = FieldDef{Name: "displayed_state", Type: "string?", Description: "The Displayed State the row shows beside its state, present only while one shows: idle_screen, or needs_intelligence, which nothing shows yet.", Nullable: true, AllowEmpty: false, AllowedValues: displayedStateEnum}
var displaySinceField = FieldDef{Name: "since", Type: "string?", Description: "Committed entry into the Displayed State shown (displayed_state), RFC3339 UTC with exactly millisecond precision; omitted otherwise. Retained while clearing settles.", Nullable: true, AllowEmpty: false, AllowedValues: nil}
var requestTokenField = FieldDef{Name: "request_token", Type: "string?", Description: "Only while displayed_state is needs_intelligence, which nothing shows yet; a permission request never sets it.", Nullable: true, AllowEmpty: false, AllowedValues: nil}
var toolNameField = FieldDef{Name: "tool_name", Type: "string?", Description: "Only while displayed_state is needs_intelligence, which nothing shows yet; a permission request never sets it.", Nullable: true, AllowEmpty: false, AllowedValues: nil}
var unchangedMinutesField = FieldDef{Name: "unchanged_minutes", Type: "int?", Description: "Completed minutes, rounded down, of the committed unchanged observation period; only while displayed_state is idle_screen.", Nullable: true, AllowEmpty: false, AllowedValues: nil}

// availabilityField is idle_screen_availability on every status, get and get-many
// row: a capability outcome, never a state.
var availabilityField = FieldDef{Name: "idle_screen_availability", Type: "string", Description: "Whether idle_screen can apply to the row's agent: available for Claude and Codex, unavailable for Cursor and pane-only agents. A capability outcome, never a state.", Nullable: false, AllowEmpty: false, AllowedValues: []string{"available", "unavailable"}}

// paneOnlyContract describes the full supervised-pane contract.
const paneOnlyContract = "pane_only is the fixed supervised-pane contract: a live row stays pending; all context fields are null, idle_screen_availability is unavailable and list-subagents is tracked false with an empty list. Provider reports are ignored. Plain send-keys requires allow_pending and returns an empty manual result without native proof or deduplication. pause, resume, decide, record-pane-answer and native-delivery inputs are unsupported. Inspection, kill and reconciliation remain available with the experimental flag off."

var integrationModeField = FieldDef{Name: "integration_mode", Type: "string?", Description: "Present only for pane-only agents; omitted for other agents. " + paneOnlyContract, Nullable: true, AllowEmpty: false, AllowedValues: []string{"pane_only"}}

// ReuseOptInSpelling is the reuse opt-in's one spelling in advice every
// surface shows (b.c4u): its param name, which MCP takes and the TypeScript
// client's field shares, then its CLI flag. The spawn and kill (live-row step
// 6) Descriptions name the opt-in by it, and internal/spawn.ReuseOptIn builds
// the runtime retry sentences on it, so no shared text names the opt-in in
// one surface's spelling only.
const ReuseOptInSpelling = "reuse_finished (--reuse-finished on the CLI)"

// RowAgentPointer is how text written for no particular row (a description,
// the live-row sequence) says that a spawn again names its agent (SR-4.4,
// P-66): the caller passes the row's agent, and get shows it. Advice built for
// a known row names that row's agent instead (internal/spawn.AgentSpelling).
const RowAgentPointer = "the row's agent, which get shows"

// TmuxSessionNameSpelling is the session-name param's one spelling in a
// runtime text every surface shows (b.ro3, after ReuseOptInSpelling): its
// param name, which MCP takes and the TypeScript client's field shares, then
// its CLI flag. pkg/api's list hint (listSessionNameHint) and
// internal/spawn's ErrTmuxSessionNameEmpty description build on it, so no
// such text names the param in one surface's spelling only.
const TmuxSessionNameSpelling = "tmux_session_name (--tmux-session-name on the CLI)"

// liveRowSequence is SR-18.6's bounded, paced live-row sequence in its short
// form (decision-0930b Q6): the same six steps and limits, with no rationale.
// Only kill's Description states it (it ends killDescription); sweep
// and spawn point to it with liveRowSequencePointer, so the sequence has one
// home and cannot drift. The full sequence with its rationale (steps 2 and 6)
// lives in docs/caller-contract.md and in docs/architecture.md. It
// names kill as a documented procedure, which SR-1.4 allows here; it states
// no timeout other than the pending grace default and the wait between
// sweep runs (SR-13.2 is the one source of the ceilings).
const liveRowSequence = "Live-row sequence (a pending row included): " +
	"1. kill and check the result; on an error follow its class. " +
	"2. If pending, wait until its launch start (status) plus the pending grace period (60 s unless configured); inside it, wait and check again, never escalate. " +
	"3. Run sweep, then check status; repeat about 5 s apart until ended or missing, at most three runs. " +
	"4. Still live: kill once more, wait about 5 s, run sweep once more and check. " +
	"5. Still live: escalate to a human. " +
	"6. Then resume the row if it has a session id and the caller wants the conversation back; otherwise spawn with " + ReuseOptInSpelling + " and " + RowAgentPointer + "; callers whose ids agent-director mints spawn fresh. For Claude, state delivery busy_send or typed in the Template or on the call."

// liveRowSequencePointer is SR-18.6's one-sentence pointer to the live-row
// sequence, verbatim. It ends the sweep and spawn Descriptions (after
// sweep's grace sentence), which restate no step: every surface that
// shows one Description shows kill's too, so the pointer always resolves.
// kill's Description carries liveRowSequence itself; the full sequence with
// its rationale lives in docs/caller-contract.md and in
// docs/architecture.md.
const liveRowSequencePointer = "To end a live row (pending included) and relaunch its id, follow the live-row sequence in kill's description."

// missingNotProofShort is SR-18.2's short form (decision-0930e), carried by
// the kill, resume, pause and expire Descriptions in place of the full
// sentence, since every verb Description reaches help and MCP. The full
// sentence ("`missing` is a check's judgement on available evidence, not
// proof that the agent has exited") stays in sweep's Description, and in
// status/get state, list spawns and both sweep aliases' ids result fields,
// so the short form points to sweep.
const missingNotProofShort = "`missing` is not proof of exit (see sweep)."

// unusableNamePointer is the short form of SR-1.7's unusable recorded-name
// ErrInternal trigger (SR-3.2, SR-1.4; Epic 19 build-lead decision 1),
// carried by the read-pane, send-keys and pause Descriptions in place of the
// full sentence, since every verb Description reaches help and MCP; resume's
// and spawn's Descriptions merge the same pointer into their own ErrInternal
// sentences. The full sentence, defining the three kinds and pointing to
// docs/operator-actions.md, stays in killDescription.
const unusableNamePointer = "Unusable recorded name: ErrInternal (see kill)."

// expireCleanupPointer is SR-18.7's cleanup guidance in short form (Epic 15
// build-lead decision 1, after decision-0930e's precedent), carried by the
// kill and sweep Descriptions in place of the full cleanup sentence,
// since every verb Description reaches help and MCP. The full sentence stays
// in expireDescription. Keep it at or under 80 bytes.
const expireCleanupPointer = "Agents never run expire (operator-scheduled finished-row cleanup)."

// expireDescription is expire's Description (SR-12.1, SR-18.2, SR-18.7,
// SR-18.9; Epic 15 build-lead decision 1): only what SR-18 requires there,
// plus the selection. Per-row detail (the deleted meaning, kept reasons,
// sweep_budget_seconds, what fails the run) lives in the result-field texts,
// which reach neither help nor MCP tools/list. It names the window's override
// by its bare param name (b.ro3), as make-template's param texts do, so an MCP
// caller is not told a CLI-only spelling and help does not grow.
const expireDescription = "Delete ended/missing rows older by ended_at than defaults.expire_retention_days (older_than overrides). " +
	"It reads tmux to decide: delete only if recorded agent process not seen running and tmux shows no agent session. " +
	"It never kills a session or touches transcripts. " + missingNotProofShort + " " +
	"Finished rows are removed by an operator-scheduled expire at the default retention, run as the same user in the same tmux environment as the agents; it keeps and reports rows whose session runs or cannot be checked. " +
	"Agents never run it (even with a zero window). " +
	"A run as another user, as root or against another tmux server can wrongly delete rows."

// sameEnvConsequences is SR-18.7's two consequences of the same-user,
// same-tmux-environment requirement, stated in full where kill and the reuse
// parameter are described; find-missing, whose help has no room for it, points
// to kill instead (expire states its own wrong-server sentence). One constant
// keeps the two sites identical.
const sameEnvConsequences = "So kill's success on a finished row is not verification of exit; " +
	"on the wrong tmux server, a row wrongly marked missing, kill's no-op success and a reuse together start a second agent for the same id."

// olderServeReleases names the releases whose MCP serve process predates
// b.c4u/b.7or: their spawn decoded only the dashed relay-mode and extra-env
// (0.11.0-rc.1 also the dashed reuse-finished; 0.10.x had no reuse
// parameter), and neither spawn nor list decoded tmux-session-name or
// no-pre-trust under any spelling. 0.11.0-rc.1 reports 0.11.0, so the
// version check cannot tell it from the fixed release. The older-serve
// sentences of the renamed spawn and list parameter texts name them by it.
const olderServeReleases = "0.10.x and earlier, or 0.11.0-rc.1, which counts as 0.11.0"

// olderServeRenamed is the older-serve sentence of a spawn parameter whose
// MCP name lost its dashes (b.c4u); it ends that parameter's text.
func olderServeRenamed(dashed, name string) string {
	return "Over MCP, a serve process from before the rename (" + olderServeReleases + ") knows this parameter only as " + dashed + " and silently ignores " + name
}

// olderServeUndecoded is the older-serve sentence of a parameter the MCP
// serve process did not decode before b.7or; it ends that parameter's text.
// Like olderServeRenamed it carries no closing period, so a site can append
// the consequence of the ignored parameter.
const olderServeUndecoded = "Over MCP, a serve process from before the fix (" + olderServeReleases + ") silently ignores this parameter under either spelling"

// reuseFinishedDescription is spawn's reuse_finished parameter text
// (SR-18.10, SR-10.7, SR-18.7, SR-18.16). Parameter texts reach MCP
// tools/list, surface.json and the generated references, never help. The Go
// (SpawnParams.ReuseFinished), CLI (--reuse-finished) and TypeScript
// (reuse_finished) texts are short forms of it. Its older-serve sentence
// (b.c4u) covers the serve processes from before the param's rename to
// reuse_finished, which the version check cannot always tell apart.
const reuseFinishedDescription = "Opt in to reusing an explicit instance_id whose row is finished (ended or missing): the id starts again on that row. " +
	"A live row (pending included) still collides with ErrInstanceIdCollision, as does a row that changed or was removed after this spawn examined it; nothing is changed then. " +
	"No effect without an explicit instance_id (a minted id cannot collide). " +
	"Applies to this call only; no template or config setting carries it. The default (off) is unchanged: any existing row with the id collides. " +
	"With no dropped arguments, a successful spawn does not say whether it created a fresh row or reset a finished one. Nonempty dropped_args identifies reuse that switches a finished row's agent; the CLI prints a notice when arguments are dropped. " +
	"The spawn names its agent (agent, or the template's) and the reused row takes it: to reuse a row for the agent it ran, pass the row's agent, which get shows. " +
	"Only an agent switch starts a new life; same-agent reuse keeps session history and subagent records but starts a fresh conversation. A switch back also starts with no memory of its earlier lives: resume, get and get-many never use or show an earlier life's history. Session selection uses the row named by instance_id or resume_from. Resume continues only the latest session; older sessions remain listed for inspection only. " +
	"AD-agent children keep their parent_id; the append-only trail retains earlier lives. Cursor and pane-only agents have no subagent tracking (tracked=false, empty records). " +
	"After the reset, a failed launch conditionally restores the prior row, agent, life and history only while the reset row is unchanged; a create timeout or lost reply never restores. Requests deleted and subagents closed by the reset are not revived. " +
	"Retrying a failed plain spawn after insertion: after a held-name refusal (duplicate session) the row is already ended unless the error says otherwise, so the retry's lookup decides it at once; after any other failed launch the row stays pending and an opted-in retry collides until a recovery check (a state read or sweep) marks it missing, past the pending grace period (60 s by default) or sooner when a Cursor row's exact recorded gateway is gone. Preflight refusals write no row (docs/caller-contract.md#launch-size-and-representation). " +
	"Feature detection: read the version of the binary that serves the caller: on the CLI the version verb; over MCP the version tool, which reports the running serve process's version until that process restarts; in the TypeScript client binaryVersion (from Client.create() or resolveSystemBinary()), never version(), which is the npm package's version. " +
	"A release candidate X.Y.Z-rc.N counts as X.Y.Z. A build without a release stamp reports 0.0.0-dev (a make build) or dev (a plain go build); a caller cannot compare it and relies on the older-binary behaviour: " +
	"an older binary returns ErrInvalidFlags on the CLI and in the TypeScript client, and over MCP silently ignores the parameter, so a finished row gives ErrInstanceIdCollision. " +
	"Over MCP, a serve process from before the rename (" + olderServeReleases + " and knows this parameter only as reuse-finished) silently ignores reuse_finished, so a finished row gives ErrInstanceIdCollision. " +
	"Use it as the same user and in the same tmux environment as the agents. " + sameEnvConsequences

// killDescription is kill's Description (SR-6.1, SR-1.7, SR-18.1, SR-18.2,
// SR-18.7, SR-18.9; decision-0930b Q4), ending with the live-row sequence.
const killDescription = "End current live launch's agent (pending included): " +
	"pane and labelled session by tmux id on row's recorded socket; succeeds only once the agent process and every other process found in the session's panes are gone; otherwise it returns ErrTmuxKillFailed. kill_sent says whether a kill was sent. " +
	"No launch session: agent gone/unrecorded succeeds, nothing sent; in another session's pane, end it and recheck. " +
	"On a finished row (ended or missing) kill is a no-op success with kill_sent false and no tmux call. " + missingNotProofShort + " " +
	"kill never changes the row's state: a state read or sweep marks it once its agent process is gone. kill signals no process directly; agent-started processes may outlive success. " +
	"Before pending session creation: kill_sent false, launch not stopped. Never end an earlier launch's session. " +
	"Success is judged per call: after ErrTmuxKillFailed names a non-agent process outliving the kill, a retried kill checks only the agent process and its success means only that the agent is gone; the named process needs a human (see docs/operator-actions.md). If the row finishes while kill waits and the agent outlives the wait, kill returns ErrTmuxKillFailed; a retried kill is a finished-row no-op. " +
	"Errors (for kill, GONE is success): ErrTmuxKillFailed (UNAVAILABLE): agent/other session pane process outlived kill exit wait; or process cannot be checked with labelled session remaining; or no launch session/pane found while agent runs; retry later. ErrTmuxUnresponsive (UNAVAILABLE): no usable tmux reply before/after kill sent; retry later with backoff. ErrTmuxSessionConflict (CONFLICT, permanent until a human looks): session is not this launch's, or tmux has conflicting labels; no kill was sent (see docs/operator-actions.md). ErrTmuxNotAvailable (ENVIRONMENT): tmux cannot run, socket inaccessible to this user, or wrong tmux server; operator must fix. A repeated kill right after the last session on its tmux server ends can get ErrTmuxUnresponsive or ErrTmuxNotAvailable while the server exits; wait and check again. None of these errors means that the agent is dead. " +
	"Run kill as the agents' user in their tmux environment. " + sameEnvConsequences + " " + expireCleanupPointer + " " +
	"A live row whose recorded tmux session name cannot be used (empty, or containing a control character or a character tmux stores differently) gets ErrInternal with no tmux call; removing the row is a human's decision (see docs/operator-actions.md). " +
	liveRowSequence

// settledStateText is the settle-time text (b.3ie, [state] settle_ms) that
// ends the state result texts of status and get: the
// setting's range, settled state and retained status/get/get-many detail, independent
// family settling, live fields and raw command guards. List has no detail.
// It also covers host-wide reach, unmarked delay and the short-turn limit.
// No verb Description carries it: those reach help, whose size has a
// hard cap (cmd/agent-director/help_size_test.go); list's state param text
// carries the filter's part, for MCP tools/list.
const settledStateText = "With [state] settle_ms set in config.toml (whole milliseconds from 0 to 60000, 0 or unset is off; a value outside that range is refused, never capped), state is the settled state: a hook-written state or readiness move shows only once it has held that long, and the last settled state shows meanwhile, so a change that reverts sooner never shows; ended, missing and other command-written states (spawn, resume, sweep/find-missing) show at once. Nothing marks a state as late, and the setting covers every caller on the host. A turn shorter than settle_ms never shows (a waiting agent that replies sooner reads waiting throughout), so keep it at 1000 to 2000. While an exit from a Displayed State settles, status, get, get-many and list retain its displayed_state, and status, get and get-many its committed since and state-specific detail; list has no detail. family_state settles independently. Fields such as state_changed_at and permission_requests follow the live state. Commands (send-keys, decide, pause, resume, kill, sweep/find-missing, expire, spawn) keep raw-state guards: a refusal can name a state status does not show yet."

const readinessUnavailableText = "A current raw-pending Codex Start cannot be watched. executable_unavailable means no Codex program resolved. resume_goal means a resume has a paused, blocked or usage-limited goal, or its intended provider context or documented app-server goal query could not establish otherwise. No running tmux server or absent launch socket alone does not exclude readiness. Legacy version_unqualified records remain readable; new Starts have no readiness version pin. Open string. Omitted without a current Start record reason, including watched/no-record Starts, other agents and rows that have left raw pending even during settling. A caller unable to read panes stops waiting for waiting and hands the row to a person or an LLM. The field authorizes nothing. See docs/caller-contract.md#pending-rows-and-startup-screens."

// codexReadinessText describes the readiness exception for watched Codex Starts.
const codexReadinessText = "Watched Codex Starts (spawn/reuse without a Startup Prompt, including Claude-to-Codex reuse, or resume) can reach waiting on readiness evidence at an eligible status/get/get-many/list/sweep before First Input and SessionStart. This supplies no session id, transcript or startup provenance; real hooks supply them. See docs/caller-contract.md#pending-rows-and-startup-screens."

// launchStartLiveSentence describes launch_started_at on status, get and
// get-many (b.3ie): the field follows the row's live state, so
// with a settle time a row whose agent has reported in can read pending
// without it.
const launchStartLiveSentence = "It follows the row's live state: with [state] settle_ms set, a row that left raw pending can still read pending without it for up to settle_ms."

// stateChangedAtText is the state_changed_at text of get's result and list's
// spawns text (b.k6i): the raw state's last change, which neither soft
// refreshes nor settling move, unlike last_seen_at and state.
const stateChangedAtText = "When the row's raw state last changed: RFC3339 UTC with millisecond precision, on every row, pending included. A hook, readiness move or command that changes the raw state moves it; a write of the same state and a hook that only refreshes last_seen_at leave it, so compare it, not last_seen_at, with your own time to learn whether the state changed since. It is the raw time: with [state] settle_ms set, state may still show the earlier settled value. It is not since, the entry into a Displayed State. 1970-01-01T00:00:00Z means the raw state has not changed since agent-director began recording it. A Cursor row that get, get-many or list finds lost reads missing at once; state_changed_at moves when that mark is stored, which can be after the read that first shows missing."

// permissionRequestsDescription is the text of the permission_requests field
// of get's result and of each get-many row (b.146 rule 15).
const permissionRequestsDescription = "Open permission requests: those that still await an answer (not acked by their relay hook and not answered at the pane, decided or not; a request with no recorded settle instant while undecided). Always a non-null array ([] when empty). Populated only when the row's live state is check_permission; empty array for all other states (a row can read waiting, working or ask_user while a request is still open: follow a tracked request with get-permission). Requests are never delayed by [state] settle_ms, so with it set ordinary raw-state settling can also show any state (even ended or missing) with open requests listed, or check_permission with [], for up to settle_ms; displayed_state settles on checks instead, with no such bound. Each element: request_id (int) — autoincrement row id; request_token (string) — UUIDv4 request token, pass to decide verb to target this row; tool_name (string) — the supplied tool name or Cursor action title/plan name; tool_input (string) — raw JSON string of the tool's input, NOT a nested object (consumers parse it themselves). Cursor preserves the received permission/plan params envelope byte for byte, including options and absent/null fields, without adding internal context; requested_at (RFC3339 timestamp) — when the request was recorded; decision and decision_reason (string?) — the recorded verdict, not the outcome; and the delivery facts as get-permission returns them: delivery (delivered, not_confirmed or fallen_back), confirm_by (timestamp), hook_alive (bool?), hook_gone_at (timestamp?), attempted_decision (string?), attempted_at (timestamp?), tool_use_id (string?), pane_answer (none or intent on an open request), pane_as (string?), proven_gone_at (timestamp?), proven_gone_how (string?) and unproven_since (timestamp?). get, get-many and list never wait for the store's write lock."

const contextDescription = "Experimental context estimate: agent internals and this output shape have no stable-format guarantee. Always an object with used_tokens (integer?), window_tokens (integer?), fraction (number?; used_tokens divided by window_tokens), source (string?) and as_of (RFC3339 UTC timestamp with millisecond precision?). Unknown retains all five keys with null values. Readings estimate last-response occupancy, never cumulative billing. Claude 2.1.280 first-party pairs automatically composed capacity callbacks with on-demand transcript usage for the same resolved model, response and current live writer, without provider, endpoint or window overrides. Codex 0.159.2 OpenAI requires admitted fresh-startup provenance and a current live writer; existing, resumed or unproven sessions return unknown. Its sequential rollouts pair last_token_usage.total_tokens with the same session's reported usable model_context_window; source codex_jsonl_last_token_usage. as_of is the source measurement time, never read time. Claude and Codex usage is read on demand without a usage cache or wall-clock age cutoff; stored capacity metadata is not cached usage. Missing, malformed, incomplete, unsupported or unresolvable evidence yields unknown; compaction requires later valid usage. Both Cursor versions have successful native interactive captures. Managed ACP lacks the ordinary usage-bearing afterAgentResponse/stop path, exposes only stopReason in prompt results and exposes no manual /summarize command. Both versions have a native shared-resource preCompact executor path; automatic managed delivery remains unqualified. Cursor context is unknown in this build; numeric support is deferred until upstream ACP supplies usage. Pane-only agents always return unknown with all five context fields null."

// subagentsDescription is the text of list-subagents' subagents field: the
// record's fields, the value sets of its enumerated fields, and the order.
// Like the other result texts it reaches surface.json and MCP tools/list, never
// help.
const subagentsDescription = "Every subagent record of the row's current life, across every launch of it. Empty array when it has none (never null). Ordered by first_started_at ascending (records with a null first_started_at last), then subagent_id. Each element has all of these keys, a field with no known value null: " +
	"subagent_id (string) — the subagent's id, unique among the records shown for its row; instance_id (string) — the row's id; session_id (string?) — the session of the event that created the record, never changed after; subagent_type (string?) — its type; " +
	"description (string?) — the short description the launching call gave it, never the prompt text; model (string?) — the model it runs; " +
	"parent_type (string?) — what launched it: agent (the row's own agent, so parent_id is the row's instance_id) or subagent (another subagent, so parent_id is that subagent's subagent_id); parent_id (string?) — as parent_type says; " +
	"tool_use_id (string?) — the id of the tool call that launched it; run_mode (string?) — background or foreground; " +
	"first_started_at (timestamp?) — when it first started; started_at (timestamp?) — when its latest run started; stopped_at (timestamp?) — when it last stopped, null if it never has (kept when it runs again); lost_at (timestamp?) — when it was judged lost, null unless it was; " +
	"state (string) — running (started, neither stopped nor judged lost), stopped (its agent reported it finished) or lost (judged gone without a stop report); " +
	"close_reason (string?) — why it is no longer running, null exactly while state is running: stop_event (its agent reported it finished), absent_from_snapshot (a snapshot of the agent's running background tasks did not list it) or agent_gone (its agent ended, went missing or began a new launch). " +
	"Each timestamp is RFC3339 UTC with millisecond precision (trailing zeros dropped, no fraction on a whole second). " +
	"context (object) — " + contextDescription + " A visible Claude child can qualify with its own capacity metadata and transcript path for the same response; otherwise child context is unknown. Parent usage or capacity is never substituted."

// deliveryFactFields are a permission request's delivery facts besides
// delivery itself (b.146 rule 15), as decide and get-permission return them
// and as every element of get's and get-many's permission_requests carries them.
// Each verb puts its own delivery field, whose values differ, before them.
var deliveryFactFields = []FieldDef{
	{Name: "confirm_by", Type: "timestamp", Description: "RFC3339 time by which not_confirmed ends: the relay hook's kill instant plus 2 s, by when its hook has acked (delivered) or is gone (fallen_back). With no recorded settle instant: requested_at plus the relay window plus 2 s. Cursor uses a finite persisted per-request settlement independent of gateway lifetime; relay-off requests settle immediately.", Nullable: false, AllowEmpty: false, AllowedValues: nil},
	{Name: "hook_alive", Type: "bool?", Description: "Whether the request's relay hook process runs, checked in the reader's pid namespace by its pid and start time: true; false (no such process, another start time, or a zombie); null when it cannot be checked (another or unreadable pid namespace, unreadable /proc, or no recorded hook identity). Cursor gateway-local controllers have no hook identity: null, never the gateway PID.", Nullable: true, AllowEmpty: false, AllowedValues: nil},
	{Name: "hook_gone_at", Type: "timestamp?", Description: "When a reader first found the request fallen back; null until then. A reading verb (get, get-many, list, get-permission) records it only if the store's write lock is free at that moment, never waiting.", Nullable: true, AllowEmpty: false, AllowedValues: nil},
	{Name: "attempted_decision", Type: "string?", Description: "The verdict a decide refused as fallen back (ErrRelayFallenBack) tried to record, the latest one; null when none. Stored and shown, never acted on.", Nullable: true, AllowEmpty: false, AllowedValues: []string{"allow", "deny"}},
	{Name: "attempted_at", Type: "timestamp?", Description: "When that refused decide ran; null when none.", Nullable: true, AllowEmpty: false, AllowedValues: nil},
	{Name: "tool_use_id", Type: "string?", Description: "The hook's tool_use_id or Cursor's supplied toolCallId; null when none was given.", Nullable: true, AllowEmpty: false, AllowedValues: nil},
	{Name: "pane_answer", Type: "string", Description: "How the request was answered at the pane. none: no pane answer recorded through agent-director (something outside it, such as a person at tmux, may still have answered it). intent: a pane answer through send-keys was started and whether its key was typed is unknown. sent: its key was sent or the Cursor gateway recorded its native choice (decision_reason pane); this does not establish ACP delivery, agent receipt or execution. outside: a caller recorded it answered outside agent-director (record-pane-answer, decision_reason pane_outside). tool_ran: validated correlated Cursor execution output established its tool ran (in practice never on a Claude or Codex row, whose requests carry no tool_use_id). That close preserves any earlier verdict and non-null reason, inferring allow only when undecided and filling a missing reason with tool_ran. These facts grant no response authority. A request with sent, outside or tool_ran is closed and stays delivery fallen_back.", Nullable: false, AllowEmpty: false, AllowedValues: []string{"none", "intent", "sent", "outside", "tool_ran"}},
	{Name: "pane_as", Type: "string?", Description: "The verdict a pane answer claims: allow, deny, or unknown (an outside record that did not see the answer); null when none was recorded. Public send-keys and outside records store a claim without screen verification or proof. Before answering ACP, Cursor additionally requires a sent claim to match the actual selected option verdict; an outside record never authorizes an ACP answer.", Nullable: true, AllowEmpty: false, AllowedValues: []string{"allow", "deny", "unknown"}},
	{Name: "proven_gone_at", Type: "timestamp?", Description: "When the agent proved the request's permission dialog gone; null until then. agent-director's own records (delivered, a pane answer, record-pane-answer) are not proof. While it is null, plain send-keys to the live spawn without expect_pane_sha256, and waiting uncovered pause, are refused (ErrDialogMaybeOpen), unless it is a Cursor request of an earlier launch of the row.", Nullable: true, AllowEmpty: false, AllowedValues: nil},
	{Name: "proven_gone_how", Type: "string?", Description: "How it was proven gone. tool_ran: validated correlated Cursor invocation output proved that exact request's dialog is gone; a captured failed MCP invocation proves closure only, not execution or success (in practice never on a Claude or Codex row, whose requests carry no tool_use_id). tool_batch_end: a qualified main Claude PostToolBatch proved matching main-agent requests of its launch and life gone, including denied calls; requires exact parsed tool input, a gone relay hook, the entry request-id ceiling and admission strictly before the hook start in milliseconds. turn_end: the turn of the agent that asked ended after it was written; the main agent's Stop, StopFailure or idle-prompt Notification, a Codex main agent's Interrupt (Esc), or a verified Cursor main Stop/Interrupt proves only a durably main-turn-eligible request recorded before the hook began; a Claude subagent's SubagentStop proves only that subagent's requests recorded before that hook began. Legacy non-Cursor main requests retain eligibility; Cursor unknown-origin and child requests are ineligible even without a child id. Decisions, delivery acknowledgements and pane-answer claims do not grant eligibility. Every Cursor request of a prompt turn not otherwise proven or closed is instead proven turn_end by its gateway when that turn completes; one with a pending execution proof keeps it. agent_gone: its non-Cursor spawn was marked missing, ended or resumed. Null until proven.", Nullable: true, AllowEmpty: false, AllowedValues: []string{"tool_ran", "tool_batch_end", "turn_end", "agent_gone"}},
	{Name: "unproven_since", Type: "timestamp?", Description: "For a request not proven gone that no longer awaits an answer in agent-director's records: when its record stopped awaiting one (its relay hook's ack, its pane answer's or record-pane-answer's write, or the close of its spawn's requests; a request with no recorded settle instant: its recorded verdict). Null while it still awaits an answer, and once proven gone.", Nullable: true, AllowEmpty: false, AllowedValues: nil},
}

// paneHashDescription is the expect_pane_sha256 text send-keys and
// record-pane-answer share (b.146 rules 7, 8 and 13); each verb says first
// whether it requires it.
const paneHashDescription = "The pane_sha256 read-pane returned for the pane the caller looked at (64 hex digits). Before acting, the agent's pane is captured with the same n_lines, ANSI stripped as read-pane gives it by default, and its SHA-256 compared byte for byte; a difference is ErrPaneChanged, nothing done, and the error does not carry the new hash: read the pane again. It means a person or LLM judged this exact screen: never pass it from an automatic flow."

// paneLinesParam is the n_lines param send-keys and record-pane-answer share:
// the lines expect_pane_sha256 is over.
var paneLinesParam = ParamDef{
	Name:          "n_lines",
	Type:          "int",
	Description:   "The n_lines of the read-pane expect_pane_sha256 came from. Defaults to 25 when 0/omitted.",
	Required:      false,
	Nullable:      false,
	AllowEmpty:    false,
	AllowedValues: nil,
}

// sendKeysLinesParam is send-keys' paneLinesParam, which a Covered Agent's
// send refuses.
var sendKeysLinesParam = func() ParamDef {
	p := paneLinesParam
	p.Description += coveredRawKey
	return p
}()

// sweepResultFields is shared by the canonical verb and its retained alias.
var sweepResultFields = []FieldDef{
	{Name: "checks", Type: "[]SweepCheck", Description: "Sorted by instance_id, once per agent whose raw state was live at selection. Rows already ended/missing are omitted; agents remain if they later finish, change, disappear or are unattempted. Never null; [] when empty. Each entry carries instance_id (string), state (string, the lifecycle value as on status), displayed_state (optional string, omitted when absent), family_state (working or waiting, stored and freshness unconfirmed), idle_screen_availability (available or unavailable), process_liveness (alive, exited or unknown), confirmations (exactly the state, process_liveness and displayed_state records), completion (complete or incomplete) and reason (null for complete; otherwise deadline, busy, unreadable, stale_observation, no_evidence, commit_unconfirmed, unsupported or unattempted). Complete means every eligible adapter was attempted or inapplicable, not that fields were confirmed; an attempted failure can be complete. Interrupted and unattempted rows retain stored applicable evidence with no new evidence timestamps. No input, answer, restart or retry is authorized. A confirmed qualified Claude turn-end recovery may notify its covered wake once when Held work has no Awaiting, dialog, force or pause hold; only the owned callback delivers. An initial selection error fails the call; per-agent failures do not suppress others. Transport termination does not promise a returned partial result or prove rollback. " + processLivenessText + " " + confirmationsText, Nullable: false, AllowEmpty: true, AllowedValues: nil},
	{Name: "count", Type: "int", Description: "Number of rows this sweep marked `missing` (the length of ids). Codex rows moved to `ended` and other repairs do not increment this count. Zero means no rows were marked missing.", Nullable: false, AllowEmpty: true, AllowedValues: nil},
	{Name: "ids", Type: "[]string", Description: "Sorted IDs of rows this sweep marked `missing`, on process or tmux evidence: rows whose agent process (the SessionStart one or the recorded pane's) is dead, and rows whose process could not be checked and tmux found no session or pane of their current launch; a pending row only past the pending grace period, and never while the spawn, reuse or resume that began its launch still runs, except a Cursor row whose exact recorded gateway is gone, which neither protects. A row whose guarded write found it changed or gone, or failed, is in neither list, and so is a Codex row the sweep moved to `ended` (its agent process gone and an end report held) and a pending row the sweep notes unreported (its agent alive) or finds already noted so. `missing` is a check's judgement on available evidence, not proof that the agent has exited. Never null; [] when none.", Nullable: false, AllowEmpty: true, AllowedValues: nil},
	{Name: "unverified", Type: "int", Description: "Number of live rows this sweep left unverified (the length of unverified_ids).", Nullable: false, AllowEmpty: true, AllowedValues: nil},
	{Name: "unverified_ids", Type: "[]string", Description: "Sorted IDs of live rows this sweep left unverified with a liveness note, whether it wrote the note or found it already current: rows whose agent process could not be checked and which tmux did not mark, for example because their own session is present, tmux could not tell or was unavailable, or tmux was not called, or their recorded tmux session name cannot be used (empty, a control character, or a character tmux stores differently: no tmux call, and a liveness note of its own; removing such a row is a human's decision, see docs/operator-actions.md). Never a pending row inside the pending grace period or while its launch runs. A row whose guarded write found it changed or gone, or failed, a row whose note was cleared, and a pending row noted unreported (its agent alive, no hook reported since its launch; find it by liveness_note in get or get-many) are in neither list. Never null; [] when none.", Nullable: false, AllowEmpty: true, AllowedValues: nil},
	{Name: "unowned_sessions", Type: "[]UnownedSession", Description: "Read-only report of sessions with a valid label for this store whose instance id matches no row of any status. Always present and non-null; [] when none. See docs/caller-contract.md#sweep-results.", Nullable: false, AllowEmpty: true, AllowedValues: nil},
}

// included is the parenthesis a busy-send option's text gives the value that
// still names or sets it, though it equals the out-of-box behaviour (false
// for a Boolean, wait_turn for send_mode); "" for an option with no such
// value.
func included(value string) string {
	if value == "" {
		return ""
	}
	return " (" + value + " included)"
}

// coveredOnlySend is how every busy-send option of send-keys says it applies
// only to Covered Agents and names the refusal for other agents (SR-8.1);
// value is the option's out-of-box value, if any (included).
func coveredOnlySend(value string) string {
	return "Covered Agents only: naming it" + included(value) + " for any other agent is refused with ErrCantSend, reason agent_not_covered; nothing is sent."
}

// coveredOnlyLaunch is the same for the Agent Defaults and
// confirm_from_transcripts of spawn (reuse included) and resume.
func coveredOnlyLaunch(value string) string {
	return "Covered Agents only: setting it" + included(value) + " for a Launch of any other agent is refused with ErrCantSend, reason agent_not_covered, before anything is written. A send_mode the agent is not offered: reason steer_unsupported."
}

// coveredOnlyTemplate is the same for make-template, whose agent-less
// template defers the decision to the spawn that uses it unless delivery is typed.
func coveredOnlyTemplate(value string) string {
	return "Covered Agents only: for a template whose agent busy send does not cover, setting it" + included(value) +
		" is refused with ErrCantSend, reason agent_not_covered (a send_mode that agent is not offered: steer_unsupported), and nothing is written; a template with no agent stores it for spawn to decide, unless delivery is typed, which refuses it with ErrCantSend, reason agent_not_covered."
}

// agentDefaultParams are the Agent Defaults and confirm_from_transcripts
// that spawn, resume and make-template take, each described with how it
// relates to other values (before) and when it applies (covered, given the
// param's out-of-box value) (SR-1.4, SR-4.5).
func agentDefaultParams(before string, covered func(value string) string) []ParamDef {
	return []ParamDef{
		{Name: "send_mode", Type: "string", Description: "Agent Default Send Mode: wait_turn or steer_turn. " + before + covered("wait_turn"), Nullable: false, AllowEmpty: false, AllowedValues: []string{"wait_turn", "steer_turn"}},
		{Name: "confirmed_delivery", Type: "bool", Description: "Agent Default Confirmed Delivery. " + before + covered("false"), Nullable: false, AllowEmpty: false},
		{Name: "confirm_from_transcripts", Type: "bool", Description: "Experimental: whether a force may be confirmed from transcripts. Relies on agent internals with no published contract; may change without notice. Changes to this setting or its reports are not breaking changes. " + before + covered("false"), Nullable: false, AllowEmpty: false},
	}
}

// forceResultText describes a force_result object (SR-4.1).
const forceResultText = "force_id (AD-made UUID), outcome (handed_over, pending, refused or failed), reason, started_at, ended_at (null while pending), carried_pairs (each caller_uuid and request_id; [] when none) and carried_results (the Results of those still retained, in that order; [] when none)."

// forceRunningText is what a read of a stored force may show besides a call's
// four outcomes (MI decision 10).
const forceRunningText = "A read may also show outcome running, with reason \"\" and ended_at null, while the attempt's call has not returned; a force call's own force_result never does."

// forceOutcomesText lists a force's outcomes and reasons (SR-4.2, SR-4.3).
const forceOutcomesText = "Every outcome is a success. refused: no_held_messages, handover_in_progress, earlier_message, input_unresolved, agent_starting, launch_ended, route_unavailable, not_submitted or not_issued (no prompt issued by the call's end), or agent_not_covered. handed_over: admitted. pending: awaiting_admission, ended later by that admission, a definitive negative or Launch End. failed: admission_unknown or launch_ended. Carried Messages not issued by the call's end return to Held for ordinary delivery."

// deliveryResultText describes a Message's Result (SR-5.1, SR-5.3): a
// Lookup's result and a Covered Agent's send-keys result.
const deliveryResultText = "class (held, queued, delivered_confirmed, sent_unconfirmed or not_started), final, reason, resend_safe and retry_with (true/new_id only for not_started), wait (null when final; else reason, since and optional earlier pair), forced, instance_id, launch_token (null until bound), session_id (omitted until bound), evidence_kind (null without receipt), record_id and record_sha256 (omitted without receipt) and outcome (submitted, not_started, submission_unconfirmed or partial_input_unconfirmed). Never Message text or raw evidence."

// coveredRow begins each busy-send read field get, get-many and status show only
// for a covered row (SR-5.6).
const coveredRow = "Covered Agents only (omitted otherwise): "

// agentDefaultsField is a covered row's published Agent Defaults on get,
// get-many and status.
var agentDefaultsField = FieldDef{Name: "agent_defaults", Type: "object?", Description: coveredRow + "the published Agent Defaults a Message takes when its send names none, send_mode and confirmed_delivery, and the experimental confirm_from_transcripts.", Nullable: true, AllowEmpty: false}

// deliveryField is a covered row's inbox facts on get, get-many and status.
var deliveryField = FieldDef{Name: "delivery", Type: "object?", Description: coveredRow + "inbox facts read from durable records, delivering nothing: held_count and held_bytes (Messages Held now and their bytes), first_wait (the first Held Message's reason, since and optional earlier pair; null with none Held), handover_count (non-Final hand-overs: each hand-over of one or more Messages with a member whose Result is not Final counts once), startup_wait (null for Claude Code), force (the running or pending force, else the latest that began a hand-over, as a force_result, outcome running while its call has not returned; null with neither) and awaiting_turn_start (this Launch's hand-overs with no evidence yet that the agent took them).", Nullable: true, AllowEmpty: false}

// deliveryCapabilitiesField is a covered row's offered limits on get and
// get-many.
var deliveryCapabilitiesField = FieldDef{Name: "delivery_capabilities", Type: "object?", Description: coveredRow + "modes, each send_mode offered with message_bytes (the most UTF-8 bytes of one Message's own text), prompt_bytes (of a complete prompt with AD's separators and the route's wrapper; a Message at message_bytes always fits alone) and text_kind (utf8_tab_lf: UTF-8 with no C0 control characters other than TAB and LF); held_count and held_bytes, the most Held Messages and bytes, counting custody that can return to Held; force (null if none): admission (prompt_sighting), limits (duplicate_text, unrecoverable_escaping, user_hook_after_sighting) and states, per agent state when forced (idle, tool_running, between_tools, permission_dialog, plan_dialog, compacting, not_started, ended), the measured outcome (handed_over, pending first, or refused) and its force reason; measured behaviour, no time promised: a call returns pending if admission has not arrived by its return, and a later sighting can settle it to handed_over; and confirm_from_transcripts_capability (can_confirm, not_needed or cannot_confirm; not_needed on Claude Code) with confirm_from_transcripts_reason (hook_sighting_first).", Nullable: true, AllowEmpty: false}

// coveredRawKey is how send-keys' raw-key parameters say a Covered Agent's
// send takes none of them (SR-1.5).
const coveredRawKey = " A Covered Agent's send refuses it, even at its zero value, with ErrInvalidFlags."

// lookupField is get-force's and get-delivery's lookup answer (SR-4.1,
// SR-5.4): never an error, and never permission to resend.
var lookupField = FieldDef{Name: "lookup", Type: "string", Description: "found, unknown (nothing stored) or retention_expired. unknown and retention_expired are not permission to resend; a store failure is an error, never unknown.", Nullable: false, AllowEmpty: false, AllowedValues: []string{"found", "unknown", "retention_expired"}}

// Verbs is the canonical, ordered list of verbs implemented by this binary.
// Epic 2+ workers append entries here as they implement new verbs.
var Verbs = []VerbDef{
	{
		Name:        "help",
		Description: "JSON verbs: SessionStart/SessionEnd reason=compact hooks. --help, -h.",
		Callable:    false,
		HandleFree:  false,
		Params:      []ParamDef{},
		ResultFields: []FieldDef{
			{
				Name:          "verbs",
				Type:          "[]VerbSummary",
				Description:   "Array of {name, description} for every verb in the manifest.",
				Nullable:      false,
				AllowEmpty:    true,
				AllowedValues: nil,
			},
		},
		// Empty (not nil) so JSON marshalling renders [] consistently and
		// SRD §12.4 "help has no error conditions" is reflected in shape.
		ErrorNames: []string{},
	},
	{
		Name:        "spawn",
		Description: "Launch tmux; Claude needs delivery busy_send/typed via call/Template. Returns instance_id and pre_trust (ok, skipped or failed). Starts pending; waiting follows report-in or watched Codex spawn/reuse readiness without a Startup Prompt. Readiness supplies no session/transcript/provenance; see docs/caller-contract.md#pending-rows-and-startup-screens. Create timeout: ErrTmuxUnresponsive (UNAVAILABLE, transient): session may have been created; row stays pending; do not retry until get shows the row ended or missing, since a retry without an explicit id would start a second agent; then retry an explicit id with the reuse opt-in and " + RowAgentPointer + ". This store's explicit-id session with no row (left over from an earlier life): ErrTmuxSessionConflict; nothing is written. Name held: spawn ends its new row at once (unless error says otherwise); ErrTmuxSessionConflict names the holder's tmux id and label match to this id; ErrTmuxSessionCreate (LAUNCH FAILURE) if holder vanished first, ErrTmuxNotAvailable (ENVIRONMENT) or ErrTmuxUnresponsive if tmux fails. ErrTmuxSessionConflict is CONFLICT (permanent until a human looks): another row's/store's session is another agent; never end it; a leftover of an earlier life or a session with no valid instance id is a human's to end (see docs/operator-actions.md); then, if refused for a held name, spawn the id again with " + ReuseOptInSpelling + " and the row's agent. Size/NUL: ErrInvalidFlags; no writes. ErrInternal, nothing changed: collision pre-check cannot read the store (id use unknown), reuse's archive of the previous session or change failed (busy store included), or unusable recorded name on reuse (see kill). " + liveRowSequencePointer,
		Callable:    true,
		HandleFree:  false,
		Params: append([]ParamDef{
			{Name: "delivery", Type: "string", Description: "Claude requires delivery busy_send or typed on the call or in the Template, else ErrDeliveryMissing before writes/launch. A call value overrides the Template for this launch only; omission inherits it. Other agents refuse delivery from either source with ErrDeliveryUnsupported; remove it from the call and, if set there, name a Template without delivery, remove its delivery, or launch without the Template. Invalid call values are ErrInvalidFlags; Template load errors still come first for a valid call value.", Required: false, Nullable: false, AllowEmpty: false, AllowedValues: []string{"busy_send", "typed"}},
			{
				Name:          "cwd",
				Type:          "string",
				Description:   "Absolute (or ~/-prefixed) path the Spawn's agent starts in. Required.",
				Required:      true,
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: nil,
			},
			{
				Name:          "template",
				Type:          "string",
				Description:   "Optional named template under ~/.config/agent-director/templates/. Per-call scalars replace defaults, maps merge and permission arrays concatenate. Supplied agent_args replace the list but keep the same pane-only agent's Template settings listed in docs/experimental.md.",
				Required:      false,
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: nil,
			},
			{
				Name:          "agent",
				Type:          "string",
				Description:   "The agent to launch: claude (Claude Code), codex (Codex) or cursor (Cursor fresh Linux ACP), case-sensitive; empty or absent means not given. A per-call agent overrides the template's; with neither, ErrAgentMissing; an unrecognized value, ErrAgentInvalid. Experimental agents require an install opt-in. Inheriting non-empty agent_args from another agent's template gives ErrAgentArgsMismatch. Supplied agent_args replace the list, even an explicit empty Go/MCP array. CLI/TypeScript empty arrays are omitted. When the pane-only agent matches, the Template keeps its settings listed in docs/experimental.md. A codex, cursor or pane-only spawn with any allow, deny or ask entry, from the call or the template, is refused with ErrPermissionsUnsupported. The row records the agent for life; get, get-many and list show it.",
				Required:      false,
				Nullable:      false,
				AllowEmpty:    true,
				AllowedValues: []string{"claude", "codex", "cursor", ""},
			},
			{
				Name:          "instance_id",
				Type:          "string",
				Description:   "Optional explicit id; an empty or absent id mints a fresh UUID4. An explicit id containing an ASCII control character (0x00-0x1f or 0x7f) is rejected with ErrInvalidFlags. An explicit id that already has a row returns ErrInstanceIdCollision: without the reuse opt-in any existing row collides, in any state; with it, only a live row (pending included) or a row that changed or was removed after this spawn examined it.",
				Required:      false,
				Nullable:      false,
				AllowEmpty:    true,
				AllowedValues: nil,
			},
			{
				Name:          "label",
				Type:          "[]string",
				Description:   "Label k=v entries, one per array element (on the CLI, a repeatable flag). Each becomes AGENT_DIRECTOR_LABEL_<UPPER_KEY> on the session env and persists in labels; the resulting environment entry counts toward launch-size checks.",
				Required:      false,
				Nullable:      false,
				AllowEmpty:    true,
				AllowedValues: nil,
			},
			{
				Name:          "notes",
				Type:          "string",
				Description:   "Optional caller-supplied text for the row. Plain text any caller and the agent can read: never store secrets. See [Notes](https://github.com/gabemahoney/agent-director/blob/main/docs/caller-contract.md#notes).",
				Required:      false,
				Nullable:      false,
				AllowEmpty:    true,
				AllowedValues: nil,
			},
			{
				Name:          "allow",
				Type:          "[]string",
				Description:   "permissions.allow entries, one per array element (on the CLI, a repeatable flag), concatenated with the user / project tiers.",
				Required:      false,
				Nullable:      false,
				AllowEmpty:    true,
				AllowedValues: nil,
			},
			{
				Name:          "deny",
				Type:          "[]string",
				Description:   "permissions.deny entries, one per array element (on the CLI, a repeatable flag), concatenated with the user / project tiers.",
				Required:      false,
				Nullable:      false,
				AllowEmpty:    true,
				AllowedValues: nil,
			},
			{
				Name:          "ask",
				Type:          "[]string",
				Description:   "permissions.ask entries, one per array element (on the CLI, a repeatable flag), concatenated with the user / project tiers.",
				Required:      false,
				Nullable:      false,
				AllowEmpty:    true,
				AllowedValues: nil,
			},
			{
				Name:          "relay_mode",
				Type:          "string",
				Description:   "on / off. After template resolution, empty uses off for pane-only agents and config defaults.relay_mode (default off) for other agents. Pane-only agents refuse on with ErrAgentCapabilityUnsupported. " + olderServeRenamed("relay-mode", "relay_mode") + ".",
				Required:      false,
				Nullable:      false,
				AllowEmpty:    true,
				AllowedValues: []string{"on", "off", ""},
			},
			{
				Name:          "extra_env",
				Type:          "map[string]string",
				Description:   "Env-var entries injected on the tmux session env, as an object mapping each variable name to its value (on the CLI, a repeatable KEY=VALUE flag). Full KEY=VALUE entries count toward launch-size checks (docs/caller-contract.md#launch-size-and-representation). Keys rejected with ErrReservedEnvKey, a template's included, never rewritten: the reserved names AGENT_DIRECTOR_* and HOME with any value (an extra_env HOME would move the agent's hook to another agent-director store; set an absolute CLAUDE_CONFIG_DIR (Claude Code) or CODEX_HOME (Codex) to give the agent its own config), and a key that is not a valid env-var name (empty, or containing '=' or a NUL byte, which tmux would read as a different variable; the message says which); auth env vars (ANTHROPIC_API_KEY, CLAUDE_CODE_OAUTH_TOKEN) allowed. Cursor: CURSOR_CONFIG_DIR and CURSOR_DATA_DIR must be nonempty absolute, lexically clean paths without control bytes; literal selection only, no expansion or filesystem validation. Directory selection uses existing personal login, without account isolation. Explicit CURSOR_API_KEY or AGENT_CLI_CREDENTIAL_STORE, even empty, is refused with ErrReservedEnvKey before mutation or launch because the credential profile is unreleased. Absent Cursor selectors are not inherited from caller, parent or server. Resume uses saved selection; reuse uses the new resolved request. Pane-only agents refuse their credential, configuration and home selectors with ErrReservedEnvKey, even empty or inherited from a template; ambient values of these keys are excluded from the pane or replaced by agent-director's own values. They keep the invoking HOME. " + olderServeRenamed("extra-env", "extra_env") + ", so its variables (CLAUDE_CONFIG_DIR and CODEX_HOME included) are not set.",
				Required:      false,
				Nullable:      false,
				AllowEmpty:    true,
				AllowedValues: nil,
			},
			{
				Name:          "agent_args",
				Type:          "[]string",
				Description:   "Launch arguments, one argument per array element. On the CLI, only words after -- are agent_args; a bare word before it is ErrInvalidFlags. An empty tail keeps the template args. Long launches use stdin transport; composed argv/env size or NUL refusals are ErrInvalidFlags before files, trust or row changes; see docs/caller-contract.md#launch-size-and-representation. Claude refuses --settings, --output-format and print (-p/--print, clusters included). Session selectors/owned values are refused except on a finished-agent switch: dropped_args reports their removal; the agent starts fresh and resumes nothing. Exact denied long tokens owned as values always refuse. For a codex agent, refused (ErrSpawnDeniedFlag): a Codex subcommand in command position, --remote, --remote-auth-token-env, -c/--config keys at, above or under hooks, tui.disable_paste_burst, features.hooks or its alias features.codex_hooks, and --disable hooks or codex_hooks; with disable_ask_user on, also --enable default_mode_request_user_input and the question-tool keys. agent-director adds --no-alt-screen to run Codex inline. It adds no second --no-daemon, --no-alt-screen, --dangerously-bypass-hook-trust (pre-trust ok) or --enable write_stdin_approval when the arguments already carry one before any --; Codex rejects a flag the arguments themselves repeat. Cursor accepts --model/-m (split or equals), --mode agent|plan|ask, --plan and one final initial prompt (use -- before a flag-like prompt). Explicit mode is configured through ACP before prompt admission; launch success alone does not confirm it. Other or malformed Cursor arguments return ErrSpawnDeniedFlag; remove the named argument and any owned value, then retry. Pane-only agents require exactly one split --model ID from the call or Template. Calls cannot supply other arguments, custom-model selectors or task text. A model override keeps the matching pane-only Template's settings listed in docs/experimental.md.",
				Required:      false,
				Nullable:      false,
				AllowEmpty:    true,
				AllowedValues: nil,
			},
			{
				Name:          "no_pre_trust",
				Type:          "bool",
				Description:   "Skip the folder pre-trust. For a claude agent, pre-trust pre-writes projects.<cwd>.hasTrustDialogAccepted=true into the spawn's .claude.json (<CLAUDE_CONFIG_DIR>/.claude.json, CLAUDE_CONFIG_DIR from extra_env, otherwise from agent-director's own environment; ~/.claude.json if neither sets it). For a codex agent, it puts the cwd's trust and the hook-trust bypass on the launch's command line and writes no file, so Codex does not stop at its folder-trust prompt. Default off (best-effort pre-trust for Claude/Codex). Cursor grants no trust: failed by default (ACP pre-trust unsupported), skipped with no_pre_trust; permission policy is independent and readiness is not guaranteed. Pane-only agents always report skipped, with no trust grant or trust-file write, regardless of no_pre_trust. The choice is recorded on the row until the next spawn or reuse; agents that support resume follow it, so no pre-trust is attempted over an opt-out. Pane-only rows cannot resume. " + olderServeUndecoded + ".",
				Required:      false,
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: nil,
			},
			{
				Name:          "tmux_session_name",
				Type:          "string",
				Description:   "Optional explicit tmux session name. Empty/omitted falls back to <basename(cwd)>-<id[:8]>. Validated app-side: rejects empty (when supplied), '#' ':' '.' '$' '\\' (backslash), ASCII control chars, non-UTF-8, and >64 bytes. NO DB uniqueness check; a name already held by a tmux session when spawn creates its session ends the new row at once and returns the classified error spawn's description states (ErrTmuxSessionConflict naming the holding session), unless spawn refused earlier and wrote nothing. Name reuse across ended spawns is supported. " + olderServeUndecoded + ".",
				Required:      false,
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: nil,
			},
			{
				Name:          "reuse_finished",
				Type:          "bool",
				Description:   reuseFinishedDescription,
				Required:      false,
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: nil,
			},
			{
				Name:          "idle_screen_timeout_seconds",
				Type:          "int",
				Description:   "This row's idle_screen timeout in whole seconds, 1 to 9223372036, used by every status, get, get-many and list in place of their [state] idle_screen_timeout_seconds. 0, null or omitted gives no override. A negative, fractional, non-numeric or larger value is refused with ErrInvalidFlags before anything is written or launched, never clamped. Recorded on the row: resume keeps it; the next spawn or reuse replaces it, clearing it when that call gives none; an applied restoration after a failed reuse restores the earlier one. Cursor and pane-only rows keep it, but idle_screen is unavailable for them.",
				Required:      false,
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: nil,
			},
		}, agentDefaultParams("Overrides the template's. ", coveredOnlyLaunch)...),
		ResultFields: []FieldDef{
			{
				Name:          "instance_id",
				Type:          "string",
				Description:   "The id (caller-supplied or freshly-minted UUID4) the row is tracked under.",
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: nil,
			},
			{
				Name:          "pre_trust",
				Type:          "string",
				Description:   "What the launch's folder-trust pre-trust did. Pane-only agents: always skipped, regardless of no_pre_trust; no trust grant or trust-file write. Cursor: no trust grant, failed by default or skipped with no_pre_trust; never ok. For Claude/Codex: ok = the folder trust took effect (claude: the entry was written to .claude.json; codex: the launch carries the folder trust and the hook-trust bypass); skipped = pre-trust was off for this launch because the caller passed no_pre_trust, so nothing was attempted; failed = pre-trust was attempted and the entry was not written (for a claude agent, the .claude.json file is missing, or could not be read, parsed or written, or CLAUDE_CONFIG_DIR is set but not an absolute path; the file is <CLAUDE_CONFIG_DIR>/.claude.json, CLAUDE_CONFIG_DIR from extra_env, otherwise from agent-director's own environment, and ~/.claude.json if neither sets it; for a codex agent, extra_env sets CODEX_HOME to a path that is not absolute, and the launch carries neither the folder trust nor the hook-trust bypass); the launch still proceeds and the agent may stop at its folder-trust prompt (Claude Code's or Codex's).",
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: []string{"ok", "skipped", "failed"},
			},
			{Name: "dropped_args", Type: "[]string", Description: "Original resume arguments removed on a finished-agent switch, in argv order. Omitted when empty; starts fresh and resumes nothing.", Nullable: false, AllowEmpty: true, AllowedValues: nil},
		},
		ErrorNames: []string{
			"ErrStoreOpen",
			"ErrDeliveryUnsupported",
			"ErrDeliveryMissing",
			"ErrCwdMissing",
			"ErrCwdNotAPath",
			"ErrCwdNotFound",
			"ErrCwdNotADirectory",
			"ErrRelayModeInvalid",
			"ErrSpawnDeniedFlag",
			"ErrModelMissing",
			"ErrAgentSettingRefused",
			"ErrHostCredentialMissing",
			"ErrPermissionRulesRefused",
			"ErrLaunchGuardRefused",
			"ErrAgentMissing",
			"ErrAgentInvalid",
			"ErrAgentArgsMismatch",
			"ErrExperimentalAgentDisabled",
			"ErrAgentCapabilityUnsupported",
			"ErrPermissionsUnsupported",
			"ErrReservedEnvKey",
			"ErrInvalidFlags",
			"ErrInvalidNotes",
			"ErrInstanceIdCollision",
			"ErrTmuxSessionNameEmpty",
			"ErrTmuxSessionNameInvalid",
			"ErrTmuxSessionNameTooLong",
			"ErrTmuxNotAvailable",
			"ErrTmuxSessionCreate",
			"ErrTmuxUnresponsive",
			"ErrTmuxSessionConflict",
			"ErrTemplateNotFound",
			"ErrTemplateUnreadable",
			"ErrTemplateMalformed",
			"ErrTemplateAgentMissing",
			"ErrTemplateNameUnsafe",
			"ErrCantSend",
		},
	},
	{
		Name:        "status",
		Description: "State: pending/waiting/working/ask_user/check_permission/ended/missing; displayed_state idle_screen: unchanged working pane. pending: launch (spawn/reuse/resume) underway; no SessionStart hook yet; may be loading or at a startup prompt; resume keeps history, sets session. Codex readiness: see spawn/resume.",
		Callable:    true,
		HandleFree:  false,
		Params: []ParamDef{
			{
				Name:          "instance_id",
				Type:          "string",
				Description:   "Id of the Spawn to inspect.",
				Required:      true,
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: nil,
			},
		},
		ResultFields: []FieldDef{
			{
				Name:          "state",
				Type:          "string",
				Description:   "Current state, one of the allowed values. pending: a launch (spawn, reuse or resume) is in progress and the agent has not reported in yet (its SessionStart hook); it may be loading or waiting at a startup prompt. A resumed pending row keeps history and records its own session id or the Source's current session id (non-empty session_id). " + codexReadinessText + " `missing` is a check's judgement on available evidence, not proof that the agent has exited. " + needsIntelligenceText + " " + idleScreenText + " " + settledStateText,
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: stateEnum,
			},
			{Name: "context", Type: "object", Description: contextDescription, Nullable: false, AllowEmpty: false, AllowedValues: nil},
			familyStateField,
			failureReasonField,
			processLivenessField,
			confirmationsField,
			availabilityField,
			integrationModeField,
			displayedStateField, displaySinceField, requestTokenField, toolNameField, unchangedMinutesField,
			{Name: "tmux_session_name", Type: "string?", Description: "Attach target; present only while displayed_state is.", Nullable: true, AllowEmpty: false, AllowedValues: nil},
			{
				Name:        "readiness_unavailable",
				Type:        "string?",
				Description: readinessUnavailableText,
				Nullable:    false,
				AllowEmpty:  true, // The zero Go value is omitted by omitempty.
			},
			{
				Name:          "launch_started_at",
				Type:          "timestamp?",
				Description:   "Start of the launch in progress: RFC3339 UTC with millisecond precision. Present only while the row is pending; omitted otherwise. " + launchStartLiveSentence,
				Nullable:      true,
				AllowEmpty:    false,
				AllowedValues: nil,
			},
			agentDefaultsField, deliveryField,
		},
		ErrorNames: []string{
			"ErrInvalidFlags",
			"ErrSpawnNotFound",
			"ErrStoreBusy",
		},
	},
	{
		Name:        "get",
		Description: "Identity/state/session/tmux socket. Notes: Plain text any caller and the agent can read: never store secrets. See docs/caller-contract.md \"Notes\".",
		Callable:    true,
		HandleFree:  false,
		Params: []ParamDef{
			{
				Name:          "instance_id",
				Type:          "string",
				Description:   "Id of the Spawn to fetch.",
				Required:      true,
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: nil,
			},
		},
		ResultFields: []FieldDef{
			{Name: "row_version", Type: "int", Description: "Opaque row version, advanced by every write to the row, including soft refreshes and recovery notes. Pass it back as if_row_version to send-keys or kill; it implies no state check.", Nullable: false, AllowEmpty: true, AllowedValues: nil},
			lastTurnErroredField,
			{Name: "busy_send", Type: "string", Description: "The published current Launch's recorded busy-send coverage. Pending or uncertain resume/reuse retains the published coverage until successful creation publishes its candidate.", Nullable: false, AllowEmpty: false, AllowedValues: []string{"covered", "not_covered"}},
			agentDefaultsField, deliveryField, deliveryCapabilitiesField,
			{Name: "instance_id", Type: "string", Description: "Stable id of the Spawn.", Nullable: false, AllowEmpty: false, AllowedValues: nil},
			{Name: "context", Type: "object", Description: contextDescription, Nullable: false, AllowEmpty: false, AllowedValues: nil},
			{Name: "parent_id", Type: "string", Description: "Parent Spawn id (AGENT_DIRECTOR_INSTANCE_ID env at spawn time), empty when launched by a human shell.", Nullable: false, AllowEmpty: true, AllowedValues: nil},
			{Name: "state", Type: "string", Description: "Current state, one of the allowed values. pending: a launch (spawn, reuse or resume) is in progress and the agent has not reported in yet (its SessionStart hook); it may be loading or waiting at a startup prompt. A resumed pending row keeps history and records its own session id or the Source's current session id (non-empty session_id). " + codexReadinessText + " `missing` is a check's judgement on available evidence, not proof that the agent has exited. " + needsIntelligenceText + " " + idleScreenText + " " + settledStateText, Nullable: false, AllowEmpty: false, AllowedValues: stateEnum},
			familyStateField,
			failureReasonField,
			processLivenessField,
			confirmationsField,
			availabilityField,
			integrationModeField,
			displayedStateField, displaySinceField, requestTokenField, toolNameField, unchangedMinutesField,
			{Name: "cwd", Type: "string", Description: "Canonicalized cwd.", Nullable: false, AllowEmpty: false, AllowedValues: nil},
			{Name: "agent", Type: "string", Description: "The agent the row runs. Set at spawn, replaced by a reuse, followed by resume.", Nullable: false, AllowEmpty: false, AllowedValues: []string{"claude", "codex", "cursor"}},
			{Name: "tmux_session_name", Type: "string", Description: "tmux session under which the Spawn is running.", Nullable: false, AllowEmpty: false, AllowedValues: nil},
			{Name: "tmux_socket", Type: "string?", Description: "The tmux socket the row's launch uses; omitted when the row has no recorded socket.", Nullable: true, AllowEmpty: false, AllowedValues: nil},
			{Name: "agent_args", Type: "[]string", Description: "Recorded launch arguments. Pane-only Template settings may be delivered separately and omitted from this list.", Nullable: false, AllowEmpty: true, AllowedValues: nil},
			{Name: "relay_mode", Type: "string", Description: "on / off.", Nullable: false, AllowEmpty: false, AllowedValues: []string{"on", "off"}},
			{Name: "jsonl_path", Type: "string", Description: "Current session's recorded transcript path; empty until a present path is recorded. An applied Claude or Codex main-agent hook can fill a missing path for the same session without replacing a recorded path. Claude state reads and sweeps also try conventional-path recovery. For resume eligibility, current-session lookup and recovery, see [Transcript recovery](https://github.com/gabemahoney/agent-director/blob/main/docs/caller-contract.md#transcript-recovery).", Nullable: false, AllowEmpty: true, AllowedValues: nil},
			{Name: "session_id", Type: "string", Description: "Current agent session id, empty until reported or adopted. Claude's is its transcript file's name, Codex's the session_id its hooks report. Resume From records the Source's current session id at pending.", Nullable: false, AllowEmpty: true, AllowedValues: nil},
			{Name: "labels", Type: "map[string]string", Description: "Caller-supplied labels.", Nullable: false, AllowEmpty: true, AllowedValues: nil},
			{Name: "notes", Type: "string", Description: "Current Notes text, empty when none is stored. Null means unread this time (store busy or no Notes reader); read again. Any other Notes read failure fails the call. Plain text any caller and the agent can read: never store secrets. See [Notes](https://github.com/gabemahoney/agent-director/blob/main/docs/caller-contract.md#notes).", Nullable: true, AllowEmpty: true, AllowedValues: nil},
			{Name: "started_at", Type: "timestamp", Description: "Row insert time.", Nullable: false, AllowEmpty: false, AllowedValues: nil},
			{Name: "last_seen_at", Type: "timestamp", Description: "Last hook UPSERT time.", Nullable: false, AllowEmpty: false, AllowedValues: nil},
			{Name: "state_changed_at", Type: "timestamp", Description: stateChangedAtText, Nullable: false, AllowEmpty: false, AllowedValues: nil},
			{Name: "ended_at", Type: "timestamp?", Description: "Set when state moves to ended (omitted while live).", Nullable: true, AllowEmpty: false, AllowedValues: nil},
			{Name: "readiness_unavailable", Type: "string?", Description: readinessUnavailableText, Nullable: false, AllowEmpty: true},
			{Name: "launch_started_at", Type: "timestamp?", Description: "Start of the launch in progress: RFC3339 UTC with millisecond precision. Present only while the row is pending; omitted otherwise. " + launchStartLiveSentence, Nullable: true, AllowEmpty: false, AllowedValues: nil},
			{Name: "liveness_unverified_since", Type: "timestamp?", Description: "RFC3339 timestamp of the first check that noted this live row (left it unverified, or noted it unreported); kept while later checks change liveness_note, unreported included. Cleared to NULL together with liveness_note when a check finds the agent process alive, except on a pending row it notes unreported and a pending row noted provenance_conflict, which keeps it; null/omitted while the row has no note.", Nullable: true, AllowEmpty: false, AllowedValues: nil},
			{Name: "liveness_note", Type: "string?", Description: "Reason token of the latest check that left this live row unverified (its agent process could not be checked and tmux did not settle it), for example process_not_seen_session_present, process_not_seen_tmux_unchecked, probe_eacces, tmux_server_changed or provenance_conflict; overwritten when the reason changes. Cleared to NULL together with liveness_unverified_since when a check finds the agent process alive, except on a pending row it notes unreported and a pending row noted provenance_conflict, which keeps it; null/omitted while the row has no note. Or unreported, on a pending row past the pending grace period: its agent is alive, but no hook has reported since its launch, so it may sit at an agent startup screen or idle at its prompt. The row stays pending. To act on it: read-pane, then send-keys with allow_pending (--allow-pending on the CLI); only a caller that looked should type. A later check that finds the agent alive keeps the note; the agent's next hook or a Codex readiness move clears it. unreported never replaces provenance_conflict.", Nullable: true, AllowEmpty: false, AllowedValues: nil},
			{Name: "permission_requests", Type: "[]object", Description: permissionRequestsDescription, Nullable: false, AllowEmpty: true, AllowedValues: nil},
			{Name: "unproven_requests", Type: "[]object", Description: "Every permission request of the row that the agent has not proven gone (proven_gone_at null), less Cursor requests of an earlier launch of the row, oldest first, in any state but ended and missing ([] on those). Unlike permission_requests it also lists requests agent-director's records read closed (delivered, answered at the pane, or recorded answered outside it), each with unproven_since: a request that stays unproven a while after it is a reason to read the pane, since its dialog may still be on it. Elements have the same fields as permission_requests'. While it is not empty, plain send-keys without expect_pane_sha256, and waiting uncovered pause, are refused. Always a non-null array. It follows the row's live state: with [state] settle_ms set, a row can read ended or missing with requests here for up to settle_ms.", Nullable: false, AllowEmpty: true, AllowedValues: nil},
			{Name: "outstanding_prompts", Type: "[]object", Description: "The row's own relay-on and relay-off permission prompts that may still be on screen, ordered by requested_at, relay-on before relay-off, then numeric source record order. The cross-source tie-break is deterministic, not chronological; prompt_id is opaque. Raw ended/missing owners contribute none, without [state] settle_ms delay. An array ([] when empty); null only on a busy Family read for a Claude Code or Codex row with stored relay_mode off (unknown, never an all-clear); read again. Other rows keep their own arrays; earlier row/request fields stand. Each element: prompt_id (string), stable across reads; kind (string), open while a relay-on request awaits an answer, otherwise answered_may_still_show until proven gone; relay-off entries stay open until proven gone, even after a pane answer; subagent_id (string or null), reported Native Subagent ID, whose null does not imply main-agent origin; tool_name (string); tool_input (string), raw JSON text; requested_at (timestamp); request (object or null), the full relay-on request identical in every field to its unproven_requests entry, including delivery facts and hook_gone_at. Relay-off entries have request null and no request_token. The family summary is read after the row's own requests and may differ if facts change. See docs/caller-contract.md \"Permission relay\" for recovery and tokenless answers.", Nullable: true, AllowEmpty: true, AllowedValues: nil},
			{Name: "family_outstanding_prompts", Type: "[]object", Description: "Outstanding relay-on and relay-off permission prompts in the whole stored Family, own prompts included once each. An array ([] when empty); null on a busy Family read (unknown, never an all-clear); read again. Earlier row/request fields stand; own outstanding_prompts is also null exactly for stored-relay-off Claude Code/Codex rows. Other errors fail the call. Ordered by requested_at, owner instance_id, relay-on before relay-off, then numeric source record order; the cross-source tie-break is deterministic, not chronological. Owners contribute by raw state other than ended/missing, without settling; live descendants reach ancestors through retained ended/missing intermediates, so terminal targets can have Family prompts. Each element has owner instance_id (string) beside all outstanding_prompts fields: opaque prompt_id; kind open or answered_may_still_show; nullable reported subagent_id; tool_name (string); tool_input (string), raw JSON text; requested_at (timestamp); request (object or null), the full relay-on request with request_token and delivery facts as permission_requests describes. Relay-off entries stay open until proven gone, with request null and no request_token. The family summary is read after the row's own requests and may differ if facts change. See docs/caller-contract.md \"Permission relay\" for recovery and tokenless answers.", Nullable: true, AllowEmpty: true, AllowedValues: nil},
			{Name: "transcript_status", Type: "string", Description: "Derived operator-facing summary of the current session's transcript state: 'present' (jsonl_path recorded), 'never_written' (session id but NULL jsonl_path and prior_sessions is empty — no transcript path is recorded in the current life), 'rotated' (NULL jsonl_path but prior_sessions is non-empty — the current life has history under a different session id), or 'no_session' (no session_id yet). Session history belongs to a life; 'never_written' and 'rotated' are decided on the same entries prior_sessions lists. Same-agent reuse retains the history; an agent switch or switch back starts a new life with no history. A failed reuse's applied restore returns the pre-reuse life.", Nullable: false, AllowEmpty: false, AllowedValues: []string{"present", "never_written", "rotated", "no_session"}},
			{Name: "prior_sessions", Type: "[]object", Description: "Archived prior sessions of the current life, newest first, excluding the row's current session id. Same-agent reuse retains session history; an agent switch or switch back starts a new life, hiding earlier lives. Resume From archives a displaced session here. Resume selects only the current session of the Target or Source. Archived entries are for inspection only. An applied restore after failed reuse or resume returns the prior visible history. Always a non-null array ([] when empty). Each element: session_id (string) — archived session id; jsonl_path (string) — archived transcript path (may be empty); recorded_at (timestamp) — when the archive was written (the rotation moment).", Nullable: false, AllowEmpty: true, AllowedValues: nil},
		},
		ErrorNames: []string{
			"ErrInvalidFlags",
			"ErrSpawnNotFound",
			"ErrStoreBusy",
		},
	},
	{
		Name:        "get-many",
		Description: "Return get's full row for each given id, in order; ids with no row are listed in not_found. Notes: Plain text any caller and the agent can read: never store secrets. See docs/caller-contract.md \"Notes\".",
		Callable:    true,
		HandleFree:  false,
		Params: []ParamDef{
			{
				Name:          "instance_ids",
				Type:          "[]string",
				Description:   "Instance ids to read, from one up to the Id Cap ([get_many] id_cap, 20 by default), none empty or repeated. On the CLI every word after get-many is an unchanged id, including global-flag spellings and --; put global flags before the verb.",
				Required:      true,
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: nil,
			},
		},
		ResultFields: []FieldDef{
			{Name: "spawns", Type: "[]object", Description: "For each id with a record, in input order, exactly the row get returns, including outstanding_prompts and family_outstanding_prompts, plus notes (empty when none is stored). Null notes means unread this time (store busy or no Notes reader); read again. Any other Notes read failure fails the call. Plain text any caller and the agent can read: never store secrets. See [Notes](https://github.com/gabemahoney/agent-director/blob/main/docs/caller-contract.md#notes). A busy Family read leaves that entry's Family field null and also its own outstanding_prompts null exactly for stored-relay-off Claude Code/Codex rows (unknown, never an all-clear); read again. Earlier row/request fields and other entries stand. The family summary is read after the row's own requests and may differ if facts change. See get's fields for element shapes, kinds, ordering and nullability, and docs/caller-contract.md \"Permission relay\" for recovery and tokenless answers. Never null; [] when none are found. Each row carries optional readiness_unavailable (string). " + readinessUnavailableText, Nullable: false, AllowEmpty: true, AllowedValues: nil},
			{Name: "not_found", Type: "[]string", Description: "Ids unknown at selection, in the order given. A row disappearing after selection fails the call with ErrSpawnNotFound. Never null; [] when every id is found.", Nullable: false, AllowEmpty: true, AllowedValues: nil},
		},
		ErrorNames: []string{
			"ErrInvalidFlags",
			"ErrTooManyIds",
			"ErrSpawnNotFound",
			"ErrStoreBusy",
		},
	},
	{
		Name:        "send-keys",
		Description: "Covered: Held. Else text+Enter (empty text: Enter only). ErrCodexTurnErrored: read-pane, then key/hash. ErrSubmissionUnconfirmed: never auto-retry; gateway_refused: unsubmitted, else hook-derived get/status, escalate if unknown. caller-contract.md. ErrTmuxSendKeys (GONE: no session), ErrTmuxUnresponsive (UNAVAILABLE), ErrTmuxSessionConflict (CONFLICT), ErrTmuxNotAvailable (ENVIRONMENT). " + unusableNamePointer,
		Callable:    true,
		HandleFree:  false,
		Params: []ParamDef{
			{Name: "if_row_version", Type: "int", Description: "Optional row_version from get or get-many. A different current version is ErrRowChanged, with nothing sent or killed; err_details carries the current row_version and raw state. Negative or non-integer values are ErrInvalidFlags. Omitted: unguarded.", Required: false, Nullable: false, AllowEmpty: false, AllowedValues: nil},
			{
				Name:          "instance_id",
				Type:          "string",
				Description:   "Id of the live Spawn to drive.",
				Required:      true,
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: nil,
			},
			{
				Name:          "text",
				Type:          "string",
				Description:   "Text to type into the Spawn's input. `\\r` stripped pre-send; `\\n` preserved as newline-in-input. Empty/omitted: nothing typed (Enter only, unless no_enter or key). Exclusive with key; must be empty on a pane answer. A Covered Agent's Message is this text byte for byte, never typed: empty or invalid UTF-8 is ErrInvalidFlags; C0 control characters other than TAB and LF (NUL and CR included) are ErrCantSend, reason text_kind; a first non-whitespace / or ! is reason agent_command; over its limits, text_bytes or prompt_size (get's delivery_capabilities).",
				Required:      false,
				Nullable:      false,
				AllowEmpty:    true,
				AllowedValues: nil,
			},
			{
				Name: "delivery_request_id", Type: "string",
				Description: "Owns one native ordinary text attempt on this launch (1-128 letters, digits, underscore or hyphen). Retry the same id and normalized text to observe without replay, after state, relay, dialog and ordinary-Codex error guards pass; those guards precede the unusable-name check. An errored Codex row returns ErrCodexTurnErrored instead of reconciling. A fresh id permits an intentional identical native turn. Omitted ids conservatively reuse the last confirmed identical native payload. Unresolved or unreadable/corrupt native evidence blocks fallback resends too; discovering old proof never dispatches a different request. Fallback pane input has no native request deduplication guarantee. Exclusive with manual key, no_enter, pane hash and permission answers. For a Covered Agent instead: a confirmed send's Message ID, any nonempty UTF-8, only with caller_uuid; omitted, AD makes a UUID; given empty, null or not valid UTF-8, ErrInvalidFlags.",
				Required:    false, Nullable: false, AllowEmpty: true,
			},
			{
				Name:          "allow_pending",
				Type:          "bool",
				Description:   "When true, also allows a pending row: a launch (spawn, reuse or resume) whose agent has not reported in yet. Keys are delivered only to a session started by the row's current launch. ended and missing rows are still rejected (ErrSpawnNotInteractive), including requests to reconcile stored or late proof. Does not bypass ErrCodexTurnErrored. Ignored for a Covered Agent, whose Messages are held in any state.",
				Required:      false,
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: nil,
			},
			{
				Name:          "no_enter",
				Type:          "bool",
				Description:   "Type text with no Enter after it. With neither text nor key: ErrInvalidFlags (nothing to send). A pane answer never presses Enter. This manual operation passes the Codex turn-error hold but does not clear it." + coveredRawKey,
				Required:      false,
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: nil,
			},
			{
				Name:          "key",
				Type:          "string",
				Description:   "Send this one key instead of text, never followed by Enter: a named key (Escape, Enter, Up, Down, Tab), sent by name, or one character, typed literally. The caller picks the key; agent-director never interprets the screen. Answer menus with key, not pasted text. Passes the Codex turn-error hold only; relay and dialog guards still apply. Required on a pane answer. Anything else: ErrInvalidFlags." + coveredRawKey,
				Required:      false,
				Nullable:      false,
				AllowEmpty:    true,
				AllowedValues: nil,
			},
			{
				Name:          "expect_pane_sha256",
				Type:          "string",
				Description:   "Required on a pane answer, optional otherwise. " + paneHashDescription + " On a plain call a matching hash also passes the hold of a request not proven gone (ErrDialogMaybeOpen) and the ordinary Codex turn-error hold (ErrCodexTurnErrored); every other refusal still applies." + coveredRawKey,
				Required:      false,
				Nullable:      false,
				AllowEmpty:    true,
				AllowedValues: nil,
			},
			sendKeysLinesParam,
			{
				Name:          "request_token",
				Type:          "string",
				Description:   "Makes the call a pane answer to this permission request of the Spawn (as get, get-permission or ErrRelayFallenBack's err_details name it): with as, key and expect_pane_sha256, and no text, it sends exactly one key and never Enter. A Covered Agent's send refuses it (ErrInvalidFlags). Accepted only once the request has fallen back (its relay hook gone, no verdict acked, no pane answer completed), while no relay hook of the Spawn may still answer (else ErrSendKeysWhileRelayed) and no other pane answer on it is still being sent (else ErrPaneAnswerInProgress). Cursor requests proven gone at their turn's end (proven_gone_at set and proven_gone_how turn_end) are excluded from the row-wide relay and fallback holds of send-keys without request_token and waiting uncovered pause. A pane answer naming such an open request still gets ErrSendKeysWhileRelayed while delivery is not_confirmed. Do not answer or decide a proven-gone request. pane_answer intent means sending started but whether the key was sent is unknown; sent records the key was sent, with decision as and decision_reason pane, not ACP delivery, agent receipt or proof. Not open: ErrNoOpenPermissionRequest or ErrAlreadyDecided. A retry after a sender that died is accepted with a fresh hash. Without it the call is plain: refused with ErrRelayFallenBack (with err_details) while any remaining request of the Spawn has fallen back with no pane answer recorded, then, without expect_pane_sha256, with ErrDialogMaybeOpen (with err_details) while any request of the Spawn is not proven gone by the agent (get's unproven_requests, which leaves out Cursor requests of an earlier launch), whatever agent-director's records say of it.",
				Required:      false,
				Nullable:      false,
				AllowEmpty:    true,
				AllowedValues: nil,
			},
			{
				Name:          "as",
				Type:          "string",
				Description:   "A pane answer's claimed verdict, allow or deny: recorded as the request's pane_as and, once its key is sent, its decision. The public send-keys operation stores the claim without screen verification or proof. Before answering ACP, Cursor additionally requires the sent claim to match the actual selected offered option's verdict. Only with request_token." + coveredRawKey,
				Required:      false,
				Nullable:      false,
				AllowEmpty:    true,
				AllowedValues: []string{"allow", "deny", ""},
			},
			{Name: "send_mode", Type: "string", Description: "This Message's Send Mode: wait_turn or steer_turn; omitted, the Agent Default. One the agent is not offered: ErrCantSend, reason steer_unsupported. " + coveredOnlySend("wait_turn"), Nullable: false, AllowEmpty: false, AllowedValues: []string{"wait_turn", "steer_turn"}},
			{Name: "confirmed_delivery", Type: "bool", Description: "This Message's Confirmed Delivery; omitted, the Agent Default. Confirmed needs caller_uuid; unconfirmed takes neither caller_uuid nor delivery_request_id (else ErrInvalidFlags). " + coveredOnlySend("false"), Nullable: false, AllowEmpty: false},
			{Name: "caller_uuid", Type: "string", Description: "Caller UUID: hyphenated hexadecimal, either case. With delivery_request_id it names the Message store-wide: the same text to the same target returns its current Result; anything else, ErrCantSend, reason id_conflict, with the owner's Result. " + coveredOnlySend(""), Nullable: false, AllowEmpty: false},
			{Name: "force", Type: "bool", Description: "true: once the Message is accepted, or its pair repeated, also force the agent's Held Messages, as force-delivery does, adding force_result; each repeat forces again, and a refused send forces nothing. A force error is ErrSendAcceptedForceFailed: err_details.result holds the accepted Message Result; do not send it as new. Any force already stored keeps its recovery. " + coveredOnlySend("false"), Nullable: false, AllowEmpty: false},
		},
		ResultFields: []FieldDef{
			{Name: "caller_uuid", Type: "string", Description: "A Covered Agent's confirmed send: its Caller UUID, lowercase; omitted otherwise.", AllowEmpty: true},
			{Name: "request_id", Type: "string", Description: "Native ordinary delivery attempt identity; absent on fallback pane input and manual operations. A Covered Agent's confirmed send: its Message ID; omitted for an unconfirmed one.", AllowEmpty: true},
			{Name: "class", Type: "string", Description: "A Covered Agent's accepted send only (absent otherwise): its Message's current Result, stored Held before the call returns: " + deliveryResultText + " An unconfirmed send shows only held, or sent_unconfirmed with confirmation_off.", AllowEmpty: true},
			{Name: "outcome", Type: "string", Description: "submitted only with exact native transcript proof; absent on fallback pane input and manual operations. A Covered Agent's send: the Result's compatibility outcome.", AllowEmpty: true},
			{Name: "session_id", Type: "string", Description: "Native session that recorded the ordinary prompt.", AllowEmpty: true},
			{Name: "record_id", Type: "string", Description: "Native user record id when provided by the pinned schema.", AllowEmpty: true},
			{Name: "record_sha256", Type: "string", Description: "SHA-256 of the exact structured user record.", AllowEmpty: true},
			{Name: "force_result", Type: "object?", Description: "A Covered Agent's send with force true only (omitted otherwise): its own force attempt, as force-delivery returns it; after the target's deletion, refused, record_deleted. " + forceResultText, Nullable: true, AllowEmpty: false},
		},
		ErrorNames: []string{
			"ErrAgentCapabilityUnsupported",
			"ErrInvalidFlags",
			"ErrSpawnNotFound",
			"ErrRowChanged",
			"ErrCantSend",
			"ErrSendAcceptedForceFailed",
			"ErrSpawnNotInteractive",
			"ErrSubmissionUnconfirmed",
			"ErrSendKeysWhileRelayed",
			"ErrRelayFallenBack",
			"ErrDialogMaybeOpen",
			"ErrCodexTurnErrored",
			"ErrNoOpenPermissionRequest",
			"ErrAlreadyDecided",
			"ErrPaneAnswerInProgress",
			"ErrPaneChanged",
			"ErrStoreBusy",
			"ErrTmuxNotAvailable",
			"ErrTmuxSendKeys",
			"ErrTmuxUnresponsive",
			"ErrTmuxSessionConflict",
		},
	},
	{
		Name:        "force-delivery",
		Description: "Force Held Messages. Uncovered: success, force_result refused, agent_not_covered.",
		Callable:    true,
		HandleFree:  false,
		Params: []ParamDef{
			{Name: "instance_id", Type: "string", Description: "Id of the agent whose Held Messages to force.", Required: true, Nullable: false, AllowEmpty: false},
		},
		ResultFields: []FieldDef{
			{Name: "force_result", Type: "object", Description: "This attempt, stored before the call returns, within about 15 seconds; each call stores its own, and get-force reads it by force_id: " + forceResultText + " " + forceOutcomesText, Nullable: false, AllowEmpty: false},
		},
		ErrorNames: []string{"ErrInvalidFlags", "ErrSpawnNotFound", "ErrStoreBusy"},
	},
	{
		Name:        "get-force",
		Description: "Read force_result by force_id. Durable facts only; starts no work.",
		Callable:    true,
		HandleFree:  false,
		Params: []ParamDef{
			{Name: "force_id", Type: "string", Description: "A force_result's force_id: hyphenated hexadecimal UUID, either case.", Required: true, Nullable: false, AllowEmpty: false},
		},
		ResultFields: []FieldDef{
			lookupField,
			{Name: "force_result", Type: "object?", Description: "Null unless lookup is found: " + forceResultText + " " + forceRunningText, Nullable: true, AllowEmpty: false},
		},
		ErrorNames: []string{"ErrInvalidFlags", "ErrStoreBusy"},
	},
	{
		Name:        "get-delivery",
		Description: "Get confirmed Message Result. Durable facts only; starts no work.",
		Callable:    true,
		HandleFree:  false,
		Params: []ParamDef{
			{Name: "caller_uuid", Type: "string", Description: "The send's Caller UUID: hyphenated hexadecimal, either case.", Required: true, Nullable: false, AllowEmpty: false},
			{Name: "delivery_request_id", Type: "string", Description: "The send's Message ID: nonempty UTF-8.", Required: true, Nullable: false, AllowEmpty: false},
		},
		ResultFields: []FieldDef{
			lookupField,
			{Name: "result", Type: "object?", Description: "Null unless lookup is found: the Result's caller_uuid, request_id, " + deliveryResultText + " The same Result the owner's send returned at the same durable state.", Nullable: true, AllowEmpty: false},
		},
		ErrorNames: []string{"ErrInvalidFlags", "ErrStoreBusy"},
	},
	{
		Name:        "read-pane",
		Description: "Read last N agent pane lines (default 25, uncapped). Strip ANSI, keep Unicode; `ansi=true`: raw bytes. tmux: ErrTmuxCaptureFailed (GONE: only it means the row's session is not there), ErrTmuxUnresponsive (UNAVAILABLE), ErrTmuxSessionConflict (CONFLICT), ErrTmuxNotAvailable (ENVIRONMENT). " + unusableNamePointer,
		Callable:    true,
		HandleFree:  false,
		Params: []ParamDef{
			{
				Name:          "instance_id",
				Type:          "string",
				Description:   "Id of the Spawn to read.",
				Required:      true,
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: nil,
			},
			{
				Name:          "n_lines",
				Type:          "int",
				Description:   "Number of trailing pane lines to return, counted up from the last line with content: blank lines below it are left out, blank lines above it count. Defaults to 25 when 0/omitted. No upper cap. A negative value is refused (ErrInvalidFlags). Codex launches run inline (--no-alt-screen), so retained scrollback is readable as for a Claude pane, up to tmux's history-limit (default 2000 rows; agent-director sets none). Output tmux never kept cannot be read back. Existing alternate-screen Codex panes return only the visible screen until relaunched or resumed. Requests above the pane height can include older conversation, menus and headers.",
				Required:      false,
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: nil,
			},
			{
				Name:          "ansi",
				Type:          "bool",
				Description:   "When true, return raw bytes from tmux (escape codes preserved). When false (default), strip ANSI sequences while preserving unicode glyphs.",
				Required:      false,
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: nil,
			},
			{
				Name:          "allow_pending",
				Type:          "bool",
				Description:   "No effect: pending, ended and missing rows are all readable.",
				Required:      false,
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: nil,
			},
		},
		ResultFields: []FieldDef{
			{
				Name:          "pane",
				Type:          "string",
				Description:   "Captured pane text. ANSI handling depends on the `ansi` parameter.",
				Nullable:      false,
				AllowEmpty:    true,
				AllowedValues: nil,
			},
			{
				Name:          "pane_sha256",
				Type:          "string",
				Description:   "SHA-256, lowercase hex, of exactly the bytes of pane. Pass it as send-keys' or record-pane-answer's expect_pane_sha256, with the same n_lines, when acting on what this pane shows; they compare it with the pane captured as read-pane gives it by default (ANSI stripped), so the hash of an ansi=true read never matches. A checksum: agent-director does not look at what the bytes say.",
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: nil,
			},
		},
		ErrorNames: []string{
			"ErrInvalidFlags",
			"ErrSpawnNotFound",
			"ErrTmuxNotAvailable",
			"ErrTmuxCaptureFailed",
			"ErrTmuxUnresponsive",
			"ErrTmuxSessionConflict",
		},
	},
	{
		Name:        "kill",
		Description: killDescription,
		Callable:    true,
		HandleFree:  false,
		Params: []ParamDef{
			{Name: "if_row_version", Type: "int", Description: "Optional row_version from get or get-many. A different current version is ErrRowChanged, including on a finished row, with nothing sent or killed; err_details carries the current row_version and raw state. Negative or non-integer values are ErrInvalidFlags. Omitted: unguarded.", Required: false, Nullable: false, AllowEmpty: false, AllowedValues: nil},
			{
				Name:          "instance_id",
				Type:          "string",
				Description:   "Id of the Spawn to kill.",
				Required:      true,
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: nil,
			},
		},
		ResultFields: []FieldDef{
			{
				Name:          "kill_sent",
				Type:          "bool",
				Description:   "True exactly when a pane kill or a session kill was sent, including one whose call failed; false when no kill was sent, for example for a finished row.",
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: nil,
			},
		},
		ErrorNames: []string{
			"ErrInvalidFlags",
			"ErrSpawnNotFound",
			"ErrRowChanged",
			"ErrStoreBusy",
			"ErrTmuxNotAvailable",
			"ErrTmuxKillFailed",
			"ErrTmuxUnresponsive",
			"ErrTmuxSessionConflict",
		},
	},
	{
		Name:        "decide",
		Description: "Allow/deny open PermissionRequest (relay_mode=on only): first wins (else ErrAlreadyDecided). Cursor allow: offered allow_once or blocking-plan acceptance; deny: supported rejection; persistent native choices need deliberate pane selection. Relay-hook ack up to 1 s: delivery delivered/not_confirmed (poll get-permission; ends by confirm_by). Hook gone: immediate ErrRelayFallenBack. ErrNoOpenPermissionRequest (absent, closed, proven-gone or obsolete): no pane answer.",
		Callable:    true,
		HandleFree:  false,
		Params: []ParamDef{
			{
				Name:          "instance_id",
				Type:          "string",
				Description:   "Id of the Spawn sitting on the PermissionRequest.",
				Required:      true,
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: nil,
			},
			{
				Name:          "request_token",
				Type:          "string",
				Description:   "UUIDv4 token identifying the specific permission request to decide. Required to select one request when the Spawn has several.",
				Required:      true,
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: nil,
			},
			{
				Name:          "decision",
				Type:          "string",
				Description:   "Either `allow` or `deny`.",
				Required:      true,
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: []string{"allow", "deny"},
			},
			{
				Name:          "reason",
				Type:          "string",
				Description:   "Accepted but ignored; a deny records decision_reason operator regardless of this value.",
				Required:      false,
				Nullable:      false,
				AllowEmpty:    true,
				AllowedValues: nil,
			},
			{
				Name:          "max_wait_ms",
				Type:          "int",
				Description:   "Optional bound on the whole call, in milliseconds from its start (no default). Required waits before recording, for the store or a request with no recorded settle instant, respect the bound; if they cannot finish in time, ErrStoreBusy records nothing and a retry is safe. An expired positive bound starts no new SQL, even if the store is free; already-entered SQL may continue. Zero: one-second allowance for immediately available work, store free at once, no lock retries. The wait for the relay hook's ack also ends at the bound, with not_confirmed: once the verdict is recorded decide never returns ErrStoreBusy. A caller with a deadline passes at most its deadline minus 1 s. Omitted: no bound, the store's busy timeout applies. Negative: ErrInvalidFlags.",
				Required:      false,
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: nil,
			},
		},
		ResultFields: append([]FieldDef{
			{Name: "delivery", Type: "string", Description: "delivered: the relay durably acknowledged the verdict before enqueue/write; this is not transport completion, agent receipt, execution or dialog closure. not_confirmed: no ack within decide's wait of at most 1 s (or by the max_wait_ms bound); ask get-permission, at the latest at confirm_by, by when it is delivered or fallen_back. decide never returns fallen_back: such a request is refused with ErrRelayFallenBack, or ErrAlreadyDecided once answered at the pane.", Nullable: false, AllowEmpty: false, AllowedValues: []string{"delivered", "not_confirmed"}},
		}, deliveryFactFields...),
		ErrorNames: []string{
			"ErrAgentCapabilityUnsupported",
			"ErrMissingRequestToken",
			"ErrSpawnNotFound",
			"ErrRelayModeOff",
			"ErrRelayFallenBack",
			"ErrNoOpenPermissionRequest",
			"ErrAlreadyDecided",
			"ErrAmbiguousRequest",
			"ErrInvalidDecision",
			"ErrInvalidFlags",
			"ErrStoreBusy",
		},
	},
	{
		Name:        "get-permission",
		Description: "Get by request_token. Cursor keeps raw permission/plan params. Undecided: decision/decided_at null. Decided may stay open until acked. Delivery isn't proof; verdict/closeout has no response authority.",
		Callable:    true,
		HandleFree:  false,
		Params: []ParamDef{
			{
				Name:          "request_token",
				Type:          "string",
				Description:   "UUIDv4 token identifying the permission_requests row to fetch.",
				Required:      true,
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: nil,
			},
		},
		ResultFields: append([]FieldDef{
			{Name: "request_token", Type: "string", Description: "UUIDv4 token the row is keyed under (echoed back).", Nullable: false, AllowEmpty: false, AllowedValues: nil},
			{Name: "request_id", Type: "int", Description: "Autoincrement primary key of the permission_requests row.", Nullable: false, AllowEmpty: false, AllowedValues: nil},
			{Name: "tool_name", Type: "string", Description: "The supplied tool name (e.g. \"Bash\", \"Write\") or Cursor action title/plan name.", Nullable: false, AllowEmpty: false, AllowedValues: nil},
			{Name: "tool_input", Type: "string", Description: "Raw JSON string, NOT a nested JSON object; consumers parse it themselves. Cursor preserves the complete received permission/plan params envelope byte for byte, including options and absent/null fields, without adding internal context.", Nullable: false, AllowEmpty: true, AllowedValues: nil},
			{Name: "requested_at", Type: "timestamp", Description: "RFC3339 timestamp when the request was recorded.", Nullable: false, AllowEmpty: false, AllowedValues: nil},
			{Name: "decision", Type: "string?", Description: "\"allow\" or \"deny\" once a verdict is recorded; null while undecided, and for a record-pane-answer claiming unknown. A recorded verdict does not authorize a response: read delivery, pane_answer and proof separately.", Nullable: true, AllowEmpty: false, AllowedValues: []string{"allow", "deny"}},
			{Name: "decision_reason", Type: "string?", Description: "Canonical decision-reason string: for deny rows operator / timeout / find_missing / ended (find_missing and ended: the request was still undecided when a shared check marked its spawn missing, or when its spawn ended or was resumed, and is closed); pane (a pane answer through send-keys or a Cursor native choice) and pane_outside (record-pane-answer) describe claims, not ACP delivery, receipt or execution proof. tool_ran records tool execution evidence. Initially null while undecided without an outside claim, and for an allow from decide. Validated Cursor execution proof fills a missing reason with tool_ran while preserving any earlier verdict and non-null reason; this grants no response authority.", Nullable: true, AllowEmpty: false, AllowedValues: []string{"operator", "timeout", "find_missing", "ended", "pane", "pane_outside", "tool_ran"}},
			{Name: "decided_at", Type: "timestamp?", Description: "RFC3339 timestamp when the verdict was written; null while undecided.", Nullable: true, AllowEmpty: false, AllowedValues: nil},
			{Name: "delivery", Type: "string", Description: "delivered: the relay durably acknowledged a verdict before enqueue/write; this is not transport completion, agent receipt, execution or dialog closure. not_confirmed: no ack yet and the hook may still run; it ends by confirm_by and grants no authority to a closed or proven-gone request. fallen_back: no ack, and the hook is gone (or cannot be checked and confirm_by has passed): no answer from the relay reached the agent. While pane_answer is none or intent the request awaits an answer unless acknowledged or closed with its spawn; a pane answer, record-pane-answer or validated execution proof can close it; with sent, outside or tool_ran it is closed. Derived on every read; a request with no recorded settle instant falls back by its relay window plus 2 s.", Nullable: false, AllowEmpty: false, AllowedValues: []string{"delivered", "not_confirmed", "fallen_back"}},
		}, deliveryFactFields...),
		ErrorNames: []string{
			"ErrPermissionRequestNotFound",
		},
	},
	{
		Name:        "record-pane-answer",
		Description: "Record outside answer to fallen-back request; no typing, response authority or proof. Needs read-pane's pane_sha256; early: ErrClaimTooSoon.",
		Callable:    true,
		HandleFree:  false,
		Params: []ParamDef{
			{
				Name:          "request_token",
				Type:          "string",
				Description:   "Token of the permission request answered outside agent-director (as get, get-permission or ErrRelayFallenBack's err_details name it). Accepted only while it has fallen back (its relay hook gone, no verdict acked, no pane answer completed) and no pane answer through send-keys on it is still being sent (else ErrPaneAnswerInProgress); acked or answered at the pane: ErrAlreadyDecided; closed with its spawn: ErrNoOpenPermissionRequest. Its relay hook must have been gone at least 2 s, from the request's hook_gone_at (written now when it has none), or from its confirm_by when earlier and the hook is judged by time (it cannot be checked, or the request has no recorded settle instant); else ErrClaimTooSoon with err_details.not_before (null only while the hook is seen running). The 2 s wait guards against an agent drawing its dialog only after the hook ends, so an earlier pane read may miss it. Once recorded, plain send-keys is no longer refused with ErrRelayFallenBack on its account; without expect_pane_sha256 it is still refused with ErrDialogMaybeOpen until the agent proves the request gone (its proven_gone_at).",
				Required:      true,
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: nil,
			},
			{
				Name:          "as",
				Type:          "string",
				Description:   "How it was answered, as the caller claims: allow, deny, or unknown. Pass unknown unless the answer was seen. Recorded as pane_as, and as decision (null for unknown) with decision_reason pane_outside; never checked and never authorizes a Cursor ACP answer or supplies proof.",
				Required:      true,
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: []string{"allow", "deny", "unknown"},
			},
			{
				Name:          "expect_pane_sha256",
				Type:          "string",
				Description:   "Required. " + paneHashDescription,
				Required:      true,
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: nil,
			},
			paneLinesParam,
		},
		ResultFields: []FieldDef{
			{Name: "request_token", Type: "string", Description: "The request's token (echoed back).", Nullable: false, AllowEmpty: false, AllowedValues: nil},
			{Name: "pane_answer", Type: "string", Description: "Always outside: the request is closed as answered outside agent-director.", Nullable: false, AllowEmpty: false, AllowedValues: nil},
			{Name: "pane_as", Type: "string", Description: "The claim recorded.", Nullable: false, AllowEmpty: false, AllowedValues: []string{"allow", "deny", "unknown"}},
			{Name: "decision", Type: "string?", Description: "The claim when allow or deny; null for unknown.", Nullable: true, AllowEmpty: false, AllowedValues: []string{"allow", "deny"}},
			{Name: "decision_reason", Type: "string", Description: "Always pane_outside.", Nullable: false, AllowEmpty: false, AllowedValues: nil},
		},
		ErrorNames: []string{
			"ErrAgentCapabilityUnsupported",
			"ErrInvalidFlags",
			"ErrPermissionRequestNotFound",
			"ErrSpawnNotFound",
			"ErrNoOpenPermissionRequest",
			"ErrAlreadyDecided",
			"ErrClaimTooSoon",
			"ErrPaneAnswerInProgress",
			"ErrPaneChanged",
			"ErrStoreBusy",
			"ErrTmuxNotAvailable",
			"ErrTmuxCaptureFailed",
			"ErrTmuxUnresponsive",
			"ErrTmuxSessionConflict",
		},
	},
	{
		Name:        "set-notes",
		Description: "Replace/clear Notes.",
		Callable:    true,
		HandleFree:  false,
		Params: []ParamDef{
			{Name: "instance_id", Type: "string", Description: "Id of the row whose Notes will change.", Required: true, Nullable: false, AllowEmpty: false, AllowedValues: nil},
			{Name: "notes", Type: "string", Description: "Replacement text; empty clears. Plain text any caller and the agent can read: never store secrets. See [Notes](https://github.com/gabemahoney/agent-director/blob/main/docs/caller-contract.md#notes).", Required: true, Nullable: false, AllowEmpty: true, AllowedValues: nil},
		},
		ResultFields: []FieldDef{
			{Name: "instance_id", Type: "string", Description: "Id of the row whose Notes write committed.", Nullable: false, AllowEmpty: false, AllowedValues: nil},
		},
		ErrorNames: []string{
			"ErrInvalidFlags",
			"ErrInvalidNotes",
			"ErrSpawnNotFound",
			"ErrStoreBusy",
		},
	},
	{
		Name: "resume",
		Description: "Ended/missing: latest args/env/cwd; new tmux. Claude needs delivery busy_send/typed via call/recorded Template. Cursor history loss fails async; no fallback. No prompt/input/readiness/decisions/proof replay. " + missingNotProofShort + " Cwd best-effort pre-trust unless the row's latest spawn set no_pre_trust; pre-trust failure never fails the resume. Returns instance_id and pre_trust (ok, skipped or failed). Moves to pending with history and its own or resume_from's session id; waiting on report-in (Cursor: verified first prompt) or watched Codex logs before First Input/SessionStart. Plain First Input continues; no new session facts/typing: docs/caller-contract.md#pending-rows-and-startup-screens. Non-timeout error restores the row's prior ended or missing state if applied. Lost tmux reply: success; no restore/retry. ErrTmuxNotAvailable ENVIRONMENT; ErrTmuxSessionCreate LAUNCH FAILURE; preflight unchanged. Timeout: ErrTmuxUnresponsive UNAVAILABLE/transient; the session may have been created and the row stays pending; do not retry until get shows the row ended or missing. Pre-move unchanged: ErrTmuxSessionConflict, human; ErrTmuxUnresponsive (starting/stopping), retry. Held create: restore/refuse. A pending row (a launch in progress): ErrSpawnNotResumable. ErrSessionInUse: live holder. Cursor: keep row/session/transcript/artifacts. " +
			"Fresh: follow kill; survivors: STOP, human (docs/operator-actions.md#inspect-and-end-a-session-by-hand); spawn agent=cursor, project cwd, omit instance_id, same HOME, supported extra_env/template intent. None: personal login/default dirs; dirs don't isolate accounts. Unavailable intent/needs protected data: STOP, human; no saved-env edit/drop credential intent. Saved credential/bad-dir: ErrReservedEnvKey pre-mutation. " +
			"No delegate reply: ErrInternal, possible Launch; get, no retry. ErrInternal: control-character id/unusable recorded name (see kill); log, no tmux/launch.",
		Callable:   true,
		HandleFree: false,
		Params: append([]ParamDef{
			{Name: "delivery", Type: "string", Description: "Claude requires delivery busy_send or typed for this launch only: the call's, else its recorded Template's. None on record, missing or without delivery: ErrDeliveryMissing before writes/launch; state it on the call, or in that Template when applicable. Other agents refuse a supplied setting with ErrDeliveryUnsupported before delegation; leave delivery off the call. Invalid values are ErrInvalidFlags before row lookup.", Required: false, Nullable: false, AllowEmpty: false, AllowedValues: []string{"busy_send", "typed"}},
			{
				Name:          "instance_id",
				Type:          "string",
				Description:   "Id of the finished (ended or missing) Target to resume. For ordinary resume, a covered provider absent from this runtime delegates the whole call to the newest retained compatible covering version by installed_sequence, independent of current. None installed: ErrSpawnNotResumable with err_details.cause covering_version_unavailable and provider; nothing changes, install a covering version and retry. ErrInternal err_details.cause launch_adapter_unavailable means the private launch environment adapter is unavailable; goal_helper_cleanup_unverified means goal-helper process-group cleanup could not be verified. Recovery: docs/caller-contract.md#launch-end-resume-and-reuse. A started delegate without a usable reply gives plain ErrInternal without details: outcome unknown, a Launch may exist; check get, never auto-retry. Sets parent_id from the caller's AGENT_DIRECTOR_INSTANCE_ID. Cursor uses current cursor_path and the latest conversation/protected transcript. Successful creation with a lost tmux create reply returns instance_id and pre_trust for every agent, with no restoration or retry. Delegated outcomes follow docs/caller-contract.md#launch-end-resume-and-reuse. Replay removes parsed session selectors, Claude print mode, cloud controls orphaned by selector removal and the prompt (operands, an unowned -- and what follows; an unknown option's next word counts) without changing stored agent_args. Claude inputs missing a recognized required value get literal filtering only; otherwise options and owned values retain parsed meaning. Altered Claude short clusters are re-encoded only when needed to preserve that meaning; otherwise order and spelling survive.",
				Required:      true,
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: nil,
			},
			{
				Name:          "resume_from",
				Type:          "string",
				Description:   "resume_from (--resume-from on the CLI) is the Source row id in this store. Omitted, empty or equal to instance_id resumes the Target's own current session. A Claude Target can adopt the Source's current session and resolved transcript if the agent, cwd and resolved account folder match. Both earlier launches must be gone and no other live row may hold the session. The Target keeps its settings and busy-send conversation and archives any displaced session. The Source stays unchanged. Only adoption refusals carry err_details.resume_from. ErrJsonlMissing with err_details.cause transcript_empty: the Source transcript is empty. ErrResumeFromMismatch lists differing launch context fields in differs (agent, cwd, account_folder), never paths. ErrSpawnNotResumable causes include resume_from_changed, resume_from_launch_not_gone and covering_version_lacks_resume_from (with provider). Cursor's protected transcript belongs to one instance and life.",
				Required:      false,
				Nullable:      false,
				AllowEmpty:    true,
				AllowedValues: nil,
			},
			{
				Name:          "allow",
				Type:          "[]string",
				Description:   "permissions.allow entries for this Claude launch only; never saved. Caller order retained; CLI flag repeatable. Omitted or empty adds none. Codex/Cursor refuse entries with ErrPermissionsUnsupported after state and any applicable Target session-ID check.",
				Required:      false,
				Nullable:      false,
				AllowEmpty:    true,
				AllowedValues: nil,
			},
		}, agentDefaultParams("Omitted keeps the conversation's only without a delivery switch; see docs/caller-contract.md#launch-end-resume-and-reuse. ", coveredOnlyLaunch)...),
		ResultFields: []FieldDef{
			{Name: "instance_id", Type: "string", Description: "The same id passed in (resume keeps the instance id).", Nullable: false, AllowEmpty: false, AllowedValues: nil},
			{
				Name:          "pre_trust",
				Type:          "string",
				Description:   "What the launch's folder-trust pre-trust did. Cursor grants no trust: failed by default, skipped with no_pre_trust. ok = the folder trust took effect (claude: the entry was written to .claude.json; codex: the launch carries the folder trust and the hook-trust bypass); skipped = pre-trust was off for this launch because the row's latest spawn turned it off with no_pre_trust, so nothing was attempted; failed = pre-trust was attempted and the entry was not written (for a claude agent, the .claude.json file is missing, or could not be read, parsed or written, or CLAUDE_CONFIG_DIR is set but not an absolute path; the file is <CLAUDE_CONFIG_DIR>/.claude.json, CLAUDE_CONFIG_DIR from the row's extra_env only (which holds the value the spawn inherited), and ~/.claude.json if it is not set there; for a codex agent, the row's extra_env sets CODEX_HOME to a path that is not absolute, and the launch carries neither the folder trust nor the hook-trust bypass); the launch still proceeds and the agent may stop at its folder-trust prompt (Claude Code's or Codex's).",
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: []string{"ok", "skipped", "failed"},
			},
		},
		ErrorNames: []string{
			"ErrDeliveryUnsupported",
			"ErrDeliveryMissing",
			"ErrInvalidFlags",
			"ErrCantSend",
			"ErrAgentCapabilityUnsupported",
			"ErrSpawnNotFound",
			"ErrSpawnNotResumable",
			"ErrResumeFromMismatch",
			"ErrSessionInUse",
			"ErrStoreOpen",
			"ErrNoSessionId",
			"ErrPermissionsUnsupported",
			"ErrReservedEnvKey",
			"ErrCwdNotFound",
			"ErrCwdNotADirectory",
			"ErrJsonlMissing",
			"ErrJsonlNeverWritten",
			"ErrTmuxNotAvailable",
			"ErrTmuxSessionCreate",
			"ErrTmuxUnresponsive",
			"ErrTmuxSessionConflict",
			"ErrTemplateMalformed",
			"ErrTemplateUnreadable",
			"ErrTemplateAgentMissing",
			"ErrTemplateNameUnsafe",
		},
	},
	{
		Name:         "sweep",
		Description:  "One bounded snapshot of all agents: liveness, Codex readiness, Codex/Claude turn ends, stale check_permission, display, provisional transcripts, late input proof. No input/answer/restart; only qualified Claude recovery may touch its covered wake. Liveness uses the agent process at its recorded start identity, never children or copied IDs; no process environment is read. A dead agent marks missing (Codex with an end report: ended, not in ids), without tmux. Only an uncheckable or unrecorded process uses tmux (Cursor only if unrecorded), once per recorded socket (else caller's). No session, or (with no recorded pane) no pane with its launch token, marks missing; else an owned session leaves it unverified. Cursor uses its exact gateway: gone overrides pending protections; unknown stays unverified, no tmux fallback. Unusable tmux leaves it unverified; held names are untouched (docs/operator-actions.md). ErrProbeUnsupported: never returned. `missing` is a check's judgement on available evidence, not proof that the agent has exited. Run as the agents' user in their tmux environment: another user, root or another server can mark live rows missing; see kill. " + expireCleanupPointer + " Liveness protects pending launches while launching or within pending_grace_seconds (default 60 s) of launch start, not started_at; an unreadable start is judged at once. Past grace, a running agent with no hook report gets liveness_note unreported: read-pane before send-keys with allow_pending. " + liveRowSequencePointer,
		Callable:     true,
		HandleFree:   false,
		Params:       []ParamDef{},
		ResultFields: sweepResultFields,
		ErrorNames:   []string{"ErrInvalidFlags", "ErrProbeUnsupported", "ErrStoreBusy"},
	},
	{
		Name:         "find-missing",
		Description:  "Sweep alias; same checks/counters/guards/errors. See sweep: liveness, pending grace, same-user/tmux safety.",
		Callable:     true,
		HandleFree:   false,
		Params:       []ParamDef{},
		ResultFields: sweepResultFields,
		ErrorNames:   []string{"ErrInvalidFlags", "ErrProbeUnsupported", "ErrStoreBusy"},
	},
	{
		Name:        "expire",
		Description: expireDescription,
		Callable:    true,
		HandleFree:  false,
		Params: []ParamDef{
			{
				Name:          "older_than",
				Type:          "duration",
				Description:   "Duration override (e.g. `7d`, `2h`). When omitted, defaults.expire_retention_days from config applies.",
				Required:      false,
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: nil,
			},
		},
		ResultFields: []FieldDef{
			{Name: "count", Type: "int", Description: "Number of rows deleted (the length of ids): rows deleted after tmux showed no session of the agent (Gone) and its recorded process was not seen running. Zero is a legitimate result when no row was deleted.", Nullable: false, AllowEmpty: true, AllowedValues: nil},
			{Name: "ids", Type: "[]string", Description: "Sorted IDs of the rows deleted after tmux showed no session of the agent (Gone) and its recorded process was not seen running, each only while the row was unchanged since expire examined it. Never null; [] when none.", Nullable: false, AllowEmpty: true, AllowedValues: nil},
			{Name: "kept", Type: "int", Description: "Number of selected rows kept rather than deleted (the length of kept_ids), for example because the agent's process or a session of the agent (its own, or a leftover of an earlier launch) may still run, tmux could not be checked or answered from a different server, the run's tmux time budget (sweep_budget_seconds) was spent, the row changed after it was examined, or its recorded tmux session name cannot be used (kept on every run, before any other check, with no tmux call).", Nullable: false, AllowEmpty: true, AllowedValues: nil},
			{Name: "kept_ids", Type: "[]string", Description: "Sorted IDs of the selected rows kept rather than deleted, each reported with its reason in the trail (ad.expire.kept). A row whose recorded tmux session name cannot be used (empty, a control character, or a character tmux stores differently) is kept on every run, before any other check, with no tmux call and a reason of its own; removing it is a human's decision (see docs/operator-actions.md). tmux problems and a failed delete of one row never fail the run: the row is kept. A failed read of the selected rows fails the run. A row another caller removed first is in neither list. Never null; [] when none.", Nullable: false, AllowEmpty: true, AllowedValues: nil},
		},
		ErrorNames: []string{"ErrInvalidFlags"},
	},
	{
		Name:        "make-template",
		Description: "Save ~/.config/agent-director/templates/NAME.toml. Refuse template/instance_id/tmux_session_name/reuse_finished. Claude needs delivery busy_send or typed.",
		Callable:    true,
		HandleFree:  false,
		Params: append([]ParamDef{
			{Name: "delivery", Type: "string", Description: "Store delivery = busy_send or typed. An invalid value is ErrTemplateMalformed. A named non-Claude agent refuses it with ErrDeliveryUnsupported; leave delivery off the call. With typed, any Agent Default is ErrCantSend agent_not_covered, even without an agent. A named Claude agent requires it (ErrDeliveryMissing before writes); an agent-less Template may omit it, storing no key.", Required: false, Nullable: false, AllowEmpty: false, AllowedValues: []string{"busy_send", "typed"}},
			{
				Name:          "name",
				Type:          "string",
				Description:   "Template name. Must be filename-safe (no path separators, no leading dot, no `..`).",
				Required:      true,
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: nil,
			},
			{
				Name:          "cwd",
				Type:          "string",
				Description:   "Bake a default cwd into the template. Per-call cwd overrides.",
				Required:      false,
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: nil,
			},
			{
				Name:          "agent",
				Type:          "string",
				Description:   "Bake the template's agent: claude (Claude Code), codex (Codex) or cursor (Cursor fresh Linux ACP), case-sensitive; empty or absent means none, and no agent key is stored. An unrecognized value is refused with ErrTemplateMalformed. Experimental agents require an install opt-in. A non-empty agent_args needs an agent (ErrTemplateAgentMissing): the arguments belong to it. A codex, cursor or pane-only template with any allow, deny or ask entry is refused with ErrPermissionsUnsupported. A spawn that names no agent takes the template's.",
				Required:      false,
				Nullable:      false,
				AllowEmpty:    true,
				AllowedValues: []string{"claude", "codex", "cursor", ""},
			},
			{
				Name:          "relay_mode",
				Type:          "string",
				Description:   "Bake a default relay_mode (on/off). Pane-only templates refuse on. If the resolved spawn is pane-only, empty defaults to off. Per-call relay_mode (--relay-mode on the CLI) overrides.",
				Required:      false,
				Nullable:      false,
				AllowEmpty:    true,
				AllowedValues: []string{"on", "off", ""},
			},
			{
				Name:          "agent_args",
				Type:          "[]string",
				Description:   "Default launch arguments for the Template. Per-call agent_args (on the CLI, spawn's arguments after --) REPLACES the list but keeps the same pane-only agent's Template settings listed in docs/experimental.md. Bare words before that separator are ErrInvalidFlags. An empty CLI tail keeps the template args. Cursor uses spawn's supported model/mode/initial-prompt subset. Unsupported or malformed arguments return ErrSpawnDeniedFlag before writing. Pane-only Templates may include one split --model ID or leave it for spawn to supply. Custom-model selectors are refused.",
				Required:      false,
				Nullable:      false,
				AllowEmpty:    true,
				AllowedValues: nil,
			},
			{
				Name:          "extra_env",
				Type:          "map[string]string",
				Description:   "Bake env-var entries. Per-call extra_env (--extra-env on the CLI) merges by key; per-call wins on collision. A key spawn would refuse is refused here by the same check with ErrReservedEnvKey, never rewritten, and no file is written: the reserved names AGENT_DIRECTOR_* and HOME with any value (set an absolute CLAUDE_CONFIG_DIR (Claude Code) or CODEX_HOME (Codex) to give the agent its own config), and a key that is not a valid env-var name (empty, or containing '=' or a NUL byte; the message says which). Cursor templates additionally refuse explicit CURSOR_API_KEY or AGENT_CLI_CREDENTIAL_STORE, even empty, and require nonempty absolute, lexically clean CURSOR_CONFIG_DIR/CURSOR_DATA_DIR paths without control bytes. These directories select configuration/data with existing personal login, without account isolation. Pane-only templates additionally refuse their credential, configuration and home selectors with ErrReservedEnvKey, even empty; these agents keep the invoking HOME. Agent-independent templates defer agent-specific checks until the effective agent is resolved at spawn, when inherited entries are checked too.",
				Required:      false,
				Nullable:      false,
				AllowEmpty:    true,
				AllowedValues: nil,
			},
			{
				Name:          "label",
				Type:          "[]string",
				Description:   "Bake label k=v entries. Per-call label merges by key; per-call wins on collision.",
				Required:      false,
				Nullable:      false,
				AllowEmpty:    true,
				AllowedValues: nil,
			},
			{
				Name:          "allow",
				Type:          "[]string",
				Description:   "Bake permissions.allow entries. Per-call allow CONCATENATES (does not replace).",
				Required:      false,
				Nullable:      false,
				AllowEmpty:    true,
				AllowedValues: nil,
			},
			{
				Name:          "deny",
				Type:          "[]string",
				Description:   "Bake permissions.deny entries. Per-call deny CONCATENATES.",
				Required:      false,
				Nullable:      false,
				AllowEmpty:    true,
				AllowedValues: nil,
			},
			{
				Name:          "ask",
				Type:          "[]string",
				Description:   "Bake permissions.ask entries. Per-call ask CONCATENATES.",
				Required:      false,
				Nullable:      false,
				AllowEmpty:    true,
				AllowedValues: nil,
			},
			{
				Name:          "overwrite",
				Type:          "bool",
				Description:   "Replace any existing template at this name atomically. Default false refuses an existing template.",
				Required:      false,
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: nil,
			},
		}, agentDefaultParams("Bakes a default; a per-call value overrides. ", coveredOnlyTemplate)...),
		ResultFields: []FieldDef{
			{Name: "path", Type: "string", Description: "Absolute path of the written template file.", Nullable: false, AllowEmpty: false, AllowedValues: nil},
		},
		ErrorNames: []string{
			"ErrDeliveryUnsupported",
			"ErrDeliveryMissing",
			"ErrTemplateNameUnsafe",
			"ErrTemplateExists",
			"ErrStoreOpen",
			"ErrTemplateMalformed",
			"ErrTemplateAgentMissing",
			"ErrSpawnDeniedFlag",
			"ErrAgentSettingRefused",
			"ErrExperimentalAgentDisabled",
			"ErrAgentCapabilityUnsupported",
			"ErrPermissionsUnsupported",
			"ErrReservedEnvKey",
			"ErrCantSend",
		},
	},
	{
		Name:        "list",
		Description: "Light rows; other fields: get-many. Filters AND then limit; check fixed IDs. Unordered.",
		Callable:    true,
		HandleFree:  false,
		Params: []ParamDef{
			{
				Name:          "state",
				Type:          "[]string",
				Description:   "Filter by state. Multiple values OR together. Comma-separated on CLI; JSON array via MCP. Values are case-sensitive. An unknown value refuses the entire call with `ErrInvalidFlags`, naming the value and accepted states. A row matches when its state or its displayed_state is one of the values, so `working` keeps a working row that shows `idle_screen`, and `idle_screen` keeps it too; `needs_intelligence` is accepted and matches only a row showing it. Applied before limit. Selection uses stored state/display facts; checks retain those IDs even after a state change.",
				Required:      false,
				Nullable:      false,
				AllowEmpty:    true,
				AllowedValues: nil,
			},
			{
				Name:          "label",
				Type:          "[]string",
				Description:   "Filter by label k=v. Repeatable on CLI; each entry must contain a literal `=`. Multiple entries AND together.",
				Required:      false,
				Nullable:      false,
				AllowEmpty:    true,
				AllowedValues: nil,
			},
			{
				Name:          "parent",
				Type:          "string",
				Description:   "Filter by parent_id exact match.",
				Required:      false,
				Nullable:      false,
				AllowEmpty:    true,
				AllowedValues: nil,
			},
			{
				Name:          "cwd",
				Type:          "string",
				Description:   "Filter by canonicalized cwd exact match.",
				Required:      false,
				Nullable:      false,
				AllowEmpty:    true,
				AllowedValues: nil,
			},
			{
				Name:          "tmux_session_name",
				Type:          "string",
				Description:   "Filter by tmux session name exact match. Returns any live or ended row whose tmux_session_name equals the value byte-for-byte; correlation across re-uses, not uniqueness enforcement. " + olderServeUndecoded + ", so list is not filtered by session name.",
				Required:      false,
				Nullable:      false,
				AllowEmpty:    true,
				AllowedValues: nil,
			},
			{
				Name:          "limit",
				Type:          "int",
				Description:   "Cap result count. 0 / omitted means no cap. A negative value is refused (ErrInvalidFlags).",
				Required:      false,
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: nil,
			},
		},
		ResultFields: []FieldDef{
			{Name: "spawns", Type: "[]Spawn", Description: "Matching Light Rows; empty array when none match (never null). State filtering occurs before limit; checks retain the selected IDs even if their state changes. Every row carries exactly instance_id (string, stable row id), state (string, as status: pending, waiting, working, ask_user, check_permission, ended or missing), labels (object of caller-supplied string key/value pairs), agent (string, the agent it runs), family_state (string: working or waiting), state_changed_at (timestamp) and prompt_marker (object or null). parent_id (string) is omitted for a root row; displayed_state (string: idle_screen or needs_intelligence) is present only while a Displayed State shows; integration_mode (string: pane_only) is present only on Droid and OpenCode rows. Read any other field with get-many (or get). Each row has the same meaning of pending: a launch (spawn, reuse or resume) in progress whose agent has not reported in; a resumed pending row keeps history and records its own session id or the Source's current session id. " + codexReadinessText + " `missing` is a check's judgement on available evidence, not proof that the agent has exited. With [state] settle_ms set, a hook-written state or readiness move settles; state_changed_at follows raw state. Commands (send-keys, decide, pause, resume, kill, sweep/find-missing, expire, spawn) keep raw-state guards. displayed_state is report-only, beside state: idle_screen marks a working Claude or Codex row whose own pane stayed unchanged across successful checks for its configured idle-screen timeout; quiet work can qualify, so look before acting. Entering or clearing the display settles on checks. Nothing infers needs_intelligence yet. A permission request never shows needs_intelligence. Find open prompts through Outstanding Prompts in docs/permissions.md. " + familyStateText + " Each row carries state_changed_at (timestamp): " + stateChangedAtText + " Each row carries an always-present nullable prompt_marker object: count (int), the number of distinct outstanding relay-on and relay-off prompts in the whole stored Family, and owner_ids ([]string), each owner once ordered by its oldest counted prompt then instance_id. The empty marker is {count: 0, owner_ids: []}. A busy Family read leaves all markers null (unknown, never an all-clear); read again. Earlier row facts stand; other errors fail the call. Raw-live owners (neither ended nor missing) reach ancestors through retained ended/missing intermediates. Filters and limit never narrow Family membership; parent filtering returns direct children, each with its own marker. Markers follow all rows' own request readings and may differ if facts change. See docs/caller-contract.md \"Permission relay\" for recovery and tokenless answers. The marker changes no state filter or family_state.", Nullable: false, AllowEmpty: true, AllowedValues: nil},
		},
		ErrorNames: []string{
			"ErrInvalidFlags",
			"ErrListInvalidLabel",
			"ErrStoreBusy",
		},
	},
	{
		Name:        "list-subagents",
		Description: "Its subagent records; tracked status.",
		Callable:    true,
		HandleFree:  false,
		Params: []ParamDef{
			{
				Name:          "instance_id",
				Type:          "string",
				Description:   "Id of the Spawn whose subagents to list.",
				Required:      true,
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: nil,
			},
		},
		ResultFields: []FieldDef{
			{Name: "tracked", Type: "bool", Description: "Whether the row's launch registered subagent tracking: false for a row launched before subagent tracking existed, which has no records, and false for a row whose launch registers no subagent events; pane-only agents always return false and an empty subagents list; true for any other row.", Nullable: false, AllowEmpty: true, AllowedValues: nil},
			{Name: "subagents", Type: "[]object", Description: subagentsDescription, Nullable: false, AllowEmpty: true, AllowedValues: nil},
		},
		ErrorNames: []string{
			"ErrInvalidFlags",
			"ErrSpawnNotFound",
		},
	},
	{
		Name:        "pause",
		Description: "Pane-only: ErrAgentCapabilityUnsupported. Ended/missing: no-op. " + missingNotProofShort + " Covered live/busy Codex: identity-checked SIGTERM, session kept; ErrSpawnNotPausable (cause, signal_sent). Uncovered waiting: `/exit`, await `ended` (pause.timeout_seconds). ErrPauseTimeout/ErrSubmissionUnconfirmed: check get/read-pane; `/exit` may be unsubmitted, no blind retry. Codex end report + exit ends row before keys/in wait. Send-keys guards; ErrDialogMaybeOpen: answer it, send-keys `/exit`+expect_pane_sha256, or kill. ErrTmuxSendKeys (GONE: only it means no session), ErrTmuxUnresponsive (UNAVAILABLE), ErrTmuxSessionConflict (CONFLICT), ErrTmuxNotAvailable (ENVIRONMENT). " + unusableNamePointer,
		Callable:    true,
		HandleFree:  false,
		Params: []ParamDef{
			{
				Name:          "instance_id",
				Type:          "string",
				Description:   "Id of the Spawn to pause.",
				Required:      true,
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: nil,
			},
			{Name: "only_if_waiting", Type: "bool", Description: "Pause only an agent proven waiting with no turn pending. Covered Agents only: true for any other agent is refused with ErrSpawnNotPausable, err_details cause agent_not_covered, and nothing is ended. On a Covered Agent one store transaction checks its raw state and delivery records: a state other than waiting is ErrSpawnNotPausable cause not_waiting (err_details observed_state holds that state), and input it has not started, a prompt with incomplete output or a pending force is cause turn_pending; either changes nothing and can be retried. Otherwise pause claims the Launch, so no input is issued to it after the claim, and ends the agent keylessly; Held Messages stay Held. With or without this option, a pause of a Launch whose claim stands signals nothing and gets the claim's answer: pause_in_progress, pause_uncertain, or the claiming pause's recorded exit_uncertain (signal_sent true) or failure (its cause, or pause_uncertain); a claim abandoned before its signal intent is instead released and the pause goes on as if none stood. Once the agent's exit is known (the claim ended, or recorded paused) or, with this option, the Launch ended with no claim, pause of a finished row is a no-op and of a live row finishes the shutdown with no signal. The claim and its fence end only at Launch End with exit evidence (kill establishes it) or a new Launch, judged on its own. Table: docs/caller-contract.md#standing-pause-claims. false or omitted: today's pause, which signals only while no claim stands.", Nullable: false, AllowEmpty: false},
		},
		ResultFields: []FieldDef{},
		ErrorNames: []string{
			"ErrInvalidFlags",
			"ErrAgentCapabilityUnsupported",
			"ErrSpawnNotFound",
			"ErrSpawnNotPausable",
			"ErrSubmissionUnconfirmed",
			"ErrSendKeysWhileRelayed",
			"ErrRelayFallenBack",
			"ErrDialogMaybeOpen",
			"ErrPauseTimeout",
			"ErrTmuxNotAvailable",
			"ErrTmuxSendKeys",
			"ErrTmuxUnresponsive",
			"ErrTmuxSessionConflict",
		},
	},
	{
		Name:        "serve",
		Description: "MCP (JSON-RPC stdio): CLI verbs except `hook`, `serve`, `trail-emit`, `cursor-host`, `tool-guard`.",
		Callable:    false,
		HandleFree:  false,
		Params: []ParamDef{
			{
				Name:          "stdio",
				Type:          "bool",
				Description:   "Enter the stdio MCP loop.",
				Required:      true,
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: nil,
			},
		},
		ResultFields: []FieldDef{},
		ErrorNames:   []string{"ErrInvalidFlags"},
	},
	{
		Name:        "version",
		Description: "JSON: {version, commit, config_dir}. --version, -v.",
		Callable:    true,
		HandleFree:  true,
		Params:      []ParamDef{},
		ResultFields: []FieldDef{
			{
				Name:          "version",
				Type:          "string",
				Description:   "Human-readable version stamp from `git describe --tags --always --dirty` at build time. \"dev\" for unstamped builds.",
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: nil,
			},
			{
				Name:          "commit",
				Type:          "string",
				Description:   "Full git SHA the binary was built from. \"unknown\" for unstamped builds.",
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: nil,
			},
			{
				Name:          "config_dir",
				Type:          "string",
				Description:   "Directory the binary keeps agent-director's files in: \"~/.config/agent-director\", unexpanded, for every HOME.",
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: nil,
			},
		},
		ErrorNames: []string{},
	},
	{
		Name:        "trail-emit",
		Description: "Emit ad.* trail event (relay-attempt sub-verb), without state.db.",
		Callable:    false,
		HandleFree:  false,
		Params: []ParamDef{
			{
				Name:          "sub_verb",
				Type:          "string",
				Description:   "Sub-verb to invoke. Currently: relay-attempt.",
				Required:      true,
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: nil,
			},
			{
				Name:          "token",
				Type:          "string",
				Description:   "request_token. Required.",
				Required:      true,
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: nil,
			},
			{
				Name:          "endpoint",
				Type:          "string",
				Description:   "target_endpoint (URL or socket path). Required.",
				Required:      true,
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: nil,
			},
			{
				Name:          "outcome",
				Type:          "string|int",
				Description:   "3-digit HTTP status code (100-599, emitted as integer) or named error class: connection_refused, timeout, dns_failure (emitted as string). Required.",
				Required:      true,
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: []string{"connection_refused", "timeout", "dns_failure"},
			},
			{
				Name:          "bytes_sent",
				Type:          "int",
				Description:   "Bytes sent. Default 0. A negative value is refused (ErrInvalidFlags).",
				Required:      false,
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: nil,
			},
			{
				Name:          "bytes_received",
				Type:          "int",
				Description:   "Bytes received. Default 0. A negative value is refused (ErrInvalidFlags).",
				Required:      false,
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: nil,
			},
			{
				Name:          "instance_id",
				Type:          "string",
				Description:   "instance_id. Required.",
				Required:      true,
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: nil,
			},
		},
		ResultFields: []FieldDef{},
		ErrorNames:   []string{"ErrInvalidFlags", "ErrTrailWrite"},
	},
	{
		Name:        "cursor-host",
		Description: "Internal CLI-only Cursor ACP pane gateway.",
		Callable:    false,
		HandleFree:  false,
		Params: []ParamDef{
			{Name: "runtime", Type: "string", Description: "Selected Cursor executable (internal).", Required: true},
			{Name: "runtime_args", Type: "string", Description: "Validated Cursor model argv as JSON (internal)."},
			{Name: "initial_prompt", Type: "string", Description: "Fresh initial prompt (internal)."},
			{Name: "load_session", Type: "string", Description: "Latest saved conversation to load, checked against the owned row (internal)."},
			{Name: "requested_mode", Type: "string", Description: "Validated startup session mode to confirm before prompt admission (internal)."},
		}, ResultFields: []FieldDef{}, ErrorNames: []string{},
	},
	{
		Name:        "tool-guard",
		Description: "Internal CLI-only PreToolUse guard.",
		Callable:    false,
		HandleFree:  false,
		Params: []ParamDef{
			{Name: "path_entries", Type: "[]string", Description: "One or more absolute paths after the required -- separator; tool-guard must be the first argument. Stable across executable upgrades.", Required: true},
			{Name: "stdin", Type: "json", Description: "One PreToolUse object. Silent exit 0 means no decision; exit 2 blocks with one fixed stderr line. Never stdout or a JSON decision.", Required: true},
		}, ResultFields: []FieldDef{}, ErrorNames: []string{},
	},
	{
		Name:        "hook",
		Description: "Internal: row's hooks write; others: ad.hook.ignored. Lifecycle: exit 0 (fail-open); Claude context callbacks forward command exit status.",
		Callable:    false,
		HandleFree:  false,
		Params: []ParamDef{
			{
				Name:          "stdin",
				Type:          "json",
				Description:   "Agent hook payload (hook_event_name, transcript_path, tool_name, reason, ...).",
				Required:      true,
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: nil,
			},
			{
				Name:          "agent",
				Type:          "string",
				Description:   "The agent whose hook this is. Absent: claude. Any other value is a hook failure (fail-open; a relayed PermissionRequest is denied).",
				Required:      false,
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: []string{"claude", "codex", "cursor"},
			},
			{
				Name:          "timeout",
				Type:          "int",
				Description:   "The per-hook timeout, in seconds, spawn wrote for this hook in the agent's settings (the PermissionRequest entry: the relay window). The relay hook's kill instant is its start plus it; the write budget ends 2 s before it. A final parent/deadline check suppresses late output; a late or uncertain commit may retain acknowledgement without an answer. Absent, unparseable or not positive: the loaded config's relay.timeout_seconds.",
				Required:      false,
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: nil,
			},
			{
				Name:          "context_source",
				Type:          "string",
				Description:   "Internal native Claude capacity callback: statusLine or subagentStatusLine, set automatically by spawn. Absent or empty: ordinary lifecycle hook handling.",
				Required:      false,
				Nullable:      false,
				AllowEmpty:    true,
				AllowedValues: []string{"statusLine", "subagentStatusLine"},
			},
			{
				Name:          "context_forward",
				Type:          "string",
				Description:   "Internal original Claude status-line command, encoded as unpadded standard base64 by spawn. Native capacity callbacks preserve its stdin, stdout, stderr and exit status. Absent or empty: no command to forward.",
				Required:      false,
				Nullable:      false,
				AllowEmpty:    true,
				AllowedValues: nil,
			},
			{
				Name:          "claude_startup_rewake",
				Type:          "bool",
				Description:   "Internal Claude startup/resume SessionStart re-wake, set automatically by spawn. Uses ordinary busy-send delivery; exit 2 only after a complete prompt on stderr. Absent or false: ordinary hook handling.",
				Required:      false,
				Nullable:      false,
				AllowEmpty:    false,
				AllowedValues: nil,
			},
		},
		ResultFields: []FieldDef{},
		ErrorNames:   []string{},
	},
}

// CallableVerbs returns the subset of Verbs that the pkg/api.Client
// exposes as synchronous methods. help, serve, and hook are excluded:
// help is informational and rendered cmd-side; serve is a long-running
// server (not a one-shot verb); hook is SRD §3.2 fail-open. The internal
// trail-emit, cursor-host and tool-guard entry points are excluded too.
// Library callers wanting the verb list iterate this slice directly.
func CallableVerbs() []VerbDef {
	out := make([]VerbDef, 0, len(Verbs))
	for _, v := range Verbs {
		if v.Callable {
			out = append(out, v)
		}
	}
	return out
}

// HandleFreeVerbs returns the subset of Verbs that can be invoked without
// a *pkg/api.Client handle. SR-2.1: this is the single source of truth
// for handle-free dispatch — used by downstream language bindings (e.g. the
// TS subprocess client's version() call) to bypass the open-client
// requirement for verbs that don't need session state.
func HandleFreeVerbs() []VerbDef {
	out := make([]VerbDef, 0, len(Verbs))
	for _, v := range Verbs {
		if v.HandleFree {
			out = append(out, v)
		}
	}
	return out
}

// Lookup returns the VerbDef registered under name. The second return is
// false when no verb with that name exists.
func Lookup(name string) (VerbDef, bool) {
	for _, v := range Verbs {
		if v.Name == name {
			return v, true
		}
	}
	return VerbDef{}, false
}
