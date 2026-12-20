package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/gabemahoney/agent-director/internal/store"
)

// ErrListInvalidLabel is returned by the list verb when a caller-supplied
// label filter cannot be parsed as `key=value`. The error name is stable so
// the CLI envelope can pin it; the description carries the offending raw input.
var ErrListInvalidLabel = errors.New("ErrListInvalidLabel")

// ListStore is the narrow store surface List needs to return Light Rows:
// instance_id, state, displayed_state, parent_id, labels, agent, family_state,
// state_changed_at, integration_mode and prompt_marker, and nothing else.
// Use get-many (or get) for other fields. *store.Store satisfies it via
// ListSpawns and OpenPermissionRequestsForSpawn. The request reads support
// checks and fallback writes, not response fields. A ListStore that also
// records hook_gone_at (*store.Store does) gets that write from List; one
// without the capability makes no such write.
type ListStore interface {
	ListSpawns(f ListFilters) ([]Spawn, error)
	// OpenPermissionRequestsForSpawn reads a Spawn's permission requests that
	// still await an answer (b.146 rule 9).
	OpenPermissionRequestsForSpawn(instanceID string) ([]PermissionRow, error)
}

// ListParams is the typed parameter shape for the list verb.
// State accepts a comma-separated slice from the CLI parser ("a,b"
// becomes []string{"a","b"}). Labels arrives as a flat slice of
// "k=v" strings — List parses it into the store's typed filter map
// so the JSON / CLI / MCP surfaces share one validation seam.
type ListParams struct {
	// State filters by lifecycle state or Displayed State: a row matches when
	// its state or its displayed_state is one of the values. Multiple values
	// OR together. Nil/empty means no state filter (all states returned).
	// Values are exact and case-sensitive. An unknown value refuses the whole
	// call with [ErrInvalidFlags], naming the value and accepted states.
	State []string
	// Labels filters by label key=value pairs. Each entry must be "k=v"
	// (returns [ErrListInvalidLabel] otherwise). Multiple entries AND together.
	Labels []string
	// Parent filters by parent_id exact match. Empty means no filter.
	Parent string
	// Cwd filters by canonicalized cwd exact match. Empty means no filter.
	Cwd string
	// TmuxSessionName filters by tmux session name exact match. Empty means
	// no filter. Matches both live and ended rows.
	TmuxSessionName string
	// Limit caps the number of rows returned. 0 means no cap. A negative
	// value is refused with [ErrInvalidFlags].
	Limit int
}

// ListRow is a Light Row: instance_id, state, displayed_state, parent_id,
// labels, agent, family_state, state_changed_at, integration_mode and
// prompt_marker, and nothing else. Optional fields retain their omission
// rules below. Read other fields with get-many (or get).
type ListRow struct {
	// IntegrationMode identifies the fixed pane-only capability contract;
	// omitted for agents with native integration.
	IntegrationMode string `json:"integration_mode,omitempty"`
	// InstanceID is the stable id of the Spawn.
	InstanceID string `json:"instance_id"`
	// ParentID is the id of the spawning Spawn. Omitted from JSON when empty.
	ParentID string `json:"parent_id,omitempty"`
	// State is the current lifecycle state. One of: pending, waiting, working,
	// ask_user, check_permission, ended, missing; never a Displayed State,
	// which DisplayedState carries beside it. pending means a launch (spawn,
	// reuse or resume) is in progress and the agent has not reported in yet
	// (its SessionStart hook); it may be loading or waiting at a startup
	// prompt. A pending resume keeps the Target's history
	// and records the selected session (the Source's for Resume From).
	// Watched Codex Starts (spawn/reuse without a Startup Prompt, or resume)
	// can reach waiting on
	// readiness before SessionStart; this supplies no session/transcript/provenance.
	// See docs/caller-contract.md#pending-rows-and-startup-screens.
	State string `json:"state"`
	// DisplayedState is, as StatusResult's, the Displayed State the row shows,
	// present only while one shows; its detail only get and status carry.
	DisplayedState string `json:"displayed_state,omitempty"`
	// FamilyState reports working or waiting for the complete stored family.
	// Both directions settle independently using [state] settle_ms.
	FamilyState string `json:"family_state"`
	// Agent is the agent the row runs: set by the spawn
	// that most recently launched the row, followed by
	// resume, never changed by anything else (SR-1.5).
	Agent string `json:"agent"`
	// Labels are the caller-supplied key-value tags set at spawn time.
	Labels map[string]string `json:"labels"`
	// StateChangedAt is, as SpawnRow.StateChangedAt, when the raw state last
	// changed, RFC3339 UTC with millisecond precision (b.k6i); the Unix epoch
	// when it has not changed since the stamp was added. Present on every row.
	// A Cursor row the list finds lost shows missing at once; this moves when
	// that mark is stored, which can be after the read that first shows missing.
	StateChangedAt time.Time `json:"state_changed_at"`
	// PromptMarker counts distinct outstanding prompts in this row's whole
	// Family, regardless of filters or limit. Owners are ordered by their
	// oldest prompt, then instance_id. Zero with owner_ids [] means no prompt.
	// Nil (null) on a busy Family Read means unknown: read again; every other
	// row field stays as read. Nil also on a custom store without the capability.
	PromptMarker *PromptMarker `json:"prompt_marker"`
}

