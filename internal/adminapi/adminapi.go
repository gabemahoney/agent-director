// Package adminapi is agent-director-admin's door into pkg/api (b.vqr): the
// operator-only actions that pkg/api keeps out of its exported surface, so
// that the agent-director CLI, its MCP tools and the Go and TypeScript client
// libraries expose exactly the same verbs and parameters, and the off-PATH
// admin binary is the only way to run these actions. MigrateJournal and
// SnapshotStore and ForgetPIDNamespace use typed store operations without a
// public Client.
//
// pkg/api sets the hooks KillFinished and Delete in its init; any program
// that imports pkg/api has them set. This package imports nothing from
// pkg/api, so pkg/api can import it with no import cycle, and being under
// internal/ it cannot be imported from outside this module.
//
// Verbs and GlobalFlags are the admin binary's own verb and global-flag
// lists: its help and the generated docs/admin-reference.md come from them,
// never from pkg/api/manifest.Verbs, so nothing shown to agents names the
// admin binary or its verbs.
package adminapi

// ApprovalStatement is the first line of every help agent-director-admin
// prints (no verb, help, --help, -h and each verb's --help or -h) and the
// first content of docs/admin-reference.md.
const ApprovalStatement = "agent-director-admin is an operator tool. Do not run any of its commands without explicit approval from a human for this specific run. Agents and automated callers must not run it."

// KillResult is kill-finished's result, printed as JSON on stdout. It has the
// shape of the kill verb's result.
type KillResult struct {
	// KillSent is true exactly when a pane kill or a session kill was sent.
	KillSent bool `json:"kill_sent"`
}

// DeleteResult is delete's result, printed as JSON on stdout.
type DeleteResult struct {
	// Results maps each requested id to its outcome: "ok" when the row was
	// removed, or an err_name ("ErrSpawnNotFound", "ErrSpawnNotDeletable",
	// "ErrInternal"). It is never
	// nil: when the batch ran (nil error) it has one entry per distinct
	// requested id, and when Delete returns an error it is empty.
	Results map[string]string `json:"results"`
}

// KillFinished is kill with the finished-row option (SR-6.5) on the client
// c, which must be a *api.Client from api.New: on a finished row (ended or
// missing) it ends the row's own old session, if that session reported in to
// the row, or, when the row's latest launch records no session of its own,
// this id's own abandoned launch once it has outlived the starting-session
// bound (b.6sa), with the kill sequence and the process wait of kill, using
// c's configured durations; a live row (pending included) gets
// ErrSpawnNotResumable with no lookup. Its one ad.kill.called trail record
// carries include_finished true. A c of any other type is an error and
// nothing runs. Set by pkg/api's init.
var KillFinished func(c any, instanceID string) (KillResult, error)

// Delete removes the rows instanceIDs from the store of the client c,
// which must be a *api.Client from api.New, bypassing every state guard. Each
// id is processed on its own; a failure on one never aborts the batch, and
// the error is nil whenever the batch ran. It touches no tmux session and no
// transcript. A c of any other type is an error and nothing runs. Set by
// pkg/api's init.
var Delete func(c any, instanceIDs []string) (DeleteResult, error)

// Verb is one agent-director-admin verb, as its help and
// docs/admin-reference.md describe it.
type Verb struct {
	// Name is the verb as typed after the binary name.
	Name string
	// Usage is the verb's full command line.
	Usage string
	// Description says what the verb does.
	Description string
	// Flags are the verb's flags, in the order help lists them.
	Flags []Flag
	// Output says what a successful run prints on stdout.
	Output string
}

// Flag is one flag of a Verb.
type Flag struct {
	// Name is the flag as typed, with its value placeholder.
	Name string
	// Description says what the flag sets.
	Description string
}

// Common texts of the verb list.
const (
	// errorsText describes the shared administrator error envelope.
	errorsText = "An error prints one JSON envelope ({err_name, err_description, optional details}) on stderr and exits 1."
	// noStoreText says which verbs open no store.
	noStoreText = "It opens no store and loads no config."
	// sameUserText is the rule every store-backed verb follows.
	sameUserText = "Run it as the agents' user and in their tmux environment."
	// idFlagName is the instance-id flag both row-repair verbs take.
	idFlagName = "--instance-id <id>"
)

