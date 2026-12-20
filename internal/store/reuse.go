package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ReuseRow is reuse's pre-check read of one row (SR-10.2, SR-10.3, Appendix
// F.4): what spawn with reuse_finished examines before it resets the row, and
// the pre-reuse life it keeps for the restore (SR-10.4). It is read without
// decoding labels, agent_args or extra_env and without failing on any stored
// value of the SR-5.5 columns or the timestamp columns, so a row a hand edit
// made malformed can still be reused and restored byte for byte (SR-5.5).
type ReuseRow struct {
	// Agent is the exact stored text, or empty for NULL/non-text values.
	Agent string
	// State is the row's state.
	State string
	// EndedAtText is ended_at exactly as stored, never parsed and
	// re-formatted; "" = NULL (SR-5.3).
	EndedAtText string
	// EndedAt is ended_at as the driver parses it, the way GetSpawn's
	// Spawn.EndedAt is read; nil when ended_at is NULL or holds a value the
	// driver does not parse as a time, so an unparseable ended_at never fails
	// the read (SR-5.5).
	EndedAt *time.Time
	// Snapshot is the row snapshot reuse examined: its reset applies only
	// while the row still holds it (SR-5.3, SR-10.3). It equals GetSpawn's
	// Snapshot for the same row.
	Snapshot RowSnapshot
	// Identity is the row's launch identity (SR-3.6). Identity.Token is ""
	// unless the stored token is well formed (SR-5.5). It equals GetSpawn's
	// Identity for the same row.
	Identity LaunchIdentity
	// Life is the pre-reuse life exactly as stored, which a failed reuse's
	// restore writes back (SR-10.4).
	Life RawLife
}

// RawLife is a row's pre-reuse life exactly as stored (SR-5.3, SR-5.5,
// SR-10.3, SR-10.4): every spawns column except instance_id,
// row_version, launch_started_at and the settle columns settled_state and
// state_changed_ms (the restore writes those as an immediate write of the
// prior state, b.3ie), and the report-only display and pane observation columns
// (that write starts a new permission epoch, which no earlier observation
// belongs to), and the busy-send coverage columns busy_send and
// busy_conversation_id, which no restore writes yet, each with its stored value and SQLite
// storage class, NULL distinct from an empty value. Its fields are unexported:
// only ReadForReuse fills it, and only RestoreAfterFailedReuse reads it. The
// zero RawLife was not produced by ReadForReuse, and the restore refuses it.
type RawLife struct {
	state                   rawValue
	lifeNumber              rawValue
	noPreTrust              rawValue
	sessionID               rawValue
	jsonlPath               rawValue
	pid                     rawValue
	procStarttime           rawValue
	startedAt               rawValue
	lastSeenAt              rawValue
	livenessUnverifiedSince rawValue
	livenessNote            rawValue
	endedAt                 rawValue
	cwd                     rawValue
	tmuxSessionName         rawValue
	agentArgs               rawValue
	relayMode               rawValue
	labels                  rawValue
	extraEnv                rawValue
	parentID                rawValue
	launchToken             rawValue
	tmuxSocket              rawValue
	tmuxServerPID           rawValue
	tmuxServerStarted       rawValue
	tmuxServerStarttime     rawValue
	paneID                  rawValue
	panePID                 rawValue
	paneStarttime           rawValue
	launchOwnerPID          rawValue
	launchOwnerStarttime    rawValue
	launchOwnerPIDNS        rawValue
	agent                   rawValue
	endReportedAt           rawValue
	subagentTracking        rawValue
	codexStartup            rawValue
	claudeCapacity          rawValue
	idleScreenTimeout       rawValue
	processEvidence         rawValue
	stateEvidence           rawValue
	permissionEpoch         rawValue
	turnStarts              rawValue
	templateName            rawValue
}

// rawValue is one column's value exactly as stored: class is the column's
// typeof() ("null", "integer", "real", "text" or "blob"; "" only in a zero
// RawLife) and v the driver's value for that class (nil, int64, float64,
// string or []byte). The column is read through unary + so its declared type
// is not reported and the driver never converts TIMESTAMP text to a
// time.Time.
type rawValue struct {
	class string
	v     any
}

