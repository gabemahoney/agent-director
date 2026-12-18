package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// This feature owns its schema; only an applied relay-off record transaction
// creates it. Do not register it in fresh-store DDL, migrations or core checks.
// Readers (including both Family Read forms) and terminal/proof writers MUST
// reuse relayOffPromptsAbsent and never create it. Records count only when
// their launch_token IS the owning row's current token, preserving raw NULLs.
const (
	relayOffPromptsTable         = "relay_off_prompts"
	relayOffPromptsInstanceIndex = "relay_off_prompts_instance_id"
	relayOffPromptsDDL           = `CREATE TABLE IF NOT EXISTS ` + relayOffPromptsTable + ` (
 record_id INTEGER PRIMARY KEY AUTOINCREMENT,
 instance_id TEXT NOT NULL REFERENCES spawns(instance_id) ON DELETE CASCADE,
 launch_token TEXT,
 tool_name TEXT NOT NULL,
 tool_input TEXT NOT NULL,
 agent_id TEXT,
 main_turn_end_eligible INTEGER NOT NULL,
 created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS ` + relayOffPromptsInstanceIndex + ` ON ` + relayOffPromptsTable + `(instance_id);`
)

// RelayOffPrompt is the payload recorded with an ordinary PermissionRequest.
// ToolInput is raw JSON text ("null" when absent); an empty AgentID stores NULL.
// This is observational data, never a permission request or response authority.
type RelayOffPrompt struct {
	ToolName  string
	ToolInput string
	AgentID   string
}

// relayOffPromptsAbsent tests actual schema absence without DDL. Pass the
// caller's connection/context inside a transaction, never s.db while that
// transaction owns the store's connection. Errors and wrong object kinds are
// not absence. The feature never drops its table.
func relayOffPromptsAbsent(ctx context.Context, q contextExecer) (bool, error) {
	var kind string
	err := q.QueryRowContext(ctx, `SELECT type FROM sqlite_master WHERE name = ? COLLATE NOCASE`, relayOffPromptsTable).Scan(&kind)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if kind != "table" {
		return false, fmt.Errorf("store: %s is a %s, not a table", relayOffPromptsTable, kind)
	}
	return false, nil
}

// ApplyRelayOffPermission reuses the ordinary check_permission write, its
// hookGateSQL, outcomes and post-commit trail. The handler calls it only for a
// Claude/Codex PermissionRequest whose environment has relay mode off; stored
// relay_mode does not decide hook routing. The record, earlier-launch cleanup,
// candidate publication and family/display work all commit with that write.
func (s *Store) ApplyRelayOffPermission(instanceID string, gate HookGate, prompt RelayOffPrompt, jsonlPath string, jsonlPresent bool) (UpsertOutcome, HookApplied, error) {
	return s.applyHookTransitionResult(instanceID, gate, StateCheckPermission, false, gate.Event, jsonlPath, jsonlPresent,
		func(ctx context.Context, conn *sql.Conn) error {
			return insertRelayOffPrompt(ctx, conn, instanceID, prompt)
		})
}

// insertRelayOffPrompt runs only after the gated ordinary UPDATE applied,
// under that transaction's write lock. It is the only schema-creating entry.
// Unsupported stored agents keep the ordinary write but gain no table/record.
// NULL/empty legacy agents retain the readers' Claude interpretation.
func insertRelayOffPrompt(ctx context.Context, conn *sql.Conn, instanceID string, prompt RelayOffPrompt) error {
	var agent sql.NullString
	if err := conn.QueryRowContext(ctx, `SELECT agent FROM spawns WHERE instance_id = ?`, instanceID).Scan(&agent); err != nil {
		return err
	}
	if agent.String != "" && agent.String != AgentClaude && agent.String != AgentCodex {
		return nil
	}
	if _, err := conn.ExecContext(ctx, relayOffPromptsDDL); err != nil {
		return err
	}
	eligible := (RelayRequest{AgentID: prompt.AgentID}).mainTurnEndEligible(agent)
	if _, err := conn.ExecContext(ctx, `INSERT INTO `+relayOffPromptsTable+`
 (instance_id, launch_token, tool_name, tool_input, agent_id, main_turn_end_eligible)
 SELECT instance_id, launch_token, ?, ?, ?, ? FROM spawns WHERE instance_id = ?`,
		prompt.ToolName, prompt.ToolInput, nullableStringArg(prompt.AgentID), eligible, instanceID); err != nil {
		return err
	}
	_, err := conn.ExecContext(ctx, `DELETE FROM `+relayOffPromptsTable+`
 WHERE instance_id = ? AND launch_token IS NOT (SELECT launch_token FROM spawns WHERE instance_id = ?)`, instanceID, instanceID)
	return err
}

