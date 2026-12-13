package apitest

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	_ "modernc.org/sqlite"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
)

// SeedSpawn inserts a single spawn row and transitions it to state.
//
//   - dbPath: path to the SQLite store file.
//
//   - id: instance_id; auto-generated UUID if empty.
//
//   - state: target state (e.g. "waiting", "working", "ended"). Defaults to
//     "waiting" if empty.
//
//   - cwd: working directory stored on the row; defaults to "/tmp" if empty.
//
//   - relayMode: relay_mode value ("on"|"off"|""). Defaults to "off" if empty.
//
//   - sessionID: if non-empty, recorded after InsertPending through a gated
//     soft-refresh hook (SR-22.9) so the row has a session_id (required
//     by the resume verb's pre-flight) and keeps its state: a pending row
//     seeded with a session id stays pending. Only the session id is seeded
//     here; the identity columns (pid/proc_starttime/jsonl_path) are seeded
//     via opts below.
//
//   - createStore: if true the store is created when missing (OpenOrInit);
//     if false the store must already exist (Open).
//
//   - opts: optional trailing SpawnOption values seeding columns the store
//     writes above cannot (the v3 identity/liveness columns, the v5 columns,
//     timestamps and raw structured text) and session history
//     (WithSessionHistory). WithNotes supplies input to the production
//     InsertPending transaction, before these column overrides. Other options
//     and the SR-20.3 defaults are applied by
//     apitest-internal SQL in one transaction after the InsertPending and
//     gated hook sequence:
//     one UPDATE writes the options and defaults, for a pending row with no
//     launch-start option a second UPDATE sets the default launch start from
//     the final started_at, and then each WithSessionHistory entry is
//     inserted into session_history in seeding order (a duplicate session id
//     is an error; with no WithSessionHistory no history is written). None of
//     these statements advances row_version.
//
// The hook writes are the row's own agent's (SR-22.9): every hook write is
// gated on the hook's parent being the row's recorded pane process, so the
// seed pane (TestPanePID with storefix.SeedPaneStarttime) is recorded first
// (storefix.WithSeedPane) and the gated writes carry the matching gate
// (storefix.SeedAgentWrites); the pane and process identity are then written
// back, and the final UPDATE below writes the defaults and options.
//
// SR-20.3 defaults, for every column no option names: a well-formed launch
// token (16 lowercase hex, distinct per row), tmux_socket TestSocket,
// no_pre_trust 0, life_number 0, no process identity (pid and proc_starttime
// NULL) and no server identity (NULL); a live row
// (store.IsLiveState) gets the pane TestPaneID with pid TestPanePID and no
// pane start time, and a row in a terminal state no pane (NULL), so the
// Recorder session tmuxfix.Recorder.SeedRowSession seeds for the row holds
// the row's pane; a pending row's launch start is its final started_at
// (after WithStartedAt) in whole seconds as milliseconds (none when
// started_at does not parse as a time), and a row in any other state has
// none. WithLaunchIdentity and WithNoLaunchToken override the pane default
// with the other launch-identity columns. Every seeded row is settled
// (b.3ie): settled_state is its state and state_changed_ms 0, so status, get
// and list report its state at once whatever the settle time.
//
// Seeding and row_version: InsertPending starts the row at 0, and the gated
// soft refresh that records the session id (when sessionID is non-empty) and
// the gated transition (when state is not "pending") each add one. The seed
// pane writes, the option/default UPDATEs above and the apitest and storefix
// backdating fixtures add nothing. So a pending row seeded with no session id is at 0,
// like a fresh insert, and every other seed starts above 0. Tests assert
// version deltas (after minus before, both read through ReadSpawnColumns),
// never absolute values, except for a row the test inserted itself.
//
// Every seeded row is a Claude row (agent claude, no end report) unless
// WithAgent or WithEndReportedAt says otherwise. Options also seed matching
// core provider/life/token facts, and the final agent's busy-send coverage
// (seedAgentCoverage), in their transaction. Its Turn Start counter is
// the insert's 0 unless WithTurnStarts says otherwise, and it has no Template
// on record (template_name NULL) unless WithTemplateName names one.
//
// Returns the instance_id that was written.
func SeedSpawn(dbPath, id, state, cwd, relayMode, sessionID string, createStore bool, opts ...SpawnOption) (string, error) {
	var (
		s   *store.Store
		err error
	)
	if createStore {
		s, err = store.OpenOrInit(dbPath)
	} else {
		s, err = store.Open(dbPath)
	}
	if err != nil {
		return "", fmt.Errorf("SeedSpawn: open store: %w", err)
	}
	defer s.Close() //nolint:errcheck

	if id == "" {
		id = uuid.NewString()
	}
	if cwd == "" {
		cwd = "/tmp"
	}
	if state == "" {
		state = store.StateWaiting
	}
	if relayMode == "" {
		relayMode = "off"
	}
	input := &spawnOpts{}
	for _, opt := range opts {
		opt(input)
	}

	if err := s.InsertPending(store.Spawn{
		InstanceID:      id,
		CWD:             cwd,
		TmuxSessionName: "ts-" + id,
		RelayMode:       relayMode,
		Agent:           store.AgentClaude,
		Notes:           input.notes,
	}); err != nil {
		return "", fmt.Errorf("SeedSpawn: InsertPending: %w", err)
	}

	if sessionID != "" || state != store.StatePending {
		if err := storefix.WithSeedPane(dbPath, id, func(gate store.HookGate) error {
			return storefix.SeedAgentWrites(s, gate, id, sessionID, state)
		}); err != nil {
			return "", fmt.Errorf("SeedSpawn: %w", err)
		}
	}

	if err := applySpawnColumns(dbPath, id, state, input); err != nil {
		return "", err
	}

	return id, nil
}

