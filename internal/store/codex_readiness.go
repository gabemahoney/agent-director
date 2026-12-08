package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/gabemahoney/agent-director/internal/trail"
)

// CodexReadinessSample retains the row before any readiness file or process
// observation. Identity is the recorded launch pane, whose exact PID/start
// time the caller must verify alive after finding the marker.
type CodexReadinessSample struct {
	InstanceID         string
	Snapshot           RowSnapshot
	Identity           LaunchIdentity
	LifeNumber         int64
	ObservationVersion int64
	PermissionEpoch    int64
}

const (
	CodexReadyEvent = "codex_ready"
	CodexReadyCause = "codex_tui_readiness_marker"
)

// MarkCodexReadySample is the single Readiness Move. The caller retains t
// across the current launch's watched record, bounded marker read and exact
// pane-process check. This write revalidates that sample, including reports
// of SessionEnd made before or after sampling; it establishes no session,
// transcript, startup provenance or last-seen hook time.
//
// Like EndCodexTurnSample, it uses one guarded UPDATE and commits family and
// display changes in the same bounded transaction. maxWait=0 never waits for
// a writer. Rejection returns false; failed or unconfirmed commits return
// false with an error and emit no successful transition.
func (s *Store) MarkCodexReadySample(t CodexReadinessSample, maxWait time.Duration) (bool, error) {
	id := t.Identity
	if decodeLaunchToken(id.Token) == "" || id.PaneID == "" || id.PanePID <= 0 || id.PaneStarttime == "" {
		return false, nil
	}
	stateSet, stateArgs := s.hookWriteStateEvidenceSet(StateWaiting, EvidenceAgentLog)
	q := `UPDATE spawns SET ` + stateSet + `,
 pid = ?, proc_starttime = ?, ` + launchStartClear + `, ` + idleClear + `,
 liveness_unverified_since = CASE WHEN liveness_note = 'unreported' THEN NULL ELSE liveness_unverified_since END,
 liveness_note = CASE WHEN liveness_note = 'unreported' THEN NULL ELSE liveness_note END,
 ` + rowVersionAdvance + `
 WHERE instance_id = ? AND agent = 'codex' AND state = 'pending'
 AND end_reported_at IS NULL AND COALESCE(liveness_note, '') <> 'provenance_conflict'
 AND ` + snapshotMatchSQL + ` AND COALESCE(life_number, 0) = ?
 AND observation_version = ? AND permission_epoch = ? AND launch_token = ?
 AND COALESCE(tmux_socket, '') = ? AND COALESCE(tmux_server_pid, 0) = ?
 AND COALESCE(tmux_server_started, 0) = ? AND COALESCE(tmux_server_starttime, '') = ?
 AND pane_id = ? AND pane_pid = ? AND pane_starttime = ?`
	args := append(stateArgs, id.PanePID, id.PaneStarttime, t.InstanceID)
	args = append(args, snapshotMatchArgs(t.Snapshot)...)
	args = append(args, t.LifeNumber, t.ObservationVersion, t.PermissionEpoch,
		id.Token, id.Socket, id.ServerPID, id.ServerStart, id.ServerStarttime,
		id.PaneID, id.PanePID, id.PaneStarttime)
	// Reuse the hook's pre-update seam for deterministic competing-writer
	// tests, before acquiring the transaction's write lock.
	if s.hookBeforeUpdateForTest != nil {
		s.hookBeforeUpdateForTest()
	}
	var moved bool
	var exits []displayTransition
	ctx, cancel := s.operationContext(maxWait)
	defer cancel()
	err := s.inWriteTxContext(ctx, maxWait, func(ctx context.Context, conn *sql.Conn) error {
		res, err := conn.ExecContext(ctx, q, args...)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil || n == 0 {
			return err
		}
		moved = true
		if err := s.refreshFamilies(connQuerier{ctx, conn}); err != nil {
			return err
		}
		exits, err = takeDisplayExits(ctx, conn, t.InstanceID)
		return err
	})
	if err != nil {
		return false, fmt.Errorf("store: codex readiness: %w", err)
	}
	if !moved {
		return false, nil
	}
	emitDisplayTransitionsContext(ctx, exits)
	_ = trail.Emit(ctx, "ad.spawn.state_transition", map[string]any{
		"instance_id":           t.InstanceID,
		"prior_state":           StatePending,
		"new_state":             StateWaiting,
		"triggering_event_name": CodexReadyEvent,
		"cause":                 CodexReadyCause,
		"soft_refresh":          false,
		"source":                "ad_spawn_store",
	})
	return true, nil
}