// deleteRelayOffPrompts is the absent-safe terminal cleanup, including records
// from earlier launches. Only call after an applied terminal UPDATE, on its
// transaction's connection. Failure must roll that terminal write back. Resume
// and reuse do not call this: their new launch token hides leftover records.
func deleteRelayOffPrompts(ctx context.Context, conn *sql.Conn, instanceID string) error {
	absent, err := relayOffPromptsAbsent(ctx, conn)
	if err != nil || absent {
		return err
	}
	_, err = conn.ExecContext(ctx, `DELETE FROM `+relayOffPromptsTable+` WHERE instance_id = ?`, instanceID)
	return err
}

// ProveRelayOffPromptsGone deletes only current-launch records covered by a
// main turn end or a Claude subagent end. Tool-run proof is inapplicable. It
// MUST share turnEndCut and readProofIDCut with ProveRequestsGone: capture the
// id ceiling before the DELETE can wait for the write lock. The DELETE retains
// both cuts, source ownership, NULL-safe launch matching and its own hook gate.
// Claude main ends also compare their sampled turn under the write lock, as
// ProveRequestsGone does: a superseded end cannot erase a newer turn's prompts.
// An absent table or no matching current-launch record causes no write, and
// never cleans up old-launch records. Errors leave records for a later proof;
// the hook logs and proceeds with its own state write. No trail is emitted.
func (s *Store) ProveRelayOffPromptsGone(instanceID string, gate HookGate, proof RequestProof) (int64, error) {
	const errPrefix = "store: prove relay-off prompts gone"
	if proof.How == ProvenGoneToolRan {
		return 0, nil
	}
	if proof.How != ProvenGoneTurnEnd {
		return 0, fmt.Errorf("%w %q", errUnknownProof, proof.How)
	}
	cut, args, err := proof.turnEndCut("pr.created_at")
	if err != nil {
		return 0, err
	}
	ctx := context.Background()
	absent, err := relayOffPromptsAbsent(ctx, s.db)
	if err != nil {
		return 0, fmt.Errorf("%s: read: %w", errPrefix, err)
	}
	if absent {
		return 0, nil
	}
	match := `pr.main_turn_end_eligible = 1 AND pr.agent_id IS NULL`
	owner := `COALESCE(agent, '') IN ('', 'claude', 'codex')`
	if proof.AgentID != "" {
		match = `pr.agent_id = ?`
		args = append(args, proof.AgentID)
		owner = `COALESCE(agent, '') IN ('', 'claude')`
	}
	current := `EXISTS (SELECT 1 FROM spawns WHERE instance_id = pr.instance_id
 AND launch_token IS pr.launch_token AND ` + owner
	where := `pr.instance_id = ? AND ` + cut + ` AND ` + match + ` AND ` + current + `)`
	cut, args, found, err := readProofIDCut(ctx, s.db, relayOffPromptsTable+` pr`, "pr.record_id", where, append([]any{instanceID}, args...))
	if err != nil {
		return 0, fmt.Errorf("%s: read: %w", errPrefix, err)
	}
	if !found {
		return 0, nil
	}
	write := `DELETE FROM ` + relayOffPromptsTable + ` AS pr WHERE ` + cut + ` AND ` + current + ` AND ` + hookGateSQL + `)`
	args = append(args, hookGateArgs(gate)...)
	var res sql.Result
	if gate.ClaudeEnd != nil && proof.AgentID == "" {
		s.beforeClaudeEndEffect(gate, "proof")
		err = s.inWriteTx(DefaultLockWait, func(ctx context.Context, conn *sql.Conn) error {
			current, err := claudeEndCurrent(ctx, conn, instanceID, gate)
			if err != nil || !current {
				return err
			}
			res, err = conn.ExecContext(ctx, write, args...)
			return err
		})
	} else {
		res, err = s.execAutocommit(ctx, "ProveRelayOffPromptsGone", write, args...)
	}
	if err != nil {
		return 0, fmt.Errorf("%s: %w", errPrefix, err)
	}
	if res == nil {
		return 0, nil
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("%s rows affected: %w", errPrefix, err)
	}
	return n, nil
}