// applySpawnColumns writes the option overrides and the SR-20.3 defaults onto
// the already-seeded row through a raw parameterised UPDATE, then inserts the
// WithSessionHistory entries, all in one transaction. apitest is the single blessed location for these column
// literals (SR-20.2 binds the no-inline-SQL rule to tests, not this helper).
// The column names come from the options' literals, never from input. The
// pending default launch start is a second statement because it reads the
// final started_at, which the first may have written.
func applySpawnColumns(dbPath, id, state string, o *spawnOpts) error {
	token, err := newLaunchToken()
	if err != nil {
		return fmt.Errorf("SeedSpawn: launch token: %w", err)
	}
	defaults := map[string]any{
		"launch_token":          token,
		"tmux_socket":           TestSocket,
		"no_pre_trust":          int64(0),
		"life_number":           int64(0),
		"tmux_server_pid":       nil,
		"tmux_server_started":   nil,
		"tmux_server_starttime": nil,
		"pane_id":               nil,
		"pane_pid":              nil,
		"pane_starttime":        nil,
		"pid":                   nil,
		"proc_starttime":        nil,
		// Settled (b.3ie): the seeding hook writes run with no settle time,
		// which leaves the previous raw value as settled_state and stamps
		// the change now, so a read with a settle time would report the
		// seed's pending; the seeded row reads its state at once instead.
		"settled_state":        state,
		"state_changed_ms":     int64(0),
		"family_state":         familySeedState(state),
		"family_settled_state": familySeedState(state),
		"family_changed_ms":    int64(0),
	}
	if store.IsLiveState(state) {
		defaults["pane_id"], defaults["pane_pid"] = TestPaneID, int64(TestPanePID)
	}
	for col, v := range defaults {
		if !o.has(col) {
			o.set(col, v)
		}
	}
	seen := make(map[string]bool, len(o.history))
	for _, h := range o.history {
		if seen[h.SessionID] {
			return fmt.Errorf("SeedSpawn: WithSessionHistory: duplicate session id %q for instance %s (one entry per instance and session id)", h.SessionID, id)
		}
		seen[h.SessionID] = true
	}
	pendingDefaultStart := !o.has("launch_started_at") && state == store.StatePending
	if !o.has("launch_started_at") && !pendingDefaultStart {
		o.set("launch_started_at", nil)
	}

	cols := make([]string, 0, len(o.cols))
	for col := range o.cols {
		cols = append(cols, col)
	}
	sort.Strings(cols)
	setClauses := make([]string, 0, len(cols))
	args := make([]any, 0, len(cols)+1)
	for _, col := range cols {
		setClauses = append(setClauses, col+" = ?")
		args = append(args, o.cols[col])
	}
	args = append(args, id)

	raw, err := openRawStore(dbPath)
	if err != nil {
		return fmt.Errorf("SeedSpawn: %w", err)
	}
	defer raw.Close() //nolint:errcheck

	tx, err := raw.Begin()
	if err != nil {
		return fmt.Errorf("SeedSpawn: begin options tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }() // no-op after Commit
	q := "UPDATE spawns SET " + strings.Join(setClauses, ", ") + " WHERE instance_id = ?"
	if _, err := tx.Exec(q, args...); err != nil {
		return fmt.Errorf("SeedSpawn: apply options UPDATE: %w", err)
	}
	if pendingDefaultStart {
		if _, err := tx.Exec(`UPDATE spawns
		    SET launch_started_at = CAST(strftime('%s', started_at) AS INTEGER) * 1000
		  WHERE instance_id = ?`, id); err != nil {
			return fmt.Errorf("SeedSpawn: default launch start UPDATE: %w", err)
		}
	}
	// Options can replace the insertion's provider, life and token. Keep the
	// permanent core consistent in this same fixture transaction; production
	// resume deliberately refuses a provider change within a conversation.
	if _, err := tx.Exec(`UPDATE busy_conversations SET provider = (
	    SELECT CASE WHEN COALESCE(agent, '') = '' THEN 'claude' ELSE agent END FROM spawns WHERE instance_id = ?)
	    WHERE conversation_id = (SELECT busy_conversation_id FROM spawns WHERE instance_id = ?)`, id, id); err != nil {
		return fmt.Errorf("SeedSpawn: core provider: %w", err)
	}
	if _, err := tx.Exec(`UPDATE busy_send_launches SET
	    provider = (SELECT CASE WHEN COALESCE(agent, '') = '' THEN 'claude' ELSE agent END FROM spawns WHERE instance_id = ?),
	    life_number = (SELECT life_number FROM spawns WHERE instance_id = ?),
	    launch_token = (SELECT CASE WHEN typeof(launch_token) = 'text' THEN launch_token END FROM spawns WHERE instance_id = ?)
	    WHERE instance_id = ? AND phase = 'current'`, id, id, id, id); err != nil {
		return fmt.Errorf("SeedSpawn: core Launch identity: %w", err)
	}
	if err := seedAgentCoverage(tx, id, o); err != nil {
		return err
	}
	if err := insertSessionHistory(tx, id, o.history); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("SeedSpawn: commit options tx: %w", err)
	}
	return nil
}

// seedAgentCoverage records, on tx, the busy-send coverage of id's final
// agent (store.BusySendCoverageForAgent) on its row, current Launch and
// published conversation, as that agent's own insertion records it: the seed
// inserts a Claude row, and WithAgent changes the agent afterwards. A Launch
// that is not a covered Claude one keeps no route, as recordBusySendClaudeRoute
// records none for it.
func seedAgentCoverage(tx *sql.Tx, id string, o *spawnOpts) error {
	var agent string
	if err := tx.QueryRow(`SELECT COALESCE(agent, '') FROM spawns WHERE instance_id = ?`, id).Scan(&agent); err != nil {
		return fmt.Errorf("SeedSpawn: core coverage: %w", err)
	}
	coverage := store.BusySendCoverageForAgent(agent)
	var capabilities []*store.BusySendLaunchCapabilities
	if o.busyCapabilitiesSet {
		coverage = store.BusySendNotCovered
		if o.busyCapabilities != nil {
			coverage = store.BusySendCovered
		}
		capabilities = append(capabilities, o.busyCapabilities)
	}
	if err := seedBusySendCoverageTx(tx, id, coverage, coverage, capabilities...); err != nil {
		return fmt.Errorf("SeedSpawn: core coverage: %w", err)
	}
	if coverage == store.BusySendCovered && (agent == "" || agent == store.AgentClaude) {
		return nil
	}
	if _, err := tx.Exec(`UPDATE busy_send_launches SET route_kind = NULL, route_id = NULL, wake_path = NULL
	    WHERE instance_id = ? AND phase = 'current'`, id); err != nil {
		return fmt.Errorf("SeedSpawn: core route: %w", err)
	}
	return nil
}

// insertSessionHistory inserts the WithSessionHistory entries for id on tx,
// one INSERT each in seeding order, so history_id rises with seeding order.
// An entry with no RecordedAt takes the column's default (the current time).
func insertSessionHistory(tx *sql.Tx, id string, entries []SessionHistorySeed) error {
	for _, h := range entries {
		var pathArg any
		if h.JSONLPath != "" {
			pathArg = h.JSONLPath
		}
		var err error
		if h.RecordedAt.IsZero() {
			_, err = tx.Exec(`INSERT INTO session_history
			    (instance_id, session_id, jsonl_path, life_number)
			  VALUES (?, ?, ?, ?)`, id, h.SessionID, pathArg, h.Life)
		} else {
			_, err = tx.Exec(`INSERT INTO session_history
			    (instance_id, session_id, jsonl_path, life_number, recorded_at)
			  VALUES (?, ?, ?, ?, ?)`, id, h.SessionID, pathArg, h.Life,
				h.RecordedAt.UTC().Format(storeTimestampLayout))
		}
		if err != nil {
			return fmt.Errorf("SeedSpawn: WithSessionHistory %q: %w", h.SessionID, err)
		}
	}
	return nil
}

// newLaunchToken returns a fresh well-formed launch token: 64 random bits as
// 16 lowercase hexadecimal characters (SR-3.5).
func newLaunchToken() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// openRawStore opens a raw connection to an existing store file, never
// creating one, with the store's busy timeout.
func openRawStore(dbPath string) (*sql.DB, error) {
	if _, err := os.Stat(dbPath); err != nil {
		return nil, fmt.Errorf("store file: %w", err)
	}
	raw, err := sql.Open("sqlite", fmt.Sprintf("%s?_pragma=busy_timeout(%d)", dbPath, store.DefaultBusyTimeoutMs))
	if err != nil {
		return nil, fmt.Errorf("raw open: %w", err)
	}
	return raw, nil
}

// SeedParentChild sets the parent_id on childID to parentID.
// Both rows must already exist in the store at dbPath.
func SeedParentChild(dbPath, parentID, childID string) error {
	s, err := store.Open(dbPath)
	if err != nil {
		return fmt.Errorf("SeedParentChild: open store: %w", err)
	}
	defer s.Close() //nolint:errcheck

	if err := s.SetParentID(childID, parentID); err != nil {
		return fmt.Errorf("SeedParentChild: SetParentID: %w", err)
	}
	return InitializeFamilyHistory(dbPath)
}

// PermissionRequestSeed is the result of SeedPermissionRequest.
type PermissionRequestSeed struct {
	// RequestID is the AUTOINCREMENT row id assigned by the store on insert.
	RequestID int64
	// RequestToken is the UUIDv4 token used to address the request from clients.
	RequestToken string
}

// SeedPermissionRequest inserts an open permission request for spawnID
// using toolName. The spawn row must already exist. The INSERT is the gated
// hook write (SR-22.9) played by the row's own agent (storefix.WithSeedPane;
// the row's pane and process identity are left as they were). Returns both
// the request_id (AUTOINCREMENT) and the request_token (UUIDv4) so callers can
// reference the row by either key.
func SeedPermissionRequest(dbPath, spawnID, toolName string, opts ...PermissionOption) (PermissionRequestSeed, error) {
	s, err := store.Open(dbPath)
	if err != nil {
		return PermissionRequestSeed{}, fmt.Errorf("SeedPermissionRequest: open store: %w", err)
	}
	defer s.Close() //nolint:errcheck

	requestToken := uuid.NewString()
	if err := storefix.WithSeedPane(dbPath, spawnID, func(gate store.HookGate) error {
		applied, err := s.UpsertOpenPermissionRequest(spawnID, gate, requestToken, toolName, "{}", 0, "")
		if err == nil && !applied.Applied {
			err = fmt.Errorf("hook not applied (reason %q)", applied.Reason)
		}
		return err
	}); err != nil {
		return PermissionRequestSeed{}, fmt.Errorf("SeedPermissionRequest: upsert: %w", err)
	}

	row, err := s.GetPermissionRequest(spawnID, requestToken)
	if err != nil {
		return PermissionRequestSeed{}, fmt.Errorf("SeedPermissionRequest: get: %w", err)
	}
	if err := SetPermissionFacts(dbPath, row.RequestID, opts...); err != nil {
		return PermissionRequestSeed{}, err
	}
	row, err = s.GetPermissionRequest(spawnID, permissionToken(opts, requestToken))
	if err != nil {
		return PermissionRequestSeed{}, err
	}
	return PermissionRequestSeed{RequestID: row.RequestID, RequestToken: row.RequestToken}, nil
}

// AgePermissionRequest backdates the created_at of request requestID by
// createdAgo and records its hook_gone_at hookGoneAgo before now, each only
// when positive, through a raw connection (the store writes neither on
// request): a request recorded before schema v7 (SeedPermissionRequest)
// backdated past the relay window has fallen back by time, and one whose
// hook was found gone more than 2 s ago can be recorded answered outside
// agent-director (record-pane-answer; b.146 rule 13).
func AgePermissionRequest(dbPath string, requestID int64, createdAgo, hookGoneAgo time.Duration) error {
	if createdAgo <= 0 && hookGoneAgo <= 0 {
		return nil
	}
	raw, err := openRawStore(dbPath)
	if err != nil {
		return fmt.Errorf("AgePermissionRequest: %w", err)
	}
	defer raw.Close() //nolint:errcheck
	now := time.Now().UTC()
	if createdAgo > 0 {
		if _, err := raw.Exec(`UPDATE permission_requests SET created_at = ? WHERE request_id = ?`,
			now.Add(-createdAgo).Format("2006-01-02 15:04:05"), requestID); err != nil {
			return fmt.Errorf("AgePermissionRequest: created_at: %w", err)
		}
	}
	if hookGoneAgo > 0 {
		if _, err := raw.Exec(`UPDATE permission_requests SET hook_gone_at = ? WHERE request_id = ?`,
			now.Add(-hookGoneAgo).UnixMilli(), requestID); err != nil {
			return fmt.Errorf("AgePermissionRequest: hook_gone_at: %w", err)
		}
	}
	return nil
}

// SeedTemplate writes body to templatesDir/<name>.toml (creating the
// directory if missing). Returns the absolute path of the written file.
func SeedTemplate(templatesDir, name, body string) (string, error) {
	if err := os.MkdirAll(templatesDir, 0o700); err != nil {
		return "", fmt.Errorf("SeedTemplate: mkdir %q: %w", templatesDir, err)
	}
	outPath := filepath.Join(templatesDir, name+".toml")
	if err := os.WriteFile(outPath, []byte(body), 0o600); err != nil {
		return "", fmt.Errorf("SeedTemplate: write %q: %w", outPath, err)
	}
	return outPath, nil
}

// InitStore creates a fresh initialized SQLite store at dbPath
// (creating parent directories as needed), then closes it immediately.
// Returns the dbPath so callers can chain: path, err := InitStore(p).
func InitStore(dbPath string) (string, error) {
	s, err := store.OpenOrInit(dbPath)
	if err != nil {
		return "", fmt.Errorf("InitStore: %w", err)
	}
	if err := s.Close(); err != nil {
		return "", fmt.Errorf("InitStore: close: %w", err)
	}
	return dbPath, nil
}

// currentLaunchToken reads instanceID's current launch_token on raw, the launch
// a seeded subagent entry or claimable launch belongs to by default. A missing
// row, or one with no launch token, is an error.
func currentLaunchToken(raw *sql.DB, who, instanceID string) (string, error) {
	var token sql.NullString
	err := raw.QueryRow(`SELECT launch_token FROM spawns WHERE instance_id = ?`, instanceID).Scan(&token)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("%s: %w: %s", who, store.ErrSpawnNotFound, instanceID)
	}
	if err != nil {
		return "", fmt.Errorf("%s: read launch token: %w", who, err)
	}
	if !token.Valid || token.String == "" {
		return "", fmt.Errorf("%s: instance %s has no launch token", who, instanceID)
	}
	return token.String, nil
}

