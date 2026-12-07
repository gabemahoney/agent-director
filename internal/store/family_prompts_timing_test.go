package store

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

// b.5to SR-7.6: observe both Family Read forms across the default retention
// cap, with one incremental fixture and no latency requirement.
func TestFamilyPromptRetainedHistoryTiming(t *testing.T) {
	started := time.Now()
	var setupElapsed time.Duration
	t.Cleanup(func() {
		t.Logf("FAMILY_PROMPT_TIMING_COST setup_elapsed=%s total_elapsed=%s", setupElapsed, time.Since(started))
	})
	s, path := openTempStore(t)
	const root, owner = "timing-00", "timing-01"
	const history, extraHistory = "timing-02", "timing-03"
	for i := 0; i < 64; i++ {
		id := fmt.Sprintf("timing-%02d", i)
		seedSpawnForPerm(t, s, id, "on")
		if err := agentSessionStart(s, id, "session-"+id, "", false); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetParentID(owner, root); err != nil {
		t.Fatal(err)
	}
	// Cap 0 deliberately disables retention eviction, a supported reason for
	// history to exceed the default 1000. The unchanged history helper uses 0.
	base := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	seedClosedPermRequests(t, s, path, history, 998, base, time.Second)
	var wantIDs []int64
	for _, token := range []string{tokenA, tokenB} {
		if err := agentPermissionRequest(s, owner, token, "Bash", `{}`, 0, ""); err != nil {
			t.Fatal(err)
		}
		request, err := s.GetPermissionRequest(owner, token)
		if err != nil {
			t.Fatal(err)
		}
		wantIDs = append(wantIDs, request.RequestID)
	}
	slices.Sort(wantIDs)
	var wantOff []FamilyRelayOffRecord
	for _, child := range []string{"", "timing-child"} {
		wantOff = append(wantOff, familyOffDetail(recordOff(t, s, owner, child)))
	}
	setupElapsed = time.Since(started)
	for _, retained := range []int{1000, 1001} {
		if retained == 1001 {
			setupStarted := time.Now()
			// A separate owner keeps the helper's generated tokens distinct.
			seedClosedPermRequests(t, s, path, extraHistory, 1, base, time.Second)
			setupElapsed += time.Since(setupStarted)
		}
		// Confirm the fixture independently of either Family Read, outside
		// their measured intervals, so a truncated/empty read cannot pass.
		if n := countPermRows(t, s, "1"); n != retained {
			t.Fatalf("retained requests = %d; want %d", n, retained)
		}
		outstanding := countPermRows(t, s, "proven_gone_at IS NULL")
		if outstanding != 2 {
			t.Fatalf("unproven requests = %d; want 2", outstanding)
		}
		if n := len(offRecords(t, s, owner)); n != 2 {
			t.Fatalf("relay-off records = %d; want 2", n)
		}
		var spawns int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM spawns`).Scan(&spawns); err != nil {
			t.Fatal(err)
		}
		if spawns != 64 {
			t.Fatalf("spawn rows = %d; want 64", spawns)
		}

		readStarted := time.Now()
		counts, err := s.ReadFamilyPromptCounts(DefaultLockWait)
		elapsed := time.Since(readStarted)
		t.Logf("FAMILY_PROMPT_TIMING method=ReadFamilyPromptCounts retained=%d spawns=%d outstanding_on=%d outstanding_off=%d elapsed=%s", retained, spawns, outstanding, len(wantOff), elapsed)
		if err != nil {
			t.Fatalf("ReadFamilyPromptCounts at %d requests: %v", retained, err)
		}
		var countIDs, offIDs []int64
		for _, reach := range counts {
			if reach.ReachedInstanceID == root {
				if reach.Source == "on" {
					countIDs = append(countIDs, reach.RecordID)
				} else if reach.Source == "off" {
					offIDs = append(offIDs, reach.RecordID)
				} else {
					t.Errorf("unexpected prompt source %q", reach.Source)
				}
			}
		}
		slices.Sort(countIDs)
		if !slices.Equal(countIDs, wantIDs) {
			t.Errorf("ReadFamilyPromptCounts at %d requests: IDs = %v; want %v", retained, countIDs, wantIDs)
		}

		slices.Sort(offIDs)
		if !slices.Equal(offIDs, []int64{wantOff[0].RecordID, wantOff[1].RecordID}) {
			t.Errorf("ReadFamilyPromptCounts at %d requests: off IDs = %v; want %+v", retained, offIDs, wantOff)
		}

		readStarted = time.Now()
		full, err := s.ReadFamilyPrompts(root, DefaultLockWait)
		elapsed = time.Since(readStarted)
		t.Logf("FAMILY_PROMPT_TIMING method=ReadFamilyPrompts retained=%d spawns=%d outstanding_on=%d outstanding_off=%d elapsed=%s", retained, spawns, outstanding, len(wantOff), elapsed)
		if err != nil {
			t.Fatalf("ReadFamilyPrompts at %d requests: %v", retained, err)
		}
		if !slices.Equal(full.RelayOffRecords, wantOff) {
			t.Errorf("ReadFamilyPrompts at %d requests: off records = %+v; want %+v", retained, full.RelayOffRecords, wantOff)
		}
		var fullIDs []int64
		for _, request := range full.Requests {
			fullIDs = append(fullIDs, request.RequestID)
		}
		slices.Sort(fullIDs)
		if !slices.Equal(fullIDs, wantIDs) {
			t.Errorf("ReadFamilyPrompts at %d requests: IDs = %v; want %v", retained, fullIDs, wantIDs)
		}
	}
}
