package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/gabemahoney/agent-director/internal/trail"
)

// ClaudeEndSample pins a main end callback to its entry generation. It is
// correlation only: neither a prompt identity nor this sample grants input or
// permission authority. Every effect must recheck it on its own connection.
type ClaudeEndSample struct {
	Session string `json:"session"`
	Token   string `json:"token"`
	Life    int64  `json:"life"`
	Starts  int64  `json:"starts"`
}

// claudeEndHistory is separate from live transcript-recovery correlation:
// waiting ends that correlation but must retain positive predecessor order.
type claudeEndHistory struct {
	ClaudeEndSample
	Last     string   `json:"last"`
	Previous []string `json:"previous"`
}

const claudeEndHistorySQL = `(CASE WHEN json_valid(state_evidence) THEN CASE WHEN json_type(state_evidence, '$.claude_end') = 'object' THEN json_extract(state_evidence, '$.claude_end') END END)`

// Keep a turn rejection distinct from an ownership miss through the SQL
// executor, so a later diagnostic read cannot turn it into pid_mismatch.
type claudeEndRejectedResult struct{ sql.Result }

// preserveClaudeEndHistory copies only a same-context optional history. Its
// own binding survives state/permission epoch changes, never a launch/life or
// session boundary. Malformed optional evidence supplies no fence.
func preserveClaudeEndHistory(expr string) string {
	history := `CASE WHEN agent IN ('claude', '') AND ` + claudeEndHistorySQL + ` IS NOT NULL
 AND json_extract(` + claudeEndHistorySQL + `, '$.life') = COALESCE(life_number, 0)
 AND json_extract(` + claudeEndHistorySQL + `, '$.token') = COALESCE(launch_token, '')
 AND json_extract(` + claudeEndHistorySQL + `, '$.session') = COALESCE(session_id, '')
 THEN json_object('claude_end', json(` + claudeEndHistorySQL + `)) END`
	// A writer may deliberately clear the state confirmation. Retain optional
	// history alone in that case, without manufacturing confirmation evidence.
	return `COALESCE(json_patch(` + expr + `, COALESCE(` + history + `, '{}')), ` + history + `)`
}

func claudeEndEvidenceSet(set string) string {
	const prefix = "state_evidence = "
	return prefix + preserveClaudeEndHistory(strings.TrimPrefix(set, prefix))
}

type claudeEndQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func readClaudeEnd(ctx context.Context, q claudeEndQuerier, id string) (ClaudeEndSample, claudeEndHistory, bool, error) {
	var sample ClaudeEndSample
	var evidence sql.NullString
	var agent string
	err := q.QueryRowContext(ctx, `SELECT COALESCE(agent,''), COALESCE(session_id,''), COALESCE(launch_token,''),
 COALESCE(life_number,0), turn_starts, state_evidence FROM spawns WHERE instance_id=?`, id).
		Scan(&agent, &sample.Session, &sample.Token, &sample.Life, &sample.Starts, &evidence)
	if errors.Is(err, sql.ErrNoRows) {
		sample.Life = -1 // no row at entry never authorizes a later insertion
		return sample, claudeEndHistory{}, false, nil
	}
	if err != nil {
		return sample, claudeEndHistory{}, false, err
	}
	var record struct {
		History claudeEndHistory `json:"claude_end"`
	}
	h := claudeEndHistory{}
	if len(evidence.String) <= 64<<10 && json.Unmarshal([]byte(evidence.String), &record) == nil {
		candidate := record.History
		valid := candidate.ClaudeEndSample == sample && candidate.Previous != nil && len(candidate.Previous) <= 8 &&
			(candidate.Last == "" || ValidClaudePromptID(candidate.Last))
		for _, p := range candidate.Previous {
			valid = valid && ValidClaudePromptID(p)
		}
		if valid {
			h = candidate
		}
	}
	return sample, h, agent == "" || agent == AgentClaude, nil
}

func (h claudeEndHistory) supersedes(prompt string) bool {
	if !ValidClaudePromptID(prompt) {
		return false
	}
	for _, prior := range h.Previous {
		if strings.EqualFold(prior, prompt) {
			return true
		}
	}
	return false
}

// SampleClaudeEnd captures even rows without live recovery metadata or a
// transcript path. Missing prompt IDs must not discard genuine end reports.
func (s *Store) SampleClaudeEnd(id string) (*ClaudeEndSample, error) {
	sample, _, claude, err := readClaudeEnd(s.readContext(), s.db, id)
	if err != nil || !claude && sample.Life >= 0 {
		return nil, err
	}
	return &sample, nil
}

// claudeEndCurrent is called inside each effect's transaction. A new start
// with the same UUID, or no UUID, still invalidates the original generation.
func claudeEndCurrent(ctx context.Context, conn busySendLaunchSQL, id string, g HookGate) (bool, error) {
	if g.ClaudeEnd == nil {
		return true, nil
	}
	sample, history, claude, err := readClaudeEnd(ctx, conn, id)
	if g.ClaudeEnd.Session == "" && sample.Session == g.SessionID {
		// The ordinary end write may catch up its own unrecorded session.
		sample.Session = ""
	}
	return claude && sample == *g.ClaudeEnd && !history.supersedes(g.ClaudePromptID), err
}