// SeedSubagent inserts one subagents row for the seeded spawn instanceID,
// through a raw connection: it bypasses the hook gate, the entry cap and every
// transition rule, so a test can seed any entry, running, stopped or lost,
// record or observation, of the current or an earlier launch, with any field
// null or set. Defaults for a column no option names: subagent_id as given, the
// row's current launch token, confirmed 1, state running, opened_at and
// activity_at SeededSubagentMs, life_number the owning row's current life, every other column NULL (see SubagentOption).
// The row must exist. Install writefailfix's subagent kind
// (storefix.WriteFailSubagentRecord) after seeding: it fails this insert too.
func SeedSubagent(dbPath, instanceID, subagentID string, opts ...SubagentOption) error {
	o := &subagentOpts{}
	for _, opt := range opts {
		opt(o)
	}
	raw, err := openRawStore(dbPath)
	if err != nil {
		return fmt.Errorf("SeedSubagent: %w", err)
	}
	defer raw.Close() //nolint:errcheck

	launch := o.launch
	if launch == "" {
		if launch, err = currentLaunchToken(raw, "SeedSubagent", instanceID); err != nil {
			return err
		}
	}
	var life int64
	if err := raw.QueryRow(`SELECT life_number FROM spawns WHERE instance_id = ?`, instanceID).Scan(&life); err != nil {
		return fmt.Errorf("SeedSubagent: current life: %w", err)
	}
	defaults := map[string]any{
		"life_number": life,
		"confirmed":   int64(1),
		"state":       store.SubagentStateRunning,
		"opened_at":   SeededSubagentMs,
		"activity_at": SeededSubagentMs,
	}
	for col, v := range defaults {
		if _, ok := o.cols[col]; !ok {
			o.set(col, v)
		}
	}
	o.set("instance_id", instanceID)
	o.set("subagent_id", subagentID)
	o.set("launch_token", launch)

	cols := make([]string, 0, len(o.cols))
	for col := range o.cols {
		cols = append(cols, col)
	}
	sort.Strings(cols)
	args := make([]any, len(cols))
	for i, col := range cols {
		args[i] = o.cols[col]
	}
	q := "INSERT INTO subagents (" + strings.Join(cols, ", ") + ") VALUES (?" + strings.Repeat(", ?", len(cols)-1) + ")"
	if _, err := raw.Exec(q, args...); err != nil {
		return fmt.Errorf("SeedSubagent: insert %q for %s: %w", subagentID, instanceID, err)
	}
	return nil
}

