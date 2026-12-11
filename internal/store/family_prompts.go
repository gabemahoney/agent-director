package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"time"
)

// FamilyPromptReach is one selected prompt/reached-row pair, without request
// detail. Source is "on" (request_id) or "off" (record_id), InstanceID is the
// owner, and RequestedAt is created_at. The source/record pair identifies the
// prompt; callers deduplicate by that identity per ReachedInstanceID, not by
// owner. Each prompt reaches its owner and every
// existing ancestor once, even through terminal rows or parent-link cycles.
type FamilyPromptReach struct {
	Source            string
	RecordID          int64
	InstanceID        string
	RequestedAt       time.Time
	ReachedInstanceID string
}

// FamilyRelayOffRecord is a selected relay-off record's detail. AgentID retains
// SQL NULL attribution; the record has no relay request or delivery authority.
type FamilyRelayOffRecord struct {
	RecordID   int64
	InstanceID string
	ToolName   string
	ToolInput  string
	AgentID    sql.NullString
	CreatedAt  time.Time
}

// FamilyPromptRows holds one named Family's selected prompts, once each.
// Both slices are non-nil on success, ordered within their source by created_at,
// owner instance_id, then numeric identity. Requests retain every PermissionRow
// field; relay-off records keep their own shape and are never hook-judged.
type FamilyPromptRows struct {
	Requests        []PermissionRow
	RelayOffRecords []FamilyRelayOffRecord
}

// familyPromptSourceSQL selects narrow prompt identities and owners, separately
// from reachability so both sources reuse the same walk. A live owner's
// retained request is selected exactly when
// PermissionRow.HoldsDialog holds: no relay-mode or awaiting-answer filter.
// Only Cursor applies the earlier-launch rule; unknown tokens keep the hold.
var familyPromptSourceSQL = `WITH RECURSIVE family_prompt_source(source, record_id, owner_id, requested_at) AS (
 SELECT 'on', pr.request_id, pr.instance_id, pr.created_at
 FROM permission_requests AS pr
 JOIN spawns AS owner ON owner.instance_id = pr.instance_id
 WHERE owner.state NOT IN ('ended', 'missing')
   AND ((owner.agent <> 'cursor' AND pr.proven_gone_at IS NULL)
     OR (owner.agent = 'cursor' AND ` + cursorHoldsDialogForSQL("COALESCE(owner.launch_token, '')") + `))
`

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
// retained requests (including above permission_request_cap) and relay-off
// records, and walks the selected owners' existing ancestors. Absence is tested
// inside the same deferred read transaction; the absent branch never references
// the feature table. No index, truncation or per-result query is added.
func familyPromptReadSQL(includeOff bool) string {
	source := familyPromptSourceSQL
	if includeOff {
		source += ` UNION ALL
 SELECT 'off', record.record_id, record.instance_id, record.created_at
 FROM ` + relayOffPromptsTable + ` AS record
 JOIN spawns AS owner ON owner.instance_id = record.instance_id
 WHERE owner.state NOT IN ('ended', 'missing')
   AND record.launch_token IS owner.launch_token
`
	}
	return source + ")" + familyPromptWalkSQL
}

// readFamilyPromptSnapshot keeps the absence probe and all data SELECTs on the
// leased connection in one deferred transaction. Each collection-read retry starts
// afresh. sql.Tx handles cancellation rollback; deferred rollback finishes every
// other error before the read can retry or release the connection. This
// read-only snapshot always ends by rollback; a failed rollback discards the
// connection so no later reader can inherit its transaction.
func readFamilyPromptSnapshot(ctx context.Context, conn *sql.Conn, read func(*sql.Tx, string, bool) error) (err error) {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		if rollbackErr := tx.Rollback(); rollbackErr != nil && !errors.Is(rollbackErr, sql.ErrTxDone) {
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
			err = errors.Join(err, rollbackErr)
		}
	}()
	absent, err := relayOffPromptsAbsent(ctx, tx)
	if err != nil {
		return err
	}
	return read(tx, familyPromptReadSQL(!absent), !absent)
}