// ListResult is the typed return shape. Spawns is always a non-nil
// slice (possibly empty) so the JSON envelope encodes as `[]`, never
// `null`.
type ListResult struct {
	// Spawns is the slice of matching rows. Never nil — encodes as [] when empty.
	Spawns []ListRow `json:"spawns"`
}

// List enumerates matching Light Rows: instance_id, state, displayed_state,
// parent_id, labels, agent, family_state, state_changed_at, integration_mode
// and prompt_marker, and nothing else. Read other fields with get-many (or get).
// Behavior (SRD §12 + §4.2):
//
//   - All filters AND together. An absent filter is permissive.
//   - State accepts multiple values, OR'd together server-side.
//   - Labels match by exact JSON value via json_extract.
//   - Parent and Cwd are exact-match against the column.
//   - Limit caps the result count; 0 means "no cap".
//   - Returned order is unspecified. Callers wanting stable order
//     sort the slice themselves (e.g. via jq).
//
// Validation: a negative Limit yields ErrInvalidFlags, refused rather than
// read as "no cap" (b.c4n). Every Labels entry must contain a literal `=`.
// A label of the form `foo` (no separator) yields ErrListInvalidLabel. Empty
// key (`=v`) is also rejected so the json_extract path never receives an
// empty key string. Unknown State values yield ErrInvalidFlags, quoting the
// value and listing accepted states. Matching is exact and case-sensitive;
// one unknown value refuses the whole call before the store is read.
// These validation refusals never reach the store.
//
// Every failure (a negative limit, an unknown state, an invalid label, the store read's error,
// the permission-request read's error, or ErrClientClosed from (c
// *Client).List) returns Spawns as a non-nil empty slice, as ListResult
// documents (b.hbt).
//
// Each raw check_permission row's requests are still read and judged through
// v by the check-before-read rule (b.146 rule 5), reusing the Active Checks'
// sample unless the final refresh invalidated it. List is a reading verb and
// never waits for the store's write lock (b.146 problem 4): it writes
// hook_gone_at and eligible fallback clocks on requests it found fallen back
// only if the lock is free at that moment. A busy display observation or
// fallback write suppresses further fallback writes in the same invocation.
// Each request gets at most one eligible fallback write attempt per invocation.
// A nonempty result takes one later counting Family Read after every retained
// request read, before deferred Active Check writes. Markers include raw-live
// descendants through terminal rows and are independent of filters and limit.
// A custom store without the optional Family Read returns nil markers (null).
// A busy Family Read leaves every marker nil (unknown: read again), keeping
// earlier row results. Any other Family Read error, and any judged-request read
// error, fails the call with the same empty ListResult.
//
// List reads with no settle time and samples no pane, so a working Claude or
// Codex row keeps its pane's current idle_screen finding as committed; the
// Client applies its [state] settle_ms and samples panes (listSettled).
func List(s ListStore, v RelayView, params ListParams) (ListResult, error) {
	return listSettled(s, v, store.SettleRead{}, params)
}