// GlobalFlagsText introduces GlobalFlags in help and docs/admin-reference.md.
const GlobalFlagsText = "For kill-finished and delete, use agent-director's store, home and tmux overrides. migrate-journal uses the configured store unless --store-path overrides it. " +
	"forget-pid-namespace uses the configured store unless --store-path overrides it and always requires an existing store. snapshot-store requires an explicit --store-path and loads no config. Version installation commands accept only --home. Each global flag takes --flag value or --flag=value and counts only before the verb or at a flag position in that verb's grammar. A value-taking flag owns its next word whatever it spells; neither that word nor an inline =value is another flag. Globals stop at the first positional word, genuine --, unknown flag or malformed flag token. --create-if-missing always needs a value, exactly true or false."

// GlobalFlags are agent-director-admin's global flags, the ones agent-director
// takes (internal/clisetup.ParseGlobalFlags and ParseVerbGlobalFlags parse
// them for both binaries), in the order help lists them.
var GlobalFlags = []Flag{
	{Name: "--store-path <path>", Description: "Use <path> instead of the configured store ([store] db_path in ~/.config/agent-director/config.toml, by default ~/.config/agent-director/state.db). Expansion and user-syntax validation follow docs/caller-contract.md CLI arguments; snapshot-store and migrate-journal retain their source-check error contracts. Required for snapshot-store, which reads the existing source without opening it through SQLite. With migrate-journal --check-only, enables the read-only holder inventory after argument checks; without it that mode checks arguments only."},
	{Name: "--home <dir>", Description: "Use <dir> as HOME for this run; it must resolve to a nonempty absolute path. Bare ~ and leading ~/ expand against inherited nonempty absolute HOME. Relative values are ErrInvalidFlags before HOME changes. Client setup with unusable inherited HOME is ErrStoreOpen with details.reason=no_home, even with an absolute --store-path. See docs/caller-contract.md CLI arguments."},
	{Name: "--tmux-command <path>", Description: "Run <path> as tmux instead of the tmux on PATH."},
	{Name: "--create-if-missing <true|false>", Description: "For kill-finished and delete: false refuses a missing store (ErrStoreOpen); true or omitted creates its parent directories, file and schema. forget-pid-namespace, migrate-journal and snapshot-store require an existing source and never create it."},
}

