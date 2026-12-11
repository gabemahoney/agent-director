// error_cases.go defines the per-verb error-path fixture table used by
// TestEnvelopeDiff_Error in error_cases_test.go.
//
// Each errorCase entry describes:
//
//   - verb:    one of manifest.CallableVerbs()
//   - errName: one of verb.ErrorNames — the expected err_name in both envelopes.
//   - seed:    seeds a fresh store (and optional ancillary filesystem state)
//     in a temp dir; returns srcDir (the directory whose contents
//     copyFixtureStore copies into homeDir/.config/agent-director/) and a
//     ctx map with any dynamic values the params / cliArgv callbacks
//     need.
//   - params:  builds the params map[string]any for runClient.
//   - cliArgv: builds the []string argv (verb + flags) for runCLI.
//
// Coverage note for find-missing / ErrProbeUnsupported:
// find-missing no longer returns ErrProbeUnsupported; the manifest still lists
// it for find-missing (SR-1.7). TestErrorTableCoverage needs a row while the
// manifest lists the name, so the row stays and its skip hook skips it on
// every platform.
//
// An init() guard at the bottom of this file panics at program startup if any
// row names an err_name not present in the verb's manifest.ErrorNames or
// references a non-callable verb.
package envelope_diff

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
	"github.com/gabemahoney/agent-director/pkg/api/manifest"
)

// errorCase describes one error-path fixture for the envelope-diff harness.
type errorCase struct {
	verb string

	// errName is the expected err_name string in both CLI and Client envelopes.
	// It must appear in the corresponding VerbDef.ErrorNames slice.
	errName string

	// skip, if non-nil, is called at the start of the subtest and may call
	// t.Skip to bypass execution on platforms where the error cannot be
	// triggered. The row must still exist in errorCases for
	// TestErrorTableCoverage to pass.
	skip func(t *testing.T)

	// seed builds a fixture store (and any ancillary filesystem state) in a
	// fresh temp dir and returns:
	//   srcDir: the directory whose contents copyFixtureStore copies into
	//           homeDir/.config/agent-director/.
	//   ctx:    a map of dynamic values consumed by params / cliArgv.
	seed func(t *testing.T) (srcDir string, ctx map[string]any)

	// params returns the params map passed to runClient.
	params func(ctx map[string]any) map[string]any

	// cliArgv returns the argv slice (verb + flags) passed to runCLI.
	cliArgv func(ctx map[string]any) []string

	// desc, if set, returns the SR-1.4 description case both err_descriptions
	// are checked against with apitest.AssertDescription (SR-20.2), and the
	// values they must never carry (a token, a store id, a label value), for
	// rows whose errName alone does not show which path gave it.
	desc func(ctx map[string]any) (c apitest.DescCase, forbid []string)

	// details, if set, is the err_details both envelopes must carry exactly
	// (as JSON decodes it): a refusal's machine fields, such as ErrCantSend's,
	// whose loss on both sides the structural diff alone would pass.
	details map[string]any

	// detailsFor checks per-call state and builds an exact oracle for dynamic fields.
	detailsFor func(t *testing.T, dbPath string, ctx map[string]any) map[string]any
}

// zeroPaneHash is a well-formed expect_pane_sha256 (64 hex digits) no pane has.
var zeroPaneHash = strings.Repeat("0", 64)

