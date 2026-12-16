// Package apitest provides test fixture helpers extracted from pkg/api/*_test.go
// for use in cross-package test programs (e.g. test/envelope-diff).
//
// All helpers live in regular (non-_test.go) Go files so they can be imported
// from any package, not just from within pkg/api. The package depends only on
// stdlib, internal/store, internal/spawn, internal/config (for the [tmux] key
// definitions), internal/testsupport/storefix, the leaf fixture-value
// packages internal/testsupport/launchfix (the test socket and the default
// pane) and internal/testsupport/procstarttimefix, github.com/google/uuid,
// github.com/BurntSushi/toml (to encode the config file) and the
// modernc.org/sqlite driver — it does NOT import pkg/api, which avoids any
// import cycle.
//
// # Config writer
//
//   - WriteTmuxConfig writes a config file whose [tmux] table holds the given
//     TmuxSetting values (TmuxInt, and TmuxFloat / TmuxString / TmuxBool for
//     the malformed cases), keyed by config.TmuxKey so no test spells a
//     [tmux] key name (SR-20.3). config.TmuxKeys() lists the nine keys in
//     table order. It is the only way pkg/api, CLI and MCP tests write
//     [tmux] settings; see its doc comment for the usage rules.
//     WriteRetentionConfig adds [defaults] expire_retention_days, and
//     WriteKeysConfig the keys outside [tmux] with a range (ConfigKeys:
//     that one, [relay] and [pause] timeout_seconds, [pre_trust]
//     lock_wait_seconds and retry delays, [store] busy_timeout_ms, [state] settle_ms and the
//     [launch] claude_path and codex_path, written as given).
//     SettleOnConfig is a whole config.toml with the largest settle_ms.
//
// # Schema-v5 seeding and store reads (SR-20.2, SR-20.3)
//
//   - SeedSpawn options for the v5 columns and raw values: WithTmuxSessionName,
//     WithStartedAt / WithEndedAt (a time.Time or raw text), WithNoEndedAt
//     (NULL), WithLastSeenAt (a past time.Time), WithLaunchStartedAt,
//     WithRawLaunchStartedAt, WithNoLaunchStartedAt, WithLifeNumber,
//     WithNoPreTrust, WithRawNoPreTrust, WithLaunchIdentity, WithTmuxSocket
//     (the row's recorded socket in place of TestSocket), WithNoLaunchToken
//     (a row from before the release: no token, socket or identity, the same
//     as WithLaunchIdentity(store.LaunchIdentity{})), WithNoPane (a live row
//     with no pane identity that keeps its token and socket), WithRawLabels,
//     WithRawAgentArgs, WithRawExtraEnv, and WithSessionHistory (one archived
//     session_history entry per use, a SessionHistorySeed: session id,
//     transcript path or NULL, the life it belongs to and an optional
//     recorded_at). SeedSpawn's doc comment states the
//     SR-20.3 defaults; TestSocket is the default socket, and TestPaneID /
//     TestPanePID the default pane of a live row. To make the Recorder hold
//     a seeded row's own session (the row's socket and pane, labelled valid
//     with the row's id and token and the store's id), use
//     tmuxfix.Recorder.SeedRowSession (internal/testsupport/tmuxfix), so no
//     test copies a token or store id by hand.
//   - ReadSpawnColumns returns one row's columns raw (NULL distinguishable,
//     storage class kept), for columns no verb shows.
//   - ReadSessionHistoryAllLives returns an id's history entries from every
//     life, with each entry's life number and recorded_at, newest first.
//   - The store id (store_meta's store_id; SR-5.1, WD 2026-09-29 STORE):
//     ReadStoreID reads the file's value raw (never creating a store file;
//     ErrNoStoreID when the table or row is missing); SeedStoreID pins a
//     well-formed id (16 lowercase hex) for deterministic labels, before the
//     client or store under test opens, since an open store keeps the id it
//     read; OtherStoreID returns a well-formed id certain to differ from a
//     given one, for another store's labels.
//   - HoldWriteLock holds a store's write lock on a connection of its own, as
//     another process's write would, for a while or until released, so a test
//     sees how long a store connection waits for it ([store]
//     busy_timeout_ms, b.c7f).
//
// # Light Row surface contract
//
// SeedLightListFixture extends SeedSpawn and the display/family fixtures for
// Go, CLI and MCP. CheckLightList rejects extra fields; CheckLightListMatchesMany
// compares every retained value and Family Summary marker without masking
// Full Row confirmations. It never imports pkg/api or derives expected keys
// from the production type or manifest.
// CheckRetainedCursorLightList uses registered Cursor bindings and a SQLite
// version conflict to check actual CLI/MCP fallback rows and final markers.
// Future Light Row tests must reuse these helpers for the checks they cover.
//
// # Read-surface goldens (b.3ie)
//
//   - SeedReadSurfaceStore seeds the fixed store (a row in every state, rows
//     that flapped through hooks, permission requests, every shown time
//     pinned) that the settle-off goldens pin status, get and list on.
//     LoadReadSurfaceCases reads the case table those goldens belong to
//     (variants of config.toml times status, get and list calls);
//     ReadSurfaceCase.CLIArgs gives a case's CLI argv, SettleVariant.WriteConfig
//     its config and ReadSurfaceCases.Golden its golden bytes. Its last step
//     scrambles every row's settle columns (a settled_state other than its
//     state, stamped ahead of any clock), which a read with no settle time
//     must ignore; ReadSurfaceCases.CheckSettleOn checks a case's output with
//     a settle time against its golden (only the state read as settled,
//     ReadSurfaceSettled), and SeedSettleFilterRows / SettleFilterIDs seed
//     and select the rows that pin list --state on the settled state.
//   - The settle columns (schema v8): WithSettle seeds a row's settled_state
//     and state_changed_ms (SeedSpawn otherwise seeds every row settled);
//     SetSettle writes them on an existing row and ReadSettle reads them back.
//
// # Hooks through the gate (SR-22.9)
//
//   - Every hook write is gated on the hook's parent process being the row's
//     recorded pane process. ApplyAgentHook fires one hook event at a row as
//     its own agent (the parent is the row's pane process) and
//     ApplyForeignHook as another process carrying the row's id; both return
//     the store's store.HookApplied, so no test builds a store.HookGate by
//     hand. SeedSessionID records a session id on an existing row through
//     the gated soft refresh. The seeders make their hook writes the same
//     way, through storefix.WithSeedPane (a seed pane, written back
//     afterwards) and storefix.SeedAgentWrites; storefix has the equivalents
//     of both helpers for a store handle (storefix.ApplyAgentHook,
//     storefix.ApplyForeignHook).
//
// # Description helper (SR-20.2)
//
//   - AssertDescription checks an error description against a DescCase (a
//     Desc* constructor holding an SR-1.4 case's required and must-not
//     phrases) and always rejects SR-1.4's session-ending command forms (only
//     "retry kill later", and only for an ErrTmuxKillFailed case, excepted),
//     the tmux attach commands (attach-session, and tmux attach as whole
//     words), the opt-in's SR-6.8 spellings, a label value and the caller's
//     forbid values. AssertAgentText is the forbidden-only check for
//     manifest-like texts (the same session-ending, attach and opt-in forms,
//     so no agent-visible text tells an agent to run a tmux command; the
//     ad.launch.name_held trail and docs/operator-actions.md are not
//     checked); AssertAgentTextCase adds
//     a DescCase's phrases for a rule such a text must state (for example
//     DescSpawnLaunchTimeoutRule, DescSpawnScanRefusal). AssertMustNot checks
//     only a DescCase's must-not phrases, naming each match with its
//     context, for a text the agent-text forms do not govern (a Go source
//     file, a README); a scan of such texts for a forbidden form uses it,
//     never its own matcher. No test spells these
//     phrases or forms itself; a new case is a new Desc* constructor in
//     descriptions.go, or in a sibling file of one verb's cases
//     (descriptions_resume.go, whose DescCase.AfterResumeRestore adds the
//     restore's result a resume launch error ends with; descriptions_kill.go,
//     whose DescCase.AfterKillSent states a kill was sent, and whose
//     tmuxErrorClasses is the one tmux error name to class definition that
//     DescKillManifest and DescPaneManifest share; descriptions_kill_optin.go,
//     kill's finished-row opt-in: DescKillOptInLiveRow, its live-row
//     refusal, and DescKillOptInNeverReportedIn and
//     DescKillOptInNeverReportedInLeftover, its "never reported in"
//     refusals), of the pane
//     verbs' cases, parameterised by PaneVerb (descriptions_pane.go:
//     DescPaneNotFound with its lost-reply variant, DescPaneLeftover,
//     DescPaneGone; a pane verb's tmux trouble uses the shared cases, which
//     say "nothing was done"; the keys actions' DescKeysTimeout,
//     DescCase.AfterEnterFailed and DescCase.AfterTextFailed; send-keys'
//     pending-row DescSendKeysPendingNoLaunch and
//     DescSendKeysPendingLeftover; DescPaneManifest, the classes a pane
//     verb's manifest Description states for its tmux errors, driven by its
//     ErrorNames; DescAllowPending, send-keys' SR-18.14 allow_pending text at
//     a flag site, AllowPendingFlag, or a refusals site,
//     AllowPendingRefusals), of plain spawn's
//     errors after "duplicate session" (descriptions_held.go, whose
//     DescCase.AfterHeldName adds the requested name, the holder's tmux id
//     and the end write's row sentence, never "retry later", and on an
//     unanswered re-lookup or a vanished holder the retry guidance by the
//     same result: the reuse opt-in once the name is free when the row was
//     ended, else the launch-timeout rule followed by that opted-in retry,
//     the vanished holder also naming the instance id (HeldName.InstanceID;
//     b.1qq); HeldName.BeforeLaunch makes the DescHeld* holder
//     cases resume's pre-launch holder refusals instead, with no
//     "duplicate session" overlay (descriptions_resume_lookup.go); and
//     HeldName.Restore makes AfterHeldName, and the DescHeld* cases that
//     apply it, resume's errors after "duplicate session"
//     (descriptions_resume_held.go: the restore's row sentence,
//     ResumeRestore, in place of "nothing was done" or "nothing was
//     written", also over DescPreLaunchLeftover for an old holder and over
//     the starting-session cases for the row's own session; on an
//     unanswered or transient case, the retry sentence the restore picks
//     (ResumeRestore.heldRetry; b.gu6): "retry later" when the row was
//     restored or for reuse's removed row, resume's removed-row sentence,
//     else the launch-timeout rule; DescHeldLeftover
//     stays plain spawn's wording only; ResumeRestore.Launch, LaunchReuse,
//     words it for reuse), of reuse's own cases (descriptions_reuse.go:
//     DescReuseLostRace, DescReuseArchiveFailure, DescReuseChangeFailure;
//     its launch timeout is DescLaunchTimeout with RowReset), of the
//     starting-session refusal
//     that resume, reuse and kill's finished-row opt-in share
//     (descriptions_starting.go: DescStillStopping, DescStillStarting and
//     DescOwnOldSession, parameterised by StartingSession; the own old
//     session is told apart from a Leftover refusal by its own phrases,
//     never by "this row's own id" alone), of resume's pre-launch check
//     (descriptions_resume_lookup.go: DescPreLaunchLeftover, its Leftover
//     refusal, worded as the plain-spawn scan's but for a row that exists;
//     DescAbandonedLaunch, parameterised by AbandonedLaunch, that Leftover
//     met while the row's latest launch records no session (b.1n6), at
//     resume's and reuse's lookups and after "duplicate session", and
//     still starting at kill's finished-row opt-in (b.6sa);
//     its other refusals reuse the starting-session and Can't tell cases
//     unchanged), of the
//     lookup's shared Can't tell cases (descriptions_lookup.go), or of the
//     live-row sequence (descriptions_live_row.go: DescLiveRowSequence, its
//     short form, which only kill's manifest description states;
//     DescLiveRowPointer and LiveRowPointer, the one sentence that ends the
//     find-missing and spawn descriptions in its place and restates no step;
//     LiveRowSequenceCount and LiveRowPointerCount, which count statements
//     of the sequence and pointer sentences in a text separately), or of
//     find-missing's manifest texts (descriptions_find_missing.go:
//     DescFindMissingGrace, its pending-grace rule; DescFindMissingManifest,
//     its liveness and same-environment rules with SR-18.7's two
//     consequences, whose phrases DescKillManifest shares;
//     DescFindMissingField, its ids and unverified_ids result fields;
//     DescMissingNotProof, SR-18.2's full statement for a text that states
//     it in full, and DescMissingNotProofShort, its short form for the
//     kill, resume, pause and expire descriptions (decision-0930e);
//     and FindMissingOwnText, which cuts find-missing's own text
//     before the pointer), or of expire's manifest texts
//     (descriptions_expire.go: DescExpireManifest, its Description;
//     DescExpireField, its count, ids, kept and kept_ids result fields;
//     DescCleanupGuidance, SR-18.7's cleanup guidance in full at expire, and
//     DescCleanupPointer, its short pointer at kill and find-missing), or of
//     reuse's documentation (descriptions_reuse_docs.go:
//     DescReuseFinishedParam, spawn's reuse_finished parameter text;
//     DescReuseHistoryByLife, SR-18.16's forbidden history-by-life claims;
//     DescInstanceIDCollision, SR-18.9's collision text, parameterised by
//     CollisionSite; DescReuseRecourse, SR-18.4's recovery recourse,
//     parameterised by RecourseSite; and DescReuseDocsForbidden, the
//     recovery, collision and history-by-life forbidden forms together, for
//     AssertMustNot), or of the older-serve sentence ending each spawn and
//     list parameter text b.c4u renamed or b.7or made MCP decode
//     (descriptions_older_serve.go: DescOlderServeParam), or of a row whose
//     recorded tmux session name is unusable (descriptions_unusable.go:
//     DescUnusableNameEmpty,
//     DescUnusableNameControlChar and DescUnusableNameRewritten, the
//     ErrInternal refusal every verb gives; DescUnusableNameTrigger, the
//     full trigger sentence of kill's manifest Description and a Client
//     method's Go doc prose; DescUnusableNamePointer, the short pointer the
//     read-pane, send-keys, pause, resume and spawn Descriptions carry;
//     DescUnusableNameFindMissingField and DescUnusableNameExpireField, the
//     unverified_ids, kept and kept_ids result fields that report such a row).
//
// Rules for tests (the same as docs/architecture.md, "apitest Seed* factory
// contract (reusable test fixtures)"):
//
//   - New tests contain no inline SQL. They seed rows through SeedSpawn and
//     its options, OpenStoreWithRow, SeedExpireFixture or the storefix
//     seeders, and read columns no verb shows through ReadSpawnColumns and
//     history through ReadSessionHistoryAllLives.
//   - They seed session history only through WithSessionHistory or the hook
//     path (a session rotation), never by writing session_history.
//   - They assert row_version deltas (after minus before, both read through
//     ReadSpawnColumns), never absolute values, except for a row the test
//     inserted itself. A seeded row's starting version depends on the seed:
//     a pending row seeded with no session id is at 0 and every other seed
//     starts above 0 (SeedSpawn's doc comment, "Seeding and row_version").
//   - Labels of this store end with its id, taken from ReadStoreID, the
//     store's StoreID() or an id pinned with SeedStoreID; another store's
//     labels use OtherStoreID. No test writes store_meta any other way.
//   - Concrete-store write failures come only from
//     storefix.InjectWriteFailure (internal/store's own write-failure tests
//     use it from the external test package). Writes behind a store
//     interface fail through a failing wrapper of that interface.
package apitest
