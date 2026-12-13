// success_cases.go defines the per-verb fixture table used by
// TestEnvelopeDiff_Success in success_cases_test.go.
//
// Each successCase entry describes:
//
//   - verb:        one of manifest.CallableVerbs()
//   - name:        optional; tells a verb's further cases apart (expire).
//   - seed:       seeds a fresh store in a temp dir; returns srcDir (the
//     directory whose contents copyFixtureStore copies into
//     homeDir/.config/agent-director/) and a ctx map with any dynamic
//     values (ids, sessionIDs, cwds) the other callbacks need.
//   - params:      builds the params map[string]any for runClient.
//   - cliArgv:     builds the []string argv (verb + flags) for runCLI.
//   - extraSetup:  optional hook called after each copyFixtureStore with the
//     resulting homeDir.  Used for verbs that need files outside
//     .config/agent-director/ (e.g. resume needs a JSONL transcript at
//     HOME/.claude/projects/<slug>/<session_id>.jsonl; spawn and resume
//     need HOME/.claude.json for pre-trust).
//   - wantPreTrust: when set, both envelopes must carry pre_trust equal to it.
//   - want:        when set, fields both envelopes must carry (kill_sent, pane).
//   - tmuxTable:   when set, writes each run's fake-tmux tables (read-pane,
//     send-keys).
//
// The test driver (success_cases_test.go) always calls
// t.Setenv("HOME", homeDir) immediately before each extraSetup invocation so
// helpers that use os.UserHomeDir() (such as apitest.SeedJsonl) resolve to
// the correct homeDir.
//
// An init() guard at the bottom of this file panics at startup if any
// callable verb has no case, any case references a non-callable verb, or any
// verb and name pair appears more than once.
package envelope_diff

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/faketmuxfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
	"github.com/gabemahoney/agent-director/pkg/api/manifest"
)

// successCase describes one callable verb's happy-path fixture for the
// envelope-diff harness.
type successCase struct {
	verb string

	// name, when set, tells this case apart from the verb's other cases;
	// the subtest is verb/name. A verb's first case leaves it empty.
	name string

	// seed builds a fixture store in a fresh temp dir and returns:
	//   srcDir: the directory whose contents copyFixtureStore copies into
	//           homeDir/.config/agent-director/.  A minimal srcDir contains only
	//           state.db; WAL shards are copied automatically when present.
	//   ctx:    a map of dynamic values (ids, sessionIDs, cwds, …) consumed
	//           by the params / cliArgv / extraSetup callbacks.
	seed func(t *testing.T) (srcDir string, ctx map[string]any)

	// params returns the params map passed to runClient.
	params func(ctx map[string]any) map[string]any

	// cliArgv returns the argv slice (verb + flags) passed to runCLI.
	cliArgv func(ctx map[string]any) []string

	// extraSetup is an optional post-copyFixtureStore hook called once per
	// homeDir copy (CLI copy and Client copy each receive their own call).
	// Use it for verbs that need files outside .config/agent-director/.
	//
	// The test driver sets HOME=homeDir via t.Setenv before invoking this
	// callback so any helper that calls os.UserHomeDir() (e.g.
	// apitest.SeedJsonl, config.EnsureTemplatesDir) resolves to homeDir.
	// nil for most verbs.
	extraSetup func(t *testing.T, homeDir string, ctx map[string]any)

	// wantPreTrust, when non-empty, is the pre_trust both envelopes must
	// carry (spawn and resume); see success_pretrust.go.
	wantPreTrust string

	// want, when set, holds fields both envelopes must carry with these
	// values (success_fields.go).
	want map[string]any

	// wantNonNull, when set, names top-level fields both envelopes must
	// carry with a non-null value: fields nondeterministic.json excludes
	// from the diff, which would otherwise pass if they read null on both
	// sides (success_fields.go).
	wantNonNull []string

	// tmuxTable, when set, writes the case's fake-tmux tables into each
	// run's private tables (read-pane, send-keys), so both runners see the
	// same tmux.
	tmuxTable func(t *testing.T, tables faketmuxfix.Tables, ctx map[string]any)
}