// ReadFamilyPromptCounts reads the whole store's selected prompt/reached-row
// pairs in unspecified order, carrying only identity, owner, requested time
// and reachability, never tool or request detail. There is no list filter or
// limit. Owners must have raw state neither ended nor missing and their
// requests must HoldsDialog or records must match the current launch (IS).
// Every existing ancestor, terminal rows included,
// is reached once per owner, sharing the walk across that owner's prompts.
//
// This and ReadFamilyPrompts are the reusable Family Read: future Family reads
// must use their shared selection/walk (familyPromptReadSQL). Each call uses
// one absence probe and one data SELECT in one explicit deferred read
// transaction, a fixed statement count
// independent of store size, with no writes, write lock, hook judgement or
// display observation. Retained-request scans may exceed permission_request_cap
// (including cap 0); no index or arbitrary truncation is added. maxWait bounds
// connection/lock waits through readCollectionWithin; a blocked read returns
// ErrStoreBusy. Zero wait imposes no fixed execution deadline on the scan;
// an enclosing caller context still bounds it.
// A WAL writer alone does not block the read. Success returns a non-nil slice;
// failure returns no partial result and preserves the error.
func (s *Store) ReadFamilyPromptCounts(maxWait time.Duration) ([]FamilyPromptReach, error) {
	var out []FamilyPromptReach
	err := s.readCollectionWithin(maxWait, "store: read family prompt counts", func(ctx context.Context, conn *sql.Conn) error {
		return readFamilyPromptSnapshot(ctx, conn, func(tx *sql.Tx, query string, _ bool) error {
			rows, err := tx.QueryContext(ctx, query+`SELECT prompt.source, prompt.record_id, prompt.owner_id, prompt.requested_at, reach.reached_id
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
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ReadFamilyPrompts reads only instanceID's selected Family prompts, with
// complete recorded PermissionRows and separate relay-off record detail.
// Each source is ordered by created_at, owner instance_id and numeric identity.
// An empty or absent Family returns both slices non-nil and empty, not a
// lookup error. Failures return no partial result and preserve their error.
//
// It reuses ReadFamilyPromptCounts' selection and per-owner ancestor walk:
// only raw-live owners contribute HoldsDialog requests or current-launch
// relay-off records, while ended/missing
// ancestors pass the walk through and can receive descendants' prompts. The
// shared familyPromptReadSQL is mandatory for future Family reads. Retained
// requests may exceed permission_request_cap, including cap 0; there is no
// new index or truncation. Each call has one absence probe and one SELECT per
// present source in one explicit deferred transaction: a fixed statement count
// independent of row count, with no owner lookups, writes,
// write lock, hook judgement or display observation. readCollectionWithin bounds
// waits by maxWait and returns ErrStoreBusy when blocked; zero wait imposes no
// fixed execution deadline, retaining any enclosing caller context. A WAL
// writer alone does not block it. Calls around an external hook judgement take
// independent snapshots: the later read is authoritative, with no store-side
// judgement cache or manufactured fallback or hook-gone facts.
func (s *Store) ReadFamilyPrompts(instanceID string, maxWait time.Duration) (FamilyPromptRows, error) {
	var out FamilyPromptRows
	err := s.readCollectionWithin(maxWait, "", func(ctx context.Context, conn *sql.Conn) error {
		return readFamilyPromptSnapshot(ctx, conn, func(tx *sql.Tx, query string, includeOff bool) error {
			requests, err := queryPermissionRows(func(q string, args ...any) (*sql.Rows, error) {
				return tx.QueryContext(ctx, q, args...)
			}, query+`SELECT `+permissionColumns+`
 FROM (SELECT owner_id FROM family_prompt_reach WHERE reached_id = ?) AS family
 JOIN family_prompt_source AS prompt ON prompt.owner_id = family.owner_id
	 JOIN permission_requests AS pr ON prompt.source = 'on' AND pr.request_id = prompt.record_id
 ORDER BY pr.created_at, pr.instance_id, pr.request_id`, "store: read family prompts", instanceID)
			if err != nil {
				return err
			}
			attempt := FamilyPromptRows{Requests: requests, RelayOffRecords: []FamilyRelayOffRecord{}}
			if includeOff {
				rows, err := tx.QueryContext(ctx, query+`SELECT record.record_id, record.instance_id, record.tool_name, record.tool_input, record.agent_id, record.created_at
 FROM (SELECT owner_id FROM family_prompt_reach WHERE reached_id = ?) AS family
 JOIN family_prompt_source AS prompt ON prompt.owner_id = family.owner_id
 JOIN `+relayOffPromptsTable+` AS record ON prompt.source = 'off' AND record.record_id = prompt.record_id
 ORDER BY record.created_at, record.instance_id, record.record_id`, instanceID)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					var record FamilyRelayOffRecord
					if err := rows.Scan(&record.RecordID, &record.InstanceID, &record.ToolName, &record.ToolInput, &record.AgentID, &record.CreatedAt); err != nil {
						return err
					}
					attempt.RelayOffRecords = append(attempt.RelayOffRecords, record)
				}
				if err := rows.Err(); err != nil {
					return err
				}
			}
			out = attempt
			return nil
		})
	})
	if err != nil {
		return FamilyPromptRows{}, err
	}
	return out, nil
}
