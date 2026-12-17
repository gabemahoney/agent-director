package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

// claudeCompactionRecord is the optional state_evidence.claude_compaction
// member. An inactive record retains its generation to fence an older clear
// after another compaction starts. It is not lifecycle confirmation evidence.
type claudeCompactionRecord struct {
	Generation  int64  `json:"generation"`
	Active      bool   `json:"active"`
	Token       string `json:"token"`
	Life        int64  `json:"life"`
	Session     string `json:"session"`
	ParentPID   int    `json:"parent_pid"`
	ParentStart string `json:"parent_start"`
}

// decodeClaudeCompactionRecord decodes the optional member of the entire
// state_evidence object. Absent or malformed data supplies no record; binding
// the decoded record to the current row is the store reader's responsibility.
func decodeClaudeCompactionRecord(raw string) (claudeCompactionRecord, bool) {
	var envelope struct {
		Record *claudeCompactionRecord `json:"claude_compaction"`
	}
	if len(raw) > 64<<10 || json.Unmarshal([]byte(raw), &envelope) != nil || envelope.Record == nil {
		return claudeCompactionRecord{}, false
	}
	r := *envelope.Record
	return r, r.Generation > 0 && r.Token != "" && r.Life >= 0 && r.Session != "" && r.ParentPID > 0 && r.ParentStart != ""
}

// ClaudeCompactionSample pins a callback to the launch, turn, parent and
// compaction generation observed at entry. It grants no authority without
// the committing write's own gate. It is internal hook/store data, never a
// public row or confirmation field.
type ClaudeCompactionSample struct {
	ClaudeEndSample
	ParentPID   int
	ParentStart string
	Generation  int64
	Active      bool
}

// SampleClaudeCompaction captures the current generation and its binding
// before a clearing callback waits on a writer. An eligible row without a
// record returns a bound sample at generation zero; no eligible row returns
// nil. A cleared record keeps its last generation with Active false.
func (s *Store) SampleClaudeCompaction(instanceID string) (*ClaudeCompactionSample, error) {
	var out *ClaudeCompactionSample
	err := s.readWithin(DefaultLockWait, "store: sample Claude compaction", func(ctx context.Context, conn *sql.Conn) error {
		var err error
		out, _, err = readClaudeCompaction(ctx, conn, instanceID)
		return err
	})
	return out, err
}

// SetClaudeCompactionHold sets the owned main PreCompact's hold and
// refresh Held waits in one transaction, without changing lifecycle state or
// its confirmation. The hook layer must exclude child callbacks; the store
// rechecks parent, session and the current covered, unended Claude route.
// The result says whether this invocation established a new generation.
func (s *Store) SetClaudeCompactionHold(ctx context.Context, instanceID string, gate HookGate, at time.Time) (bool, error) {
	var changed bool
	err := s.inWriteTxContext(ctx, DefaultLockWait, func(ctx context.Context, conn *sql.Conn) error {
		var err error
		changed, err = setClaudeCompactionHold(ctx, conn, instanceID, gate, busySendAt(at))
		return err
	})
	return changed && err == nil, err
}

// ClearClaudeCompactionHold clears only the still-current active generation
// sampled at entry to SessionStart compact, PostCompact, Stop, StopFailure or
// UserPromptSubmit. Nil, inactive, foreign or superseded samples clear nothing.
// The write rechecks ownership and any supplied current-end gate, refreshes
// Held waits atomically, and returns true only for the first matching clear.
// It neither emits input nor touches a wake file.
func (s *Store) ClearClaudeCompactionHold(ctx context.Context, instanceID string, gate HookGate, sample *ClaudeCompactionSample, at time.Time) (bool, error) {
	var changed bool
	err := s.inWriteTxContext(ctx, DefaultLockWait, func(ctx context.Context, conn *sql.Conn) error {
		var err error
		changed, err = clearClaudeCompactionHold(ctx, conn, instanceID, gate, sample, busySendAt(at))
		return err
	})
	return changed && err == nil, err
}

// ReadClaudeCompactionHold returns only an applicable active hold, or nil
// when none applies. This read-only observation makes no eligibility decision,
// changes no Result and issues no wake; tests should establish holds through
// SetClaudeCompactionHold or owned hook JSON rather than editing stored JSON.
func (s *Store) ReadClaudeCompactionHold(instanceID string) (*ClaudeCompactionSample, error) {
	sample, err := s.SampleClaudeCompaction(instanceID)
	if sample != nil && !sample.Active {
		sample = nil
	}
	return sample, err
}