// arg returns the value to bind so the column stores it again with the same
// storage class and bytes. The driver reads a zero-length blob as nil, which
// would bind as NULL, so a blob is always bound as a non-nil []byte. A value
// read from a column and written back to it keeps its storage class under
// the column's affinity, since affinity already applied when it was stored.
func (r rawValue) arg() any {
	if r.class == "blob" {
		b, _ := r.v.([]byte)
		if b == nil {
			b = []byte{}
		}
		return b
	}
	return r.v
}

// rawLifeColumn names one RawLife column and its field.
type rawLifeColumn struct {
	name  string
	field func(*RawLife) *rawValue
}

// rawLifeColumns lists every RawLife column, in the order ReadForReuse
// selects them.
var rawLifeColumns = []rawLifeColumn{
	{"state", func(l *RawLife) *rawValue { return &l.state }},
	{"life_number", func(l *RawLife) *rawValue { return &l.lifeNumber }},
	{"no_pre_trust", func(l *RawLife) *rawValue { return &l.noPreTrust }},
	{"session_id", func(l *RawLife) *rawValue { return &l.sessionID }},
	{"jsonl_path", func(l *RawLife) *rawValue { return &l.jsonlPath }},
	{"pid", func(l *RawLife) *rawValue { return &l.pid }},
	{"proc_starttime", func(l *RawLife) *rawValue { return &l.procStarttime }},
	{"started_at", func(l *RawLife) *rawValue { return &l.startedAt }},
	{"last_seen_at", func(l *RawLife) *rawValue { return &l.lastSeenAt }},
	{"liveness_unverified_since", func(l *RawLife) *rawValue { return &l.livenessUnverifiedSince }},
	{"liveness_note", func(l *RawLife) *rawValue { return &l.livenessNote }},
	{"ended_at", func(l *RawLife) *rawValue { return &l.endedAt }},
	{"cwd", func(l *RawLife) *rawValue { return &l.cwd }},
	{"tmux_session_name", func(l *RawLife) *rawValue { return &l.tmuxSessionName }},
	{"agent_args", func(l *RawLife) *rawValue { return &l.agentArgs }},
	{"relay_mode", func(l *RawLife) *rawValue { return &l.relayMode }},
	{"labels", func(l *RawLife) *rawValue { return &l.labels }},
	{"extra_env", func(l *RawLife) *rawValue { return &l.extraEnv }},
	{"parent_id", func(l *RawLife) *rawValue { return &l.parentID }},
	{"launch_token", func(l *RawLife) *rawValue { return &l.launchToken }},
	{"tmux_socket", func(l *RawLife) *rawValue { return &l.tmuxSocket }},
	{"tmux_server_pid", func(l *RawLife) *rawValue { return &l.tmuxServerPID }},
	{"tmux_server_started", func(l *RawLife) *rawValue { return &l.tmuxServerStarted }},
	{"tmux_server_starttime", func(l *RawLife) *rawValue { return &l.tmuxServerStarttime }},
	{"pane_id", func(l *RawLife) *rawValue { return &l.paneID }},
	{"pane_pid", func(l *RawLife) *rawValue { return &l.panePID }},
	{"pane_starttime", func(l *RawLife) *rawValue { return &l.paneStarttime }},
	{"launch_owner_pid", func(l *RawLife) *rawValue { return &l.launchOwnerPID }},
	{"launch_owner_starttime", func(l *RawLife) *rawValue { return &l.launchOwnerStarttime }},
	{"launch_owner_pidns", func(l *RawLife) *rawValue { return &l.launchOwnerPIDNS }},
	{"agent", func(l *RawLife) *rawValue { return &l.agent }},
	{"end_reported_at", func(l *RawLife) *rawValue { return &l.endReportedAt }},
	{"subagent_tracking", func(l *RawLife) *rawValue { return &l.subagentTracking }},
	{"codex_startup", func(l *RawLife) *rawValue { return &l.codexStartup }},
	{"claude_capacity", func(l *RawLife) *rawValue { return &l.claudeCapacity }},
	{"idle_screen_timeout_seconds", func(l *RawLife) *rawValue { return &l.idleScreenTimeout }},
	{"process_evidence", func(l *RawLife) *rawValue { return &l.processEvidence }},
	{"state_evidence", func(l *RawLife) *rawValue { return &l.stateEvidence }},
	{"permission_epoch", func(l *RawLife) *rawValue { return &l.permissionEpoch }},
	{"turn_starts", func(l *RawLife) *rawValue { return &l.turnStarts }},
	{"template_name", func(l *RawLife) *rawValue { return &l.templateName }},
}