// SeedSubagentLaunch inserts one subagent_launches row (a claimable launch)
// for the seeded spawn instanceID and the Agent tool call toolUseID, through a
// raw connection that bypasses the gate and the claimable-launch cap.
// Defaults: the row's current launch token, the type "general-purpose",
// opened_at SeededSubagentMs (see SubagentLaunchOption). The row must exist.
// Install writefailfix's subagent kind after seeding: it fails this insert too.
func SeedSubagentLaunch(dbPath, instanceID, toolUseID string, opts ...SubagentLaunchOption) error {
	o := &subagentLaunchOpts{typ: "general-purpose", openedAt: SeededSubagentMs}
	for _, opt := range opts {
		opt(o)
	}
	raw, err := openRawStore(dbPath)
	if err != nil {
		return fmt.Errorf("SeedSubagentLaunch: %w", err)
	}
	defer raw.Close() //nolint:errcheck

	launch := o.launch
	if launch == "" {
		if launch, err = currentLaunchToken(raw, "SeedSubagentLaunch", instanceID); err != nil {
			return err
		}
	}
	if _, err := raw.Exec(`INSERT INTO subagent_launches
	    (instance_id, launch_token, tool_use_id, subagent_type, opened_at)
	  VALUES (?, ?, ?, ?, ?)`, instanceID, launch, toolUseID, o.typ, o.openedAt); err != nil {
		return fmt.Errorf("SeedSubagentLaunch: insert %q for %s: %w", toolUseID, instanceID, err)
	}
	return nil
}