// errorCases is the authoritative per-verb error-path fixture table: the rows
// below, then the spawn, kill, read-pane, send-keys, pause and resume rows
// that need a private fake-tmux socket (spawnTmuxErrorCases,
// killTmuxErrorCases, paneTmuxErrorCases, keysTmuxErrorCases,
// resumeTmuxErrorCases; error_cases_*_tmux.go), then busy send's
// (busySendErrorCases, error_cases_busy_send.go). The
// init() guard below validates every errName and verb name at startup.
// TestErrorTableCoverage (error_cases_test.go) enforces completeness.
var errorCases = append(append(append(append(append(append([]errorCase{
	{
		verb:    "set-notes",
		errName: "ErrInvalidNotes",
		seed: func(t *testing.T) (string, map[string]any) {
			path := apitest.SeedEmptyStore(t)
			id, err := apitest.SeedSpawn(path, "notes-envelope-id", "ended", "", "", "", false, apitest.WithNotes("previous"))
			if err != nil {
				t.Fatal(err)
			}
			return filepath.Dir(path), map[string]any{"id": id}
		},
		params: func(ctx map[string]any) map[string]any {
			return map[string]any{"instance_id": ctx["id"], "notes": strings.Repeat("x", 1025)}
		},
		cliArgv: func(ctx map[string]any) []string {
			return []string{"set-notes", "--instance-id", ctx["id"].(string), "--notes=" + strings.Repeat("x", 1025)}
		},
		details: map[string]any{"rule": "too_long", "limit_bytes": float64(1024)},
	},
	{
		verb:    "spawn",
		errName: "ErrLaunchGuardRefused",
		seed: func(t *testing.T) (string, map[string]any) {
			srcDir := filepath.Dir(apitest.SeedEmptyStore(t))
			apitest.SeedErrLaunchGuardRefused(t, srcDir)
			return srcDir, nil
		},
		params: func(_ map[string]any) map[string]any {
			return map[string]any{"cwd": "/tmp", "agent": "droid", "agent_args": []string{"--model", "model"}}
		},
		cliArgv: func(_ map[string]any) []string {
			return []string{"spawn", "--agent", "droid", "--cwd", "/tmp", "--", "--model", "model"}
		},
	},
	{
		verb:    "spawn",
		errName: "ErrPermissionRulesRefused",
		seed: func(t *testing.T) (string, map[string]any) {
			srcDir := filepath.Dir(apitest.SeedEmptyStore(t))
			apitest.SeedErrPermissionRulesRefused(t, srcDir)
			return srcDir, nil
		},
		params: func(_ map[string]any) map[string]any {
			return map[string]any{"cwd": "/tmp", "agent": "droid", "agent_args": []string{"--model", "model"}}
		},
		cliArgv: func(_ map[string]any) []string {
			return []string{"spawn", "--agent", "droid", "--cwd", "/tmp", "--", "--model", "model"}
		},
	},

	{
		verb: "get-many", errName: "ErrTooManyIds",
		seed: func(t *testing.T) (string, map[string]any) {
			ids := make([]string, 21)
			for i := range ids {
				ids[i] = fmt.Sprintf("many-%02d", i)
			}
			return filepath.Dir(apitest.SeedEmptyStore(t)), map[string]any{"ids": ids}
		},
		params:  func(ctx map[string]any) map[string]any { return map[string]any{"instance_ids": ctx["ids"]} },
		cliArgv: func(ctx map[string]any) []string { return append([]string{"get-many"}, ctx["ids"].([]string)...) },
	},
	{
		verb: "get-many", errName: "ErrInvalidFlags",
		seed:    func(t *testing.T) (string, map[string]any) { return filepath.Dir(apitest.SeedEmptyStore(t)), nil },
		params:  func(_ map[string]any) map[string]any { return map[string]any{"instance_ids": []string{"same", "same"}} },
		cliArgv: func(_ map[string]any) []string { return []string{"get-many", "same", "same"} },
	},

	// ── spawn / ErrCwdMissing ─────────────────────────────────────────────
	// Most representative spawn error: pure parameter validation, no tmux
	// interaction, reproducible on any host without fake-tmux involvement.
	{
		verb:    "spawn",
		errName: "ErrCwdMissing",
		seed: func(t *testing.T) (string, map[string]any) {
			t.Helper()
			_, dbPath := apitest.SeedErrCwdMissing(t)
			return filepath.Dir(dbPath), nil
		},
		params: func(_ map[string]any) map[string]any {
			// cwd absent → strParam returns "" → ErrCwdMissing.
			return map[string]any{}
		},
		cliArgv: func(_ map[string]any) []string {
			// No --cwd flag → p.CWD="" → ErrCwdMissing.
			return []string{"spawn"}
		},
	},

	// ── spawn / ErrAgentMissing ───────────────────────────────────────────
	// A valid cwd and no agent, from the call or a template: pure parameter
	// validation (SR-1.3 step 5), no tmux interaction.
	{
		verb:    "spawn",
		errName: "ErrAgentMissing",
		seed: func(t *testing.T) (string, map[string]any) {
			t.Helper()
			return filepath.Dir(apitest.SeedEmptyStore(t)), nil
		},
		params: func(_ map[string]any) map[string]any {
			return map[string]any{"cwd": "/tmp"}
		},
		cliArgv: func(_ map[string]any) []string {
			return []string{"spawn", "--cwd", "/tmp"}
		},
	},

	// ── spawn / ErrAgentInvalid ───────────────────────────────────────────
	// The agent is compared case-sensitively: "Claude" is not "claude".
	{
		verb:    "spawn",
		errName: "ErrAgentInvalid",
		seed: func(t *testing.T) (string, map[string]any) {
			t.Helper()
			return filepath.Dir(apitest.SeedEmptyStore(t)), nil
		},
		params: func(_ map[string]any) map[string]any {
			return map[string]any{"cwd": "/tmp", "agent": "Claude"}
		},
		cliArgv: func(_ map[string]any) []string {
			return []string{"spawn", "--cwd", "/tmp", "--agent", "Claude"}
		},
	},

	// ── spawn / ErrAgentArgsMismatch ──────────────────────────────────────
	// A claude template's agent_args are not inherited by a codex spawn
	// that supplies none of its own (SR-2.1).
	{
		verb:    "spawn",
		errName: "ErrAgentArgsMismatch",
		seed: func(t *testing.T) (string, map[string]any) {
			t.Helper()
			srcDir := filepath.Dir(apitest.SeedEmptyStore(t))
			body := apitest.TemplateBody(apitest.TemplateFields{
				Agent:     "claude",
				AgentArgs: []string{"--model", "x"},
			})
			if _, err := apitest.SeedTemplate(filepath.Join(srcDir, "templates"), "claude-args", body); err != nil {
				t.Fatalf("seed template: %v", err)
			}
			return srcDir, nil
		},
		params: func(_ map[string]any) map[string]any {
			return map[string]any{"cwd": "/tmp", "template": "claude-args", "agent": "codex"}
		},
		cliArgv: func(_ map[string]any) []string {
			return []string{"spawn", "--cwd", "/tmp", "--template", "claude-args", "--agent", "codex"}
		},
	},

	// ── spawn / ErrPermissionsUnsupported ─────────────────────────────────
	// A codex spawn takes no allow, deny or ask entries (SR-5.5).
	{
		verb:    "spawn",
		errName: "ErrPermissionsUnsupported",
		seed: func(t *testing.T) (string, map[string]any) {
			t.Helper()
			return filepath.Dir(apitest.SeedEmptyStore(t)), nil
		},
		params: func(_ map[string]any) map[string]any {
			return map[string]any{"cwd": "/tmp", "agent": "codex", "allow": []string{"Bash(ls)"}}
		},
		cliArgv: func(_ map[string]any) []string {
			return []string{"spawn", "--cwd", "/tmp", "--agent", "codex", "--allow", "Bash(ls)"}
		},
	},

	// ── make-template / ErrTemplateAgentMissing ───────────────────────────
	// agent_args belong to an agent: a template that sets them names none
	// (SR-1.4). The check runs before any file is written.
	{
		verb:    "make-template",
		errName: "ErrTemplateAgentMissing",
		seed: func(t *testing.T) (string, map[string]any) {
			t.Helper()
			return filepath.Dir(apitest.SeedEmptyStore(t)), nil
		},
		params: func(_ map[string]any) map[string]any {
			return map[string]any{"name": "no-agent", "agent_args": []string{"--model", "x"}}
		},
		cliArgv: func(_ map[string]any) []string {
			return []string{"make-template", "--name", "no-agent", "--agent-args", "--model", "--agent-args", "x"}
		},
	},

	// ── status / ErrSpawnNotFound ─────────────────────────────────────────
	// Canonical missing-row error: empty store + non-existent id.
	{
		verb:    "status",
		errName: "ErrSpawnNotFound",
		seed: func(t *testing.T) (string, map[string]any) {
			t.Helper()
			_, dbPath := apitest.SeedErrSpawnNotFound(t)
			return filepath.Dir(dbPath), nil
		},
		params: func(_ map[string]any) map[string]any {
			return map[string]any{"instance_id": "nonexistent-id"}
		},
		cliArgv: func(_ map[string]any) []string {
			return []string{"status", "--instance-id", "nonexistent-id"}
		},
	},

	// ── get / ErrSpawnNotFound ────────────────────────────────────────────
	{
		verb:    "get",
		errName: "ErrSpawnNotFound",
		seed: func(t *testing.T) (string, map[string]any) {
			t.Helper()
			_, dbPath := apitest.SeedErrSpawnNotFound(t)
			return filepath.Dir(dbPath), nil
		},
		params: func(_ map[string]any) map[string]any {
			return map[string]any{"instance_id": "nonexistent-id"}
		},
		cliArgv: func(_ map[string]any) []string {
			return []string{"get", "--instance-id", "nonexistent-id"}
		},
	},

	// ── list-subagents / ErrSpawnNotFound ─────────────────────────────────
	{
		verb:    "list-subagents",
		errName: "ErrSpawnNotFound",
		seed: func(t *testing.T) (string, map[string]any) {
			t.Helper()
			_, dbPath := apitest.SeedErrSpawnNotFound(t)
			return filepath.Dir(dbPath), nil
		},
		params: func(_ map[string]any) map[string]any {
			return map[string]any{"instance_id": "nonexistent-id"}
		},
		cliArgv: func(_ map[string]any) []string {
			return []string{"list-subagents", "--instance-id", "nonexistent-id"}
		},
	},

	// ── send-keys / ErrSpawnNotInteractive ────────────────────────────────
	// Most representative send-keys error: state check fires before any
	// tmux interaction, so fake-tmux is not reached. The ended row is a
	// Codex agent's: a covered Claude row holds a Message in any state.
	{
		verb:    "send-keys",
		errName: "ErrSpawnNotInteractive",
		seed: func(t *testing.T) (string, map[string]any) {
			t.Helper()
			dbPath := filepath.Join(t.TempDir(), "state.db")
			if _, err := apitest.SeedSpawn(dbPath, "id-err-ni-1", store.StateEnded, "/tmp", "off", "", true, apitest.WithAgent("codex")); err != nil {
				t.Fatal(err)
			}
			return filepath.Dir(dbPath), nil
		},
		params: func(_ map[string]any) map[string]any {
			return map[string]any{
				"instance_id": "id-err-ni-1",
				"text":        "hello",
			}
		},
		cliArgv: func(_ map[string]any) []string {
			return []string{"send-keys",
				"--instance-id", "id-err-ni-1",
				"--text", "hello",
			}
		},
	},

	// ── read-pane / ErrSpawnNotFound ──────────────────────────────────────
	// Missing-row path: empty store + non-existent id. The tmux
	// capture-pane call is never reached.
	{
		verb:    "read-pane",
		errName: "ErrSpawnNotFound",
		seed: func(t *testing.T) (string, map[string]any) {
			t.Helper()
			_, dbPath := apitest.SeedErrSpawnNotFound(t)
			return filepath.Dir(dbPath), nil
		},
		params: func(_ map[string]any) map[string]any {
			return map[string]any{"instance_id": "nonexistent-id"}
		},
		cliArgv: func(_ map[string]any) []string {
			return []string{"read-pane", "--instance-id", "nonexistent-id"}
		},
	},

	// ── kill / ErrSpawnNotFound ───────────────────────────────────────────
	{
		verb:    "kill",
		errName: "ErrSpawnNotFound",
		seed: func(t *testing.T) (string, map[string]any) {
			t.Helper()
			_, dbPath := apitest.SeedErrSpawnNotFound(t)
			return filepath.Dir(dbPath), nil
		},
		params: func(_ map[string]any) map[string]any {
			return map[string]any{"instance_id": "nonexistent-id"}
		},
		cliArgv: func(_ map[string]any) []string {
			return []string{"kill", "--instance-id", "nonexistent-id"}
		},
	},

	// ── decide / ErrRelayModeOff ──────────────────────────────────────────
	// Most representative decide error: relay_mode check fires immediately
	// after the spawn lookup, before any permission-request DB access.
	{
		verb:    "decide",
		errName: "ErrRelayModeOff",
		seed: func(t *testing.T) (string, map[string]any) {
			t.Helper()
			_, dbPath := apitest.SeedErrRelayModeOff(t)
			return filepath.Dir(dbPath), nil
		},
		params: func(_ map[string]any) map[string]any {
			return map[string]any{
				"instance_id":   "id-err-rmo-1",
				"request_token": storefix.TestRequestTokenA,
				"decision":      "allow",
			}
		},
		cliArgv: func(_ map[string]any) []string {
			return []string{"decide",
				"--instance-id", "id-err-rmo-1",
				"--request-token", storefix.TestRequestTokenA,
				"--decision", "allow",
			}
		},
	},

	// ── decide / ErrNoOpenPermissionRequest ───────────────────────────────
	// relay_mode=on but no permission_requests row: the UPDATE finds no
	// target, the follow-up SELECT finds no row.
	{
		verb:    "decide",
		errName: "ErrNoOpenPermissionRequest",
		seed: func(t *testing.T) (string, map[string]any) {
			t.Helper()
			_, dbPath := apitest.SeedErrNoOpenPermissionRequest(t)
			return filepath.Dir(dbPath), nil
		},
		params: func(_ map[string]any) map[string]any {
			return map[string]any{
				"instance_id":   "id-err-nopr-1",
				"request_token": storefix.TestRequestTokenA,
				"decision":      "allow",
			}
		},
		cliArgv: func(_ map[string]any) []string {
			return []string{"decide",
				"--instance-id", "id-err-nopr-1",
				"--request-token", storefix.TestRequestTokenA,
				"--decision", "allow",
			}
		},
	},

	// ── decide / ErrAlreadyDecided ────────────────────────────────────────
	// relay_mode=on, row exists but decision already written: UPDATE
	// no-ops, follow-up SELECT finds non-NULL decision.
	// SeedErrAlreadyDecided pre-decides the row using TestRequestTokenA.
	{
		verb:    "decide",
		errName: "ErrAlreadyDecided",
		seed: func(t *testing.T) (string, map[string]any) {
			t.Helper()
			_, dbPath := apitest.SeedErrAlreadyDecided(t)
			return filepath.Dir(dbPath), nil
		},
		params: func(_ map[string]any) map[string]any {
			return map[string]any{
				"instance_id":   "id-err-ad-1",
				"request_token": storefix.TestRequestTokenA,
				"decision":      "deny",
			}
		},
		cliArgv: func(_ map[string]any) []string {
			return []string{"decide",
				"--instance-id", "id-err-ad-1",
				"--request-token", storefix.TestRequestTokenA,
				"--decision", "deny",
			}
		},
	},

	// ── decide / ErrRelayFallenBack ──────────────────────────────────────
	// relay_mode=on, row open but its relay window has elapsed: the guarded
	// UPDATE refuses the undeliverable row, the follow-up SELECT finds it open
	// (decision NULL) and outside the deliverability window. SeedErrRelayFallenBack
	// backdates created_at 48h past the default 86400s window (real clock).
	{
		verb:    "decide",
		errName: "ErrRelayFallenBack",
		seed: func(t *testing.T) (string, map[string]any) {
			t.Helper()
			_, dbPath := apitest.SeedErrRelayFallenBack(t)
			return filepath.Dir(dbPath), nil
		},
		params: func(_ map[string]any) map[string]any {
			return map[string]any{
				"instance_id":   "id-err-rfb-1",
				"request_token": storefix.TestRequestTokenA,
				"decision":      "allow",
			}
		},
		cliArgv: func(_ map[string]any) []string {
			return []string{"decide",
				"--instance-id", "id-err-rfb-1",
				"--request-token", storefix.TestRequestTokenA,
				"--decision", "allow",
			}
		},
	},

	// ── get-permission / ErrPermissionRequestNotFound ────────────────────
	// Token-only lookup against an empty store: GetPermissionRequestByToken
	// returns ErrPermissionRequestNotFound for any token that was never
	// written. The token is a valid UUIDv4 shape so any future format
	// validation at the CLI layer would still pass through to the store.
	{
		verb:    "get-permission",
		errName: "ErrPermissionRequestNotFound",
		seed: func(t *testing.T) (string, map[string]any) {
			t.Helper()
			dbPath := apitest.SeedEmptyStore(t)
			return filepath.Dir(dbPath), nil
		},
		params: func(_ map[string]any) map[string]any {
			return map[string]any{"request_token": storefix.TestRequestTokenA}
		},
		cliArgv: func(_ map[string]any) []string {
			return []string{"get-permission", "--request-token", storefix.TestRequestTokenA}
		},
	},

	// ── record-pane-answer / ErrPermissionRequestNotFound ────────────────
	// Token-only lookup against an empty store, as get-permission's row; as
	// and the hash are well formed, so the params pass their check first.
	{
		verb:    "record-pane-answer",
		errName: "ErrPermissionRequestNotFound",
		seed: func(t *testing.T) (string, map[string]any) {
			t.Helper()
			dbPath := apitest.SeedEmptyStore(t)
			return filepath.Dir(dbPath), nil
		},
		params: func(_ map[string]any) map[string]any {
			return map[string]any{"request_token": storefix.TestRequestTokenA, "as": "unknown", "expect_pane_sha256": zeroPaneHash}
		},
		cliArgv: func(_ map[string]any) []string {
			return []string{"record-pane-answer", "--request-token", storefix.TestRequestTokenA, "--as", "unknown",
				"--expect-pane-sha256", zeroPaneHash}
		},
	},

	// ── resume / ErrSpawnNotResumable ─────────────────────────────────────
	// Most representative resume error: state check fires before JSONL
	// stat or tmux new-session, so no filesystem dependency.
	{
		verb:    "resume",
		errName: "ErrSpawnNotResumable",
		seed: func(t *testing.T) (string, map[string]any) {
			t.Helper()
			_, dbPath := apitest.SeedErrSpawnNotResumable(t)
			return filepath.Dir(dbPath), nil
		},
		params: func(_ map[string]any) map[string]any {
			return resumeParams("id-err-nr-1")
		},
		cliArgv: func(_ map[string]any) []string {
			return resumeArgv("id-err-nr-1")
		},
	},

	// ── make-template / ErrTemplateNameUnsafe ────────────────────────────
	// Pure parameter validation: name "../evil" contains a path separator,
	// validated before EnsureTemplatesDir or any file I/O.
	{
		verb:    "make-template",
		errName: "ErrTemplateNameUnsafe",
		seed: func(t *testing.T) (string, map[string]any) {
			t.Helper()
			_, dbPath := apitest.SeedErrTemplateNameUnsafe(t)
			return filepath.Dir(dbPath), nil
		},
		params: func(_ map[string]any) map[string]any {
			return map[string]any{"name": "../evil"}
		},
		cliArgv: func(_ map[string]any) []string {
			return []string{"make-template", "--name", "../evil"}
		},
	},

	// ── make-template / ErrTemplateExists ────────────────────────────────
	// NOTE: ErrTemplateExists is intentionally absent from this table.
	// Its err_description embeds the absolute path of the pre-existing file
	// (e.g. "/tmp/TestXxx/002/.config/agent-director/templates/err-tmpl.toml"),
	// which differs between the CLI copy (homeDir1) and the Client copy
	// (homeDir2). Since Linux paths contain no ':', the prefix-match policy
	// cannot sidestep the homeDir-specific mismatch. ErrTemplateNameUnsafe
	// above already covers make-template for the TestErrorTableCoverage gate.

	// ── list / ErrListInvalidLabel ────────────────────────────────────────
	// Label "badlabel" lacks a '=' separator: the validator fires at the
	// API layer before any DB query.
	{
		verb:    "list",
		errName: "ErrListInvalidLabel",
		seed: func(t *testing.T) (string, map[string]any) {
			t.Helper()
			_, dbPath := apitest.SeedErrListInvalidLabel(t)
			return filepath.Dir(dbPath), nil
		},
		params: func(_ map[string]any) map[string]any {
			return map[string]any{"labels": []string{"badlabel"}}
		},
		cliArgv: func(_ map[string]any) []string {
			return []string{"list", "--label", "badlabel"}
		},
	},

	// ── pause / ErrSpawnNotPausable ───────────────────────────────────────
	// State check fires before any tmux interaction: pending-state spawns
	// are not pausable (only waiting-state spawns are).
	{
		verb:    "pause",
		errName: "ErrSpawnNotPausable",
		seed: func(t *testing.T) (string, map[string]any) {
			t.Helper()
			_, dbPath := apitest.SeedErrSpawnNotPausable(t)
			return filepath.Dir(dbPath), nil
		},
		params: func(_ map[string]any) map[string]any {
			return map[string]any{"instance_id": "id-err-np-1"}
		},
		cliArgv: func(_ map[string]any) []string {
			return []string{"pause", "--instance-id", "id-err-np-1"}
		},
	},

	// b.hb2 S1: invalid duration text is refused by both the CLI and this
	// harness's string-parameter adapter before the typed Go Expire call.
	{
		verb:    "expire",
		errName: "ErrInvalidFlags",
		seed: func(t *testing.T) (string, map[string]any) {
			t.Helper()
			return filepath.Dir(apitest.SeedEmptyStore(t)), nil
		},
		params: func(_ map[string]any) map[string]any {
			return map[string]any{"older_than": "nonsense"}
		},
		cliArgv: func(_ map[string]any) []string {
			return []string{"expire", "--older-than", "nonsense"}
		},
	},

	// ── find-missing / ErrProbeUnsupported ───────────────────────────────
	// No verb returns ErrProbeUnsupported any more, but the manifest still
	// lists it for find-missing (SR-1.7). The row must exist for
	// TestErrorTableCoverage; the skip hook skips it on every platform.
	{
		verb:    "find-missing",
		errName: "ErrProbeUnsupported",
		skip: func(t *testing.T) {
			t.Helper()
			t.Skip("find-missing no longer returns it; kept by SR-1.7")
		},
		seed: func(t *testing.T) (string, map[string]any) {
			t.Helper()
			dbPath := apitest.SeedEmptyStore(t)
			return filepath.Dir(dbPath), nil
		},
		params: func(_ map[string]any) map[string]any {
			return map[string]any{}
		},
		cliArgv: func(_ map[string]any) []string {
			return []string{"find-missing"}
		},
	}, // ── sweep / ErrProbeUnsupported ───────────────────────────────
	// No verb returns ErrProbeUnsupported any more, but the manifest still
	// lists it for sweep (SR-1.7). The row must exist for
	// TestErrorTableCoverage; the skip hook skips it on every platform.
	{
		verb:    "sweep",
		errName: "ErrProbeUnsupported",
		skip: func(t *testing.T) {
			t.Helper()
			t.Skip("sweep no longer returns it; kept by SR-1.7")
		},
		seed: func(t *testing.T) (string, map[string]any) {
			t.Helper()
			dbPath := apitest.SeedEmptyStore(t)
			return filepath.Dir(dbPath), nil
		},
		params: func(_ map[string]any) map[string]any {
			return map[string]any{}
		},
		cliArgv: func(_ map[string]any) []string {
			return []string{"sweep"}
		},
	},
}, spawnTmuxErrorCases...), killTmuxErrorCases...), paneTmuxErrorCases...),
	keysTmuxErrorCases...), resumeTmuxErrorCases...), busySendErrorCases...)

