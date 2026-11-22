package api

import (
	"github.com/gabemahoney/agent-director/internal/spawn"
	"github.com/gabemahoney/agent-director/internal/store"
)

// readinessUnavailable is the shared status/get/list projection; get-many
// inherits get's projection. Use the selected row after active checks, never
// its settled state. The record supplies information only, not input authority.
func readinessUnavailable(s any, row Spawn) string {
	if row.Agent != store.AgentCodex || row.State != store.StatePending || row.Identity.Token == "" {
		return ""
	}
	if run, ok := s.(*activeReadStore); ok {
		s = run.source
	}
	reader, ok := s.(interface{ StoreID() string })
	if !ok {
		return ""
	}
	record, found, err := spawn.ReadCodexReadinessRecord(reader.StoreID(), row.Identity.Token)
	if err != nil || !found || record.Watched {
		return ""
	}
	return record.Reason
}