// listSettled is List with the reader's settle time and clock settle (b.3ie),
// passed to the store as ListFilters.Settle: each row's state field is its
// settled state. The filters and LIMIT apply once, in the store's statement,
// on stored facts: a row matches a State filter by its state or its committed
// displayed_state (ListFilters.StoredDisplay). The checks then run on those
// fixed IDs only, and every selected row is returned even when a check changes
// it; no filter is reapplied and no freed limit slot is filled.
// Whether a row's permission requests are read keys on the raw state, as
// before (permission requests are never debounced). With no settle time it
// is List exactly as before b.3ie. It never waits for a state to settle.
func listSettled(s ListStore, v RelayView, settle store.SettleRead, params ListParams) (ListResult, error) {
	filters, err := parseListFilters(params, settle)
	if err != nil {
		return ListResult{Spawns: []ListRow{}}, err
	}
	return listFiltered(s, v, filters)
}

// parseListFilters validates before either candidate enumeration or projection.
func parseListFilters(params ListParams, settle store.SettleRead) (ListFilters, error) {
	if params.Limit < 0 {
		return ListFilters{}, fmt.Errorf("%w: limit = %d is negative; pass 0 (or omit it) for no cap, or a positive number of rows",
			ErrInvalidFlags, params.Limit)
	}
	states := []string{
		store.StatePending, store.StateWaiting, store.StateWorking,
		store.StateAskUser, store.StateCheckPermission, store.StateEnded,
		store.StateMissing, store.StateNeedsIntelligence, store.StateIdleScreen,
	}
	for _, state := range params.State {
		if !slices.Contains(states, state) {
			return ListFilters{}, fmt.Errorf("%w: unknown state %q; accepted states: %s",
				ErrInvalidFlags, state, strings.Join(states, ", "))
		}
	}
	labels := make(map[string]string, len(params.Labels))
	for _, raw := range params.Labels {
		idx := strings.IndexByte(raw, '=')
		if idx <= 0 {
			return ListFilters{}, fmt.Errorf("%w: %q is not in key=value form", ErrListInvalidLabel, raw)
		}
		labels[raw[:idx]] = raw[idx+1:]
	}

	return ListFilters{
		State:           params.State,
		Labels:          labels,
		Parent:          params.Parent,
		Cwd:             params.Cwd,
		TmuxSessionName: params.TmuxSessionName,
		Limit:           params.Limit,
		Settle:          settle,
	}, nil
}