// readClaudeCompaction binds optional metadata independently of confirmation
// value/epoch. A state-changing child/tool callback cannot erase the hold.
func readClaudeCompaction(ctx context.Context, q busySendLaunchSQL, id string) (*ClaudeCompactionSample, claudeCompactionRecord, error) {
	var sample ClaudeCompactionSample
	var raw sql.NullString
	var eligible bool
	err := q.QueryRowContext(ctx, `SELECT COALESCE(session_id,''), COALESCE(launch_token,''),
 COALESCE(life_number,0), turn_starts, COALESCE(pane_pid,0), COALESCE(pane_starttime,''), state_evidence,
 COALESCE(agent,'') IN ('','claude') AND state NOT IN ('pending','ended','missing') AND EXISTS (
 SELECT 1 FROM busy_send_launches l JOIN busy_conversations c ON c.conversation_id=l.conversation_id
 WHERE l.instance_id=spawns.instance_id AND c.conversation_id=spawns.busy_conversation_id
 AND c.publication='published' AND l.phase='current' AND l.launch_token=spawns.launch_token
 AND l.busy_send='covered' AND spawns.busy_send='covered' AND l.provider='claude'
 AND l.ended_at_ms IS NULL AND l.route_kind='claude_hooks' AND COALESCE(l.wake_path,'')<>'')
 FROM spawns WHERE instance_id=?`, id).Scan(&sample.Session, &sample.Token, &sample.Life, &sample.Starts,
		&sample.ParentPID, &sample.ParentStart, &raw, &eligible)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, claudeCompactionRecord{}, nil
	}
	if err != nil {
		return nil, claudeCompactionRecord{}, err
	}
	record, valid := decodeClaudeCompactionRecord(raw.String)
	if !eligible || sample.Token == "" || sample.Session == "" || sample.ParentPID <= 0 || sample.ParentStart == "" {
		return nil, record, nil
	}
	if valid && compactionBindingMatches(record, sample) {
		sample.Generation, sample.Active = record.Generation, record.Active
	}
	return &sample, record, nil
}

func compactionBindingMatches(r claudeCompactionRecord, s ClaudeCompactionSample) bool {
	return r.Token == s.Token && r.Life == s.Life && r.Session == s.Session &&
		r.ParentPID == s.ParentPID && r.ParentStart == s.ParentStart
}

func claudeCompactionOwned(ctx context.Context, q busySendLaunchSQL, id string, gate HookGate) (bool, error) {
	var owned bool
	err := q.QueryRowContext(ctx, `SELECT `+hookGateSQL+` FROM spawns WHERE instance_id=?`,
		append(hookGateArgs(gate), id)...).Scan(&owned)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return owned, err
}

func writeClaudeCompaction(ctx context.Context, q busySendLaunchSQL, id string, record claudeCompactionRecord, now int64) error {
	raw, err := json.Marshal(record)
	if err != nil {
		return err
	}
	if _, err := q.ExecContext(ctx, `UPDATE spawns SET state_evidence=json_set(
 CASE WHEN json_valid(state_evidence) THEN CASE WHEN json_type(state_evidence)='object' THEN state_evidence ELSE '{}' END ELSE '{}' END,
 '$.claude_compaction',json(?)), `+rowVersionAdvance+` WHERE instance_id=?`, string(raw), id); err != nil {
		return err
	}
	p, err := readBusySendPublished(ctx, q, id)
	if err != nil {
		return err
	}
	// On clear, resolve the former compaction cause from current facts. In
	// particular, an auto-compact or later submit can leave a real turn running.
	return refreshBusySendHeldWaits(ctx, q, p.conversation, BusySendWaitCompaction, now)
}

func setClaudeCompactionHold(ctx context.Context, q busySendLaunchSQL, id string, gate HookGate, now int64) (bool, error) {
	if gate.Event != "PreCompact" {
		return false, nil
	}
	owned, err := claudeCompactionOwned(ctx, q, id, gate)
	if err != nil || !owned {
		return false, err
	}
	sample, _, err := readClaudeCompaction(ctx, q, id)
	if err != nil || sample == nil || gate.SessionID != sample.Session {
		return false, err
	}
	if sample.Generation == math.MaxInt64 {
		return false, fmt.Errorf("store: Claude compaction generation exhausted")
	}
	r := claudeCompactionRecord{Generation: sample.Generation + 1, Active: true, Token: sample.Token,
		Life: sample.Life, Session: sample.Session, ParentPID: sample.ParentPID, ParentStart: sample.ParentStart}
	err = writeClaudeCompaction(ctx, q, id, r, now)
	return err == nil, err
}

