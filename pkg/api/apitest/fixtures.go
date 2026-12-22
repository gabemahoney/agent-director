package apitest

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/gabemahoney/agent-director/internal/spawn"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
)

// SeedListFixture inserts 6 spawn rows with mixed states/labels/parents/cwds
// into a fresh temp store and returns the open store and its DB path.
// The store is registered for cleanup via t.Cleanup. An optional writerPID keeps
// the reporting fixtures alive across external CLI and client reads.
//
// Layout (each row's instance id reads as a quick identity):
//
//	row-a-wait-foo:        waiting, labels project=foo+env=dev, cwd /tmp,  no parent
//	row-b-wait-foo-other:  waiting, label  project=foo,         cwd /tmp,  parent=row-a-wait-foo
//	row-c-work-bar:        working, label  project=bar,         cwd /tmp,  no parent
//	row-d-ended-foo:       ended,   label  project=foo,         cwd /opt,  no parent
//	row-e-ask:             ask_user, no labels,                 cwd /tmp,  no parent
//	row-f-wait-no-label:   waiting, no labels,                  cwd /opt,  no parent
func SeedListFixture(t *testing.T, writerPID ...int) (*store.Store, string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.OpenOrInit(dbPath)
	if err != nil {
		t.Fatalf("SeedListFixture: store.OpenOrInit: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	storefix.RegisterStorePath(t, s, dbPath)

	insert := func(id, parent, state, cwd string, labels map[string]string) {
		t.Helper()
		row := store.Spawn{
			InstanceID:      id,
			Agent:           store.AgentClaude,
			ParentID:        parent,
			CWD:             cwd,
			TmuxSessionName: "cd-" + id,
			RelayMode:       "off",
			Labels:          labels,
		}
		if err := s.InsertPending(row); err != nil {
			t.Fatalf("SeedListFixture: InsertPending %s: %v", id, err)
		}
		seedAgentState(t, s, id, state, "SeedListFixture")
		if len(writerPID) > 0 {
			if _, err := BindReadSurfaceProcess(dbPath, id, writerPID[0]); err != nil {
				t.Fatal(err)
			}
		}
	}

	insert("row-a-wait-foo", "", store.StateWaiting, "/tmp",
		map[string]string{"project": "foo", "env": "dev"})
	insert("row-b-wait-foo-other", "row-a-wait-foo", store.StateWaiting, "/tmp",
		map[string]string{"project": "foo"})
	insert("row-c-work-bar", "", store.StateWorking, "/tmp",
		map[string]string{"project": "bar"})
	insert("row-d-ended-foo", "", store.StateEnded, "/opt",
		map[string]string{"project": "foo"})
	insert("row-e-ask", "", store.StateAskUser, "/tmp", nil)
	insert("row-f-wait-no-label", "", store.StateWaiting, "/opt", nil)
	return s, dbPath
}

// SeedDeleteFixture seeds a store with a live row and an ended row.
// Returns the open store and its DB path.
// The store is registered for cleanup via t.Cleanup.
func SeedDeleteFixture(t *testing.T) (*store.Store, string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.OpenOrInit(dbPath)
	if err != nil {
		t.Fatalf("SeedDeleteFixture: store.OpenOrInit: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	storefix.RegisterStorePath(t, s, dbPath)

	for _, sp := range []struct {
		id, state string
	}{
		{"row-live", store.StateWaiting},
		{"row-ended", store.StateEnded},
	} {
		row := store.Spawn{
			InstanceID:      sp.id,
			Agent:           store.AgentClaude,
			CWD:             "/tmp",
			TmuxSessionName: "cd-" + sp.id,
			RelayMode:       "off",
		}
		if err := s.InsertPending(row); err != nil {
			t.Fatalf("SeedDeleteFixture: InsertPending %s: %v", sp.id, err)
		}
		seedAgentState(t, s, sp.id, sp.state, "SeedDeleteFixture")
	}
	return s, dbPath
}

// SeedDecideFixture opens a store and inserts a Spawn row with a configurable
// relay_mode in state check_permission. Returns the open store and its DB path.
// The store is registered for cleanup via t.Cleanup.
func SeedDecideFixture(t *testing.T, relayMode string) (*store.Store, string) {
	t.Helper()
	return SeedDecideFixtureAgent(t, relayMode, store.AgentClaude)
}

// SeedDecideFixtureAgent is SeedDecideFixture for a row of agent
// (Claude/Codex, or synthetic Cursor), with optional seeded requests.
func SeedDecideFixtureAgent(t *testing.T, relayMode, agent string, requests ...store.RelayRequest) (*store.Store, string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.OpenOrInit(dbPath)
	if err != nil {
		t.Fatalf("SeedDecideFixture: store.OpenOrInit: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	storefix.RegisterStorePath(t, s, dbPath)

	identity := store.LaunchIdentity{}
	if agent == store.AgentCursor {
		identity.Token = "1111111111111111"
	}
	if err := s.InsertPending(store.Spawn{
		Identity:        identity,
		InstanceID:      "id-d-1",
		Agent:           agent,
		CWD:             "/tmp",
		TmuxSessionName: "cd-d-1",
		RelayMode:       relayMode,
	}); err != nil {
		t.Fatalf("SeedDecideFixture: InsertPending: %v", err)
	}
	if agent == store.AgentCursor {
		if err := storefix.WithSeedPane(dbPath, "id-d-1", func(gate store.HookGate) error {
			const session = "synthetic-decide-session"
			ok, err := s.SetCursorRuntimeSession(*gate.Cursor, session)
			if err != nil || !ok {
				return fmt.Errorf("seed Cursor session binding: applied=%v: %w", ok, err)
			}
			gate.Cursor.SessionID, gate.SessionID = session, session
			return storefix.SeedAgentWrites(s, gate, "id-d-1", session, store.StatePending)
		}); err != nil {
			t.Fatal(err)
		}
	}
	// Transition into check_permission so it looks realistic.
	seedAgentState(t, s, "id-d-1", store.StateCheckPermission, "SeedDecideFixture")
	for _, request := range requests {
		storefix.SeedRelayRequest(t, s, "id-d-1", request)
	}
	return s, dbPath
}

// SeedPermissionRow inserts an open permission request for id into s using
// TestRequestTokenA as the canonical single-row test token, through the gated
// INSERT played by the row's own agent (SR-22.9; the row's pane and process
// identity are left as they were). s must come from an apitest fixture or
// storefix.OpenTempStore (or be registered with storefix.RegisterStorePath).
func SeedPermissionRow(t *testing.T, s *store.Store, id string) {
	t.Helper()
	seedOpenRequest(t, s, id, storefix.TestRequestTokenA, "Bash", `{"cmd":"echo"}`, "SeedPermissionRow")
}

// SeedExpireFixture builds a 5-row DB with mixed states and ages for use
// with the expire verb. Returns the open store and its DB path.
//
// The store is registered for cleanup via t.Cleanup. The caller may open
// a separate raw sql.DB against dbPath to backdate rows (as expire_test.go
// does); the returned *store.Store remains the primary handle.
func SeedExpireFixture(t *testing.T) (*store.Store, string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.OpenOrInit(dbPath)
	if err != nil {
		t.Fatalf("SeedExpireFixture: store.OpenOrInit: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	storefix.RegisterStorePath(t, s, dbPath)

	insert := func(id, state, cwd string) {
		t.Helper()
		row := store.Spawn{
			InstanceID:      id,
			Agent:           store.AgentClaude,
			CWD:             cwd,
			TmuxSessionName: "cd-" + id,
			RelayMode:       "off",
		}
		if err := s.InsertPending(row); err != nil {
			t.Fatalf("SeedExpireFixture: InsertPending %s: %v", id, err)
		}
		seedAgentState(t, s, id, state, "SeedExpireFixture")
	}

	insert("row-ended-old", store.StateEnded, "/tmp")
	insert("row-ended-fresh", store.StateEnded, "/tmp")
	insert("row-missing-old", store.StateMissing, "/tmp")
	insert("row-waiting-live", store.StateWaiting, "/tmp")
	insert("row-ended-null-at", store.StateEnded, "/tmp")

	// Backdate two terminal rows so they predate "now - 1h"; the
	// 3rd terminal row's ended_at stays at insert time (~now), the
	// live row has no ended_at, and the 5th has its ended_at NULLed
	// out to exercise the "ended_at IS NOT NULL" predicate.
	raw, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatalf("SeedExpireFixture: raw open: %v", err)
	}
	t.Cleanup(func() { _ = raw.Close() })

	backdate := time.Now().UTC().Add(-2 * time.Hour).Format("2006-01-02 15:04:05")
	if _, err := raw.Exec(
		`UPDATE spawns SET ended_at = ? WHERE instance_id = ?`,
		backdate, "row-ended-old"); err != nil {
		t.Fatalf("SeedExpireFixture: backdate old: %v", err)
	}
	if _, err := raw.Exec(
		`UPDATE spawns SET ended_at = ? WHERE instance_id = ?`,
		backdate, "row-missing-old"); err != nil {
		t.Fatalf("SeedExpireFixture: backdate missing: %v", err)
	}
	if _, err := raw.Exec(
		`UPDATE spawns SET ended_at = NULL WHERE instance_id = ?`,
		"row-ended-null-at"); err != nil {
		t.Fatalf("SeedExpireFixture: null-at: %v", err)
	}

	return s, dbPath
}

// SeedJsonl writes a minimal placeholder JSONL file at the path
// spawn.JsonlPath(cwd, sessionID) resolves to (under $HOME/.claude). Returns
// the resolved path. Delegates to SeedJsonlUnder with the default config dir.
func SeedJsonl(t *testing.T, cwd, sessionID string) string {
	t.Helper()
	p, err := spawn.JsonlPath(cwd, sessionID)
	if err != nil {
		t.Fatalf("SeedJsonl: JsonlPath: %v", err)
	}
	return seedJsonlAt(t, p)
}

// SeedJsonlUnder writes a minimal placeholder JSONL file at the path
// spawn.JsonlPathIn(configDir, cwd, sessionID) resolves to — i.e. under a
// custom CLAUDE_CONFIG_DIR rather than $HOME/.claude. Used by the b.1ba
// CONFIG_DIR fallback tests. Returns the resolved path (callers may ignore it,
// matching the Seed* contract).
func SeedJsonlUnder(t *testing.T, configDir, cwd, sessionID string) string {
	t.Helper()
	p, err := spawn.JsonlPathIn(configDir, cwd, sessionID)
	if err != nil {
		t.Fatalf("SeedJsonlUnder: JsonlPathIn: %v", err)
	}
	return seedJsonlAt(t, p)
}

// seedJsonlAt creates the parent dir and writes the placeholder transcript at
// an already-resolved path. Shared by SeedJsonl and SeedJsonlUnder.
func seedJsonlAt(t *testing.T, p string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatalf("seedJsonlAt: mkdir jsonl parent: %v", err)
	}
	if err := os.WriteFile(p, []byte("{}\n"), 0o600); err != nil {
		t.Fatalf("seedJsonlAt: write jsonl: %v", err)
	}
	return p
}

// ResumeSelectors lists, in order, every session a launch command line asks
// Claude to resume, in each form AD's Claude grammar (spawn.ReadClaudeArgs)
// reads: --resume X, --resume=X, -r X, -rX and -r=X. As in that grammar, a
// detached selector takes the next token only when it is not option-shaped
// (otherwise it is the picker, ""), and -r=X keeps its leading "=". Tests
// compare the whole list with the one expected id, so a suffixed id or a
// second selector in any form fails, where finding the first --resume would
// pass. Use it for every resume selector check rather than an argv index.
func ResumeSelectors(argv []string) []string {
	var out []string
	for i := 0; i < len(argv); i++ {
		a := argv[i]
		if value, ok := strings.CutPrefix(a, "--resume="); ok {
			out = append(out, value)
		} else if a == "--resume" || a == "-r" {
			value := ""
			if i+1 < len(argv) && !isOptionToken(argv[i+1]) {
				i++
				value = argv[i]
			}
			out = append(out, value)
		} else if value, ok := strings.CutPrefix(a, "-r"); ok {
			out = append(out, value)
		}
	}
	return out
}

// isOptionToken mirrors the grammar's option shape: a dash and at least one
// more character.
func isOptionToken(s string) bool { return len(s) > 1 && s[0] == '-' }

// SeedStore creates a valid initialised store at path and immediately closes
// it, leaving a well-formed SQLite file on disk.
func SeedStore(t *testing.T, path string) {
	t.Helper()
	s, err := store.OpenOrInit(path)
	if err != nil {
		t.Fatalf("SeedStore OpenOrInit(%q): %v", path, err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("SeedStore Close: %v", err)
	}
}

// OpenStoreWithRow inserts a single Spawn row at the requested state and
// relay_mode into a fresh temp store and returns the open store and its DB path.
// The store is registered for cleanup via t.Cleanup.
func OpenStoreWithRow(t *testing.T, id, sessionName, state, relayMode string) (*store.Store, string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.OpenOrInit(dbPath)
	if err != nil {
		t.Fatalf("OpenStoreWithRow: store.OpenOrInit: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	storefix.RegisterStorePath(t, s, dbPath)

	if err := s.InsertPending(store.Spawn{
		InstanceID:      id,
		Agent:           store.AgentClaude,
		CWD:             "/tmp",
		TmuxSessionName: sessionName,
		RelayMode:       relayMode,
	}); err != nil {
		t.Fatalf("OpenStoreWithRow: InsertPending: %v", err)
	}
	seedAgentState(t, s, id, state, "OpenStoreWithRow")
	return s, dbPath
}