// successCases is the authoritative per-verb fixture table, with expire's
// cases (expireSuccessCases, success_expire.go), list-subagents' cases
// (listSubagentsSuccessCases, success_subagents.go) and busy send's
// (busySendSuccessCases, success_busy_send.go) appended.
// The init() guard below ensures every callable verb is represented at least
// once, no verb and name pair twice, and that no non-callable verb sneaks in.
var successCases = append([]successCase{
	{
		verb: "set-notes",
		seed: func(t *testing.T) (string, map[string]any) {
			path := apitest.SeedEmptyStore(t)
			id, err := apitest.SeedSpawn(path, "notes-envelope-id", "ended", "", "", "", false, apitest.WithNotes("previous"))
			if err != nil {
				t.Fatal(err)
			}
			return filepath.Dir(path), map[string]any{"id": id}
		},
		params: func(ctx map[string]any) map[string]any {
			return map[string]any{"instance_id": ctx["id"], "notes": "replacement\n雪"}
		},
		cliArgv: func(ctx map[string]any) []string {
			return []string{"set-notes", "--instance-id", ctx["id"].(string), "--notes=replacement\n雪"}
		},
		want: map[string]any{"instance_id": "notes-envelope-id"},
	},

	// ── spawn ─────────────────────────────────────────────────────────────
	// spawn mints a fresh instance_id (excluded from diff via
	// nondeterministic.json ".instance_id") and launches a tmux
	// session via fake-tmux. An empty store is sufficient — spawn creates
	// its own row. Each home gets the same .claude.json, so both sides
	// report pre_trust "ok" (compared, not excluded).
	{
		verb: "spawn",
		seed: func(t *testing.T) (string, map[string]any) {
			t.Helper()
			dir := t.TempDir()
			apitest.SeedStore(t, filepath.Join(dir, "state.db"))
			return dir, map[string]any{"cwd": "/tmp"}
		},
		params: func(ctx map[string]any) map[string]any {
			return map[string]any{"cwd": ctx["cwd"], "agent": "claude", "delivery": "busy_send"}
		},
		cliArgv: func(ctx map[string]any) []string {
			return []string{"spawn", "--agent", "claude", "--cwd", ctx["cwd"].(string), "--delivery", "busy_send"}
		},
		extraSetup:   plantClaudeJSON,
		wantPreTrust: "ok",
	},

	// ── status ────────────────────────────────────────────────────────────
	{
		verb: "status",
		seed: func(t *testing.T) (string, map[string]any) {
			t.Helper()
			_, dbPath := apitest.OpenStoreWithRow(t,
				"id-status-1", "cd-status-1", store.StateWaiting, "off")
			return filepath.Dir(dbPath), map[string]any{"id": "id-status-1"}
		},
		params: func(ctx map[string]any) map[string]any {
			return map[string]any{"instance_id": ctx["id"]}
		},
		cliArgv: func(ctx map[string]any) []string {
			return []string{"status", "--instance-id", ctx["id"].(string)}
		},
	},

	// ── get ───────────────────────────────────────────────────────────────
	{
		verb: "get",
		want: map[string]any{"busy_send": "covered"},
		seed: func(t *testing.T) (string, map[string]any) {
			t.Helper()
			_, dbPath := apitest.OpenStoreWithRow(t,
				"id-get-1", "cd-get-1", store.StateWaiting, "off")
			if _, err := apitest.BindReadSurfaceProcess(dbPath, "id-get-1", os.Getpid()); err != nil {
				t.Fatal(err)
			}
			if err := apitest.SeedBusySendCoverage(dbPath, "id-get-1", store.BusySendCovered, store.BusySendCovered); err != nil {
				t.Fatal(err)
			}
			return filepath.Dir(dbPath), map[string]any{"id": "id-get-1"}
		},
		params: func(ctx map[string]any) map[string]any {
			return map[string]any{"instance_id": ctx["id"]}
		},
		cliArgv: func(ctx map[string]any) []string {
			return []string{"get", "--instance-id", ctx["id"].(string)}
		},
	},

	{
		verb: "get-many",
		seed: func(t *testing.T) (string, map[string]any) {
			t.Helper()
			_, dbPath := apitest.OpenStoreWithRow(t, "many-first", "cd-many-first", store.StateWaiting, "off")
			if _, err := apitest.SeedSpawn(dbPath, "many-second", store.StateWaiting, "/tmp", "off", "", false); err != nil {
				t.Fatal(err)
			}
			for _, id := range []string{"many-first", "many-second"} {
				if _, err := apitest.BindReadSurfaceProcess(dbPath, id, os.Getpid()); err != nil {
					t.Fatal(err)
				}
			}
			return filepath.Dir(dbPath), map[string]any{"ids": []string{"many-second", "many-unknown", "many-first"}}
		},
		params:  func(ctx map[string]any) map[string]any { return map[string]any{"instance_ids": ctx["ids"]} },
		cliArgv: func(ctx map[string]any) []string { return append([]string{"get-many"}, ctx["ids"].([]string)...) },
		want:    map[string]any{"not_found": []any{"many-unknown"}},
	},

	// ── send-keys ─────────────────────────────────────────────────────────
	// A waiting Claude row on a socket of its own, whose launch recorded no
	// route: both runners admit the text as a Message Held route_unavailable
	// and type nothing (SR-3.9), so both print the same Result but for its
	// wait's since.
	{
		verb:      "send-keys",
		seed:      seedSendKeys,
		tmuxTable: writePaneRowTable,
		want:      map[string]any{"class": "held", "reason": "route_unavailable"},
		params: func(ctx map[string]any) map[string]any {
			return map[string]any{
				"instance_id": ctx["id"],
				"text":        ctx["text"],
			}
		},
		cliArgv: func(ctx map[string]any) []string {
			return []string{"send-keys",
				"--instance-id", ctx["id"].(string),
				"--text", ctx["text"].(string),
			}
		},
	},

	// ── record-pane-answer ────────────────────────────────────────────────
	// A fallen-back request whose relay hook was found gone a minute ago, on
	// a row whose own session each run's fake table holds (success_pane.go):
	// both runners capture the pane, match its hash and record it answered
	// outside agent-director, typing nothing (b.146 rule 13).
	{
		verb:      "record-pane-answer",
		seed:      seedRecordPaneAnswer,
		tmuxTable: writePaneRowTable,
		params: func(ctx map[string]any) map[string]any {
			return map[string]any{"request_token": storefix.TestRequestTokenA, "as": "deny", "expect_pane_sha256": ctx["hash"]}
		},
		cliArgv: func(ctx map[string]any) []string {
			return []string{"record-pane-answer", "--request-token", storefix.TestRequestTokenA, "--as", "deny",
				"--expect-pane-sha256", ctx["hash"].(string)}
		},
		want: map[string]any{"pane_answer": "outside", "decision": "deny", "decision_reason": "pane_outside"},
	},

	// ── read-pane ─────────────────────────────────────────────────────────
	// A live row on a socket of its own; each run's fake table holds the
	// row's own labelled session and @ad_pane-tagged pane (Ours, agent's
	// pane found), so both runners capture that pane by id and both
	// envelopes carry its fixed text (success_pane.go; SR-7.2, SR-3.7).
	{
		verb:      "read-pane",
		seed:      seedReadPane,
		tmuxTable: writePaneRowTable,
		want:      map[string]any{"pane": readPaneText},
		params: func(ctx map[string]any) map[string]any {
			return map[string]any{"instance_id": ctx["id"]}
		},
		cliArgv: func(ctx map[string]any) []string {
			return []string{"read-pane",
				"--instance-id", ctx["id"].(string),
			}
		},
	},

	// ── kill ──────────────────────────────────────────────────────────────
	// A live row whose socket's fake table is empty (Gone) and whose
	// recorded agent reads gone: no kill is sent, so both sides carry
	// kill_sent false (SR-6.1, SR-6.6).
	{
		verb: "kill",
		seed: seedKillGone,
		want: map[string]any{"kill_sent": false},
		params: func(ctx map[string]any) map[string]any {
			return map[string]any{"instance_id": ctx["id"]}
		},
		cliArgv: func(ctx map[string]any) []string {
			return []string{"kill",
				"--instance-id", ctx["id"].(string),
			}
		},
	},

	// ── decide ────────────────────────────────────────────────────────────
	// decide's result is the request's delivery facts (b.146 rule 15); the
	// request, recorded before schema v7, reads not_confirmed with its
	// fixture-derived confirm_by.  The row must be in check_permission
	// with relay_mode=on and an open permission request (ErrRelayModeOff
	// guards the relay_mode=off path; ErrNoOpenPermissionRequest guards the
	// missing-request path). Decided, the request reads unproven since its
	// decided_at, written by each run (b.146 step 2c): excluded from the
	// diff, it must be non-null on both sides.
	{
		verb:        "decide",
		wantNonNull: []string{"unproven_since"},
		seed: func(t *testing.T) (string, map[string]any) {
			t.Helper()
			s, dbPath := apitest.SeedDecideFixture(t, "on")
			apitest.SeedPermissionRow(t, s, "id-d-1")
			return filepath.Dir(dbPath), map[string]any{"id": "id-d-1"}
		},
		params: func(ctx map[string]any) map[string]any {
			return map[string]any{
				"instance_id":   ctx["id"],
				"request_token": storefix.TestRequestTokenA,
				"decision":      "allow",
			}
		},
		cliArgv: func(ctx map[string]any) []string {
			return []string{"decide",
				"--instance-id", ctx["id"].(string),
				"--request-token", storefix.TestRequestTokenA,
				"--decision", "allow",
			}
		},
	},

	// ── get-permission ────────────────────────────────────────────────────
	// Token-only lookup: seed an open permission_requests row and read it
	// back. The result carries 8 fields and the 7 delivery facts;
	// nondeterminism.json must exclude request_id (autoincrement) and
	// requested_at (CURRENT_TIMESTAMP).
	{
		verb: "get-permission",
		seed: func(t *testing.T) (string, map[string]any) {
			t.Helper()
			s, dbPath := apitest.SeedDecideFixture(t, "on")
			apitest.SeedPermissionRow(t, s, "id-d-1")
			return filepath.Dir(dbPath), nil
		},
		params: func(_ map[string]any) map[string]any {
			return map[string]any{"request_token": storefix.TestRequestTokenA}
		},
		cliArgv: func(_ map[string]any) []string {
			return []string{"get-permission", "--request-token", storefix.TestRequestTokenA}
		},
	},

	// ── resume ────────────────────────────────────────────────────────────
	// resume needs:
	//   1. An ended row with SessionID set (so the JSONL Stat can run).
	//   2. A JSONL transcript at HOME/.claude/projects/<slug(cwd)>/<sessID>.jsonl.
	//
	// extraSetup creates the JSONL inside homeDir after the test driver has
	// pointed HOME there via t.Setenv.  OpenStoreWithRow records no tmux
	// socket (a row from before the release), so resume resolves one from
	// the environment, which the driver points at each run's private fake
	// tmux; its empty table answers the pre-launch lookup Gone with no
	// holder, and fake-tmux creates and labels the session on that socket.
	//
	// extraSetup also plants the same .claude.json in each home, so the
	// result {instance_id: "id-resume-1", pre_trust: "ok"} is fully
	// deterministic; nondeterministic.json lists no excluded fields for resume.
	{
		verb: "resume",
		seed: func(t *testing.T) (string, map[string]any) {
			t.Helper()
			const (
				id     = "id-resume-1"
				sessID = "session-uuid-resume-1"
				cwd    = "/tmp"
			)
			_, dbPath := apitest.OpenStoreWithRow(t,
				id, "cd-resume-1", store.StateEnded, "off")
			// The session id is recorded through the gated hook path, as
			// the row's own agent would (SR-22.9); the row stays ended.
			apitest.SeedSessionID(t, dbPath, id, sessID)
			return filepath.Dir(dbPath), map[string]any{
				"id":     id,
				"sessID": sessID,
				"cwd":    cwd,
			}
		},
		params: func(ctx map[string]any) map[string]any {
			return resumeParams(ctx["id"].(string))
		},
		cliArgv: func(ctx map[string]any) []string {
			return resumeArgv(ctx["id"].(string))
		},
		extraSetup: func(t *testing.T, homeDir string, ctx map[string]any) {
			// HOME has been pointed at homeDir by the test driver before
			// this call.  apitest.SeedJsonl calls spawn.JsonlPath which
			// calls os.UserHomeDir(), so the file lands at
			// HOME/.claude/projects/<slug(cwd)>/<sessID>.jsonl — the exact
			// path the resume verb Stat's during its pre-flight check.
			t.Helper()
			apitest.SeedJsonl(t,
				ctx["cwd"].(string),
				ctx["sessID"].(string))
			plantClaudeJSON(t, homeDir, ctx)
		},
		wantPreTrust: "ok",
	},

	// ── find-missing ──────────────────────────────────────────────────────
	// b.915: a finished-only store returns empty checks and counters
	// on both CLI and Client without touching tmux.
	{
		verb: "find-missing",
		seed: func(t *testing.T) (string, map[string]any) {
			t.Helper()
			dir := t.TempDir()
			apitest.SeedStore(t, filepath.Join(dir, "state.db"))
			if _, err := apitest.SeedSpawn(filepath.Join(dir, "state.db"), "finished", "ended", "/tmp", "off", "", false, apitest.WithNoPane()); err != nil {
				t.Fatal(err)
			}
			return dir, nil
		},
		params: func(_ map[string]any) map[string]any {
			return map[string]any{}
		},
		cliArgv: func(_ map[string]any) []string {
			return []string{"find-missing"}
		},
	},
	// ── sweep ──────────────────────────────────────────────────────
	// b.915: a finished-only store returns empty checks and counters
	// on both CLI and Client without touching tmux.
	{
		verb: "sweep",
		seed: func(t *testing.T) (string, map[string]any) {
			t.Helper()
			dir := t.TempDir()
			apitest.SeedStore(t, filepath.Join(dir, "state.db"))
			if _, err := apitest.SeedSpawn(filepath.Join(dir, "state.db"), "finished", "ended", "/tmp", "off", "", false, apitest.WithNoPane()); err != nil {
				t.Fatal(err)
			}
			return dir, nil
		},
		params: func(_ map[string]any) map[string]any {
			return map[string]any{}
		},
		cliArgv: func(_ map[string]any) []string {
			return []string{"sweep"}
		},
	},

	// ── expire: see success_expire.go ────────────────────────────────────

	// ── make-template ─────────────────────────────────────────────────────
	// make-template overwrite-existing: SeedErrTemplateExists pre-populates
	// HOME/.config/agent-director/templates/<name>.toml so the --overwrite path
	// exercises the atomic rename(2) write algorithm (SR-1.7) on a real
	// collision.  Without --overwrite this would yield ErrTemplateExists;
	// with it, the encoded body replaces the pre-existing file and the verb
	// returns its absolute path.  The ".path" field is excluded from diff
	// (nondeterministic.json) because the path embeds the ephemeral homeDir.
	{
		verb: "make-template",
		seed: func(t *testing.T) (string, map[string]any) {
			t.Helper()
			srcDir, name := apitest.SeedErrTemplateExists(t)
			return srcDir, map[string]any{"name": name}
		},
		params: func(ctx map[string]any) map[string]any {
			return map[string]any{
				"name":      ctx["name"],
				"overwrite": true,
			}
		},
		cliArgv: func(ctx map[string]any) []string {
			return []string{"make-template",
				"--name", ctx["name"].(string),
				"--overwrite",
			}
		},
	},

	// ── list ──────────────────────────────────────────────────────────────
	// SeedListFixture inserts 6 rows with mixed states/labels/cwds.
	// Both CLI and Client read from identical SQLite copies, so row order
	// is the same on both sides (SQLite returns rows in rowid order for
	// queries without ORDER BY when the physical storage is identical).
	{
		verb: "list",
		seed: func(t *testing.T) (string, map[string]any) {
			t.Helper()
			_, dbPath := apitest.SeedListFixture(t, os.Getpid())
			return filepath.Dir(dbPath), nil
		},
		params: func(_ map[string]any) map[string]any {
			return map[string]any{}
		},
		cliArgv: func(_ map[string]any) []string {
			return []string{"list"}
		},
	},

	// ── pause ─────────────────────────────────────────────────────────────
	// pause on an ended row is a no-op success per SRD §9 ("Terminal states
	// are no-op success").  No tmux interaction occurs; result is empty ({}).
	{
		verb: "pause",
		seed: func(t *testing.T) (string, map[string]any) {
			t.Helper()
			_, dbPath := apitest.OpenStoreWithRow(t,
				"id-pause-1", "cd-pause-1", store.StateEnded, "off")
			return filepath.Dir(dbPath), map[string]any{"id": "id-pause-1"}
		},
		params: func(ctx map[string]any) map[string]any {
			return map[string]any{"instance_id": ctx["id"]}
		},
		cliArgv: func(ctx map[string]any) []string {
			return []string{"pause",
				"--instance-id", ctx["id"].(string),
			}
		},
	},

	// ── version ───────────────────────────────────────────────────────────
	// version is handle-free; no DB rows needed. ".version" and ".commit"
	// are excluded from diff (nondeterministic.json) because they embed
	// build-time stamps.  An empty store satisfies the Client open.
	{
		verb: "version",
		seed: func(t *testing.T) (string, map[string]any) {
			t.Helper()
			dir := t.TempDir()
			apitest.SeedStore(t, filepath.Join(dir, "state.db"))
			return dir, nil
		},
		params: func(_ map[string]any) map[string]any {
			return map[string]any{}
		},
		cliArgv: func(_ map[string]any) []string {
			return []string{"version"}
		},
	},
}, append(append(expireSuccessCases, listSubagentsSuccessCases...), busySendSuccessCases...)...)

