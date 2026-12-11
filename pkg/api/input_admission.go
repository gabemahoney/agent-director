package api

import (
	"context"
	"errors"
	"reflect"
	"time"

	"github.com/gabemahoney/agent-director/internal/inputdelivery"
	"github.com/gabemahoney/agent-director/internal/store"
)

// admitInput makes one final preparation pass after target discovery. The
// snapshot read here must survive all guard/target checks and SQLite admission;
// there is no retry or refresh after intent, a failed commit or physical input.
func (r *keysRun) admitInput(ctx context.Context, session InputDeliverySession, s interface {
	GetSpawn(string) (Spawn, error)
}, validate func(Spawn) error) error {
	owned := r.row
	owned.Identity = r.adoption.Identity
	id := deliveryIdentity(owned, r.storeID)
	admitter, ok := session.(interface {
		Admit(inputdelivery.Guard, inputdelivery.Identity) error
	})
	if !ok {
		if err := r.rowGuard.check(s, r.row.InstanceID); err != nil {
			return err
		}
		if err := bindInput(session, id, r.adoption.Applied); err != nil {
			return deliveryNotStarted(r.row, "input launch binding is stale or unavailable")
		}
		return nil
	}
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	var current Spawn
	var err error
	if reader, ok := s.(interface {
		GetSpawnWithin(string, time.Duration) (Spawn, error)
	}); ok {
		budget := inputReadyTimeout
		if ctx != nil {
			if end, ok := ctx.Deadline(); ok {
				budget = min(budget, max(time.Until(end), 0))
			}
		}
		current, err = reader.GetSpawnWithin(r.row.InstanceID, budget)
	} else {
		current, err = s.GetSpawn(r.row.InstanceID)
	}
	if err != nil {
		return err
	}
	if err := r.rowGuard.compare(current); err != nil {
		return err
	}
	if !r.sameInputPreparation(current) {
		return deliveryNotStarted(r.row, "input preparation changed launch or authority")
	}
	if err := validate(current); err != nil {
		return err
	}
	// targetPane just established the physical target. The dispatch guard
	// rechecks that exact target after any waited intent/binding commit and
	// before each action; another lookup here would not make either atomic.
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	g := deliveryGuard(current, r.storeID, false)
	if r.rowGuard != nil {
		g.IfRowVersion = r.rowGuard.expected
	}
	if err := admitter.Admit(g, id); err != nil {
		if mapped := rowGuardError(err); errors.Is(mapped, ErrRowChanged) {
			return mapped
		}
		if errors.Is(err, store.ErrSpawnNotFound) {
			return err
		}
		return deliveryNotStarted(r.row, "input launch binding is stale or unavailable")
	}
	if checked, ok := session.(interface{ RowVersionAdmitted() bool }); !ok || checked.RowVersionAdmitted() {
		r.rowGuard.consume()
	}
	r.row = current
	return nil
}

