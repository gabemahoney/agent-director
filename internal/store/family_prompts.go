package store

import (
	"context"
	"database/sql"
	"time"
)

// FamilyPromptReach is one selected prompt/reached-row pair, without request
// detail. Source is "on", RecordID is request_id, InstanceID is the owner,
// and RequestedAt is created_at. The source/record pair identifies the prompt
// (on:<decimal request_id>); callers deduplicate by that identity per
// ReachedInstanceID, not by owner. Each prompt reaches its owner and every
// existing ancestor once, even through terminal rows or parent-link cycles.
type FamilyPromptReach struct {
	Source            string
	RecordID          int64
	InstanceID        string
	RequestedAt       time.Time
	ReachedInstanceID string
}

// FamilyPromptRows holds one named Family's selected relay-on requests, once
// each, with every PermissionRow field as recorded and InstanceID naming the
// owner. Requests is non-nil on success and ordered by created_at, owner
// instance_id, then numeric request_id. Keeping requests in their own slice
// lets later prompt sources retain their own record shapes.
type FamilyPromptRows struct {
	Requests []PermissionRow
}

// familyPromptSourceSQL selects narrow prompt identities and owners, separately
// from reachability so later sources can extend this relation and reuse the
// same walk. A live owner's retained request is selected exactly when
// PermissionRow.HoldsDialog holds: no relay-mode or awaiting-answer filter.
// Only Cursor applies the earlier-launch rule; unknown tokens keep the hold.
var familyPromptSourceSQL = `WITH RECURSIVE family_prompt_source(source, record_id, owner_id, requested_at) AS (
 SELECT 'on', pr.request_id, pr.instance_id, pr.created_at
 FROM permission_requests AS pr
 JOIN spawns AS owner ON owner.instance_id = pr.instance_id
 WHERE owner.state NOT IN ('ended', 'missing')
   AND ((owner.agent <> 'cursor' AND pr.proven_gone_at IS NULL)
     OR (owner.agent = 'cursor' AND ` + cursorHoldsDialogForSQL("COALESCE(owner.launch_token, '')") + `))
)`

// familyPromptWalkSQL follows the upward recursive-UNION convention of
// familyAggregateForSQL, but keeps owner/reached pairs. Seed once per selected
// owner, not per prompt; UNION on just this pair ends cycles without a depth
// or path column. Joining the parent excludes dangling links, and no state
// condition on reached rows stops a live descendant at a terminal ancestor.
const familyPromptWalkSQL = `, family_prompt_reach(owner_id, reached_id) AS (
 SELECT DISTINCT owner_id, owner_id FROM family_prompt_source
 UNION
 SELECT reach.owner_id, parent.instance_id
 FROM family_prompt_reach AS reach
 JOIN spawns AS reached ON reached.instance_id = reach.reached_id
 JOIN spawns AS parent ON parent.instance_id = reached.parent_id
)
`

// familyPromptReadSQL is the reusable Family Read component: every future
// Family prompt read must reuse this selection and per-owner walk, so counting
// and full detail cannot disagree about membership in one snapshot. It scans
// retained requests, which may exceed permission_request_cap (including cap
// 0), and walks the selected owners' existing ancestors. It adds no index or
// truncation. Each projection below uses one data SELECT and its implicit
// SQLite read transaction, with no per-result SQL; connection/busy-timeout
// setup and cleanup belong to readWithin. Retries take fresh snapshots.
var familyPromptReadSQL = familyPromptSourceSQL + familyPromptWalkSQL

// ReadFamilyPromptCounts reads the whole store's selected prompt/reached-row
// pairs in unspecified order, carrying only identity, owner, requested time
// and reachability, never tool or request detail. There is no list filter or
// limit. Owners must have raw state neither ended nor missing and their
// requests must HoldsDialog; every existing ancestor, terminal rows included,
// is reached once per owner, sharing the walk across that owner's prompts.
//
// This and ReadFamilyPrompts are the reusable Family Read: future Family reads
// must use their shared selection/walk (familyPromptReadSQL). Each call uses
// one data SELECT in one implicit read transaction, a fixed statement count
// independent of store size, with no writes, write lock, hook judgement or
// display observation. Retained-request scans may exceed permission_request_cap
// (including cap 0); no index or arbitrary truncation is added. maxWait bounds
// connection/lock waits through readWithin; a blocked read returns ErrStoreBusy.
// A WAL writer alone does not block the read. Success returns a non-nil slice;
// failure returns no partial result and preserves the error.
func (s *Store) ReadFamilyPromptCounts(maxWait time.Duration) ([]FamilyPromptReach, error) {
	var out []FamilyPromptReach
	err := s.readWithin(maxWait, "store: read family prompt counts", func(ctx context.Context, conn *sql.Conn) error {
		rows, err := conn.QueryContext(ctx, familyPromptReadSQL+`SELECT prompt.source, prompt.record_id, prompt.owner_id, prompt.requested_at, reach.reached_id
 FROM family_prompt_source AS prompt
 JOIN family_prompt_reach AS reach ON reach.owner_id = prompt.owner_id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		attempt := []FamilyPromptReach{}
		for rows.Next() {
			var r FamilyPromptReach
			if err := rows.Scan(&r.Source, &r.RecordID, &r.InstanceID, &r.RequestedAt, &r.ReachedInstanceID); err != nil {
				return err
			}
			attempt = append(attempt, r)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		out = attempt
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ReadFamilyPrompts reads only instanceID's selected Family requests, with
// complete recorded PermissionRows (including raw input, hook identity,
// attribution, ownership, decision, delivery and proof). Each selected request
// occurs once, ordered by created_at, owner instance_id and numeric request_id.
// An empty or absent Family returns a non-nil empty Requests slice, not a
// lookup error. Failures return no partial result and preserve their error.
//
// It reuses ReadFamilyPromptCounts' selection and per-owner ancestor walk:
// only raw-live owners contribute HoldsDialog requests, while ended/missing
// ancestors pass the walk through and can receive descendants' prompts. The
// shared familyPromptReadSQL is mandatory for future Family reads. Retained
// requests may exceed permission_request_cap, including cap 0; there is no
// new index or truncation. Each call has one data SELECT in one implicit read
// transaction and a fixed statement count, with no owner lookups, writes,
// write lock, hook judgement or display observation. readWithin bounds waits
// by maxWait and returns ErrStoreBusy when blocked; a WAL writer alone does
// not block it. Calls around an external hook judgement take independent
// snapshots: the later read is authoritative, with no store-side judgement
// cache or manufactured fallback or hook-gone facts.
func (s *Store) ReadFamilyPrompts(instanceID string, maxWait time.Duration) (FamilyPromptRows, error) {
	var out FamilyPromptRows
	err := s.readWithin(maxWait, "", func(ctx context.Context, conn *sql.Conn) error {
		requests, err := queryPermissionRows(func(q string, args ...any) (*sql.Rows, error) {
			return conn.QueryContext(ctx, q, args...)
		}, familyPromptReadSQL+`SELECT `+permissionColumns+`
 FROM (SELECT owner_id FROM family_prompt_reach WHERE reached_id = ?) AS family
 JOIN family_prompt_source AS prompt ON prompt.owner_id = family.owner_id
 JOIN permission_requests AS pr ON pr.request_id = prompt.record_id
 ORDER BY pr.created_at, pr.instance_id, pr.request_id`, "store: read family prompts", instanceID)
		if err != nil {
			return err
		}
		out = FamilyPromptRows{Requests: requests}
		return nil
	})
	if err != nil {
		return FamilyPromptRows{}, err
	}
	return out, nil
}