// rawLifeSelect is the column fragment that reads rawLifeColumns, each as
// typeof(col), +col, in rawLifeDest's order.
var rawLifeSelect = func() string {
	parts := make([]string, len(rawLifeColumns))
	for i, c := range rawLifeColumns {
		parts[i] = "typeof(" + c.name + "), +" + c.name
	}
	return strings.Join(parts, ",\n        ")
}()

// rawLifeDest returns the Scan destinations for rawLifeSelect, in its order.
func rawLifeDest(l *RawLife) []any {
	dest := make([]any, 0, 2*len(rawLifeColumns))
	for _, c := range rawLifeColumns {
		f := c.field(l)
		dest = append(dest, &f.class, &f.v)
	}
	return dest
}

// reuseAgentTextSQL is shared by the pre-check and both reset guards:
// preserve exact text, mapping NULL and non-text values to empty.
const reuseAgentTextSQL = `CASE WHEN typeof(agent) = 'text' THEN agent ELSE '' END`

// readForReuseSQL reads the agent, state, ended_at, shared snapshot and
// identity, and raw life in one statement by primary key.
var readForReuseSQL = `SELECT ` + reuseAgentTextSQL + `, state, ended_at, CAST(ended_at AS TEXT),` + lifeColumns + `,
        ` + rawLifeSelect + `
   FROM spawns
  WHERE instance_id = ?`

// ReadForReuse is reuse's pre-check read (SR-10.2, SR-10.3, SR-5.5; Appendix
// F.4): one SELECT of the row with the given id by primary key. found is
// false, with no error, when no row has the id. The snapshot and launch
// identity are read through lifeColumns, the fragment GetSpawn selects, so
// they equal GetSpawn's for the same row. Life captures every column the
// restore writes back exactly as stored (RawLife). labels, agent_args and
// extra_env are never decoded, and no stored started_at, ended_at,
// launch_started_at, launch_token or no_pre_trust value fails the read
// (SR-5.5). A driver error is returned wrapped. It writes nothing and emits no
// trail event.
func (s *Store) ReadForReuse(instanceID string) (row ReuseRow, found bool, err error) {
	var (
		endedAt     any
		endedAtText sql.NullString
		life        lifeScan
	)
	dest := append([]any{&row.Agent, &row.State, &endedAt, &endedAtText}, life.dest()...)
	dest = append(dest, rawLifeDest(&row.Life)...)
	err = s.db.QueryRow(readForReuseSQL, instanceID).Scan(dest...)
	if errors.Is(err, sql.ErrNoRows) {
		return ReuseRow{}, false, nil
	}
	if err != nil {
		return ReuseRow{}, false, fmt.Errorf("store: read for reuse: %w", err)
	}
	if t, ok := endedAt.(time.Time); ok {
		row.EndedAt = &t
	}
	row.EndedAtText = endedAtText.String
	row.Snapshot, row.Identity = life.result()
	return row, true, nil
}

// resetForReuseReadSQL is ResetForReuse's read inside its transaction: the
// session to archive, the pre-reset life, and whether the row is finished
// with the examined snapshot and agent, judged by the shared guards. Its placeholders take finishedStateGuardArgs,
// snapshotMatchArgs, the examined text-or-empty agent and the id, in that order.
const resetForReuseReadSQL = `SELECT COALESCE(session_id, ''), COALESCE(jsonl_path, ''), life_number,
        CASE WHEN ` + finishedStateGuardSQL + ` AND ` + snapshotMatchSQL + ` AND ` + reuseAgentTextSQL + ` = ? THEN 1 ELSE 0 END
   FROM spawns
  WHERE instance_id = ?`

// resetEvidenceSet is the reset's state record: the reuse command's durable
// admission of pending, for the life and launch token the reset writes.
func resetEvidenceSet(agent, token string) (string, []any) {
	return stateEvidenceSet(StatePending, EvidenceCallerCommand,
		`life_number + CASE WHEN `+reuseAgentTextSQL+` = ? THEN 0 ELSE 1 END`, `?`,
		[]any{agent}, []any{nullableStringArg(token)})
}

var resetForReuseEvidence, _ = resetEvidenceSet("", "")

