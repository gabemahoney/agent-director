package api_test

import (
	"testing"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/procfix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
)

// b.rho/TR3, E44: "read the row and decide again" through public get,
// then deliberately authorize the action against that newly observed row.
func TestAdviceFollow_E44_RowChangedReadAndDecideAgain(t *testing.T) {
	t.Parallel()
	for _, verb := range []string{"send-keys", "kill"} {
		t.Run(verb, func(t *testing.T) {
			e := newKillEnv(t)
			e.rowAgent = store.AgentDroid
			r := e.seedRow(t, killRowSpec{})
			read := func() api.SpawnRow {
				t.Helper()
				row, err := api.Get(e.reads(), api.RelayView{Procs: e.pc, Now: e.clock.Now}, r.ID)
				if err != nil {
					t.Fatalf("public get: %v", err)
				}
				return row
			}
			act := func(version int64) error {
				if verb == "send-keys" {
					_, err := e.sendKeys(api.SendKeysParams{InstanceID: r.ID, Key: "Escape", IfRowVersion: &version})
					return err
				}
				res, err := e.killParams(api.KillParams{InstanceID: r.ID, IfRowVersion: &version})
				if res.KillSent != (err == nil) {
					t.Errorf("kill_sent = %v, err=%v; want a kill only on success", res.KillSent, err)
				}
				return err
			}
			observed := read()
			current := e.softRowHook(t, r.ID)
			before := e.columns(t, r.ID)
			refuse := func() {
				t.Helper()
				err := act(observed.RowVersion)
				adviceAssertAdvice(t, err, api.ErrRowChanged, "read the row and decide again")
				assertRowChanged(t, err, current)
				e.assertNoCalls(t, tmux.CallSendKey, tmux.CallSendText, tmux.CallSendEnter, tmux.CallKillPane, tmux.CallKillSession)
				e.assertRowUnchanged(t, r.ID, before)
			}
			refuse()
			fresh := read()
			if fresh.RowVersion != current.RowVersion || fresh.State != observed.State {
				t.Fatalf("public get version=%d state=%s; want version=%d and unchanged state=%s", fresh.RowVersion, fresh.State, current.RowVersion, observed.State)
			}
			refuse() // Reading again does not grant authority to the old guard.
			e.setAfterCall(tmux.CallKillPane, procfix.Gone(), r.AgentPID)
			if err := act(fresh.RowVersion); err != nil {
				t.Fatalf("new guarded decision after public get: %v", err)
			}
			if verb == "send-keys" {
				if got := len(e.rec.SocketCallsOf(tmux.CallSendKey)); got != 1 {
					t.Errorf("key sends = %d; want one", got)
				}
			} else if seqHas(e, r.Socket, r.Session.ID) {
				t.Error("successful fresh kill left the agent session running")
			}
			e.assertRowUnchanged(t, r.ID, before)
		})
	}
}