func clearClaudeCompactionHold(ctx context.Context, q busySendLaunchSQL, id string, gate HookGate, entry *ClaudeCompactionSample, now int64) (bool, error) {
	if entry == nil || !entry.Active {
		return false, nil
	}
	switch gate.Event {
	case "PostCompact", "Stop", "StopFailure", "UserPromptSubmit":
	case "SessionStart":
		if !gate.SessionStartSoftRefresh {
			return false, nil
		}
	default:
		return false, nil
	}
	owned, err := claudeCompactionOwned(ctx, q, id, gate)
	if err != nil || !owned {
		return false, err
	}
	current, r, err := readClaudeCompaction(ctx, q, id)
	if err != nil || current == nil || !r.Active || r.Generation != entry.Generation || !compactionBindingMatches(r, *entry) ||
		current.Token != entry.Token || current.Life != entry.Life || current.ParentPID != entry.ParentPID ||
		current.ParentStart != entry.ParentStart || current.Session != gate.SessionID {
		return false, err
	}
	if gate.Event != "SessionStart" && current.Session != entry.Session {
		return false, nil
	}
	// The real submit may already have advanced its own counter. Main ends
	// instead use their original end gate in the lifecycle transaction.
	if gate.ClaudeEnd != nil {
		ok, err := claudeEndCurrent(ctx, q, id, gate)
		if err != nil || !ok {
			return false, err
		}
	}
	r.Active, r.Session = false, current.Session
	err = writeClaudeCompaction(ctx, q, id, r, now)
	return err == nil, err
}

// applyClaudeCompactionHook runs inside the already-applied lifecycle write's
// transaction. Entry sampling stays in Handle; no write-lock wait resamples it.
func applyClaudeCompactionHook(ctx context.Context, q busySendLaunchSQL, id string, gate HookGate) error {
	if gate.ClaudeCompactionCleared != nil {
		*gate.ClaudeCompactionCleared = false
	}
	if gate.ClaudeCompactionStart {
		_, err := setClaudeCompactionHold(ctx, q, id, gate, gate.ClaudeCompactionAt)
		return err
	}
	cleared, err := clearClaudeCompactionHold(ctx, q, id, gate, gate.ClaudeCompaction, gate.ClaudeCompactionAt)
	if err == nil && gate.ClaudeCompactionCleared != nil {
		*gate.ClaudeCompactionCleared = cleared
	}
	return err
}

// Preserve the independent record through nonterminal evidence rebuilds even
// when the lifecycle confirmation is absent. Ownership is checked on read.
const claudeCompactionRecordSQL = `(CASE WHEN json_valid(state_evidence) THEN CASE WHEN json_type(state_evidence,'$.claude_compaction')='object' THEN json_extract(state_evidence,'$.claude_compaction') END END)`

func claudeCompactionEvidenceSet(set, value string) string {
	const prefix = "state_evidence = "
	expr := strings.TrimPrefix(set, prefix)
	if value == StatePending || value == StateEnded || value == StateMissing {
		return prefix + `json_remove(` + expr + `,'$.claude_compaction')`
	}
	history := `CASE WHEN COALESCE(agent,'') IN ('claude','') AND ` + claudeCompactionRecordSQL + ` IS NOT NULL
 AND json_extract(` + claudeCompactionRecordSQL + `,'$.token')=COALESCE(launch_token,'')
 AND json_extract(` + claudeCompactionRecordSQL + `,'$.life')=COALESCE(life_number,0)
 AND json_extract(` + claudeCompactionRecordSQL + `,'$.session')=COALESCE(session_id,'')
 AND json_extract(` + claudeCompactionRecordSQL + `,'$.parent_pid')=pane_pid
 AND json_extract(` + claudeCompactionRecordSQL + `,'$.parent_start')=pane_starttime
 THEN json_object('claude_compaction',json(` + claudeCompactionRecordSQL + `)) END`
	return prefix + `COALESCE(json_patch(` + expr + `,COALESCE(` + history + `,'{}')),` + history + `)`
}