// ── completeness guard ────────────────────────────────────────────────────────

func init() {
	callable := manifest.CallableVerbs()

	// Index callable verbs for O(1) lookup.
	callableSet := make(map[string]bool, len(callable))
	for _, v := range callable {
		callableSet[v.Name] = true
	}

	// Each case must reference a callable verb with no duplicate verb and
	// name pair.
	seen := make(map[string]bool, len(successCases))
	seenCase := make(map[string]bool, len(successCases))
	for _, sc := range successCases {
		if !callableSet[sc.verb] {
			panic(fmt.Sprintf(
				"envelope_diff: successCases: %q is not a callable verb", sc.verb))
		}
		if seenCase[sc.subtestName()] {
			panic(fmt.Sprintf(
				"envelope_diff: successCases: duplicate entry %q", sc.subtestName()))
		}
		seen[sc.verb], seenCase[sc.subtestName()] = true, true
	}

	// Every callable verb must have exactly one case.
	for _, v := range callable {
		if !seen[v.Name] {
			panic(fmt.Sprintf(
				"envelope_diff: successCases: missing entry for callable verb %q", v.Name))
		}
	}
}

// successCasesFor returns verb's successCases in table order; none when no
// entry exists.
func successCasesFor(verb string) []successCase {
	var out []successCase
	for _, sc := range successCases {
		if sc.verb == verb {
			out = append(out, sc)
		}
	}
	return out
}

// subtestName is the case's subtest name: the verb, then /name when set.
func (sc successCase) subtestName() string {
	if sc.name == "" {
		return sc.verb
	}
	return sc.verb + "/" + sc.name
}
