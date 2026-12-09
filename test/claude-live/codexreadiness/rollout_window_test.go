package codexreadiness

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/test/claude-live/runner"
)

// b.e37, t2.hm7.64.6c: Go's UTC fallback must not hide Rust's local-date rollouts.
func TestCodexReadinessRolloutWindowWithoutLocalZone(t *testing.T) {
	// Serial: changes the process-wide local zone; collectorFixture sets HOME.
	old := time.Local
	time.Local = time.UTC
	t.Cleanup(func() { time.Local = old })
	for _, tc := range []struct {
		name  string
		at    time.Time
		date  string
		dates []string
	}{
		{"west-previous-date", time.Date(2026, 12, 7, 5, 23, 0, 0, time.UTC), "2026/12/06", []string{"2026/12/06", "2026/12/07"}},
		{"east-next-date", time.Date(2026, 12, 7, 11, 0, 0, 0, time.UTC), "2026/12/08", []string{"2026/12/06", "2026/12/07", "2026/12/08"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, c, _, _ := collectorFixture(t)
			// Give the baseline an existing home, without pre-creating the rollout.
			putTestFile(t, filepath.Join(c.CodexHome, "sessions/1999/01/01/old"), nil)
			at := tc.at.Add(-time.Second)
			r.Now = func() time.Time { return at }
			o := &rolloutObserver{baseline: RolloutBaseline{Home: c.CodexHome, CWD: c.CWD, Owner: uint32(os.Geteuid())}}
			o.baseline.Snapshot, o.files = observeRollouts(context.Background(), o, true, r.Now)
			at = tc.at
			o.start = runner.Command{Started: at, Ended: at}
			const session = "30000000-0000-4000-8000-000000000099"
			header, err := json.Marshal(map[string]any{"type": "session_meta", "timestamp": at, "payload": map[string]any{"id": session, "cwd": c.CWD, "cli_version": "0.166.0"}})
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join("sessions", tc.date, "new.jsonl")
			putTestFile(t, filepath.Join(c.CodexHome, path), append(header, '\n'))
			snapshot, _ := observeRollouts(context.Background(), o, false, r.Now)
			for n, snap := range []RolloutSnapshot{o.baseline.Snapshot, snapshot} {
				if !snap.Complete || len(snap.Problems) != 0 {
					t.Fatalf("snapshot %d incomplete: %+v", n, snap)
				}
				if !reflect.DeepEqual(snap.Dates, tc.dates) {
					t.Errorf("snapshot %d dates = %v, want %v", n, snap.Dates, tc.dates)
				}
				if !reflect.DeepEqual(snap.LocalOffsets, []int{-43200, 50400}) {
					t.Errorf("snapshot %d offsets = %v, want [-43200 50400]", n, snap.LocalOffsets)
				}
			}
			if len(snapshot.Candidates) != 1 || snapshot.Candidates[0].Path != path || snapshot.Candidates[0].Session != session {
				t.Errorf("local-date rollout missing or misattributed: %+v, want %s (%s)", snapshot.Candidates, path, session)
			}
		})
	}
}

// b.e37, t2.hm7.64.6c: self-consistent narrow inventories cannot prove absence.
func TestCodexReadinessRolloutWindowCredit(t *testing.T) {
	for _, target := range []string{"baseline", "observation"} {
		for _, tc := range []struct {
			name    string
			offsets []int
		}{
			{"utc-only", []int{0}},
			{"west-short-by-one-second", []int{-43199, 50400}},
			{"east-short-by-one-second", []int{-43200, 50399}},
			{"gapped-wide-window", []int{-172800, 172800}},
		} {
			t.Run(target+"/"+tc.name, func(t *testing.T) {
				f := specimenFor(t, "lifecycle-fresh")
				f.modeledObservations(t)
				c := &f.b.Cases[0]
				project := func(offsets []int, mismatch bool) {
					f.alterObservation(t, &c.After, func(o map[string]any) {
						baseline := o["baseline"].(map[string]any)["snapshot"].(map[string]any)
						observation := o["snapshot"].(map[string]any)
						for _, item := range []struct {
							name string
							snap map[string]any
						}{{"baseline", baseline}, {"observation", observation}} {
							window := []int{-43200, 50400}
							if item.name == target {
								window = offsets
							}
							var times struct {
								From  time.Time `json:"from"`
								Until time.Time `json:"until"`
							}
							raw, err := json.Marshal(item.snap)
							if err != nil {
								t.Fatal(err)
							}
							if err := json.Unmarshal(raw, &times); err != nil {
								t.Fatal(err)
							}
							item.snap["local_offsets"] = window
							dates := rolloutDates(times.From, times.Until, window)
							if mismatch && item.name == target {
								// Retain mandatory dates and roots, isolating equality
								// from the separate missing-coverage requirement.
								dates = append(dates, "2099/01/01")
							}
							item.snap["dates"] = dates
							// Reuse the specimen's directory metadata for added leaves,
							// including when its old revision modeled only UTC dates.
							prior := item.snap["roots"].([]any)
							file := prior[0].(map[string]any)["file"]
							var roots []any
							for _, root := range prior {
								switch root.(map[string]any)["path"] {
								case ".", "sessions", "archived_sessions":
									roots = append(roots, root)
								}
							}
							for _, date := range dates {
								roots = append(roots, map[string]any{"path": "sessions/" + date, "file": file})
							}
							item.snap["roots"] = roots
						}
					})
				}
				check := func() error {
					l := f.loaded(t)
					return checkRolloutObservation(l, *c, c.After, true)
				}
				project([]int{-43200, 50400}, false)
				if err := check(); err != nil {
					t.Fatalf("full window not credited: %v", err)
				}
				project(tc.offsets, false)
				if err := check(); !errors.Is(err, ErrMissing) {
					t.Errorf("incomplete %s window %v: got %v, want ErrMissing", target, tc.offsets, err)
				}
				project([]int{-43200, 50400}, true)
				if err := check(); err == nil || err.Error() != "invalid rollout inventory projection" {
					t.Errorf("mismatched %s dates: got %v, want invalid rollout inventory projection", target, err)
				}
			})
		}
	}
}