// listFiltered is listSettled past validation. Stored filters and limit fix
// the returned IDs before any row is checked.
func listFiltered(s ListStore, v RelayView, filters ListFilters) (ListResult, error) {
	if concrete, ok := s.(*store.Store); ok {
		s = concrete.WithRecoveryTickSource("ad_recovery")
	}
	if _, checked := s.(*activeReadStore); !checked {
		selected := filters
		selected.StoredDisplay = true
		rows, err := s.ListSpawns(selected)
		if err != nil {
			return ListResult{Spawns: []ListRow{}}, err
		}
		run := checkActiveRows(context.Background(), s, v, filters.Settle, rows, activeRefresh(s, filters.Settle, false, nil), false, nil)
		out, err := listFiltered(run, run.view, ListFilters{Settle: filters.Settle})
		var fallbacks map[string]ListRow
		if err == nil {
			fallbacks = cursorListFallbacks(run)
		}
		var markers map[string]*PromptMarker
		if err == nil {
			markers, err = readPromptMarkers(run, out.Spawns)
			if errors.Is(err, store.ErrStoreBusy) {
				// The Family is unknown; retain every earlier row projection.
				markers, err = nil, nil
			}
		}
		finishErr := run.finish()
		if err != nil {
			return ListResult{Spawns: []ListRow{}}, err
		}
		var stale *store.CursorMissingReadError
		if finishErr != nil && !errors.As(finishErr, &stale) {
			return ListResult{Spawns: []ListRow{}}, finishErr
		}
		for i, row := range out.Spawns {
			if fallback, ok := fallbacks[row.InstanceID]; ok && run.byID[row.InstanceID].cursorRejected {
				out.Spawns[i] = fallback
			}
			out.Spawns[i].PromptMarker = markers[row.InstanceID]
		}
		return out, nil
	}
	observer, observes := s.(needsIntelligenceStore)
	rows, err := s.ListSpawns(filters)
	if err != nil {
		return ListResult{Spawns: []ListRow{}}, err
	}

	j := newRelayJudge(v)
	out := make([]ListRow, 0, len(rows))
	// Delivery facts support fallback writes without building request output.
	// Keep each row's slice until every request read has finished, then take
	// slots into its stable backing array for the one assembly write.
	deliveries := make([][]RequestDelivery, len(rows))
	storeBusy := false
	// Each committed observation's families supersede earlier values, so an
	// ancestor already listed reports a later descendant's exit too.
	families := map[string]string{}
	for i, r := range rows {
		reported := r.State
		if filters.Settle.SettleMs > 0 {
			reported = r.ReportedState
		}
		display := store.DisplayDetail{State: reported}
		var judged *judgedRequestSet
		if observes {
			var read permissionRead
			if r.State == store.StateCheckPermission {
				// Reuse the selected row's checked requests for fallback writes.
				if read.requests, err = readJudgedRequests(observer.PermissionRequestsForSpawn, j, r.InstanceID); err != nil {
					return ListResult{Spawns: []ListRow{}}, err
				}
			}
			var busy bool
			var committed map[string]string
			display, committed, judged, busy = observeDisplay(s, v, filters.Settle, r, read)
			storeBusy = storeBusy || busy
			for id, family := range committed {
				families[id] = family
			}
		}
		if r.State == store.StateCheckPermission {
			var open []PermissionRow
			var verdicts map[int64]hookVerdict
			if judged != nil {
				for _, pr := range judged.rows {
					if pr.AwaitsAnswer() {
						open = append(open, pr)
					}
				}
				slices.SortStableFunc(open, func(a, b PermissionRow) int {
					if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
						return c
					}
					return cmp.Compare(a.RequestID, b.RequestID)
				})
				verdicts = judged.verdicts
			} else {
				open, verdicts, err = readManyJudged(func() ([]PermissionRow, error) {
					return s.OpenPermissionRequestsForSpawn(r.InstanceID)
				}, j)
				if err != nil {
					return ListResult{Spawns: []ListRow{}}, err
				}
			}
			now := j.now()
			for _, pr := range open {
				deliveries[i] = append(deliveries[i], j.delivery(pr, verdicts[pr.RequestID], now))
			}
		}
		out = append(out, listRow(r, reported, display))
	}
	for i := range out {
		if family, ok := families[out[i].InstanceID]; ok {
			out[i].FamilyState = family
		}
	}
	// Once an observation write of this read found the store busy, hook_gone_at
	// is left unwritten without another attempt, as a busy write leaves it.
	if !storeBusy {
		now := j.now()
		var slots []goneSlot
		for i, requests := range deliveries {
			for k := range requests {
				d := &requests[k]
				slots = addGone(slots, d.fallbackRequest.RequestID, d, rows[i].Agent, rows[i].RelayMode, now)
			}
		}
		recordGone(s, now, readerLockWait, slots)
	}
	return ListResult{Spawns: out}, nil
}

// cursorListFallbacks assembles older stored facts before any deferred write.
// A refused proof must not leave its speculative missing state in the result,
// nor can its fallback queue behind another row's abandoned COMMIT. This is
// stored Light Row projection only: it makes no request read and does not
// run recovery or persist fallback clocks.
func cursorListFallbacks(run *activeReadStore) map[string]ListRow {
	out := make(map[string]ListRow)
	for _, proof := range run.cursor {
		checked := run.byID[proof.Row.InstanceID]
		if checked.projectionErr != nil || checked.row.State != store.StateMissing || checked.row.Snapshot != proof.Row.Snapshot {
			// A failed projection already kept its older facts; a changed
			// stored row (including a replacement launch) has its own facts.
			continue
		}
		stored := proof.Row
		// CursorMissingReads projects only State/ReportedState. FamilyState
		// still comes from persisted family history, including independently
		// committed selected-child observations. No projected missing row has
		// yet removed a family contribution; keep that common stored view.
		stored.FamilyState = checked.row.FamilyState
		reported := stored.State
		if run.settle.SettleMs > 0 {
			reported = stored.ReportedState
		}
		display := stored.CommittedDisplay()
		if display.State == StateNeedsIntelligence {
			display = store.DisplayDetail{State: reported}
		}
		out[stored.InstanceID] = listRow(stored, reported, display)
	}
	return out
}

