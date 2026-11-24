package api

import (
	"cmp"
	"slices"
	"time"

	"github.com/gabemahoney/agent-director/internal/store"
)

// PromptMarker counts distinct outstanding prompts in the whole stored Family:
// the row's own and its live descendants', through terminal intermediates.
// Owners contribute by raw state, without settling. Currently only relay-on
// requests are represented. A supported empty marker has Count 0 and OwnerIDs [].
// A nil row marker instead means unknown: the Family Read was busy (read again)
// or the custom store does not support it.
type PromptMarker struct {
	// Count counts prompt identities, not owners.
	Count int `json:"count"`
	// OwnerIDs lists each owner once, ordered by its oldest counted prompt's
	// requested_at, then instance_id.
	OwnerIDs []string `json:"owner_ids"`
}

// FamilyPrompt is an outstanding prompt with its owning row's instance_id at
// the same JSON level. Identity, kind, attribution and request facts have the
// same meanings as OutstandingPrompt. A Family includes its own raw-live
// owner and live descendants through ended or missing intermediates; terminal
// owners contribute no own prompts. Currently only relay-on requests contribute.
// A nil row summary means unknown after a busy Family Read (read again), or
// on a custom store without the capability; an empty array means no prompt.
type FamilyPrompt struct {
	// InstanceID identifies the prompt's owner, which can differ from the row
	// whose Family is being read.
	InstanceID string `json:"instance_id"`
	OutstandingPrompt
}

// familyPromptReader is the optional, read-only Family capability. Each read
// uses an independent snapshot and never writes or waits for a write lock;
// readerLockWait bounds every underlying read. Keep it off GetStore/ListStore
// so a custom provider without it reports unknown (nil), not an empty Family.
// Read errors are preserved; callers treat only ErrStoreBusy as an unknown
// Family field, retaining the already-read row and own requests.
type familyPromptReader interface {
	ReadFamilyPromptCounts(maxWait time.Duration) ([]store.FamilyPromptReach, error)
	ReadFamilyPrompts(instanceID string, maxWait time.Duration) (store.FamilyPromptRows, error)
}

var _ familyPromptReader = (*store.Store)(nil)

// familyPromptReaderOf finds the original provider's capability: the Active
// Check wrapper must not manufacture support for a narrower custom store.
func familyPromptReaderOf(s any) (familyPromptReader, bool) {
	if run, ok := s.(*activeReadStore); ok {
		s = run.source
	}
	reader, ok := s.(familyPromptReader)
	return reader, ok
}

// readPromptMarkers takes one whole-store counting snapshot after all projected
// request reads and before deferred Active Check writes. Only returned targets
// need aggregation; filtering them never narrows their Family's membership.
// Empty selections and unsupported providers perform no Family read. Errors
// return no partial marker map; the caller leaves every marker nil on busy.
func readPromptMarkers(s any, rows []ListRow) (map[string]*PromptMarker, error) {
	reader, ok := familyPromptReaderOf(s)
	if !ok || len(rows) == 0 {
		return nil, nil
	}
	reaches, err := reader.ReadFamilyPromptCounts(readerLockWait)
	if err != nil {
		return nil, err
	}
	type identity struct {
		source string
		record int64
	}
	type family struct {
		seen   map[identity]bool
		oldest map[string]time.Time
	}
	families := make(map[string]*family, len(rows))
	for _, row := range rows {
		families[row.InstanceID] = &family{seen: map[identity]bool{}, oldest: map[string]time.Time{}}
	}
	for _, reach := range reaches {
		f := families[reach.ReachedInstanceID]
		if f == nil {
			continue
		}
		key := identity{reach.Source, reach.RecordID}
		if f.seen[key] {
			continue
		}
		f.seen[key] = true
		if oldest, exists := f.oldest[reach.InstanceID]; !exists || reach.RequestedAt.Before(oldest) {
			f.oldest[reach.InstanceID] = reach.RequestedAt
		}
	}
	markers := make(map[string]*PromptMarker, len(rows))
	for id, f := range families {
		owners := make([]string, 0, len(f.oldest))
		for owner := range f.oldest {
			owners = append(owners, owner)
		}
		slices.SortFunc(owners, func(a, b string) int {
			if c := f.oldest[a].Compare(f.oldest[b]); c != 0 {
				return c
			}
			return cmp.Compare(a, b)
		})
		markers[id] = &PromptMarker{Count: len(f.seen), OwnerIDs: owners}
	}
	return markers, nil
}

// readFamilyPromptInfos performs a fresh full Family read/judge/read operation
// after the own-request fallback attempt, reusing the call's judge and clock.
// It bypasses the own-request cache, projects the final container and never
// records descendant fallback facts: hook_gone_at stays exactly as read.
// An empty first read needs no second read. Either read error returns no partial
// summary; the caller preserves the error except for a busy Family (nil: unknown).
func readFamilyPromptInfos(reader familyPromptReader, j relayJudge, instanceID string) ([]FamilyPrompt, error) {
	var family store.FamilyPromptRows
	_, verdicts, err := readManyJudged(func() ([]PermissionRow, error) {
		var err error
		family, err = reader.ReadFamilyPrompts(instanceID, readerLockWait)
		return family.Requests, err
	}, j)
	if err != nil {
		return nil, err
	}
	requests := slices.Clone(family.Requests)
	slices.SortStableFunc(requests, func(a, b PermissionRow) int {
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		if c := cmp.Compare(a.InstanceID, b.InstanceID); c != 0 {
			return c
		}
		return cmp.Compare(a.RequestID, b.RequestID)
	})
	now := j.now()
	// Fixed storage keeps every nested pointer stable, without append aliases.
	infos := make([]PermissionRequestInfo, len(requests))
	out := make([]FamilyPrompt, len(requests))
	for i, pr := range requests {
		infos[i] = permissionRequestInfo(pr, j.delivery(pr, verdicts[pr.RequestID], now))
		out[i] = FamilyPrompt{InstanceID: pr.InstanceID, OutstandingPrompt: outstandingPromptOf(pr, &infos[i])}
	}
	return out, nil
}
