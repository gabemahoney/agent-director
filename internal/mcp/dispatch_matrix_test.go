package mcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/internal/mcp"
	"github.com/gabemahoney/agent-director/internal/spawn"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	api "github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
	"github.com/gabemahoney/agent-director/pkg/api/manifest"
)

// matrixID is the sentinel instance_id used across every verb
// case. Tests seed a row at this id and pass the same id in the JSON
// args. If a future refactor drops a `json:"..."` tag on the
// dispatcher's params struct, the id field decodes to empty (Go's
// case-insensitive matcher does not bridge snake_case ↔ CamelCase) and
// the verb's store lookup returns ErrSpawnNotFound — the regression
// signal this matrix is designed to catch.
const matrixID = "DISPATCH-MATRIX-TEST-ID"

// matrixCase is one verb's recipe: the JSON args sent through the
// dispatcher and an optional store seed. setup may be nil for verbs
// that don't lookup by id (help, list, find-missing, expire,
// make-template).
type matrixCase struct {
	args  string
	setup func(t *testing.T, s *store.Store)
}

// matrixCases returns one entry per MCP-exposed verb. The test walks
// manifest.Verbs and looks up each verb's entry here. A new verb added
// to the manifest without a corresponding entry fails the walk — that
// is the auto-coverage drift gate from AC #2.
func matrixCases() map[string]matrixCase {
	seedEnded := func(relayMode string) func(t *testing.T, s *store.Store) {
		return func(t *testing.T, s *store.Store) {
			seedMatrixSpawn(t, s, matrixID, store.StateEnded, relayMode)
		}
	}
	return map[string]matrixCase{
		"help":    {args: `{}`},
		"version": {args: `{}`},

		// spawn: a non-existent cwd makes Validate return ErrCwdNotFound
		// before tmux is touched, so the test has no real-tmux side
		// effect. The round-trip signal here is the cwd field — a
		// dropped json tag would leave CWD empty and surface
		// ErrCwdMissing instead. (The agent field's round trip is
		// TestMCPSpawnAgentReachesRow's.)
		"spawn": {args: `{"cwd":"/this/path/does/not/exist","agent":"claude","instance_id":"` + matrixID + `"}`},

		"status":   {args: `{"instance_id":"` + matrixID + `"}`, setup: seedEnded("off")},
		"get-many": {args: `{"instance_ids":["` + matrixID + `"]}`, setup: seedEnded("off")},
		"get":      {args: `{"instance_id":"` + matrixID + `"}`, setup: seedEnded("off")},

		// list-subagents: a dropped instance_id tag lists the empty id and
		// answers ErrSpawnNotFound for the seeded row.
		"list-subagents": {args: `{"instance_id":"` + matrixID + `"}`, setup: seedEnded("off")},

		"send-keys": {args: `{"instance_id":"` + matrixID + `","text":"hi"}`, setup: seedEnded("off")},

		// force-delivery refuses the seeded row's force and succeeds; the
		// lookups' ids must decode, or the verb refuses an empty one with
		// ErrInvalidFlags, which the decode check below fails on.
		"force-delivery": {args: `{"instance_id":"` + matrixID + `"}`, setup: seedEnded("off")},
		"get-force":      {args: `{"force_id":"aaaaaaaa-aaaa-4aaa-aaaa-aaaaaaaaaaaa"}`},
		"get-delivery":   {args: `{"caller_uuid":"aaaaaaaa-aaaa-4aaa-aaaa-aaaaaaaaaaaa","delivery_request_id":"matrix-request"}`},
		"read-pane":      {args: `{"instance_id":"` + matrixID + `","n_lines":1,"ansi":false}`, setup: seedEnded("off")},
		"kill":           {args: `{"instance_id":"` + matrixID + `"}`, setup: seedEnded("off")},
		"pause":          {args: `{"instance_id":"` + matrixID + `"}`, setup: seedEnded("off")},
		"resume":         {args: `{"instance_id":"` + matrixID + `","delivery":"busy_send"}`, setup: seedEnded("off")},

		// decide: relay_mode must be "on" so the row passes the
		// ErrRelayModeOff check after the id lookup succeeds.
		"decide": {args: `{"instance_id":"` + matrixID + `","decision":"allow","reason":"ok"}`, setup: seedEnded("on")},

		// get-permission: token-only lookup. A random UUIDv4 against an
		// empty store returns ErrPermissionRequestNotFound — that's the
		// dispatch-decode regression signal (a dropped json:"request_token"
		// tag would surface as the same not-found error after a missing-
		// token rejection at the CLI, but at the dispatch layer the empty
		// string is passed through to the store, which still returns
		// not-found and proves the JSON shape decoded cleanly).
		"get-permission": {args: `{"request_token":"aaaaaaaa-aaaa-4aaa-aaaa-aaaaaaaaaaaa"}`},

		// record-pane-answer: token-only lookup, as get-permission; its as and
		// hash must decode too, or the verb refuses with ErrInvalidFlags first.
		"record-pane-answer": {args: `{"request_token":"aaaaaaaa-aaaa-4aaa-aaaa-aaaaaaaaaaaa","as":"unknown","expect_pane_sha256":"` +
			strings.Repeat("0", 64) + `","n_lines":3}`},

		"set-notes": {args: `{"instance_id":"` + matrixID + `","notes":"matrix Notes"}`, setup: seedEnded("off")},

		"list":         {args: `{"limit":10}`},
		"sweep":        {args: `{}`},
		"find-missing": {args: `{}`},
		"expire":       {args: `{"older_than":"7d"}`},

		// make-template needs an isolated HOME so we don't litter the
		// developer's ~/.config/agent-director/templates/ on test runs. The
		// per-subtest t.Setenv handles that. Its agent_args need an agent,
		// so a dropped json tag on agent surfaces as ErrTemplateAgentMissing.
		"make-template": {args: `{"name":"dispatch-matrix-test","agent":"claude","delivery":"busy_send","agent_args":["--model","opus"]}`},

		// The matrix walk below skips verbs rejected by mcp.ExposedVerb,
		// so they need no dispatch case here.
	}
}

