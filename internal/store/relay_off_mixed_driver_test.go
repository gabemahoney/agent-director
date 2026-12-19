package store

import (
	"testing"
	"time"
)

// b.n2z: this file and busy_send_mixed_version_test.go are test-only overlays
// on 3b44581e. Every operation calls that revision's real production Store;
// nothing here knows the new companion schema or changes production source.
func init() {
	mixedVersionStoreExtension = func(t *testing.T, s *Store, op, id string, at time.Time) (any, error, bool) {
		switch op {
		case "relay-off-record":
			return recordOff(t, s, id, "").id, nil, true
		case "relay-off-proof":
			n, err := s.ProveRelayOffPromptsGone(id, agentGate("Stop", ""), RequestProof{How: ProvenGoneTurnEnd, RecordedBefore: at})
			return n, err, true
		case "relay-off-terminal":
			err := agentHook(s, id, StateEnded, false, "SessionEnd")
			return err == nil, err, true
		case "relay-off-relaunch":
			if id != relayID {
				t.Fatal("relaunch fixture requires relayID")
			}
			// Existing lost-terminal fixture preserves the old prompt until
			// the real resume and first new-launch record clean it up.
			endRelayRowUnclosed(t, s.Path())
			resumeRelayRow(t, s)
			return recordOff(t, s, id, "").id, nil, true
		default:
			return nil, nil, false
		}
	}
}