// ── lookup helper ─────────────────────────────────────────────────────────────

// lookupErrorCases returns all errorCase entries registered for verb.
// An empty slice means the verb has no error-path cases in the table;
// callers wanting the "at least one" guarantee should use
// TestErrorTableCoverage instead of inspecting this directly.
func lookupErrorCases(verb string) []errorCase {
	var out []errorCase
	for _, ec := range errorCases {
		if ec.verb == verb {
			out = append(out, ec)
		}
	}
	return out
}

// ── completeness guard ────────────────────────────────────────────────────────

func init() {
	// Build an index of callable verbs and their ErrorNames for O(1) lookup.
	type verbInfo struct {
		errNames []string
		errSet   map[string]bool
	}
	callableIndex := make(map[string]verbInfo)
	for _, v := range manifest.CallableVerbs() {
		info := verbInfo{
			errNames: v.ErrorNames,
			errSet:   make(map[string]bool, len(v.ErrorNames)),
		}
		for _, en := range v.ErrorNames {
			info.errSet[en] = true
		}
		callableIndex[v.Name] = info
	}

	// Validate every row: verb must be callable, errName must be in manifest.
	for _, ec := range errorCases {
		info, ok := callableIndex[ec.verb]
		if !ok {
			panic(fmt.Sprintf(
				"envelope_diff: errorCases: %q is not a callable verb", ec.verb))
		}
		if !info.errSet[ec.errName] {
			panic(fmt.Sprintf(
				"envelope_diff: errorCases: errName %q is not in manifest.ErrorNames for verb %q",
				ec.errName, ec.verb))
		}
	}

	// Assert every callable verb with ErrorNames has at least one row.
	covered := make(map[string]bool, len(errorCases))
	for _, ec := range errorCases {
		covered[ec.verb] = true
	}
	for _, v := range manifest.CallableVerbs() {
		if len(v.ErrorNames) == 0 {
			continue
		}
		if !covered[v.Name] {
			panic(fmt.Sprintf(
				"envelope_diff: errorCases: callable verb %q has ErrorNames %v but no row in errorCases; add a row or a skip hook",
				v.Name, v.ErrorNames))
		}
	}
}