// TestToolsCallDispatchMatrix walks every MCP-exposed verb and verifies
// the dispatcher's snake_case JSON → typed-struct decode is intact. The
// bug this guards against: a json tag missing from a dispatcher params
// struct silently leaves the field at the zero value, so a verb sees
// empty `instance_id` and returns ErrSpawnNotFound for every
// call. Pre-fix, the existing tests caught only the spawn verb; this
// matrix extends the regression net to every exposed verb.
//
// Walking manifest.Verbs at runtime means adding a new verb auto-
// extends coverage — the lookup against matrixCases() forces the
// author to add a parallel test case.
func TestToolsCallDispatchMatrix(t *testing.T) {
	cases := matrixCases()

	for _, v := range manifest.Verbs {
		if !mcp.ExposedVerb(v.Name) {
			continue
		}
		t.Run(v.Name, func(t *testing.T) {
			tc, ok := cases[v.Name]
			if !ok {
				t.Fatalf("missing dispatch matrix case for MCP-exposed verb %q — add an entry to matrixCases() so the regression net stays in sync with manifest.Verbs", v.Name)
			}

			// Isolate HOME so make-template (and any future verb that
			// touches ~/.config/agent-director/) writes into a temp dir that
			// the runtime cleans up.
			t.Setenv("HOME", t.TempDir())

			dir := t.TempDir()
			storePath := filepath.Join(dir, "state.db")
			cfgPath := filepath.Join(dir, "config.toml")
			if err := os.WriteFile(cfgPath, []byte(""), 0o600); err != nil {
				t.Fatalf("write config: %v", err)
			}

			// Seed the store via a short-lived handle before the client
			// opens it, matching the newTestClientWithRows pattern used in
			// pkg/api/methods_test.go.
			if tc.setup != nil {
				s, err := store.OpenOrInit(storePath)
				if err != nil {
					t.Fatalf("store.OpenOrInit: %v", err)
				}
				storefix.RegisterStorePath(t, s, storePath)
				tc.setup(t, s)
				_ = s.Close()
			}

			client, err := api.New(api.Options{
				StorePath:       storePath,
				ConfigPath:      cfgPath,
				CreateIfMissing: true,
			})
			if err != nil {
				t.Fatalf("api.New: %v", err)
			}
			t.Cleanup(func() { _ = client.Close() })

			d := mcp.NewLiveDispatcher(client)

			result, callErr := d.Call(context.Background(), mcp.ToolName(v.Name), json.RawMessage(tc.args))
			err = callErr
			if v.Name == "set-notes" {
				raw, marshalErr := json.Marshal(result)
				if err != nil || marshalErr != nil || string(raw) != `{"instance_id":"`+matrixID+`"}` {
					t.Fatalf("set-notes = %s, %v, %v; want exact target result", raw, err, marshalErr)
				}
				read, readErr := d.Call(context.Background(), "get", json.RawMessage(`{"instance_id":"`+matrixID+`"}`))
				raw, marshalErr = json.Marshal(read)
				if readErr != nil || marshalErr != nil {
					t.Fatalf("get after set-notes: %v, %v", readErr, marshalErr)
				}
				apitest.CheckNotesRead(t, raw, matrixID, "matrix Notes")
			}
			if v.Name == "sweep" || v.Name == "find-missing" {
				raw, marshalErr := json.Marshal(result)
				if err != nil || marshalErr != nil || string(raw) != `{"checks":[],"count":0,"ids":[],"unverified":0,"unverified_ids":[],"unowned_sessions":[]}` {
					t.Errorf("%s = %s, %v, %v; want exact empty sweep envelope", v.Name, raw, err, marshalErr)
				}
			}

			// An args key that is not one of the verb's params is refused
			// before any decode (b.c4u), which would leave this case
			// exercising nothing.
			if errors.Is(err, api.ErrInvalidFlags) && strings.Contains(err.Error(), "unknown parameter") {
				t.Fatalf("dispatcher refused verb %q's matrix args before decoding them; use its manifest param names: %v", v.Name, err)
			}

			// tools/list advertises every exposed verb, so each needs a
			// dispatch case; a missing one answers ErrUnknownTool, as
			// get_permission did before b.c4u.
			if errors.Is(err, mcp.ErrUnknownTool) {
				t.Fatalf("dispatcher has no case for MCP-exposed verb %q (tool %q): %v", v.Name, mcp.ToolName(v.Name), err)
			}

			// Round-trip proof for verbs taking instance_id: the
			// store was seeded at matrixID, so a healthy decode finds
			// the row. A dropped json tag silently leaves the id empty
			// and the lookup returns ErrSpawnNotFound — that's the
			// regression signal.
			if tc.setup != nil && errors.Is(err, store.ErrSpawnNotFound) {
				t.Fatalf("dispatcher returned ErrSpawnNotFound after a seeded row at id=%q — instance_id did not round-trip from JSON to the dispatcher's typed params struct (check the verb's params struct still carries the json:\"instance_id\" tag): %v", matrixID, err)
			}

			// Spawn round-trip is via cwd, not the seeded id: a healthy
			// decode hits ErrCwdNotFound (cwd is set, just nonexistent);
			// a dropped json tag would leave cwd empty and surface
			// ErrCwdMissing first.
			if v.Name == "spawn" && errors.Is(err, spawn.ErrCwdMissing) {
				t.Fatalf("dispatcher returned ErrCwdMissing — the cwd field did not round-trip from JSON to the dispatcher's spawn params struct (check the json:\"cwd\" tag on the dispatcher's local struct): %v", err)
			}

			// make-template's agent_args need its agent: a dropped json tag
			// on agent leaves it empty and surfaces ErrTemplateAgentMissing.
			if v.Name == "make-template" && errors.Is(err, api.ErrTemplateAgentMissing) {
				t.Fatalf("dispatcher returned ErrTemplateAgentMissing — the agent field did not round-trip from JSON to the dispatcher's make-template params struct (check the json:\"agent\" tag): %v", err)
			}

			// Catch decode failures too — if a future refactor types a
			// struct field so the matrix args no longer decode, we want a
			// loud failure. A refusal of the args themselves (a value of
			// the wrong type, a malformed label or duration) is
			// ErrInvalidFlags (b.ewa, b.anw); any other decode failure is
			// "decode <verb> params" (ErrInternal).
			if errors.Is(err, api.ErrInvalidFlags) || err != nil && strings.Contains(err.Error(), "decode "+v.Name+" params") {
				t.Fatalf("dispatcher refused verb %q's matrix args at decode: %v", v.Name, err)
			}
		})
	}
}

