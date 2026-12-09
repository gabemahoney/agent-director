package api

import (
	"errors"
	"fmt"
	"time"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/tmux"
)

// rowGuard belongs to one action. Only its accepted final boundary consumes
// it; discovery reads never refresh the caller's expected version.
// New action paths must reuse rowGuard rather than compare row_version
// themselves.
type rowGuard struct{ expected *int64 }

func newRowGuard(expected *int64) *rowGuard {
	g := &rowGuard{}
	if expected != nil {
		value := *expected
		g.expected = &value
	}
	return g
}

func validateRowVersion(expected *int64) error {
	if expected != nil && *expected < 0 {
		return fmt.Errorf("%w: if_row_version must be a non-negative integer", ErrInvalidFlags)
	}
	return nil
}

func rowChanged(version int64, state string) error {
	return &DetailedError{Err: fmt.Errorf("%w: the row changed; nothing was sent or killed; read the row and decide again", ErrRowChanged), Details: RowChangedDetails{RowVersion: version, State: state}}
}

func rowGuardError(err error) error {
	var mismatch *store.RowVersionMismatch
	if errors.As(err, &mismatch) {
		return rowChanged(mismatch.RowVersion, mismatch.State)
	}
	return err
}

func (g *rowGuard) compare(row Spawn) error {
	if g != nil && g.expected != nil && row.RowVersion != *g.expected {
		return rowChanged(row.RowVersion, row.State)
	}
	return nil
}

func (g *rowGuard) consume() {
	if g != nil {
		g.expected = nil
	}
}

// Production stores compare under BEGIN IMMEDIATE. Narrow external adapters
// without that capability still re-read immediately before their first action.
func (g *rowGuard) check(s interface{ GetSpawn(string) (Spawn, error) }, id string) error {
	if g == nil || g.expected == nil {
		return nil
	}
	var err error
	if locked, ok := s.(interface {
		CheckRowVersionWithin(string, int64, time.Duration) error
	}); ok {
		err = locked.CheckRowVersionWithin(id, *g.expected, store.DefaultLockWait)
	} else {
		var row Spawn
		row, err = s.GetSpawn(id)
		if err == nil {
			err = g.compare(row)
		}
	}
	if err != nil {
		return rowGuardError(err)
	}
	g.consume()
	return nil
}

// adopt preserves the unguarded adapter contract. A guarded production
// adoption compares before its own UPDATE and propagates any refusal.
func (g *rowGuard) adopt(s identityAdopter, row Spawn, res tmux.Result, panes []tmux.Pane, pc ProcChecker) (adoption, error) {
	if g == nil || g.expected == nil {
		return adoptIdentity(s, row, res, panes, pc), nil
	}
	a := findAdoption(row.Identity, res, panes, pc)
	if a.Identity == row.Identity {
		return a, nil
	}
	if guarded, ok := s.(interface {
		AdoptIdentityIfUnchangedGuarded(string, RowSnapshot, LaunchIdentity, int64) (CondResult, error)
	}); ok {
		cr, err := guarded.AdoptIdentityIfUnchangedGuarded(row.InstanceID, row.Snapshot, a.Identity, *g.expected)
		if err != nil {
			return a, rowGuardError(err)
		}
		a.Applied = cr == CondApplied
	} else {
		reader, ok := s.(interface{ GetSpawn(string) (Spawn, error) })
		if !ok {
			return a, fmt.Errorf("guarded adoption requires a row reader")
		}
		// A narrow adapter cannot combine these operations. Retain the
		// original guard until its conditional write actually applies.
		probe := newRowGuard(g.expected)
		if err := probe.check(reader, row.InstanceID); err != nil {
			return a, err
		}
		var err error
		cr, err := s.AdoptIdentityIfUnchanged(row.InstanceID, row.Snapshot, a.Identity)
		if err != nil {
			return a, err
		}
		a.Applied = cr == CondApplied
		if cr == CondAbsent {
			return a, fmt.Errorf("%w: %s", store.ErrSpawnNotFound, row.InstanceID)
		}
		if !a.Applied {
			// A hook may have landed between the read and the adapter's CAS.
			// A refused adoption must not discard that mismatch and send anyway.
			if err := g.check(reader, row.InstanceID); err != nil {
				return a, err
			}
		}
	}
	g.consume()
	return a, nil
}

// checkRowGuard is separate from beforeWrite: that ongoing admission callback
// also chooses split text/Enter transport. A one-shot caller precondition must
// leave the original transport unchanged when it matches.
func (r *keysRun) checkRowGuard() error {
	if r.rowGuard == nil || r.rowGuard.expected == nil {
		return nil
	}
	reader, ok := r.adopter.(interface{ GetSpawn(string) (Spawn, error) })
	if !ok {
		return fmt.Errorf("guarded input requires a row reader")
	}
	return r.rowGuard.check(reader, r.row.InstanceID)
}
