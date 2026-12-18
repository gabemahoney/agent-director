package api_test

import (
	"context"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// b.uc7/C: the accepted Message is durable BEFORE one immediate hint; no
// first turn, scheduler registration or later event is needed to create it.
func TestClaudeStaticWakeSend(t *testing.T) {
	// Serial: it changes the process-wide admission touch observer.
	e := newKillEnv(t)
	r := e.seedRow(t, killRowSpec{SessionID: "9f05bc61-57de-432f-b50b-0b74e05e4f94", Opts: []apitest.SpawnOption{apitest.WithTurnStarts(0)}})
	seedBusyCovered(t, e, r.ID)
	wake, touched := busyWake(t, e, r.ID)
	c, _ := e.client(t)
	// b.syg: the notification holds the intercepted Store's writer lock.
	// Inspect durable admission through an independent reader on the same DB.
	reader, err := store.Open(e.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reader.Close() })
	calls := 0
	var realTouch func(string) error
	realTouch = api.SetBusySendTouchForTest(func(path string) error {
		calls++
		if path != wake {
			t.Errorf("send touched %q; want %q", path, wake)
		}
		if o, err := reader.ReadBusySendObservation(r.ID, time.Second); err != nil || o == nil || o.HeldCount != 1 {
			t.Errorf("touch before durable admission: %+v, %v", o, err)
		}
		return realTouch(path)
	})
	defer api.SetBusySendTouchForTest(realTouch)
	busyAdmit(t, c, api.SendKeysParams{InstanceID: r.ID, Text: "wake my first turn"})
	if calls != 1 || !touched() {
		t.Errorf("admission touches = %d, changed=%v; want exactly one", calls, touched())
	}
	if facts, err := e.st.ReadBusySendRouteFacts(context.Background(), r.ID, store.HookGate{}); err != nil || facts.TurnStarts != 0 {
		t.Errorf("first-turn setup = %+v, %v", facts, err)
	}
}