func (s *Store) beforeClaudeEndEffect(g HookGate, effect string) {
	if g.ClaudeEnd != nil && s.claudeEndBeforeEffectForTest != nil {
		s.claudeEndBeforeEffectForTest(effect)
	}
}

// nextClaudeEndHistory reads before a counted start, under its write lock.
// Missing/invalid identity replaces last with empty and still retires last.
func nextClaudeEndHistory(ctx context.Context, conn *sql.Conn, id string, g HookGate) (*claudeEndHistory, error) {
	if !g.ClaudeTurnStart {
		return nil, nil
	}
	sample, h, claude, err := readClaudeEnd(ctx, conn, id)
	if err != nil || !claude || sample.Session != "" && sample.Session != g.SessionID {
		return nil, err
	}
	prompt := ""
	if ValidClaudePromptID(g.ClaudePromptID) {
		prompt = strings.ToLower(g.ClaudePromptID)
	}
	if !strings.EqualFold(h.Last, prompt) && ValidClaudePromptID(h.Last) {
		h.Previous = append([]string{strings.ToLower(h.Last)}, h.Previous...)
		if len(h.Previous) > 8 {
			h.Previous = h.Previous[:8]
		}
	}
	if h.Previous == nil {
		h.Previous = []string{}
	}
	sample.Starts++
	if sample.Session == "" {
		sample.Session = g.SessionID
	}
	h.ClaudeEndSample, h.Last = sample, prompt
	return &h, nil
}

// ResignalClaudeEndWake revalidates and touches under the same write lock.
// The filesystem hint is best effort and carries no delivery authority.
func (s *Store) ResignalClaudeEndWake(ctx context.Context, id string, g HookGate, at time.Time) error {
	s.beforeClaudeEndEffect(g, "wake")
	return s.inWriteTxContext(ctx, DefaultLockWait, func(ctx context.Context, conn *sql.Conn) error {
		current, err := claudeEndCurrent(ctx, conn, id, g)
		if err != nil || !current {
			return err
		}
		var owned bool
		if err := conn.QueryRowContext(ctx, `SELECT `+hookGateSQL+` FROM spawns WHERE instance_id=?`,
			append(hookGateArgs(g), id)...).Scan(&owned); err != nil || !owned {
			return err
		}
		f, err := readBusySendIssueFacts(ctx, conn, id)
		if err != nil {
			return err
		}
		if f.compacting || f.launchCoverage != BusySendCovered || f.launchEnded || f.provider != AgentClaude ||
			f.routeKind != string(BusySendRouteClaudeHooks) || f.sessionID != g.SessionID || f.wakePath == "" {
			return nil
		}
		if (g.Event == "PostCompact" || g.Event == "SessionStart") &&
			(f.state != StateWaiting || f.permissionHold || f.pauseFence) {
			return nil
		}
		if g.Event == "PostCompact" || g.Event == "SessionStart" {
			var forcing bool
			if err := conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM busy_send_forces WHERE conversation_id=?
 AND outcome='running' AND call_ended_at_ms IS NULL AND call_deadline_ms>=?)`, f.conversation, at.UnixMilli()).Scan(&forcing); err != nil || forcing {
				return err
			}
		}
		var abandoned bool
		if err := conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM busy_send_forces WHERE conversation_id=?
 AND outcome='running' AND call_ended_at_ms IS NULL AND call_deadline_ms < ?)`, f.conversation, at.UnixMilli()).Scan(&abandoned); err != nil {
			return err
		}
		if !abandoned {
			held, _, _, err := readBusySendHeld(ctx, conn, f.conversation)
			if err != nil || held == 0 {
				return err
			}
			awaiting, err := readBusySendAwaiting(ctx, conn, f.conversation, f.launch)
			if err != nil || awaiting > 0 {
				return err
			}
		}
		s.beforeClaudeEndEffect(g, "wake_touch_locked")
		return notifyBusySendOrdinary(ctx, conn, id, f.wakePath, nil)
	})
}

// HealClaudeEndPath keeps the optional path heal in the callback's sampled
// generation too. Ordinary hook/session heals retain their existing surface.
func (s *Store) HealClaudeEndPath(id string, g HookGate, path string) error {
	s.beforeClaudeEndEffect(g, "heal")
	changed := false
	err := s.inWriteTx(DefaultLockWait, func(ctx context.Context, conn *sql.Conn) error {
		current, err := claudeEndCurrent(ctx, conn, id, g)
		if err != nil || !current {
			return err
		}
		r, err := conn.ExecContext(ctx, `UPDATE spawns SET jsonl_path=?, `+rowVersionAdvance+`
 WHERE instance_id=? AND session_id=? AND jsonl_path IS NULL AND `+hookGateSQL,
			append([]any{path, id, g.SessionID}, hookGateArgs(g)...)...)
		if err != nil {
			return err
		}
		n, err := r.RowsAffected()
		changed = n > 0
		return err
	})
	if err == nil && changed {
		_ = trail.Emit(context.Background(), "ad.session.jsonl_healed", map[string]any{
			"instance_id": id, "session_id": g.SessionID, "jsonl_path": path, "source": "ad_spawn_store",
		})
	}
	return err
}