// NotesReadSeed describes one row in SeedNotesReadSurface (reusable fixture).
// Future Notes read-surface tests must reuse this row description.
type NotesReadSeed struct{ ID, State, Notes string }

// SeedNotesReadSurface reuses SeedSpawn and the Light Row process fixture for
// paired Notes/empty rows in every state across Go, CLI and MCP read tests.
// Future Go, CLI and MCP Notes read tests must reuse this fixture.
func SeedNotesReadSurface(t testing.TB, path string) []NotesReadSeed {
	t.Helper()
	live, err := ReadSurfaceProcessOptions()
	if err != nil {
		t.Fatal(err)
	}
	rows := []NotesReadSeed{}
	for _, state := range []string{"pending", "waiting", "working", "ask_user", "check_permission", "ended", "missing"} {
		for i, text := range []string{"", strings.Repeat("雪", 340) + "\nend"} {
			id := fmt.Sprintf("notes-%s-%d", state, i)
			opts := append([]SpawnOption{WithNotes(text), WithNoPane(), WithRawLabels(`{"notes":"matrix"}`)}, live...)
			if _, err := SeedSpawn(path, id, state, "/tmp/notes-read", "off", "", true, opts...); err != nil {
				t.Fatal(err)
			}
			rows = append(rows, NotesReadSeed{id, state, text})
		}
	}
	for _, id := range []string{"notes-waiting-0", "notes-waiting-1"} {
		if err := SeedParentChild(path, "notes-pending-0", id); err != nil {
			t.Fatal(err)
		}
	}
	return rows
}