// resetForReuseSQL is ResetForReuse's reset: the finished row set to pending
// in its retained life or a new life on an agent switch, guarded by the
// finished state, examined snapshot and exact text-or-empty agent
// (SR-10.3, SR-5.3). pending is an immediate write (immediateStateSet,
// b.3ie): it reports at once.
var resetForReuseSQL = `UPDATE spawns
    SET ` + immediateStateSet + `,
        ` + resetForReuseEvidence + `,
        process_evidence          = NULL,
        session_id                = NULL,
        jsonl_path                = NULL,
        pid                       = NULL,
        proc_starttime            = NULL,
        liveness_unverified_since = NULL,
        liveness_note             = NULL,
        ended_at                  = NULL,
        started_at                = ?,
        last_seen_at              = ?,
        launch_started_at         = ?,
        cwd                       = ?,
        tmux_session_name         = ?,
        agent_args                = ?,
        relay_mode                = ?,
        labels                    = ?,
        extra_env                 = ?,
        parent_id                 = ?,
        no_pre_trust              = ?,
        codex_startup             = NULL,
        claude_capacity           = NULL,
        launch_token              = ?,
        tmux_socket               = ?,
        tmux_server_pid           = NULL,
        tmux_server_started       = NULL,
        tmux_server_starttime     = NULL,
        pane_id                   = NULL,
        pane_pid                  = NULL,
        pane_starttime            = NULL,
        launch_owner_pid          = ?,
        launch_owner_starttime    = ?,
        launch_owner_pidns        = ?,
        agent                     = ?,
        end_reported_at           = NULL,
        subagent_tracking         = ` + subagentTrackedParamSQL + `,
        turn_starts               = 0,
        idle_screen_timeout_seconds = ?,
        template_name             = ?,
        life_number               = life_number + CASE WHEN ` + reuseAgentTextSQL + ` = ? THEN 0 ELSE 1 END,
        ` + rowVersionAdvance + `
  WHERE instance_id = ? AND ` + finishedStateGuardSQL + ` AND ` + snapshotMatchSQL + ` AND ` + reuseAgentTextSQL + ` = ?`

// resetForReuseDeleteRequestsSQL is ResetForReuse's deletion of every
// permission request of the id, decided or not (SR-10.3).
const resetForReuseDeleteRequestsSQL = `DELETE FROM permission_requests WHERE instance_id = ?`

