package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/gabemahoney/agent-director/internal/trail"
	"github.com/google/uuid"
)

// ValidClaudePromptID bounds the optional provider identity. It is correlation,
// never permission or input authority. Unknown shapes disable recovery.
func ValidClaudePromptID(id string) bool {
	return len(id) == 36 && uuid.Validate(id) == nil
}

// A compatible optional member of the existing evidence record, not a schema
// extension. Older writers may erase it: absence always disables recovery.
type claudeTurnRecord struct {
	PromptID  string `json:"prompt_id"`
	SessionID string `json:"session_id"`
	Starts    int64  `json:"turn_starts"`
}

const claudeTurnRecordSQL = `(CASE WHEN json_valid(state_evidence) THEN CASE WHEN json_type(state_evidence, '$.claude_turn') = 'object' THEN json_extract(state_evidence, '$.claude_turn') END END)`

// claudeStartEvidenceSet wraps only the evidence assignment and its arguments
// in a start's applied/held write. SET sees the old counter, hence +1. Even a
// missing/invalid identity clears the previous prompt on an already-working row.
func claudeStartEvidenceSet(set string, args []any, g HookGate) (string, []any) {
	if !g.ClaudeTurnStart {
		return set, args
	}
	const prefix = "state_evidence = "
	if !strings.HasPrefix(set, prefix) {
		panic("Claude start requires a state evidence assignment")
	}
	base, baseArgs := strings.TrimPrefix(set, prefix), append([]any(nil), args...)
	expr := `json_remove(` + base + `, '$.claude_turn')`
	args = append([]any{g.SessionID}, baseArgs...)
	if ValidClaudePromptID(g.ClaudePromptID) && g.SessionID != "" {
		expr = `json_set(` + expr + `, '$.claude_turn', json_object('prompt_id', ?, 'session_id', ?, 'turn_starts', turn_starts + 1))`
		args = append(args, g.ClaudePromptID, g.SessionID)
	}
	// Use the counter's own provider/session condition. A misrouted or old
	// session's hook must not attach identity to a counter it did not advance.
	expr = `CASE WHEN ` + claudeTurnStartSQL + ` THEN ` + expr + ` ELSE ` + base + ` END`
	return prefix + expr, append(args, baseArgs...)
}

// ClaudeTurnSample binds external transcript access to one reported main start.
// Consumers must retain the whole sample and use EndClaudeTurnSample to commit.
type ClaudeTurnSample struct {
	InstanceID, SessionID, JSONLPath, PromptID      string
	TurnStarts                                      int64
	Snapshot                                        RowSnapshot
	Identity                                        LaunchIdentity
	LifeNumber, ObservationVersion, PermissionEpoch int64
	Evidence                                        string
}

const claudeOpenTurnSQL = `agent IN ('claude', '') AND state = 'working' AND COALESCE(jsonl_path, '') <> ''`