// NotesListCase is shared by the Go, CLI and MCP exclusion checks.
// Future Go, CLI and MCP Notes exclusion tests must reuse this case type.
type NotesListCase struct {
	Params map[string]any
	IDs    []string
}

// NotesListCases extends the Light Row filter coverage with exact, nonempty
// Notes-bearing and empty selections. Limit uses a fixed selected ID.
// Future Notes list-filter tests must reuse these cases.
func NotesListCases(rows []NotesReadSeed) []NotesListCase {
	all := []string{}
	for _, r := range rows {
		all = append(all, r.ID)
	}
	cases := []NotesListCase{
		{map[string]any{}, all},
		{map[string]any{"label": []string{"notes=matrix"}}, all},
		{map[string]any{"parent": "notes-pending-0"}, []string{"notes-waiting-0", "notes-waiting-1"}},
		{map[string]any{"cwd": "/tmp/notes-read"}, all},
		{map[string]any{"tmux_session_name": "ts-notes-ended-1"}, []string{"notes-ended-1"}},
		{map[string]any{"tmux_session_name": "ts-notes-ended-1", "limit": 1}, []string{"notes-ended-1"}},
	}
	for _, state := range []string{"pending", "waiting", "working", "ask_user", "check_permission", "ended", "missing"} {
		cases = append(cases, NotesListCase{map[string]any{"state": []string{state}}, []string{"notes-" + state + "-0", "notes-" + state + "-1"}})
	}
	return cases
}