// ResetForReuse is reuse's change of a finished row to a fresh launch, the write
// that begins its launch (SR-10.3, SR-5.3, SR-5.6, SR-5.8, SR-5.9; Appendix
// F.4). Its archive, reset and permission-request deletion commit as one
// transaction or not at all. The transaction is begun with BEGIN IMMEDIATE on
// the store's one connection, so it holds the database write lock before it
// reads the row and never fails because another process committed after its
// read began; under contention it waits up to the store's busy timeout. No
// other store transaction's locking changes.
// The transaction also stages a fresh busy-send candidate conversation and
// Launch, both with fresh's launch coverage (Spawn.LaunchCoverage, refused
// before anything is written when invalid), so a typed Claude reuse stages
// an uncovered candidate. The published binding, coverage and provider stay intact until
// successful creation publishes the candidate (RecordLaunchIdentity or
// PublishBusySendLaunch), even on a same-agent reuse that keeps life_number.
// A covered published conversation needs fresh.BusySendExit, validated
// before the reset clears the examined identities and applied with the
// staging (stageBusySendLaunch); without valid evidence nothing is written
// and the error holds ErrBusySendExitNotEstablished. The publication then
// retires the old conversation's never-emitted custody (SR-6.3).
//
// Inside it, it reads the row's session id, transcript path and life_number
// (never labels, agent_args or extra_env, so a malformed row can be reset).
// No row: CondAbsent. A row that is not ended or missing, or whose snapshot
// differs from examined, or its text-or-empty agent differs from examinedAgent
// (the shared guards, compared on the values exactly as stored): CondChanged. Both
// write nothing and return archivedSessionID "" and resetVersion 0.
//
// Otherwise, in order:
//   - Archive: when the row has a session id, it is archived in the row's
//     pre-reset life through the one session-history upsert
//     (upsertSessionHistoryEntry): a new entry takes the current path; an
//     entry of the same life keeps its path unless the current one is
//     non-empty; an entry of another life moves to the ending life and takes
//     the current path exactly, NULL included. Entries stay keyed on (instance
//     id, session id) and are never duplicated.
//   - Reset, one UPDATE still guarded on the finished state and examined, and
//     required to change exactly one row: state pending, an immediate write
//     (settled_state pending, state_changed_ms the statement's clock; b.3ie);
//     session_id,
//     jsonl_path, pid, proc_starttime, liveness_unverified_since,
//     liveness_note, ended_at and the six server and pane identity columns
//     NULL, whatever fresh.Identity carries; started_at and last_seen_at
//     fresh.StartedAt in the store's CURRENT_TIMESTAMP layout;
//     launch_started_at fresh.LaunchStartedAtMillis; cwd, tmux_session_name,
//     agent_args, relay_mode, labels and extra_env from fresh, encoded before
//     the transaction begins; parent_id fresh.ParentID ("" = NULL);
//     no_pre_trust this call's fresh.NoPreTrust; launch_token and tmux_socket
//     from fresh.Identity (zero = NULL); the three launch-owner columns from
//     fresh.LaunchOwner (zero = NULL; the reuse records itself as the owner
//     of the launch it begins, b.kdf); agent fresh.Agent, which must be claude,
//     codex or cursor (checked before anything is written: ErrRowAgentInvalid) and
//     end_reported_at NULL; subagent_tracking from fresh.Agent, the flag of
//     the launch it begins (SR-9; subagentTrackedParamSQL): 1 for claude, 0
//     for codex or cursor, over whatever the row held; turn_starts, the Turn
//     Start counter, 0 for the Launch it begins; the timeout override
//     fresh.IdleScreenTimeoutSeconds (0 as NULL, so an omitted override
//     clears the old one); template_name fresh.TemplateName ("" as NULL, so
//     a reuse naming no Template clears the old one, SR-2.1); row_version
//     advanced by one, and
//     life_number advanced by one only if the exact stored agent differs
//     from fresh.Agent. Same-agent reuse keeps the life. The store reads no
//     clock: the caller supplies
//     fresh.StartedAt and fresh.LaunchStartedAtMillis. The reuse command's
//     admission becomes the state record (pending, caller_command, for the
//     life and token it writes) and the old life's process record is
//     cleared, so no earlier launch's evidence applies to the new one.
//   - Permission requests: every request of the id, decided or not, is
//     deleted. Children keep their parent_id; no other row changes.
//   - Subagent close (closeSubagentsAgentGone, SR-8.1, SR-10.3): every running
//     subagent entry of the id, of any launch, turns lost with close_reason
//     agent_gone, and every claimable launch of the id is deleted, whatever
//     the row's subagent_tracking flag, so no earlier launch's entry reads
//     running in the launch the reset begins. The entries stay (SR-10.3): only
//     running ones change; stopped and lost ones are untouched, and a
//     SubagentStart reopens one in the new launch. Its instant is
//     fresh.LaunchStartedAtMillis, the new launch's launch_started_at the
//     reset writes: lost_at and activity_at equal it, and the store reads no
//     clock for it. A non-positive fresh.LaunchStartedAtMillis is refused by
//     the close, so a reset that applied with it fails whole. Only an applied
//     reset closes; CondAbsent and CondChanged close nothing.
//
// Applied, it returns CondApplied, the archived session id ("" when the row
// had none) and resetVersion = examined.RowVersion + 1, the version the reset
// produced, which the restore's condition takes.
//
// Any failure rolls everything back (archive, reset, request deletion and
// subagent close together), leaves the row, its history, its permission
// requests, its entries and its claimable launches as they were, and returns a wrapped error with a zero
// CondResult. An archive failure's error holds ErrReuseArchive (errors.Is),
// so the caller tells it apart; every other failure (an encoding failure, a
// parentID naming no row, the reset or deletion, a busy store past its
// timeout, the commit) does not. Neither wraps a catalogued sentinel (SR-1.5).
// It emits no trail event.
func (s *Store) ResetForReuse(instanceID string, examined RowSnapshot, examinedAgent string, fresh Spawn) (res CondResult, archivedSessionID string, resetVersion int64, err error) {
	const errPrefix = "store: reset for reuse"
	if err := validateRowAgent(fresh.Agent); err != nil {
		return 0, "", 0, fmt.Errorf("%s: %w", errPrefix, err)
	}
	coverage, err := fresh.launchCoverage()
	if err != nil {
		return 0, "", 0, fmt.Errorf("%s: %w", errPrefix, err)
	}
	argsJSON, err := encodeArgs(fresh.AgentArgs)
	if err != nil {
		return 0, "", 0, fmt.Errorf("%s: encode agent_args: %w", errPrefix, err)
	}
	labelsJSON, err := encodeLabels(fresh.Labels)
	if err != nil {
		return 0, "", 0, fmt.Errorf("%s: encode labels: %w", errPrefix, err)
	}
	extraEnvJSON, err := encodeExtraEnv(fresh.ExtraEnv)
	if err != nil {
		return 0, "", 0, fmt.Errorf("%s: encode extra_env: %w", errPrefix, err)
	}
	noPreTrust := 0
	if fresh.NoPreTrust {
		noPreTrust = 1
	}

	// The pool has one connection: everything below runs on conn, never
	// through s.db (condNotApplied, GetSpawn), which would wait for it.
	ctx := context.WithoutCancel(s.readContext())
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return 0, "", 0, fmt.Errorf("%s: connection: %w", errPrefix, err)
	}
	timing := newWriteTiming(ctx, "ResetForReuse", false)
	defer timing.dispose(func() { _ = conn.Close() })
	if err := timing.begin(func() error { _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); return err }); err != nil {
		return 0, "", 0, fmt.Errorf("%s: begin: %w", errPrefix, err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = timing.rollbackTx(func() error { return rollbackConn(ctx, conn) })
		}
	}()

	var (
		sessionID, jsonlPath string
		life                 int64
		matches              int
	)
	readArgs := append(finishedStateGuardArgs(), snapshotMatchArgs(examined)...)
	readArgs = append(readArgs, examinedAgent, instanceID)
	err = conn.QueryRowContext(ctx, resetForReuseReadSQL, readArgs...).Scan(&sessionID, &jsonlPath, &life, &matches)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return CondAbsent, "", 0, nil
	case err != nil:
		return 0, "", 0, fmt.Errorf("%s: read: %w", errPrefix, err)
	case matches == 0:
		return CondChanged, "", 0, nil
	}

	// The exit gate comes before the reset clears the examined Launch's
	// recorded identities (prepareBusySendExit).
	exit, err := prepareBusySendExit(ctx, conn, s.StoreID(), instanceID, fresh.BusySendExit)
	if err != nil {
		return 0, "", 0, fmt.Errorf("%s: %w", errPrefix, err)
	}
	q := connQuerier{ctx: ctx, conn: conn}
	if sessionID != "" {
		if err := upsertSessionHistoryEntry(q, instanceID, sessionID, jsonlPath, life); err != nil {
			return 0, "", 0, fmt.Errorf("%s: %w: %w", errPrefix, ErrReuseArchive, err)
		}
	}

	startedAt := storeTimestamp(fresh.StartedAt)
	_, evidenceArgs := resetEvidenceSet(fresh.Agent, fresh.Identity.Token)
	resetArgs := append(immediateStateArgs(StatePending), evidenceArgs...)
	resetArgs = append(resetArgs,
		startedAt, startedAt,
		positiveInt64Arg(fresh.LaunchStartedAtMillis),
		fresh.CWD, fresh.TmuxSessionName,
		argsJSON, fresh.RelayMode, labelsJSON, extraEnvJSON,
		nullableStringArg(fresh.ParentID),
		noPreTrust,
		nullableStringArg(fresh.Identity.Token), nullableStringArg(fresh.Identity.Socket),
	)
	resetArgs = append(resetArgs, launchOwnerArgs(fresh.LaunchOwner)...)
	resetArgs = append(resetArgs, fresh.Agent, fresh.Agent, positiveIntArg(fresh.IdleScreenTimeoutSeconds),
		nullableStringArg(fresh.TemplateName), fresh.Agent)
	resetArgs = append(resetArgs, instanceID)
	resetArgs = append(resetArgs, finishedStateGuardArgs()...)
	resetArgs = append(resetArgs, snapshotMatchArgs(examined)...)
	resetArgs = append(resetArgs, examinedAgent)
	r, err := q.Exec(resetForReuseSQL, resetArgs...)
	if err != nil {
		return 0, "", 0, fmt.Errorf("%s: reset: %w", errPrefix, err)
	}
	n, err := r.RowsAffected()
	if err != nil {
		return 0, "", 0, fmt.Errorf("%s: reset rows affected: %w", errPrefix, err)
	}
	if n != 1 {
		return 0, "", 0, fmt.Errorf("%s: reset changed %d rows, want 1", errPrefix, n)
	}
	if err := s.stageBusySendLaunch(ctx, conn, instanceID, BusySendLaunchReuse, coverage, fresh.BusySendDefaults, exit, fresh.LaunchStartedAtMillis); err != nil {
		return 0, "", 0, fmt.Errorf("%s: stage busy-send Launch: %w", errPrefix, err)
	}
	if fresh.Notes != "" {
		if err := s.writeNotes(ctx, conn, instanceID, fresh.Notes); err != nil {
			return 0, "", 0, fmt.Errorf("%s: %w", errPrefix, err)
		}
	}

	if _, err := q.Exec(resetForReuseDeleteRequestsSQL, instanceID); err != nil {
		return 0, "", 0, fmt.Errorf("%s: delete permission requests: %w", errPrefix, err)
	}

	if err := closeSubagentsAgentGone(q, instanceID, fresh.LaunchStartedAtMillis); err != nil {
		return 0, "", 0, fmt.Errorf("%s: %w", errPrefix, err)
	}

	if err := s.refreshFamilies(connQuerier{ctx, conn}); err != nil {
		return 0, "", 0, fmt.Errorf("%s: %w", errPrefix, err)
	}
	exits, err := takeDisplayExits(ctx, conn, instanceID)
	if err != nil {
		return 0, "", 0, fmt.Errorf("%s: %w", errPrefix, err)
	}
	if err := timing.commitTx(func() error { _, err := conn.ExecContext(ctx, "COMMIT"); return err }); err != nil {
		return 0, "", 0, fmt.Errorf("%s: commit: %w", errPrefix, err)
	}
	committed = true
	emitDisplayTransitions(exits)
	return CondApplied, sessionID, examined.RowVersion + 1, nil
}

