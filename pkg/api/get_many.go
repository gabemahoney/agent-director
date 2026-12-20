package api

import (
	"errors"
	"fmt"

	"github.com/gabemahoney/agent-director/internal/tmux"
)

// GetManyResult holds the full get rows and the ids without a record.
type GetManyResult struct {
	// Spawns contains exactly get's result for each found id, in input order.
	// Always an array, empty rather than null when no ids are found.
	Spawns []SpawnRow `json:"spawns"`
	// NotFound contains the ids without a record, in input order.
	// Always an array, empty rather than null when every id is found.
	NotFound []string `json:"not_found"`
}

func emptyGetManyResult() GetManyResult {
	return GetManyResult{Spawns: []SpawnRow{}, NotFound: []string{}}
}

// GetMany returns get's full row for each given id, in order, and lists ids
// without a record in NotFound. It validates the whole list before reading
// any agent. Each found row includes get's outstanding_prompts, with identical
// nested unproven relay-on requests and open relay-off records with request
// null, following raw state without settling. It validates
// against the Id Cap from the Client's loaded config. Every failure
// returns both lists non-nil and empty. Only an ID missing at selection goes
// to NotFound. Any failure after selecting a row stops the call, leaving
// earlier reads' writes in place.
//
// GetMany never waits for the store's write lock or for a state to settle.
// Agents are read one after another, each through get's own read, so they
// are not one snapshot: family_state can disagree within one result.
// Each entry also takes get's separate, later full Family Read after its own
// request fallback attempt, through terminal targets as well as live ones.
// family_outstanding_prompts is an array ordered by requested_at,
// owner instance_id, on before off, then numeric source ID, preserving stored
// hook_gone_at without another write. Own relay-on prompts retain their earlier
// reading; own off records come from that entry's final Family read. A busy
// Family Read leaves that entry's Family array null and also its own array null
// exactly for a stored relay-off Claude/Codex row (unknown: read again),
// preserving earlier row/request fields and every other entry. Other Family errors and all JRS
// errors return the original error and no rows, including earlier results.
// A socket that stopped answering a lookup or pane listing for one id is
// not asked again for later ids in the call. A capture timeout stops nothing;
// each id keeps its own budget and held answers.
//
// CLI: agent-director get-many
//
// Errors:
//   - [ErrInvalidFlags]: no ids, an empty id or a repeated id.
//   - [ErrTooManyIds]: more ids than the configured Id Cap; err_details is
//     [TooManyIdsDetails], carrying that cap.
//   - [ErrSpawnNotFound]: a selected row disappeared before a later read.
//     An ID unknown at selection is listed in NotFound instead.
//   - [ErrStoreBusy]: a zero-wait store read selecting the row, or projecting
//     its checked result, did not finish within its bound: another operation
//     of this process held the store's operation slot or connection (another
//     call's, or an earlier one of this call; an operation keeps them until it
//     is disposed), another connection held a lock the read needed, or the
//     read ran out of time.
//
// Nondeterminism: the delivery facts depend on the clock and on whether each
// request's relay hook process runs; with a settle time, so do the states.
func (c *Client) GetMany(instanceIDs []string) (GetManyResult, error) {
	if err := c.checkClosed(); err != nil {
		return emptyGetManyResult(), err
	}
	idCap := c.cfg.GetMany.EffectiveIdCap()
	if len(instanceIDs) == 0 {
		return emptyGetManyResult(), fmt.Errorf("%w: get-many: no ids given", ErrInvalidFlags)
	}
	if len(instanceIDs) > idCap {
		return emptyGetManyResult(), &DetailedError{
			Err: fmt.Errorf("%w: get-many: %d ids given, exceeding the Id Cap of %d; split the ids across calls of at most %d",
				ErrTooManyIds, len(instanceIDs), idCap, idCap),
			Details: TooManyIdsDetails{IdCap: idCap},
		}
	}
	positions := make(map[string]int, len(instanceIDs))
	for i, id := range instanceIDs {
		if id == "" {
			return emptyGetManyResult(), fmt.Errorf("%w: get-many: id at position %d is empty", ErrInvalidFlags, i+1)
		}
		if earlier, exists := positions[id]; exists {
			return emptyGetManyResult(), fmt.Errorf("%w: get-many: id at position %d repeats position %d", ErrInvalidFlags, i+1, earlier)
		}
		positions[id] = i + 1
	}
	stopped := &tmux.StoppedSockets{}
	out := emptyGetManyResult()
	st := c.readStore()
	for _, id := range instanceIDs {
		view := c.relayView()
		view.active.stoppedSockets = stopped
		selected := false
		row, err := getSettledSelected(st, view, c.settleRead(), id, &selected)
		if !selected && errors.Is(err, ErrSpawnNotFound) {
			out.NotFound = append(out.NotFound, id)
			continue
		}
		if err != nil {
			return emptyGetManyResult(), err
		}
		out.Spawns = append(out.Spawns, row)
	}
	return out, nil
}