// Only optional adoption, liveness metadata and the initial same-process
// report-in or Codex Readiness Move may change during preparation. Report-in
// is a fresh launch's first session id, or a resumed pending Claude launch's
// first process report after resume cleared its process identity; that SessionStart may keep or
// rotate the saved session id, and the store archives a rotated one to session
// history. Otherwise a session, permission interval, turn, launch or target is
// never replaced. Compare the remaining row too so newly added authority
// fields are conservative by default.
func (r *keysRun) sameInputPreparation(current Spawn) bool {
	expected := r.row
	if r.adoption.Applied {
		expected.Identity = r.adoption.Identity
		expected.RowVersion++
		expected.Snapshot.RowVersion++
		expected.ObservationVersion++
		expected.PaneSHA256, expected.PaneSinceMillis, expected.PaneEpoch = "", 0, -1
		// Adoption clears the old idle candidate/display. Accept its payload
		// only at this exact observation version; any intervening observer
		// still fails the full-row comparison below.
		expected.DisplayObservation = current.DisplayObservation
	}
	if current.RowVersion < expected.RowVersion {
		return false
	}
	resumedReport := expected.Agent == store.AgentClaude && expected.State == store.StatePending &&
		expected.SessionID != "" && current.SessionID != "" &&
		expected.PID == 0 && expected.ProcStarttime == "" && current.PID != 0
	initialReport := (expected.SessionID == "" && current.SessionID != "") || resumedReport
	readiness := expected.Agent == store.AgentCodex && expected.State == store.StatePending &&
		current.State == store.StateWaiting && expected.SessionID == current.SessionID
	if readiness {
		id := r.adoption.Identity
		if expected.Identity != id || current.Identity != id || id.Token == "" || id.PaneID == "" ||
			id.PanePID <= 0 || id.PaneStarttime == "" || current.PID != id.PanePID || current.ProcStarttime != id.PaneStarttime ||
			(expected.PID != 0 && expected.PID != current.PID) ||
			(expected.ProcStarttime != "" && expected.ProcStarttime != current.ProcStarttime) ||
			expected.EndReportedAtMillis != 0 || expected.LivenessNote == "provenance_conflict" ||
			current.RowVersion <= expected.RowVersion {
			return false
		}
		// Accept only the move's companion changes. Session, transcript,
		// provenance, hook time and all other authority still compare below;
		// the log's confirmation record grants no input authority.
		// The move consumes one version advance. Further advances must pass
		// the existing liveness-only allowance below; readiness's own
		// unreported clear cannot stand in for another metadata write.
		expected.RowVersion++
		expected.Snapshot.RowVersion++
		if expected.LivenessNote == "unreported" {
			expected.LivenessNote, expected.LivenessUnverifiedSince = "", ""
		}
		expected.State = store.StateWaiting
		expected.PermissionEpoch++
		expected.ObservationVersion++
		expected.StateChangedMillis = current.StateChangedMillis
		expected.PID, expected.Snapshot.PID = id.PanePID, id.PanePID
		expected.ProcStarttime, expected.Snapshot.ProcStarttime = id.PaneStarttime, id.PaneStarttime
		expected.LaunchStartedAtMillis, expected.IdleSince = 0, ""
		expected.DisplayObservation = "" // a pending row has no committed display
	}
	if current.RowVersion != expected.RowVersion && !initialReport {
		if (expected.State != store.StatePending && expected.State != store.StateWaiting) ||
			(current.LivenessNote == expected.LivenessNote && current.LivenessUnverifiedSince == expected.LivenessUnverifiedSince) {
			return false
		}
	}
	if initialReport {
		id := r.adoption.Identity
		if (expected.State != store.StatePending && expected.State != store.StateWaiting) ||
			current.State != store.StateWaiting || expected.Agent == store.AgentCursor ||
			id.PaneStarttime == "" || current.PID != id.PanePID || current.ProcStarttime != id.PaneStarttime ||
			(expected.PID != 0 && expected.PID != current.PID) ||
			(expected.ProcStarttime != "" && expected.ProcStarttime != current.ProcStarttime) ||
			expected.EndReportedAtMillis != 0 {
			return false
		}
		if expected.State == store.StatePending {
			expected.PermissionEpoch++
			expected.ObservationVersion++
			expected.StateChangedMillis = current.StateChangedMillis
		}
		expected.State = store.StateWaiting
		expected.SessionID, expected.Snapshot.SessionID = current.SessionID, current.SessionID
		expected.PID, expected.Snapshot.PID = current.PID, current.PID
		expected.ProcStarttime, expected.Snapshot.ProcStarttime = current.ProcStarttime, current.ProcStarttime
		expected.JSONLPath, expected.LastSeenAt = current.JSONLPath, current.LastSeenAt
		expected.LaunchStartedAtMillis, expected.IdleSince = 0, ""
		expected.CodexStartup, expected.ClaudeCapacity = current.CodexStartup, nil
	}
	expected.RowVersion, expected.Snapshot.RowVersion = current.RowVersion, current.Snapshot.RowVersion
	expected.LivenessNote, expected.LivenessUnverifiedSince = current.LivenessNote, current.LivenessUnverifiedSince
	// Main-field evidence is freshness metadata a concurrent read or event may
	// record; it grants no authority, so it never decides admission.
	expected.StateEvidence, expected.SettledStateEvidence, expected.ProcessEvidence = current.StateEvidence, current.SettledStateEvidence, current.ProcessEvidence
	expected.DisplayEvidence = current.DisplayEvidence
	return reflect.DeepEqual(expected.RawFields(), current.RawFields())
}