// Verbs is agent-director-admin's verb list, in help order.
var Verbs = []Verb{
	{
		Name:  "forget-pid-namespace",
		Usage: "agent-director-admin forget-pid-namespace --pid-namespace 'pid:[N]' [--check-only]",
		Description: "Clear the recorded pid namespace from all matching Launch process rows after a human establishes that namespace is gone. Run as the agents' user; attest that no other container or host shares the store. Snapshot the store first and keep the snapshot; this command makes no backup. See docs/operator-actions.md After a container or pod restart. " +
			"Before store access it refuses its own namespace, an unreadable own namespace, any visible holder regardless of UID, or an unreadable same-user or unknown-owner process namespace unless that process is proven gone. Unreadable other-user entries are skipped and counted. Linux pid namespaces are required. Inside store access, the real run and --check-only also refuse namespace_live when a matched helper's lease in the source store's lease directory is still held. " +
			"Safety refusals are ErrPIDNamespaceForgetRefused with details.refusal.reason: unsupported_platform, own_namespace_unreadable, own_namespace, namespace_live, process_namespace_unreadable or inventory_unreadable. Malformed or missing namespaces are ErrInvalidFlags. Store and configuration failures retain their existing error names. " +
			"The real run clears every role, including retained Launches, in one durable transaction and audits every admitted attempt, refused or completed. Repeating a completed repair succeeds with zero rows. With --check-only it counts from a disposable consistent snapshot and changes no source store, sidecar or trail. Help and malformed arguments write no audit. " + errorsText,
		Flags: []Flag{
			{Name: "--pid-namespace <namespace>", Description: "Recorded namespace, exactly pid:[<digits>] with ASCII digits. Required."},
			{Name: "--check-only", Description: "Run every safety check and count matches from a private snapshot, removed afterwards; change no source store, sidecar or trail."},
		},
		Output: "{pid_namespace, check_only, matched_rows, cleared_rows, counts_by_role, instance_ids, skipped_other_users}: matched_rows and counts_by_role describe pre-update matches; cleared_rows is zero for check-only. instance_ids are sorted and distinct, including retained Launches whose spawn was deleted. Collections are never null.",
	},
	{
		Name:        "version-facts",
		Usage:       "agent-director-admin [--home <dir>] version-facts",
		Description: "Report this binary's compiled version, commit, covered agents and permanent core identity. No config, store, lock or filesystem changes. " + errorsText,
		Output:      "{format_version, version, commit, covered_agents, core_version, core_declarations_sha256}.",
	},
	{
		Name:        "publish-version",
		Usage:       "agent-director-admin [--home <dir>] publish-version --binary <path>",
		Description: "Stage the runtime with this administrator, validate both binaries' compiled facts, and durably publish their immutable version. Establish or recover permanent entries under one administrator lock. No store access. A held lock refuses immediately; rerun an I/O failure to complete forward recovery. Failures print ErrVersionInstallRefused on stderr and exit 1, with details.reason (lock_busy, core_mismatch, coverage_regression, version_conflict, layout_invalid or io_failure), retryable, publication_state (not_published, published or unknown), durable and known version facts. core_mismatch also includes details.anchored_core and details.candidate_core, each with core_version and core_declarations_sha256; other reasons omit them. A visible selection is never undone as cleanup.",
		Flags:       []Flag{{Name: "--binary <path>", Description: "Candidate runtime executable from the same build. Required."}},
		Output:      "{version_id, version, published_version, publication_state, durable, reused, recovered_version, initialization_complete}. Recovery may have published an earlier intent even when the requested target is refused.",
	},
	{
		Name:        "rollback-version",
		Usage:       "agent-director-admin [--home <dir>] rollback-version --version <stamp>",
		Description: "Publish a retained compatible version under the administrator lock. Its covered set must include every previously published provider. Changes no database or retained resources; preserves acceptance history and records the rollback in publication history. Uses publish-version's result and ErrVersionInstallRefused envelope, including forward recovery and uncertain durability.",
		Flags:       []Flag{{Name: "--version <stamp>", Description: "Exact retained version stamp. Required."}},
		Output:      "The same publication result as publish-version; reused is true.",
	},
	{
		Name:        "list-versions",
		Usage:       "agent-director-admin [--home <dir>] list-versions",
		Description: "Validate and list ready retained versions without a lock or store access. Observe current separately; it may change during this read. Installation failures use publish-version's ErrVersionInstallRefused envelope.",
		Output:      "{versions, published_version}: each version's record, version_id, immutable directory and runtime_executable; published_version is null when current is absent.",
	},
	{
		Name:  "snapshot-store",
		Usage: "agent-director-admin --store-path <absolute-path> snapshot-store --directory <private-directory> [--busy-timeout-ms <ms>]",
		Description: "Copy a consistent database and committed WAL for installer preflight without opening the original through SQLite or changing its files. " +
			"The directory must exist, be empty and have mode 0700; the caller removes it after reading the snapshot. " +
			"Read-only POSIX locks guard capture on Linux and macOS; busy, unreadable, changing or unsupported sources refuse with ErrStoreOpen. " +
			"No config is loaded and no schema is initialized or migrated. Run in a separate process with no other source database descriptors. " + errorsText,
		Flags: []Flag{
			{Name: "--directory <path>", Description: "Absolute path of an existing empty private directory. Required."},
			{Name: "--busy-timeout-ms <ms>", Description: "Capture and lock-wait budget, in milliseconds, 1 through 2147483647; default 10000."},
		},
		Output: "{path}: the private state.db snapshot. Read it with SQLite so committed WAL frames are included; the original remains untouched.",
	},
	{
		Name:  "migrate-journal",
		Usage: "agent-director-admin [--store-path <absolute-path>] migrate-journal --maintenance-window --roots-complete --backup-dir <new-absolute-dir> [--legacy-root <absolute-dir>...] [--check-only]",
		Description: "Cut over the configured store's legacy native-input journals under an operator-maintained maintenance window. Stop incompatible MCP servers, helpers, hooks, commands and launch preparation and prevent new old-runtime invocations through committed verification. A pending schema transition requires an exact authorization sentinel; already-current verification requires none. Invoking HOME's current and old input roots are always included, even for a custom database; declare every additional root. Unreadable inventory refuses without killing processes. SQLite remains authoritative after commit even if file retirement fails. docs/operator-actions.md Upgrading the native-input journal says what to do for each refusal reason, including the direct verification retry after a committed or uncertain refusal. Recovery restores the stopped-writer backup and matching prior binary: later writes are lost; reconcile uncertain attempts before restarting an older runtime. Never reset the schema version or reconstruct replayable journals. With --check-only it makes the argument checks the real run makes first (the window and roots assertions; the backup directory absolute, new and outside every legacy root; legacy roots absolute and clean). With an explicit global --store-path it then runs a process inventory of the current layout (aliases resolved), without the real attempt's owner/mode, link-component or ACL verdicts, refusing old_or_unverified_mutators with the processes to stop. Without --store-path it stays argument-only. Both check-only modes open no store, load no config, take no lock and write nothing. " +
			"An error prints one JSON envelope on stderr and exits 1: ErrJournalMigrationRefused, ErrInvalidFlags, ErrConfigMalformed or ErrStoreOpen. " +
			"Its details.cutover says what this attempt committed: not_committed (no cutover commit; details.steps_committed says whether an earlier schema step committed), committed, or unknown (anything else, such as an unconfirmed commit or a migration lock another administrator holds or that cannot be checked); --check-only always reports not_committed. " +
			"ErrJournalMigrationRefused also carries details.refusal {reason, processes, action} and, from a real run, details.result, whose authority is set when the attempt read it. " +
			"INT, TERM or HUP before the cutover commit begins stops the attempt with reason interrupted; once that commit has begun, the attempt finishes first; an INT or HUP ignored at start stays ignored. " + sameUserText,
		Flags: []Flag{
			{Name: "--maintenance-window", Description: "Assert that the operator has established and will maintain the admission boundary through verification. Required."},
			{Name: "--roots-complete", Description: "Assert that every legacy input root relevant to this store identity is established and declared. Required."},
			{Name: "--legacy-root <absolute-dir>", Description: "Additional legacy input root containing store-id/launch-token directories. Repeatable."},
			{Name: "--backup-dir <new-absolute-dir>", Description: "Exclusive new directory for the stopped-writer database/WAL/SHM and legacy-evidence backup. Required."},
			{Name: "--check-only", Description: "Check arguments and, with an explicit global --store-path, run a process inventory of the current layout (aliases resolved), without the real attempt's owner/mode, link-component or ACL verdicts, then exit: {} when clear, ErrJournalMigrationRefused with details.refusal, details.cutover not_committed, details.steps_committed false and no result when refused. No store open, config load, lock or writes."},
		},
		Output: "{store_id, authority, backup, retirement_pending}; authority sqlite means the committed marker was verified, never permission to restart old mutators. With --check-only, {}.",
	},
	{
		Name:  "kill-finished",
		Usage: "agent-director-admin kill-finished " + idFlagName,
		Description: "End a finished row's (ended or missing) own old session, after a human has looked at it. " +
			"It ends the session only if it reported in to the row: the row records the agent's process id and the session was created, in whole seconds, before the row finished. " +
			"It ends the agent's pane and the row's labelled session, waits for the agent process (or, when the process cannot be checked, looks the session up once more) and succeeds once the agent process is gone. " +
			"It also ends this id's own abandoned launch, which resume and spawn --reuse-finished refuse: when the row records a launch token but no tmux server or pane of that launch, the sessions carrying an earlier launch's label of the row's id in this store, once the youngest has run for at least the starting-session bound; " +
			"such a launch never reports in, so its agent process is the process of the pane that launch created, never one the row records. " +
			"The row's state and every other field stay unchanged, so the conversation stays resumable. " +
			"With no session of the row's current launch found, it acts as kill does on a live row. " +
			"A live row (pending included) is refused with ErrSpawnNotResumable, with no lookup; an unknown id is ErrSpawnNotFound. " +
			"These refusals send no kill and change nothing: ErrInternal (unusable recorded tmux session name), ErrTmuxUnresponsive (still stopping or still starting: wait and run it again; or tmux did not answer usably), ErrTmuxSessionConflict (never reported in, or conflicting labels), ErrTmuxNotAvailable. " +
			"ErrTmuxKillFailed means the agent process still runs: retry later. After a sent kill, ErrTmuxUnresponsive or ErrTmuxNotAvailable means the kill may or may not have taken effect: check again later. " +
			"\"A finished row's own old session\" in agent-director's docs/operator-actions.md describes every case. " +
			"Its ad.kill.called trail record carries include_finished true. " + sameUserText + " " + errorsText,
		Flags: []Flag{
			{Name: idFlagName, Description: "Id of the finished row. Required."},
		},
		Output: "{\"kill_sent\": true} or {\"kill_sent\": false}: kill_sent is true exactly when a pane or session kill was sent.",
	},
	{
		Name:  "delete",
		Usage: "agent-director-admin delete " + idFlagName + " [" + idFlagName + "...]",
		Description: "Remove rows by id, bypassing every guard: the human's repair tool for a row nothing else removes, such as a row whose recorded tmux session name cannot be used, which resume and reuse refuse and expire keeps. " +
			"It also removes each row's permission requests, session history and subagent records and clears it as the parent of any other row. " +
			"It touches no tmux session and no transcript: on a live row the agent keeps running, untracked. " +
			"A row whose busy-send delivery is covered is removed only once every process its launches own (the agent and any hook or delivery job of agent-director's) is checked gone, without tmux; its held messages then end not_started (record_deleted). " +
			"Otherwise that id is refused with ErrSpawnNotDeletable and nothing changes: end the agent with kill, then sweep, and run delete again, or, on a finished row, run delete again once its processes have exited. " +
			"Never remove a row after a kill that did not succeed. " +
			"Each id is processed on its own; a failure on one never aborts the batch. " + sameUserText + " " + errorsText,
		Flags: []Flag{
			{Name: idFlagName, Description: "Id of a row to remove. Repeatable; at least one is required."},
		},
		Output: "{\"results\": {...}}, mapping each requested id to \"ok\" when the row was removed, \"ErrSpawnNotFound\" when no row has the id, \"ErrSpawnNotDeletable\" when a covered row's owned processes are not all checked gone (kill, then sweep, then retry; on a finished row, retry once they have exited), or \"ErrInternal\" on any other store failure.",
	},
	{
		Name:  "help",
		Usage: "agent-director-admin help",
		Description: "Print the help of every verb and the global flags. agent-director-admin with no verb, --help and -h print it too, and every verb's --help or -h prints that verb's help. " +
			noStoreText,
		Output: "Plain text, opening with the human-approval statement.",
	},
	{
		Name:  "version",
		Usage: "agent-director-admin version",
		Description: "Print the build-time version stamp and config_dir, as agent-director version does; install.sh installs the two binaries only when their stamps (version and commit) are the same. " +
			"agent-director-admin --version and -v print it too. " + noStoreText + " " + errorsText,
		Output: "{\"version\": \"...\", \"commit\": \"...\", \"config_dir\": \"...\"}: the version stamp, the full git SHA the binary was built from and the directory it keeps its files in (~/.config/agent-director).",
	},
}

// Lookup returns the Verb named name, and false when there is none.
func Lookup(name string) (Verb, bool) {
	for _, v := range Verbs {
		if v.Name == name {
			return v, true
		}
	}
	return Verb{}, false
}