// TestNoMigrationTriggerTool is the SR-1.6 public-surface guard for the MCP
// dispatch surface: no MCP-exposed tool may be an agent-reachable schema-
// migration trigger. Migration runs only under an out-of-band administrator
// sentinel (internal/store/migrate_auth.go); there is deliberately NO migrate
// tool and NO dispatch case for one.
//
// The assertion is computed live from manifest.Verbs filtered by
// mcp.ExposedVerb + mcp.ToolName — the same path buildToolList uses to emit the
// tools/list response — so it reflects the true MCP surface, not a golden. A
// migrate verb added to the manifest and exposed would surface a "migrate" (or
// "migrate_schema") tool name here and trip the check. It also drives a live
// dispatcher Call for any such tool name to prove no hidden handler answers it.
func TestNoMigrationTriggerTool(t *testing.T) {
	for _, v := range manifest.Verbs {
		if !mcp.ExposedVerb(v.Name) {
			continue
		}
		tool := mcp.ToolName(v.Name)
		if strings.Contains(strings.ToLower(tool), "migrate") {
			t.Errorf("MCP exposes tool %q (from verb %q) whose name implies a migration trigger; "+
				"SR-1.6 forbids any agent-reachable migration tool", tool, v.Name)
		}
	}

	// Belt-and-suspenders: a hidden dispatch handler keyed on a migrate tool
	// name (bypassing the manifest) must not answer. A well-behaved dispatcher
	// returns ErrUnknownTool for an unregistered name; anything else means a
	// migration entry point leaked into dispatch.go.
	dir := t.TempDir()
	storePath := filepath.Join(dir, "state.db")
	cfgPath := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(cfgPath, []byte(""), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	client, err := api.New(api.Options{
		StorePath:       storePath,
		ConfigPath:      cfgPath,
		CreateIfMissing: true,
	})
	if err != nil {
		t.Fatalf("api.New: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	d := mcp.NewLiveDispatcher(client)
	for _, name := range []string{"migrate", "migrate_schema", "schema_migrate"} {
		_, err := d.Call(context.Background(), mcp.ToolName(name), json.RawMessage(`{}`))
		if !errors.Is(err, mcp.ErrUnknownTool) {
			t.Errorf("dispatcher answered migrate-shaped tool %q with err=%v; want ErrUnknownTool "+
				"(no migration handler may exist on the MCP surface)", name, err)
		}
	}
}

// seedMatrixSpawn inserts one Spawn row at the requested state and
// relay_mode. Mirrors the openStoreWithRow helper in
// internal/api/sendkeys_test.go but lives here to avoid an
// import cycle (mcp_test cannot import api_test).
func seedMatrixSpawn(t *testing.T, s *store.Store, id, state, relayMode string) {
	t.Helper()
	if err := s.InsertPending(store.Spawn{
		InstanceID:      id,
		Agent:           store.AgentClaude,
		CWD:             "/tmp",
		TmuxSessionName: "cd-test-" + id,
		RelayMode:       relayMode,
	}); err != nil {
		t.Fatalf("InsertPending: %v", err)
	}
	// SR-22.9: a hook write applies only for the row's own agent, so the
	// transition goes through storefix's seed pane (removed afterwards).
	if state != store.StatePending {
		dbPath := storefix.StorePath(t, s, "seedMatrixSpawn")
		if err := storefix.WithSeedPane(dbPath, id, func(gate store.HookGate) error {
			return storefix.SeedAgentWrites(s, gate, id, "", state)
		}); err != nil {
			t.Fatalf("seed %s: %v", state, err)
		}
	}
}