// listRow projects only stored row/display facts; request reads stay with the
// caller so ordinary and retained Cursor responses use the same wire mapping.
func listRow(r Spawn, reported string, display store.DisplayDetail) ListRow {
	return ListRow{
		InstanceID:      r.InstanceID,
		ParentID:        r.ParentID,
		State:           reported,
		DisplayedState:  displayedState(display),
		FamilyState:     r.FamilyState,
		Agent:           r.Agent,
		IntegrationMode: integrationMode(r.Agent),
		Labels:          r.Labels,
		StateChangedAt:  millisToUTC(r.StateChangedMillis),
	}
}

// List enumerates matching Light Rows: instance_id, state, displayed_state,
// parent_id, labels, agent, family_state, state_changed_at, integration_mode
// and prompt_marker, and nothing else. Read other fields with get-many (or get).
// All filters AND together; an absent filter is permissive. State values OR
// together. When no rows match, ListResult.Spawns is a non-nil empty slice.
// Returned order is unspecified. With [state] settle_ms set, each row's state
// is its settled state: a hook-written change shows
// only once it has held that long, the last settled state until then. A row
// that shows a Displayed State carries it in displayed_state beside its
// state; entering, leaving or moving between Displayed States instead times
// settle_ms from the read or sweep check that commits its candidate and shows from a later
// successful check that commits it. State keeps a row whose state or
// displayed_state is one of its values, so --state working lists a working
// row that shows idle_screen. Terminal states and command-driven changes show at once.
// family_state settles independently. Permission-request reads follow the
// raw state and support checks and fallback writes without projecting requests.
// Stored filters and limit select the IDs before external checks. Those same
// rows are returned after recovery,
// including a selected row whose state changed; no slot is filled from outside
// the selection. Cursor loss is projected against its exact launch/binding
// before deferred persistence. A row-local stale Cursor projection or refused
// write retains that row's earlier stored facts without suppressing other
// selected results or authorizing a terminal write from its rejected proof. Selection-wide
// Cursor projection failures still fail the call. The pass never waits for a
// state change or the store's write lock, and pane failures remain local to the
// selected row.
// Each row carries prompt_marker for its whole stored Family,
// including live descendants through terminal intermediates, independent of
// filters and limit. One later counting read follows all retained request reads;
// an empty selection needs none. It does not change family_state or the State
// filter. Family reads add no write or write-lock wait. A busy Family Read
// returns null markers (unknown: read again), preserving earlier row results;
// other Family errors and every judged-request read error fail the call.
// Package-level List returns null markers on custom stores without the capability.
// Active Checks, display/family commits and eligible fallback writes retain
// List's no-wait, per-request attempt and busy-suppression rules. Every failure
// returns a non-nil empty Spawns slice.
//
// CLI: agent-director list
//
// Errors:
//   - [ErrInvalidFlags]: Limit is negative or a State value is unknown;
//     the whole call is refused before the store is read. An unknown state
//     is quoted and the accepted states are listed; matching is case-sensitive.
//   - [ErrListInvalidLabel]: a Labels entry is not in "key=value" form.
//   - [ErrStoreBusy]: a zero-wait store read selecting the rows, or
//     projecting their checked results, did not finish within its bound:
//     another operation of this process held the store's operation slot or
//     connection (another call's, or an earlier one of this call; an
//     operation keeps them until it is disposed), another connection held a
//     lock the read needed, or the read ran out of time.
//
// Nondeterminism: checked states, displays and prompt markers depend on live
// agent and request evidence; settled states and State selection also depend
// on the clock.
func (c *Client) List(params ListParams) (ListResult, error) {
	if err := c.checkClosed(); err != nil {
		return ListResult{Spawns: []ListRow{}}, err
	}
	filters, err := parseListFilters(params, c.settleRead())
	if err != nil {
		return ListResult{Spawns: []ListRow{}}, err
	}
	return listFiltered(c.readStore(), c.relayView(), filters)
}
