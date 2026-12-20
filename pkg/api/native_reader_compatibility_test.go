package api_test

import (
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/internal/testsupport/codexfix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// b.xdb/R2-1: decode the actual public launch's persisted JSON using frozen
// base types, then send ordinary input after the candidate reports waiting.
// Only native terminal/proof I/O uses the existing deliveryBackend fixture.
func assertNativeBaseReaderAndInput(t *testing.T, e *killEnv, id, token string) {
	t.Helper()
	data, err := apitest.ReadInputLaunchRecord(e.dbPath, e.storeID, token)
	if err != nil {
		t.Fatal(err)
	}
	base, err := codexfix.DecodeBaseLaunch(data)
	if err != nil {
		t.Fatalf("new native launch rejected by fe283988 strict decoder: %v", err)
	}
	if base.Capability.Version != "0.159.2" || base.EvidenceDir == "" || !base.Capability.KeymapPinned {
		t.Fatal("base reader lost native authority or log path")
	}
	row, err := e.st.GetSpawn(id)
	if err != nil || row.State != "waiting" {
		t.Fatal("candidate has not marked this native launch waiting")
	}
	e.syncServers()
	input := newNativeSubmissionEnvOn(t, e)
	const text = "ordinary input after compatible readiness"
	result, err := input.send(api.SendKeysParams{InstanceID: id, Text: text})
	if err != nil || result.Outcome != "submitted" {
		t.Fatalf("compatible ordinary input=%+v, %v", result, err)
	}
	var written strings.Builder
	for _, call := range e.rec.SocketCallsOf(tmux.CallSendText) {
		written.WriteString(call.Text)
	}
	if written.String() != text || len(e.rec.SocketCallsOf(tmux.CallSendEnter))+len(e.rec.SocketCallsOf(tmux.CallSendKey)) != 1 {
		t.Fatal("ordinary input was not delivered once after readiness")
	}
	if len(e.rec.SocketCallsOf(tmux.CallCapture)) != 0 {
		t.Fatal("ordinary input required a pane read")
	}
}
