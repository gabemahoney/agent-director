package store

import (
	"context"
	"time"
)

// b.syg stub: implemented in the fix round
// claudeCompactionRecord is the optional state_evidence.claude_compaction
// member. An inactive record retains its generation to fence an older clear
// after another compaction starts. It is not lifecycle confirmation evidence.
type claudeCompactionRecord struct {
	Generation  int64  `json:"generation"`
	Active      bool   `json:"active"`
	Token       string `json:"token"`
	Life        int64  `json:"life"`
	Session     string `json:"session"`
	ParentPID   int    `json:"parent_pid"`
	ParentStart string `json:"parent_start"`
}

// b.syg stub: implemented in the fix round
// decodeClaudeCompactionRecord will decode the optional member of the entire
// state_evidence object. Absent or malformed data supplies no record; binding
// the decoded record to the current row is the store reader's responsibility.
func decodeClaudeCompactionRecord(raw string) (claudeCompactionRecord, bool) {
	return claudeCompactionRecord{}, false
}

// b.syg stub: implemented in the fix round
// ClaudeCompactionSample pins a callback to the launch, turn, parent and
// compaction generation observed at entry. It grants no authority without
// the committing write's own gate. It is internal hook/store data, never a
// public row or confirmation field.
type ClaudeCompactionSample struct {
	ClaudeEndSample
	ParentPID   int
	ParentStart string
	Generation  int64
	Active      bool
}

// b.syg stub: implemented in the fix round
// SampleClaudeCompaction will capture the current generation and its binding
// before a clearing callback waits on a writer. An eligible row without a
// record returns a bound sample at generation zero; no eligible row returns
// nil. A cleared record keeps its last generation with Active false.
func (s *Store) SampleClaudeCompaction(instanceID string) (*ClaudeCompactionSample, error) {
	return nil, nil
}

// b.syg stub: implemented in the fix round
// SetClaudeCompactionHold will set the owned main PreCompact's hold and
// refresh Held waits in one transaction, without changing lifecycle state or
// its confirmation. The hook layer must exclude child callbacks; the store
// rechecks parent, session and the current covered, unended Claude route.
// The result says whether this invocation established a new generation.
func (s *Store) SetClaudeCompactionHold(ctx context.Context, instanceID string, gate HookGate, at time.Time) (bool, error) {
	return false, nil
}

// b.syg stub: implemented in the fix round
// ClearClaudeCompactionHold will clear only the still-current active generation
// sampled at entry to SessionStart compact, PostCompact, Stop, StopFailure or
// UserPromptSubmit. Nil, inactive, foreign or superseded samples clear nothing.
// The write rechecks ownership and any supplied current-end gate, refreshes
// Held waits atomically, and returns true only for the first matching clear.
// It neither emits input nor touches a wake file.
func (s *Store) ClearClaudeCompactionHold(ctx context.Context, instanceID string, gate HookGate, sample *ClaudeCompactionSample, at time.Time) (bool, error) {
	return false, nil
}

// b.syg stub: implemented in the fix round
// ReadClaudeCompactionHold will return only an applicable active hold, or nil
// when none applies. This read-only observation makes no eligibility decision,
// changes no Result and issues no wake; tests should establish holds through
// SetClaudeCompactionHold or owned hook JSON rather than editing stored JSON.
func (s *Store) ReadClaudeCompactionHold(instanceID string) (*ClaudeCompactionSample, error) {
	return nil, nil
}