// ClaudeTurnSamples selects only the named row (empty explicitly selects all).
// Prompt identity is bound to its confirmation's life/token/epoch and current
// counter/session. No old transcript is assigned to a newly reported start.
// An empty scope has no fixed execution deadline; named-row reads retain the
// immediate-work budget. Both retain nonwaiting admission and caller context.
func (s *Store) ClaudeTurnSamples(id string) ([]ClaudeTurnSample, error) {
	q := `SELECT instance_id, COALESCE(session_id,''), jsonl_path, turn_starts, state_evidence, ` + lifeColumns + `,
 COALESCE(life_number,0), observation_version, permission_epoch FROM spawns WHERE ` + claudeOpenTurnSQL + ` AND ` + stateEvidenceCurrentSQL
	var args []any
	if id != "" {
		q += ` AND instance_id = ?`
		args = append(args, id)
	}
	read := s.readWithin
	if id == "" {
		read = s.readCollectionWithin
	}
	out := []ClaudeTurnSample{}
	err := read(0, "store: Claude turn sample", func(ctx context.Context, conn *sql.Conn) error {
		rows, err := conn.QueryContext(ctx, q, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var t ClaudeTurnSample
			var life lifeScan
			dest := append([]any{&t.InstanceID, &t.SessionID, &t.JSONLPath, &t.TurnStarts, &t.Evidence}, life.dest()...)
			dest = append(dest, &t.LifeNumber, &t.ObservationVersion, &t.PermissionEpoch)
			if err := rows.Scan(dest...); err != nil {
				return err
			}
			t.Snapshot, t.Identity = life.result()
			var record struct {
				Turn claudeTurnRecord `json:"claude_turn"`
			}
			if len(t.Evidence) > 64<<10 || json.Unmarshal([]byte(t.Evidence), &record) != nil {
				continue
			}
			r := record.Turn
			if r.SessionID != t.SessionID || r.Starts != t.TurnStarts || r.Starts <= 0 || !ValidClaudePromptID(r.PromptID) {
				continue
			}
			t.PromptID = r.PromptID
			out = append(out, t)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// EndClaudeTurnSample records a qualified terminal transcript observation with
// the same settle/family/evidence discipline as EndCodexTurnSample. A returned
// wake path is a best-effort notification hint, only after a confirmed commit;
// it carries no delivery/force authority. No hook proof or take evidence is made.
func (s *Store) EndClaudeTurnSample(t ClaudeTurnSample, maxWait time.Duration) (applied bool, wake string, err error) {
	if !ValidClaudePromptID(t.PromptID) || t.Evidence == "" {
		return false, "", nil
	}
	var record struct {
		Turn claudeTurnRecord `json:"claude_turn"`
	}
	if json.Unmarshal([]byte(t.Evidence), &record) != nil || record.Turn != (claudeTurnRecord{t.PromptID, t.SessionID, t.TurnStarts}) {
		return false, "", nil
	}
	set, args := s.hookWriteStateEvidenceSet(StateWaiting, EvidenceTranscript)
	q := `UPDATE spawns SET ` + set + `, ` + rowVersionAdvance + ` WHERE instance_id=? AND jsonl_path=? AND state_evidence=?
 AND turn_starts=? AND ` + claudeOpenTurnSQL + ` AND ` + snapshotMatchSQL + ` AND COALESCE(life_number,0)=? AND observation_version=? AND permission_epoch=?
 AND launch_token IS ? AND COALESCE(pane_pid,0)=? AND COALESCE(pane_starttime,'')=?`
	args = append(args, t.InstanceID, t.JSONLPath, t.Evidence, t.TurnStarts)
	args = append(args, snapshotMatchArgs(t.Snapshot)...)
	args = append(args, t.LifeNumber, t.ObservationVersion, t.PermissionEpoch)
	args = append(args, nullableStringArg(t.Identity.Token), t.Identity.PanePID, t.Identity.PaneStarttime)
	ctx, cancel := s.operationContext(maxWait)
	defer cancel()
	var exits []displayTransition
	err = s.inWriteTxContext(ctx, maxWait, func(ctx context.Context, conn *sql.Conn) error {
		applied, wake, exits = false, "", nil
		res, err := conn.ExecContext(ctx, q, args...)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil || n == 0 {
			return err
		}
		applied = true
		if err = s.refreshFamilies(connQuerier{ctx, conn}); err != nil {
			return err
		}
		if exits, err = takeDisplayExits(ctx, conn, t.InstanceID); err != nil {
			return err
		}
		wake, err = s.claudeRecoveredWake(ctx, conn, t.InstanceID)
		return err
	})
	if err != nil {
		return false, "", fmt.Errorf("store: Claude turn end: %w", err)
	}
	if applied {
		emitDisplayTransitionsContext(ctx, exits)
		_ = trail.Emit(ctx, "ad.spawn.state_transition", map[string]any{
			"instance_id": t.InstanceID, "prior_state": StateWorking, "new_state": StateWaiting,
			"triggering_event_name": "claude_terminal_error", "cause": "claude_transcript_terminal_error",
			"soft_refresh": false, "source": "ad_spawn_store",
		})
	}
	return applied, wake, nil
}

func (s *Store) claudeRecoveredWake(ctx context.Context, conn *sql.Conn, id string) (string, error) {
	var covered bool
	if err := conn.QueryRowContext(ctx, `SELECT busy_send='covered' FROM spawns WHERE instance_id=?`, id).Scan(&covered); err != nil {
		return "", err
	}
	if !covered {
		return "", nil
	}
	f, err := readBusySendIssueFacts(ctx, conn, id)
	if err != nil {
		return "", err
	}
	if f.compacting || f.launchCoverage != BusySendCovered || f.launchEnded || f.state != StateWaiting || f.provider != AgentClaude ||
		f.routeKind != string(BusySendRouteClaudeHooks) || f.permissionHold || f.pauseFence {
		return "", nil
	}
	var force bool
	if err := conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM busy_send_forces WHERE conversation_id=? AND outcome IN ('running','pending'))`, f.conversation).Scan(&force); err != nil {
		return "", err
	}
	if force {
		return "", nil
	}
	held, _, _, err := readBusySendHeld(ctx, conn, f.conversation)
	if err != nil || held == 0 {
		return "", err
	}
	awaiting, err := readBusySendAwaiting(ctx, conn, f.conversation, f.launch)
	if err != nil || awaiting != 0 {
		return "", err
	}
	return f.wakePath, nil
}