// CheckNotesLightList reuses the independent Light Row key checker and pins
// selected IDs, so exclusion never passes on an empty selection.
// Future Notes list-exclusion tests must reuse this checker.
func CheckNotesLightList(t testing.TB, raw []byte, want []string) {
	t.Helper()
	rows := CheckLightList(t, raw)
	got := []string{}
	for id, row := range rows {
		got = append(got, id)
		if _, ok := row["notes"]; ok {
			t.Fatal("Light Row exposed Notes")
		}
	}
	slices.Sort(got)
	expected := slices.Clone(want)
	slices.Sort(expected)
	if !slices.Equal(got, expected) {
		t.Fatalf("list IDs=%v; want %v", got, expected)
	}
}

// CheckNotesRead checks exact bytes and presence on a full wire row.
// Future full-row Notes wire tests must reuse this checker.
func CheckNotesRead(t testing.TB, raw []byte, id, text string) {
	t.Helper()
	var row struct {
		ID    string  `json:"instance_id"`
		Notes *string `json:"notes"`
	}
	if err := json.Unmarshal(raw, &row); err != nil {
		t.Fatal(err)
	}
	if row.ID != id || row.Notes == nil || *row.Notes != text {
		t.Fatalf("%s Notes=%v; want %q", row.ID, row.Notes, text)
	}
}
