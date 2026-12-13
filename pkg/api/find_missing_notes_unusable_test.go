package api_test

// find_missing_notes_unusable_test.go: find-missing's note for a row whose recorded tmux session name cannot be
// used (SR-3.2, SR-11.3, SR-11.4; AC-LKP-10, AC-LKP-15) on a real store: entry, overwrite and same note, with no
// tmux call. Each fixture's note with either evidence is the call table's (lookup_calltable_unusable_test.go); the
// same-life guard and store errors are the shared write tests' (find_missing_notes_test.go).

import (
	"context"
	"database/sql/driver"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/procfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/sqliteobserve"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// fmuNamed records name as the row's tmux session name.
func fmuNamed(name string) fmRowOpt {
	return func(r *store.LiveSpawnIdentity) { r.TmuxSessionName = name }
}

// fmuReps is the first unusable-name fixture of each kind, in SR-3.2's order.
func fmuReps() []unusableNameFixture {
	var out []unusableNameFixture
	for _, tok := range unusableNameTokens() {
		for _, f := range unusableNameFixtures() {
			if f.kind == tok.kind {
				out = append(out, f)
				break
			}
		}
	}
	return out
}

// TestFindMissingUnusableNameNoteRealStore: on a real store, entry writes the note and its first unverified time
// with one tick; an overwrite keeps that time; the same note leaves the row untouched. Only the
// independent recorded/default session-report lookups run for unusable rows (b.9ps).
func TestFindMissingUnusableNameNoteRealStore(t *testing.T) {
	// Serial: isolateFindMissingTrail bounds the shared trail to this test.
	isolateFindMissingTrail(t)
	const since = "2026-09-01 10:00:00"
	for _, f := range fmuReps() {
		cases := []struct {
			name  string
			opts  []apitest.SpawnOption
			delta int64
			tick  string
		}{
			{"entry from no note", nil, 1, f.note},
			{"overwrite of probe_eacces", []apitest.SpawnOption{apitest.WithLivenessNote("probe_eacces"),
				apitest.WithLivenessUnverifiedSince(since)}, 1, ""},
			{"same note", []apitest.SpawnOption{apitest.WithLivenessNote(f.note), apitest.WithLivenessUnverifiedSince(since)}, 0, ""},
		}
		for _, tc := range cases {
			for _, canonical := range []bool{false, true} {
				entry := map[bool]string{false: "FindMissing", true: "Sweep"}[canonical]
				t.Run(f.label+"/"+tc.name+"/"+entry, func(t *testing.T) {
					isolateFindMissingTrail(t)
					s, dbPath := seedPaneRow(t, append([]apitest.SpawnOption{apitest.WithTmuxSessionName(f.raw)}, tc.opts...)...)
					// b.bom: observe the r26 note write's deadline without waiting
					// for the production one-second execution budget to expire.
					var mu sync.Mutex
					var deadlines []time.Time
					stop, err := store.ObserveSQLiteForTest(s, func(d driver.Driver) driver.Driver {
						return sqliteobserve.Wrap(d, sqliteobserve.Hooks{Before: func(ctx context.Context, q string) error {
							if strings.HasPrefix(strings.TrimSpace(q), "UPDATE spawns") && strings.Contains(q, "SET liveness_note") {
								deadline, _ := ctx.Deadline()
								mu.Lock()
								deadlines = append(deadlines, deadline)
								mu.Unlock()
							}
							return nil
						}})
					})
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() {
						ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
						defer cancel()
						if err := stop(ctx); err != nil {
							t.Error(err)
						}
					})
					was := readRow(t, dbPath)
					rec := tmuxfix.NewRecorder()
					before := trailLen(t)

					started := time.Now()
					res := mustSweep(t, s, paneChecker(procfix.Unreadable()), fmSweep{canonical: canonical, tmux: rec})
					finished := time.Now()
					mu.Lock()
					observed := append([]time.Time(nil), deadlines...)
					mu.Unlock()
					if len(observed) != int(tc.delta) {
						t.Errorf("note UPDATE deadlines = %v; want %d", observed, tc.delta)
					}
					for _, d := range observed {
						if d.Before(started.Add(fmStoreWorkBudget)) || d.After(finished.Add(fmStoreWorkBudget)) {
							t.Errorf("note UPDATE deadline = %v; want sweep start/end + %v (%v to %v)", d, fmStoreWorkBudget, started.Add(fmStoreWorkBudget), finished.Add(fmStoreWorkBudget))
						}
					}
					assertLists(t, res, nil, []string{"r"})
					now := readRow(t, dbPath)
					if now.LivenessNote != f.note || now.RowVersion.(int64)-was.RowVersion.(int64) != tc.delta {
						t.Errorf("note %v, row_version %v -> %v; want %s, +%d", now.LivenessNote, was.RowVersion, now.RowVersion, f.note, tc.delta)
					}
					switch {
					case tc.delta == 0 && !reflect.DeepEqual(now, was):
						t.Errorf("row changed: %+v -> %+v; want untouched", was, now)
					case tc.opts == nil && now.LivenessUnverifiedSince == nil:
						t.Errorf("liveness_unverified_since = NULL; want set on entry")
					case tc.opts != nil && now.LivenessUnverifiedSince != since:
						t.Errorf("liveness_unverified_since = %v; want the first stored %s", now.LivenessUnverifiedSince, since)
					}
					assertNoteTick(t, before, "r", tc.tick)
					assertReportLookupsOnly(t, rec, apitest.TestSocket)
				})
			}
		}
	}
}