// restoredVerbatim reports whether the restore writes a RawLife column back
// exactly as stored; ended_at, parent_id and the state record have their own
// rules, and permission_epoch is read only to judge that record (the
// restore's immediate write advances it as every raw-state change does).
func restoredVerbatim(name string) bool {
	return name != "ended_at" && name != "parent_id" && name != "state_evidence" && name != "permission_epoch"
}

// priorStateRecord is the old life's state record when it applied to that
// life's raw state, interval and launch, "" otherwise (Spawn.PriorStateEvidence).
func (l RawLife) priorStateRecord() string {
	raw, _ := l.stateEvidence.v.(string)
	state, _ := l.state.v.(string)
	epoch, _ := l.permissionEpoch.v.(int64)
	life, _ := l.lifeNumber.v.(int64)
	sp := Spawn{StateEvidence: raw, State: state, PermissionEpoch: epoch, LifeNumber: life, Identity: LaunchIdentity{Token: decodeLaunchToken(l.launchToken.v)}}
	return sp.PriorStateEvidence()
}

// restoreAfterFailedReuseSQL is RestoreAfterFailedReuse's one statement
// (SR-10.4, SR-5.6): the pre-reuse life written back, ended_at and parent_id
// by their rules, the launch start cleared and the version advanced, guarded
// by pending and the reset's version. The verbatim columns' placeholders come
// first, in rawLifeColumns' order. The prior state is an immediate write
// (b.3ie): the generated list writes state, and immediateSettleSet, whose
// placeholders follow parent_id's, writes the settle columns, so the old
// life's state reports at once, never the reset's pending for the settle
// time. The settle columns are never part of RawLife.
var restoreAfterFailedReuseSQL = func() string {
	var set []string
	for _, c := range rawLifeColumns {
		if restoredVerbatim(c.name) {
			set = append(set, c.name+" = ?")
		}
	}
	return `UPDATE spawns
    SET ` + strings.Join(set, ",\n        ") + `,
        ended_at  = ?,
        parent_id = (SELECT instance_id FROM spawns WHERE instance_id = ?),
        ` + immediateSettleSet + `,
        ` + restoredStateEvidence + `,
        ` + launchStartClear + `,
        ` + rowVersionAdvance + `
  WHERE instance_id = ? AND state = ? AND row_version = ?`
}()

