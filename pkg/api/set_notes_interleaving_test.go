package api_test

import (
	"context"
	"database/sql/driver"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/sqliteobserve"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/pkg/api"
)

// b.oxn SR-11.2: both public Clients read before their guarded transaction.
// This shared observer runs the independent Notes Client before BEGIN, when
// the earlier read has released its transaction; it never nests on a lease.
func TestSetNotesGuardedClientWrites(t *testing.T) {
	// Serial: it checks every new trail record around the interleaved Notes call.
	for _, permission := range []bool{false, true} {
		name := "input admission"
		if permission {
			name = "permission decision"
		}
		t.Run(name, func(t *testing.T) {
			e := newKillEnv(t)
			var r killRow
			if permission {
				r = seedRelayRow(t, e, storefix.TestRequestTokenA)
				e.clock.Advance(advRequestCreatedAt(t, e, r).Sub(e.clock.Now()))
			} else {
				r = e.seedRow(t, killRowSpec{State: store.StateWorking})
				seedBusyCovered(t, e, r.ID)
			}
			c, _ := e.client(t)
			writer, logs := e.client(t)
			initial, err := e.st.GetSpawn(r.ID)
			if err != nil {
				t.Fatal(err)
			}
			var read, changed atomic.Bool
			text := notesPrivacyMarker + " guarded " + name
			stop, err := api.ObserveClientSQLiteForTest(c, func(d driver.Driver) driver.Driver {
				return sqliteobserve.Wrap(d, sqliteobserve.Hooks{
					AfterNext: func(_ context.Context, q string, _ error) {
						if strings.Contains(strings.ToLower(q), "from spawns") {
							read.Store(true)
						}
					},
					Before: func(_ context.Context, q string) error {
						if q != "BEGIN IMMEDIATE" || changed.Swap(true) {
							return nil
						}
						if !read.Load() {
							return errors.New("guarded write started without its earlier row read")
						}
						before, err := e.st.GetSpawn(r.ID)
						if err != nil {
							return err
						}
						if _, err := setNotesQuiet(t, writer, e.rec, logs, api.SetNotesParams{InstanceID: r.ID, Notes: &text}); err != nil {
							return err
						}
						after, err := e.st.GetSpawn(r.ID)
						if err != nil {
							return err
						}
						if before.RowVersion != initial.RowVersion || after.RowVersion != before.RowVersion {
							return errors.New("Notes advanced the examined row_version")
						}
						return nil
					},
				})
			})
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := stop(context.Background()); err != nil {
					t.Error(err)
				}
			}()
			if permission {
				res, err := c.Decide(api.DecideParams{InstanceID: r.ID, RequestToken: storefix.TestRequestTokenA, Decision: "allow"})
				if err != nil || res.Delivery != api.DeliveryNotConfirmed {
					t.Fatalf("guarded Decide = %+v, %v", res, err)
				}
				pr, err := e.st.GetPermissionRequest(r.ID, storefix.TestRequestTokenA)
				if err != nil || pr.Decision != "allow" || pr.DecisionReason != "" {
					t.Fatalf("permission verdict was not committed: %v", err)
				}
			} else {
				res, err := c.SendKeys(api.SendKeysParams{InstanceID: r.ID, Text: "guarded input", IfRowVersion: &initial.RowVersion,
					CallerUUID: ptr(busyCaller), DeliveryRequestID: "notes-guard", ConfirmedDelivery: ptr(true)})
				if err != nil || res.Delivery == nil {
					t.Fatalf("guarded SendKeys = %+v, %v", res, err)
				}
				facts := busyFacts(t, e.dbPath, r.ID)
				if len(facts.Messages) != 1 || string(facts.Messages[0].Text) != "guarded input" || facts.Messages[0].Place != "held" || !facts.Messages[0].Reserved {
					t.Fatal("guarded input was not durably admitted once and Held")
				}
				e.assertNoTmuxCall(t)
			}
			if !changed.Load() {
				t.Fatal("Notes change did not interleave with the guarded write")
			}
			assertChangedNotes(t, writer, r.ID, text)
		})
	}
}
