package api

import (
	"cmp"
	"slices"
	"strconv"
	"time"

	"github.com/gabemahoney/agent-director/internal/store"
)

// PromptMarker counts distinct outstanding prompts in the whole stored Family:
// the row's own and its live descendants', through terminal intermediates.
// Owners contribute relay-on requests and current-launch relay-off records by
// raw state, without settling. An empty marker has Count 0 and OwnerIDs [].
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
// owners contribute no own prompts. Relay-off records are open with Request nil.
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
// Family field, retaining the already-read row and requests. Get also marks own
// prompts unknown for a stored relay-off Claude/Codex row (D6).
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
	off := slices.Clone(family.RelayOffRecords)
	slices.SortStableFunc(off, func(a, b store.FamilyRelayOffRecord) int {
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		if c := cmp.Compare(a.InstanceID, b.InstanceID); c != 0 {
			return c
		}
		return cmp.Compare(a.RecordID, b.RecordID)
	})
	now := j.now()
	// Fixed storage keeps every nested pointer stable, without append aliases.
	infos := make([]PermissionRequestInfo, len(requests))
	out := make([]FamilyPrompt, len(requests), len(requests)+len(off))
	for i, pr := range requests {
		infos[i] = permissionRequestInfo(pr, j.delivery(pr, verdicts[pr.RequestID], now))
		out[i] = FamilyPrompt{InstanceID: pr.InstanceID, OutstandingPrompt: outstandingPromptOf(pr, &infos[i])}
	}
	for _, record := range off {
		out = append(out, FamilyPrompt{InstanceID: record.InstanceID, OutstandingPrompt: relayOffPromptOf(record)})
	}
	// The independently numbered sources cannot establish chronology at a tie.
	// Stable sorting preserves numeric insertion order within each source;
	// relay-on precedes relay-off when time and owner tie, for determinism only.
	slices.SortStableFunc(out, func(a, b FamilyPrompt) int {
		if c := a.RequestedAt.Compare(b.RequestedAt); c != 0 {
			return c
		}
		if c := cmp.Compare(a.InstanceID, b.InstanceID); c != 0 {
			return c
		}
		if (a.Request == nil) != (b.Request == nil) {
			if a.Request == nil {
				return 1
			}
			return -1
		}
		return 0
	})
	return out, nil
}

// relayOffPromptOf preserves the recorded payload and nullable attribution.
// It grants no response authority: there is no request or request token.
func relayOffPromptOf(record store.FamilyRelayOffRecord) OutstandingPrompt {
	var subagentID *string
	if record.AgentID.Valid {
		id := record.AgentID.String
		subagentID = &id
	}
	return OutstandingPrompt{
		PromptID:    "off:" + strconv.FormatInt(record.RecordID, 10),
		Kind:        "open",
		SubagentID:  subagentID,
		ToolName:    record.ToolName,
		ToolInput:   record.ToolInput,
		RequestedAt: record.CreatedAt,
	}
}

// mergeOwnRelayOffPrompts uses only this row's off entries from its final Family
// reading. The original own relay-on projection and its nested request pointers
// remain intact. Both inputs already have numeric source order; at equal times
// relay-on precedes relay-off without claiming chronology across their counters.
func mergeOwnRelayOffPrompts(own []OutstandingPrompt, family []FamilyPrompt, instanceID string) []OutstandingPrompt {
	out := make([]OutstandingPrompt, 0, len(own))
	i := 0
	for _, entry := range family {
		if entry.InstanceID != instanceID || entry.Request != nil {
			continue
		}
		for i < len(own) && !own[i].RequestedAt.After(entry.RequestedAt) {
			out = append(out, own[i])
			i++
		}
		out = append(out, entry.OutstandingPrompt)
	}
	return append(out, own[i:]...)
}
