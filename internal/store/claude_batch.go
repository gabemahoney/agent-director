package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"time"
)

// ClaudeBatchCall carries only membership evidence, never tool identity or a
// claimed verdict. Missing input differs from the JSON value null.
type ClaudeBatchCall struct {
	ToolName  string          `json:"tool_name"`
	ToolInput json.RawMessage `json:"tool_input"`
}

// ClaudeBatchSample pins the callback's entry generation and request ceiling.
// Like ClaudeEndSample it grants no authority without the write's own gate.
type ClaudeBatchSample struct {
	ClaudeEndSample
	Ceiling int64
}

// SampleClaudeBatch reads generation and ceiling in one SQLite snapshot, before
// liveness probes or a write-lock wait can admit a newer request or turn.
//
// Main Claude batch proof must use SampleClaudeBatch followed by ProveClaudeBatch;
// do not derive per-tool identity from argument equality.
func (s *Store) SampleClaudeBatch(id string) (*ClaudeBatchSample, error) {
	var sample ClaudeBatchSample
	err := s.db.QueryRow(`SELECT COALESCE(session_id,''), COALESCE(launch_token,''),
 COALESCE(life_number,0), turn_starts,
 COALESCE((SELECT MAX(request_id) FROM permission_requests WHERE instance_id=spawns.instance_id),0)
 FROM spawns WHERE instance_id=? AND COALESCE(agent,'') IN ('','claude')
 AND state NOT IN ('ended','missing')`, id).
		Scan(&sample.Session, &sample.Token, &sample.Life, &sample.Starts, &sample.Ceiling)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("store: sample Claude batch: %w", err)
	}
	return &sample, nil
}

// ProveClaudeBatch marks only matching main requests of the sampled launch/life
// gone. The synchronous batch barrier, not argument equality, establishes that
// all its calls resolved. Probes run outside the lock; the single UPDATE checks
// their exact candidates, ownership, time/ID cuts, generation and hook gate
// again. Unknown liveness or input leaves the dialog held. No answer, state or
// execution claim is written, including for an unanswered fallen-back request.
//
// Main Claude batch proof must use SampleClaudeBatch followed by ProveClaudeBatch;
// do not derive per-tool identity from argument equality.
func (s *Store) ProveClaudeBatch(id string, gate HookGate, sample ClaudeBatchSample, calls []ClaudeBatchCall,
	start, at time.Time, gone func(PermissionRow) bool) (int64, error) {
	if gone == nil || start.IsZero() || sample.Session == "" || sample.Token == "" ||
		sample.Session != gate.SessionID || sample.Ceiling == 0 || len(calls) == 0 {
		return 0, nil
	}
	// Keep every bound in both the candidate read and the UPDATE. In particular,
	// a request admitted in this millisecond is not strictly before the hook.
	where := `pr.instance_id=? AND pr.agent_id IS NULL AND pr.main_turn_end_eligible=1
 AND pr.proven_gone_at IS NULL AND pr.request_id<=? AND pr.admitted_at<?
 AND pr.owner_launch_token=? AND pr.owner_life_number=? AND pr.owner_session_id=?`
	args := []any{id, sample.Ceiling, start.UnixMilli(), sample.Token, sample.Life, sample.Session}
	rows, err := queryPermissionRows(s.db.Query, `SELECT `+permissionColumns+` FROM permission_requests pr WHERE `+where,
		"store: Claude batch candidates", args...)
	if err != nil {
		return 0, err
	}
	var candidates []string
	var candidateArgs []any
	for _, r := range rows {
		matched := false
		for _, call := range calls {
			if r.ToolName == call.ToolName && equalBatchInput([]byte(r.ToolInput), call.ToolInput) {
				matched = true
				break
			}
		}
		if !matched || !gone(r) {
			continue
		}
		// Retain the precise liveness subject and input examined before waiting.
		candidates = append(candidates, `(pr.request_id=? AND pr.tool_name=? AND pr.tool_input=?
 AND COALESCE(pr.hook_pid,0)=? AND COALESCE(pr.hook_starttime,'')=? AND COALESCE(pr.hook_pidns,'')=?)`)
		candidateArgs = append(candidateArgs, r.RequestID, r.ToolName, r.ToolInput, r.Hook.PID, r.Hook.Starttime, r.Hook.PIDNamespace)
	}
	if len(candidates) == 0 {
		return 0, nil
	}
	if at.IsZero() {
		at = time.Now()
	}
	write := `UPDATE permission_requests AS pr SET proven_gone_at=?, proven_gone_how=?
 WHERE ` + where + ` AND (` + strings.Join(candidates, " OR ") + `)
 AND EXISTS (SELECT 1 FROM spawns WHERE instance_id=? AND COALESCE(agent,'') IN ('','claude')
 AND state NOT IN ('ended','missing') AND session_id=? AND launch_token=?
 AND COALESCE(life_number,0)=? AND turn_starts=? AND ` + hookGateSQL + `)`
	writeArgs := append([]any{millisArg(at), ProvenGoneToolBatchEnd}, args...)
	writeArgs = append(writeArgs, candidateArgs...)
	writeArgs = append(writeArgs, id, sample.Session, sample.Token, sample.Life, sample.Starts)
	writeArgs = append(writeArgs, hookGateArgs(gate)...)
	var count int64
	err = s.inWriteTx(DefaultLockWait, func(ctx context.Context, conn *sql.Conn) error {
		res, err := conn.ExecContext(ctx, write, writeArgs...)
		if err == nil {
			count, err = res.RowsAffected()
		}
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("store: prove Claude batch: %w", err)
	}
	return count, nil
}

func equalBatchInput(a, b []byte) bool {
	left, ok := parseBatchInput(a)
	if !ok {
		return false
	}
	right, ok := parseBatchInput(b)
	return ok && reflect.DeepEqual(left, right)
}

// UseNumber avoids float rounding that could equate different tool arguments.
// Keep number spellings exact as well; uncertain equivalence is a safe miss.
// Reject duplicate keys rather than choosing one interpretation of evidence.
func parseBatchInput(raw []byte) (any, bool) {
	if !json.Valid(raw) {
		return nil, false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var read func() (any, bool)
	read = func() (any, bool) {
		token, err := d.Token()
		if err != nil {
			return nil, false
		}
		switch token {
		case json.Delim('{'):
			value := map[string]any{}
			for d.More() {
				key, err := d.Token()
				if err != nil {
					return nil, false
				}
				name := key.(string) // json.Valid guarantees an object key
				if _, exists := value[name]; exists {
					return nil, false
				}
				item, ok := read()
				if !ok {
					return nil, false
				}
				value[name] = item
			}
			_, err := d.Token()
			return value, err == nil
		case json.Delim('['):
			value := []any{}
			for d.More() {
				item, ok := read()
				if !ok {
					return nil, false
				}
				value = append(value, item)
			}
			_, err := d.Token()
			return value, err == nil
		default:
			return token, true
		}
	}
	value, ok := read()
	_, end := d.Token()
	return value, ok && end == io.EOF
}
