package store

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestBusySendDeliveriesShareTheRowReadTransaction (repair sf2o-2 CR1, CR7):
// a row read's delivery facts are read in the row's own SQLite read
// transaction. A second connection publishes a reuse's new conversation and
// Launch after the row SELECT and before the first delivery query; the facts
// taken are still the row's: its published conversation's Held Message and
// Agent Defaults, not the new conversation's. Both Full Row readers retain
// this binding: ListSpawns for get and RecoveryRowsWithDelivery for status.
// Public api.List does not collect delivery observations.
func TestBusySendDeliveriesShareTheRowReadTransaction(t *testing.T) {
	for _, tc := range []struct {
		name     string
		recovery bool
	}{
		{"get observation", false},
		{"status observation", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, path := openTempStore(t)
			id := busyLaunchInsert(t, s, AgentClaude)
			if _, err := s.AdmitBusySend(BusySendAdmissionRequest{InstanceID: id, Text: []byte("held")}); err != nil {
				t.Fatal(err)
			}
			old := busyLaunchFinish(t, s, id)
			if old.BusySend != BusySendCovered {
				t.Fatalf("fixture row coverage = %s; want covered", old.BusySend)
			}
			other, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			// The second connection's publication: a reuse whose new
			// conversation confirms by default, and that retires the old one's
			// Held Message.
			publish := func() {
				prior, _, err := other.ReadForReuse(id)
				if err != nil {
					t.Fatal(err)
				}
				confirmed := true
				const token = "1122334455667788"
				res, _, v, err := other.ResetForReuse(id, prior.Snapshot, prior.Agent, Spawn{Agent: AgentClaude, CWD: t.TempDir(),
					TmuxSessionName: old.TmuxSessionName, RelayMode: "off", StartedAt: time.Unix(2, 0), LaunchStartedAtMillis: 2000,
					Identity: LaunchIdentity{Token: token}, BusySendDefaults: BusySendDefaultsChoice{Confirmed: &confirmed},
					BusySendExit: busyLaunchExit(t, other, id)})
				if err != nil || res != CondApplied {
					t.Fatalf("reuse = %v, %v", res, err)
				}
				if res, err := other.RecordLaunchIdentity(id, v, token, LaunchIdentity{}); err != nil || res != CondApplied {
					t.Fatalf("publication = %v, %v", res, err)
				}
			}
			var armed, begun, published atomic.Bool
			var selects atomic.Int32
			ObserveDecisionBoundaryForTest(t, s, path, func(_ context.Context, q string) error {
				switch {
				case !armed.Load():
				case q == "BEGIN":
					begun.Store(true)
				case begun.Load() && strings.HasPrefix(q, "SELECT") && selects.Add(1) == 2:
					publish()
					published.Store(true)
				}
				return nil
			}, nil)

			read := func(d *BusySendDeliveries) ([]Spawn, error) {
				if tc.recovery {
					return s.RecoveryRowsWithDelivery([]string{id}, SettleRead{}, d)
				}
				return s.ListSpawns(ListFilters{IDs: []string{id}, Delivery: d})
			}
			d := NewBusySendDeliveries()
			armed.Store(true)
			rows, err := read(d)
			armed.Store(false)
			if err != nil || len(rows) != 1 {
				t.Fatalf("row read = %+v, %v", rows, err)
			}
			if !published.Load() {
				t.Fatal("the second connection did not publish between the row read and the delivery read")
			}
			if rows[0].Snapshot != old.Snapshot {
				t.Fatalf("row read after the publication: %+v; want the row as it was", rows[0].Snapshot)
			}
			o, found, err := d.Lookup(rows[0])
			if !found || err != nil || o == nil {
				t.Fatalf("observation taken with the row = %+v found=%v %v", o, found, err)
			}
			if o.Defaults != (BusySendAgentDefaults{SendMode: BusySendWaitTurn}) || o.HeldCount != 1 || o.HeldBytes != 4 {
				t.Errorf("observation mixed snapshots: %+v; want old unconfirmed defaults and one Held Message (4 bytes)", o)
			}
			// The publication did land: a fresh read sees the new conversation.
			fresh := NewBusySendDeliveries()
			now, err := read(fresh)
			if err != nil || len(now) != 1 || now[0].BusyConversationID == old.BusyConversationID {
				t.Fatalf("fresh read after the publication = %+v, %v", now, err)
			}
			o, found, err = fresh.Lookup(now[0])
			if !found || err != nil || o == nil || o.Defaults != (BusySendAgentDefaults{SendMode: BusySendWaitTurn, Confirmed: true}) || o.HeldCount != 0 || o.HeldBytes != 0 {
				t.Fatalf("fresh observation = %+v found=%v %v; want new confirmed defaults and no Held Message", o, found, err)
			}
			if _, found, err := d.Lookup(now[0]); found || err != nil {
				t.Errorf("old collection matched the new row: found=%v err=%v", found, err)
			}
		})
	}
}