// restoredStateEvidence is the restores' state record assignment
// (restoredStateEvidenceSet), whose placeholders are the record twice and
// the prior state.
var restoredStateEvidence, _ = restoredStateEvidenceSet("", "")

// RestoreAfterFailedReuse undoes reuse's change after a launch that failed
// other than by a timeout (SR-10.4, SR-5.2, SR-5.3, SR-5.9; Appendix F.4). It
// is one conditional statement (SR-5.6) that applies only while the row is
// pending with row_version equal to resetVersion, the version ResetForReuse
// produced. In that statement it writes back every column of prior, the
// pre-reuse life ReadForReuse captured, with its stored value and storage
// class, never parsed or re-formatted (state, life_number, no_pre_trust,
// session_id, jsonl_path, pid, proc_starttime, started_at,
// last_seen_at, liveness_unverified_since, liveness_note, cwd,
// tmux_session_name, agent_args, relay_mode, labels, extra_env,
// launch_token, tmux_socket, the six server and pane identity columns, the
// three launch-owner columns, agent, end_reported_at, subagent_tracking,
// the timeout override, the Turn Start counter and the Template on record,
// and the old life's process record), so the row
// returns to its pre-reuse life and
// that life's history is visible again (SR-5.9). ended_at is prior's as stored, or failedAt in the store's
// CURRENT_TIMESTAMP layout when it was NULL. parent_id is prior's only while a
// row with that id still exists, otherwise NULL, decided in the same
// statement, so the restore never fails on the foreign key.
// launch_started_at is set to NULL and row_version advanced by one. The prior
// state is an immediate write (b.3ie): settled_state takes it too and
// state_changed_ms the statement's clock, so it reports at once. It never
// touches session_history or permission_requests: the reuse's archived entry
// stays, and the deleted requests stay deleted. It closes no subagent entry and
// deletes no claimable launch (SR-8.1): the reset already closed the earlier
// life's running entries, and the restored life does not reopen a closed entry
// (only a SubagentStart does). It emits no trail event. The old life's state
// record comes back only when it applied to that life's raw state, interval
// and launch, rebound to the restore's interval; otherwise the restored state
// has no record (confirmations.go).
//
// A prior not produced by ReadForReuse (the zero RawLife), or whose state is
// not ended or missing, is a caller error: an error is returned and nothing
// is written. Otherwise it returns CondApplied when the write applied;
// CondChanged when the row exists but is no longer pending at resetVersion
// (another agent-director write came first; no hook can while the row records
// no pane, and the reset cleared it, SR-22.9); CondAbsent when no row has the
// id. A store failure returns a wrapped error with a zero CondResult, and the
// row stays as the reset left it (SR-5.8).
// The same applied transaction marks its busy-send candidate failed and
// abandons its candidate conversation; published coverage/binding stayed put.
func (s *Store) RestoreAfterFailedReuse(instanceID string, resetVersion int64, prior RawLife, failedAt time.Time) (CondResult, error) {
	const errPrefix = "store: restore after failed reuse"
	if prior.state.class == "" {
		return 0, fmt.Errorf("%s: prior life was not read by ReadForReuse", errPrefix)
	}
	if st, _ := prior.state.v.(string); st != StateEnded && st != StateMissing {
		return 0, fmt.Errorf("%s: prior state %v is not %s or %s", errPrefix, prior.state.v, StateEnded, StateMissing)
	}
	args := make([]any, 0, len(rawLifeColumns)+5)
	for _, c := range rawLifeColumns {
		if restoredVerbatim(c.name) {
			args = append(args, c.field(&prior).arg())
		}
	}
	endedAt := prior.endedAt.arg()
	if prior.endedAt.class == "null" {
		endedAt = storeTimestamp(failedAt)
	}
	args = append(args, endedAt, prior.parentID.arg(), prior.state.arg(), prior.state.arg(), prior.state.arg(), prior.state.arg())
	_, evidenceArgs := restoredStateEvidenceSet(prior.priorStateRecord(), prior.state.v.(string))
	args = append(args, evidenceArgs...)
	args = append(args, instanceID, StatePending, resetVersion)
	r, err := s.execBusySendRestore(instanceID, restoreAfterFailedReuseSQL, args...)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", errPrefix, err)
	}
	n, err := r.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("%s rows affected: %w", errPrefix, err)
	}
	if n > 0 {
		return CondApplied, nil
	}
	return s.condNotApplied(instanceID, errPrefix)
}

// rollbackConn rolls back the transaction begun by hand on conn. If the
// ROLLBACK fails, the connection may still hold the transaction (or SQLite
// already ended it), so the connection is discarded rather than returned to
// the pool, and the pool dials a fresh one.
func rollbackConn(ctx context.Context, conn *sql.Conn) error {
	if _, err := conn.ExecContext(ctx, "ROLLBACK"); err != nil {
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		return err
	}
	return nil
}
