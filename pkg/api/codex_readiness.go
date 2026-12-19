package api

import (
	"context"
	"path/filepath"
	"time"

	"github.com/gabemahoney/agent-director/internal/inputdelivery"
	"github.com/gabemahoney/agent-director/internal/inputjournal"
	"github.com/gabemahoney/agent-director/internal/spawn"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/tmux"
)

// checkReadiness is the invocation-only Codex startup adapter shared by all
// selected-row reads and sweep. It runs before pending protection: readiness
// can end a pending launch inside grace, but failed readiness evidence never
// weakens ordinary liveness's launch-owner or grace protections.
func (r *activeReadStore) checkReadiness(checked *activeCheckedRow) bool {
	const adapter = "codex_readiness"
	row := checked.row
	id := row.Identity
	if row.Agent != store.AgentCodex || row.State != store.StatePending ||
		row.EndReportedAtMillis != 0 || row.LivenessNote == "provenance_conflict" ||
		id.Token == "" || id.PaneID == "" || id.PanePID <= 0 || id.PaneStarttime == "" {
		checked.inapplicable(adapter)
		return true
	}
	s, ok := r.source.(interface {
		StoreID() string
		MarkCodexReadySample(store.CodexReadinessSample, time.Duration) (bool, error)
	})
	if !ok {
		checked.record(activeCheckOutcome{Adapter: adapter, Result: "unavailable"})
		return true
	}
	// Do not resample after any external observation. The same retained row
	// fences the write against hooks, end reports, observers and relaunches.
	sample := store.CodexReadinessSample{
		InstanceID: row.InstanceID, Snapshot: row.Snapshot, Identity: id,
		LifeNumber: row.LifeNumber, ObservationVersion: row.ObservationVersion,
		PermissionEpoch: row.PermissionEpoch,
	}
	record, found, err := spawn.ReadCodexReadinessRecord(s.StoreID(), id.Token)
	if err == nil && (!found || !record.Watched) {
		checked.inapplicable(adapter)
		return true
	}
	var ready bool
	if err == nil {
		var dir string
		dir, err = spawn.LaunchDirectory(s.StoreID(), id.Token)
		if err == nil {
			logPath := filepath.Join(dir, "codex-log", "codex-tui.log")
			// Native launches keep their established log and lock directory and
			// persisted wire shape, so old AD processes can still deliver input.
			// Only current-token SQLite authority selects that shared log; a file
			// left by another launch must not redirect startup readiness.
			if native, ok := r.source.(interface {
				ReadInputLaunch(context.Context, string) (*inputjournal.Launch, error)
			}); ok {
				var launch *inputjournal.Launch
				// Match proof-only observation's one-second ceiling: ordinary
				// read surfaces may supply Background. The store's contextual
				// read boundary bounds pool admission and SQL; a tighter caller
				// deadline still wins. readerLockWait is only a write-lock policy.
				ctx, cancel := context.WithTimeout(r.ctx, time.Second)
				launch, err = native.ReadInputLaunch(ctx, id.Token)
				if err == nil {
					err = ctx.Err()
				}
				cancel()
				if err == nil && launch != nil {
					i := launch.Identity
					if inputjournal.ValidateLaunch(*launch) != nil || launch.Blocker != "" ||
						i.StoreID != s.StoreID() || i.Token != id.Token || i.InstanceID != row.InstanceID ||
						i.Agent != store.AgentCodex || i.LifeNumber != row.LifeNumber || i.Socket != id.Socket ||
						(i.PaneID != "" && (i.PaneID != id.PaneID || i.PID != id.PanePID || i.Starttime != id.PaneStarttime)) {
						err = inputjournal.ErrInvalidState
					} else {
						logPath = filepath.Join(launch.EvidenceDir, "codex-tui.log")
					}
				}
			}
			if err == nil {
				ready, err = inputdelivery.CodexReady(logPath)
			}
		}
	}
	if err == nil {
		err = r.ctx.Err()
	}
	if err != nil {
		outcome := activeOutcome(adapter, false, err)
		checked.record(outcome)
		r.attempt(checked, outcomeReason(outcome.Result))
		return true
	}
	if !ready {
		checked.record(activeCheckOutcome{Adapter: adapter, Result: "unchanged"})
		return true
	}
	if r.view.Procs == nil {
		checked.record(activeCheckOutcome{Adapter: adapter, Result: "unavailable"})
		return true
	}
	if tmux.JudgeProcess(r.view.Procs, tmux.ProcIdentity{PID: id.PanePID, Starttime: id.PaneStarttime}) != tmux.ProcAlive {
		checked.record(activeCheckOutcome{Adapter: adapter, Result: "unchanged"})
		return true
	}
	if err := r.ctx.Err(); err != nil {
		checked.record(activeOutcome(adapter, false, err))
		r.attempt(checked, store.ReasonDeadline)
		return true
	}
	applied, err := s.MarkCodexReadySample(sample, readerLockWait)
	outcome := activeOutcome(adapter, applied, err)
	outcome.Evidence = store.CodexReadyCause
	if !applied && err == nil {
		outcome.Result = "stale"
	}
	checked.record(outcome)
	if err != nil || !applied {
		r.attempt(checked, outcomeReason(outcome.Result))
		return true
	}
	return r.refreshRow(checked)
}
