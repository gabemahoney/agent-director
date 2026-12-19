package codexfix

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

// GoalProgram wraps the shared stand-in with protocol/exit fault injection.
// All records are private fixture data; it creates no provider database.
type GoalProgram struct{ Path, Record string }

// NewGoalProgram reuses stand-in-codex for version, initialization and goal
// replies. The proxy mutates only selected fault responses and records requests.
// Experimental fixture for codex app-server thread/goal/get; only live qualification
// in test/claude-live/codexreadiness proves Codex still behaves this way, not passing fixture tests.
// Goal-protocol tests must reuse this fixture rather than create another peer.
func NewGoalProgram(t testing.TB, mode, status string) GoalProgram {
	t.Helper()
	_, source, _, _ := runtime.Caller(0)
	dir := t.TempDir()
	p := GoalProgram{Path: filepath.Join(dir, "codex"), Record: filepath.Join(dir, "rpc.jsonl")}
	config, err := json.Marshal(map[string]string{"mode": mode, "status": status, "record": p.Record})
	if err != nil {
		t.Fatal(err)
	}
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
	standin := filepath.Join(filepath.Dir(source), "../../../test/driver/stand-in-codex/codex")
	proxy := filepath.Join(filepath.Dir(source), "goal_proxy.py")
	script := "#!/bin/sh\nif [ \"$#\" -eq 1 ] && [ \"$1\" = --version ]; then exec " + quote(standin) + " \"$@\"; fi\nexec /usr/bin/python3 " + quote(proxy) + " " + quote(string(config)) + " " + quote(standin) + " \"$@\"\n"
	// b.xdb: this leaf imports no test-support packages; mirror execfix.WriteFile to prevent ETXTBSY.
	syscall.ForkLock.RLock()
	writeErr := os.WriteFile(p.Path, []byte(script), 0700)
	syscall.ForkLock.RUnlock()
	if writeErr != nil {
		t.Fatal(writeErr)
	}
	return p
}

type GoalRequest struct {
	ID     *int            `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

type GoalObservation struct {
	Kind        string
	PID         int
	Args        []string
	CWD         string
	Environment map[string]string
	Identities  []string
	Request     *GoalRequest
}

func (p GoalProgram) Observations(t testing.TB) []GoalObservation {
	t.Helper()
	data, err := os.ReadFile(p.Record)
	if err != nil {
		t.Fatal(err)
	}
	var out []GoalObservation
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var observed GoalObservation
		if err := json.Unmarshal([]byte(line), &observed); err != nil {
			t.Fatal(err)
		}
		out = append(out, observed)
	}
	return out
}
