package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

const (
	claudeTurnSession = "11111111-1111-4111-8111-111111111111"
	claudeTurnPrompt  = "22222222-2222-4222-8222-222222222222"
	claudeTurnNext    = "55555555-5555-4555-8555-555555555555"
)

// claudeTurnFixture derives synthetic variants from the scrubbed 2.1.335
// captured shape; nil preserves the captured structure and bookkeeping.
func claudeTurnFixture(t *testing.T, edit func([]map[string]any)) []byte {
	t.Helper()
	raw, err := os.ReadFile("testdata/claude_turn/prompt-too-long.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	var records []map[string]any
	for _, line := range bytes.Split(bytes.TrimSpace(raw), []byte("\n")) {
		var record map[string]any
		if err := json.Unmarshal(line, &record); err != nil {
			t.Fatal(err)
		}
		records = append(records, record)
	}
	if edit != nil {
		edit(records)
	}
	var out bytes.Buffer
	for _, record := range records {
		if err := json.NewEncoder(&out).Encode(record); err != nil {
			t.Fatal(err)
		}
	}
	return out.Bytes()
}

func claudeTurnError(records []map[string]any) map[string]any {
	for _, r := range records {
		if r["type"] == "assistant" {
			return r
		}
	}
	panic("captured fixture has no assistant")
}

func writeClaudeTurn(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// startClaudeTurn uses the actual decoder/owner gate/start write, so a future
// prompt_id implementation cannot be bypassed by direct store seeding.
func startClaudeTurn(t *testing.T, e *killEnv, id, path, prompt, text string) {
	t.Helper()
	fields := map[string]any{"transcript_path": path, "prompt": text}
	if prompt != "" {
		fields["prompt_id"] = prompt
	}
	if err := fireClaudeHook(t, e, id, claudeTurnSession, "UserPromptSubmit", fields, nil); err != nil {
		t.Fatal(err)
	}
	if got := mustGetSpawnState(t, e.st, id); got != store.StateWorking {
		t.Fatalf("start hook state = %s; want working", got)
	}
}

func seedClaudeTurn(t *testing.T, e *killEnv, data []byte, prompt string, opts ...apitest.SpawnOption) (killRow, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), claudeTurnSession+".jsonl")
	writeClaudeTurn(t, path, data)
	r := e.seedRow(t, killRowSpec{SessionID: claudeTurnSession, Opts: append([]apitest.SpawnOption{apitest.WithJsonlPath(path)}, opts...)})
	startClaudeTurn(t, e, r.ID, path, prompt, "fixture prompt")
	return r, path
}

// b.x5p, review blocker 1: history before a fresh correlated prompt cannot
// veto its complete terminal chain. The in-turn boundary negative stays below.
func TestClaudeTurnRecoveryAfterHistory(t *testing.T) {
	t.Parallel()
	for _, subtype := range []string{"turn_duration", "compact_boundary"} {
		t.Run(subtype, func(t *testing.T) {
			t.Parallel()
			data := claudeTurnFixture(t, func(rs []map[string]any) {
				for i, prompt := range rs {
					if prompt["type"] != "user" {
						continue
					}
					const historical = "99999999-9999-4999-8999-999999999999"
					// Replace the pre-prompt dequeue bookkeeping slot, keeping
					// startup -> history -> fresh prompt parent links consistent.
					rs[i-1] = map[string]any{"type": "system", "subtype": subtype,
						"uuid": historical, "parentUuid": prompt["parentUuid"],
						"sessionId": claudeTurnSession, "version": "2.1.335",
						"isSidechain": false, "durationMs": 10}
					prompt["parentUuid"] = historical
					break
				}
			})
			e := newKillEnv(t)
			r, _ := seedClaudeTurn(t, e, data, claudeTurnPrompt)
			c, _ := e.client(t)
			got, err := c.Status(r.ID)
			if err != nil || got.State != store.StateWaiting || got.Confirmations.State.Source == nil || *got.Confirmations.State.Source != "transcript" {
				t.Fatalf("qualified turn after %s = %s, %+v, %v; want waiting/transcript", subtype, got.State, got.Confirmations.State, err)
			}
		})
	}
}

// b.x5p, review blocker 2: both permission-repair entry points must retain
// the same-turn or permission-held new prompt for a later terminal error.
func TestClaudeTurnRecoveryAfterPermissionRepair(t *testing.T) {
	t.Parallel()
	for _, entry := range []string{"same-life", "active-checks"} {
		for _, turn := range []string{"same-turn", "held-new-start"} {
			t.Run(entry+"/"+turn, func(t *testing.T) {
				t.Parallel()
				e := newKillEnv(t)
				// No terminal evidence exists until after permission repair.
				r, path := seedClaudeTurn(t, e, nil, claudeTurnPrompt, apitest.WithRelayMode("on"))
				if applied := storefix.ApplyAgentHook(t, e.st, r.ID, "PermissionRequest", claudeTurnSession); !applied.Applied {
					t.Fatalf("permission state write = %+v", applied)
				}
				// The relay hook has gone and its finite wait has ended; the
				// dialog itself still holds the row until proof below.
				at := e.clock.Now()
				request, err := apitest.SeedPermissionRequest(e.dbPath, r.ID, "Bash",
					apitest.PermissionTimes(at, at, at, at, time.Time{}, ""))
				if err != nil {
					t.Fatal(err)
				}
				wantPrompt, wantStarts := claudeTurnPrompt, int64(1)
				if turn == "held-new-start" {
					wantPrompt, wantStarts = claudeTurnNext, 2
					if err := fireClaudeHook(t, e, r.ID, claudeTurnSession, "UserPromptSubmit",
						map[string]any{"prompt_id": wantPrompt, "prompt": "new held prompt", "transcript_path": path}, nil); err != nil {
						t.Fatal(err)
					}
				}
				before, err := e.st.GetSpawn(r.ID)
				if err != nil || before.State != store.StateCheckPermission || before.TurnStarts != wantStarts {
					t.Fatalf("before repair = %s, starts %d, %v; want check_permission/%d", before.State, before.TurnStarts, err, wantStarts)
				}
				if err := apitest.SetPermissionFacts(e.dbPath, request.RequestID, apitest.PermissionProof(e.clock.Now())); err != nil {
					t.Fatal(err)
				}
				c, _ := e.client(t)
				if entry == "same-life" {
					state, result, err := e.st.RepairCheckPermissionIfSameLife(r.ID, before.Snapshot)
					if err != nil || result != store.CondApplied || state != store.StateWorking {
						t.Fatalf("same-life repair = %s, %v, %v; want working/applied", state, result, err)
					}
				} else {
					// Client Status reaches RepairCheckPermissionSample through
					// Active Checks, with actual sampled request facts.
					got, err := c.Status(r.ID)
					if err != nil || got.State != store.StateWorking {
						t.Fatalf("active-checks repair = %s, %v; want working", got.State, err)
					}
				}
				after, err := e.st.GetSpawn(r.ID)
				if err != nil || after.State != store.StateWorking || after.PermissionEpoch != before.PermissionEpoch+1 || after.TurnStarts != wantStarts || after.StateConfirmation(store.SettleRead{}).Source != store.EvidenceStore {
					t.Fatalf("repaired row = %+v, %v; want same turn, advanced permission epoch and store confirmation", after, err)
				}
				samples, err := e.st.ClaudeTurnSamples(r.ID)
				if err != nil || len(samples) != 1 || samples[0].PromptID != wantPrompt || samples[0].TurnStarts != wantStarts {
					t.Errorf("repair lost current prompt %s/%d: samples=%+v, %v", wantPrompt, wantStarts, samples, err)
				}
				data := bytes.ReplaceAll(claudeTurnFixture(t, nil), []byte(claudeTurnPrompt), []byte(wantPrompt))
				writeClaudeTurn(t, path, data)
				got, err := c.Get(r.ID)
				if err != nil || got.State != store.StateWaiting || got.Confirmations.State.Source == nil || *got.Confirmations.State.Source != "transcript" {
					t.Fatalf("later terminal error after permission repair = %s, %+v, %v; want waiting/transcript", got.State, got.Confirmations.State, err)
				}
			})
		}
	}
}

// b.5to/b.x5p merge: transcript recovery reports a turn boundary, but supplies
// no hook proof that an observational permission prompt disappeared.
func TestClaudeTurnRecoveryRetainsRelayOffPrompts(t *testing.T) {
	t.Parallel()
	e := newKillEnv(t)
	r, path := seedClaudeTurn(t, e, nil, claudeTurnPrompt, apitest.WithRelayMode("off"))
	// An eligible main prompt must precede the proof cut; neither child
	// attribution nor the conservative same-second exclusion may save it.
	want := familySeedOffPrompt(t, e.st, e.dbPath, r.ID, "Bash", `{"command":"ls"}`, "", e.clock.Now().Add(-2*time.Second))
	startClaudeTurn(t, e, r.ID, path, claudeTurnPrompt, "fixture prompt")
	writeClaudeTurn(t, path, claudeTurnFixture(t, nil))
	c, _ := e.client(t)
	got, err := c.Get(r.ID)
	if err != nil || got.State != store.StateWaiting || got.Confirmations.State.Source == nil || *got.Confirmations.State.Source != "transcript" {
		t.Fatalf("transcript recovery = %+v, %v; want waiting/transcript", got, err)
	}
	assertOffRecords(t, e.dbPath, r.ID, 1)
	if actual := jsonOf(t, got.OutstandingPrompts); actual != jsonOf(t, []api.OutstandingPrompt{want}) {
		t.Fatalf("main relay-off prompt after transcript recovery = %s; want %s", actual, jsonOf(t, []api.OutstandingPrompt{want}))
	}
}

// b.x5p: each public operation must itself perform the first recovery.
// A list's working filter fixes membership before that recovery changes it.
func TestClaudeTurnSharedRecoveryFirstCall(t *testing.T) {
	t.Parallel()
	for _, code := range []string{"prompt_too_long", "autocompact_thrashing"} {
		for _, verb := range []string{"status", "get", "get-many", "list", "sweep", "find-missing"} {
			t.Run(code+"/"+verb, func(t *testing.T) {
				t.Parallel()
				e := newKillEnv(t)
				data := claudeTurnFixture(t, func(rs []map[string]any) {
					r := claudeTurnError(rs)
					r["apiError"] = code
					if code == "autocompact_thrashing" {
						r["apiErrorParams"] = map[string]any{"count": 3}
					}
				})
				r, _ := seedClaudeTurn(t, e, data, claudeTurnPrompt)
				before, err := e.st.GetSpawn(r.ID)
				if err != nil {
					t.Fatal(err)
				}
				c, _ := e.client(t)
				var state string
				var confirmation api.Confirmation
				var lastErrored *bool
				switch verb {
				case "status":
					got, callErr := c.Status(r.ID)
					err = callErr
					state, confirmation = got.State, got.Confirmations.State
				case "get":
					got, callErr := c.Get(r.ID)
					err = callErr
					state, confirmation, lastErrored = got.State, got.Confirmations.State, got.LastTurnErrored
				case "get-many":
					got, callErr := c.GetMany([]string{r.ID})
					err = callErr
					if len(got.Spawns) != 1 || len(got.NotFound) != 0 {
						t.Fatalf("get-many = %+v, %v", got, err)
					}
					state, confirmation, lastErrored = got.Spawns[0].State, got.Spawns[0].Confirmations.State, got.Spawns[0].LastTurnErrored
				case "list":
					got, callErr := c.List(api.ListParams{State: []string{store.StateWorking}, Limit: 1})
					err = callErr
					if len(got.Spawns) != 1 || got.Spawns[0].InstanceID != r.ID {
						t.Fatalf("fixed list membership = %+v, %v", got, err)
					}
					state = got.Spawns[0].State
				case "sweep", "find-missing":
					var got api.SweepResult
					if verb == "sweep" {
						got, err = c.Sweep(context.Background())
					} else {
						got, err = c.FindMissing(context.Background())
					}
					if got.Count != 0 || len(got.IDs) != 0 || len(got.Checks) != 1 || got.Checks[0].Completion != "complete" {
						t.Fatalf("sweep accounting = %+v, %v", got, err)
					}
					state, confirmation = got.Checks[0].State, got.Checks[0].Confirmations.State
				}
				if err != nil {
					t.Fatal(err)
				}
				after, err := e.st.GetSpawn(r.ID)
				if err != nil || after.State != store.StateWaiting || after.FamilyState != store.StateWaiting || !after.LastSeenAt.Equal(before.LastSeenAt) {
					t.Errorf("durable recovery state/family = %s/%s, last_seen unchanged = %t, err = %v", after.State, after.FamilyState, after.LastSeenAt.Equal(before.LastSeenAt), err)
				}
				if verb == "list" {
					// SR-8.4: prove list stored the recovery before get reads its
					// Full Row details. No lifecycle event intervenes.
					stored := after.StateConfirmation(store.SettleRead{})
					if stored.Status != store.ConfirmationConfirmed || stored.Source != store.EvidenceTranscript {
						t.Fatalf("before get: list's stored state confirmation = %+v; want confirmed/transcript", stored)
					}
					// This existing narrow seam omits ClaudeTurnSamples and
					// EndClaudeTurnSample; clearing Procs alone cannot fence recovery.
					got, callErr := api.Get(&narrowRecoveryStore{s: e.reads()}, api.RelayView{Now: e.clock.Now}, r.ID)
					if callErr != nil || got.State != state {
						t.Fatalf("passive get after list = %s, %v; want %s", got.State, callErr, state)
					}
					confirmation, lastErrored = got.Confirmations.State, got.LastTurnErrored
				}
				if state != store.StateWaiting || confirmation.Source == nil || *confirmation.Source != "transcript" || lastErrored != nil {
					t.Errorf("first %s = %s, confirmation %+v, last_turn_errored %v; want waiting/transcript/null", verb, state, confirmation, lastErrored)
				}
			})
		}
	}
}

// b.x5p: every unqualified or uncorrelated observation remains unknown. In
// particular, B's committed start must fence A's still-terminal transcript.
func TestClaudeTurnUnknownEvidence(t *testing.T) {
	t.Parallel()
	for _, name := range []string{
		"other prompt", "missing hook prompt", "B started before transcript append", "sidechain", "agent attributed", "API status", "other error", "no error code", "not API error", "ordinary model", "nonzero usage", "nonzero nested usage", "no no-tool stamp", "had tools", "tool call", "later assistant", "later tool", "broken chain", "checkpoint mismatch", "compaction boundary", "different session", "unsupported version", "partial line", "missing file", "unreadable file", "nonregular file", "oversized chain",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newKillEnv(t)
			data := claudeTurnFixture(t, func(rs []map[string]any) {
				r := claudeTurnError(rs)
				message := r["message"].(map[string]any)
				switch name {
				case "other prompt":
					for _, v := range rs {
						if v["type"] == "user" {
							v["promptId"], v["turnPromptId"] = claudeTurnNext, claudeTurnNext
						}
					}
				case "sidechain":
					r["isSidechain"] = true
				case "agent attributed":
					r["agentId"] = "child-agent"
				case "API status":
					r["apiErrorStatus"] = 400
				case "other error":
					r["apiError"] = "overloaded"
				case "no error code":
					delete(r, "apiError")
				case "not API error":
					r["isApiErrorMessage"] = false
				case "ordinary model":
					message["model"] = "claude-opus-4-6"
				case "nonzero usage":
					message["usage"].(map[string]any)["output_tokens"] = 1
				case "nonzero nested usage":
					message["usage"].(map[string]any)["server_tool_use"] = map[string]any{"web_search_requests": 1}
				case "no no-tool stamp":
					delete(r, "failedResponseHadNoToolCall")
				case "had tools":
					r["failedResponseHadNoToolCall"] = false
				case "tool call":
					message["content"] = []any{map[string]any{"type": "tool_use", "id": "tool-1", "name": "Bash", "input": map[string]any{}}}
				case "later assistant", "later tool":
					// Reuse a trailing bookkeeping slot for a complete continuation.
					v := rs[len(rs)-1]
					v["type"], v["uuid"], v["parentUuid"], v["isSidechain"], v["version"] = "assistant", claudeTurnNext, r["uuid"], false, "2.1.335"
					v["message"] = map[string]any{"role": "assistant", "model": "claude-opus-4-6", "content": []any{map[string]any{"type": "text", "text": "continuing"}}}
					if name == "later tool" {
						v["type"] = "user"
						v["message"] = map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "tool-1", "content": "result"}}}
					}
				case "broken chain":
					r["parentUuid"] = claudeTurnNext
				case "checkpoint mismatch":
					for _, v := range rs {
						if v["type"] == "last-prompt" {
							v["leafUuid"] = claudeTurnNext
						}
					}
				case "compaction boundary":
					for _, v := range rs {
						if a, ok := v["attachment"].(map[string]any); ok && a["type"] == "prompt_snapshot" {
							v["type"], v["subtype"] = "system", "compact_boundary"
						}
					}
				case "different session":
					for _, v := range rs {
						v["sessionId"] = claudeTurnNext
						if _, ok := v["session_id"]; ok {
							v["session_id"] = claudeTurnNext
						}
					}
				case "unsupported version":
					r["version"] = "2.1.280"
				case "oversized chain":
					for _, v := range rs {
						if a, ok := v["attachment"].(map[string]any); ok && a["type"] == "prompt_snapshot" {
							a["systemPrompt"] = []any{strings.Repeat("x", 2<<20)}
						}
					}
				}
			})
			prompt := claudeTurnPrompt
			if name == "missing hook prompt" {
				prompt = ""
			}
			r, path := seedClaudeTurn(t, e, data, prompt)
			switch name {
			case "B started before transcript append":
				startClaudeTurn(t, e, r.ID, path, claudeTurnNext, "B not persisted yet")
			case "partial line":
				writeClaudeTurn(t, path, append(data, []byte(`{"type":"assistant"`)...))
			case "missing file", "nonregular file":
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if name == "nonregular file" {
					if err := os.Mkdir(path, 0o700); err != nil {
						t.Fatal(err)
					}
				}
			case "unreadable file":
				if err := os.Chmod(path, 0); err != nil {
					t.Fatal(err)
				}
			}
			c, _ := e.client(t)
			got, err := c.Get(r.ID)
			if err != nil || got.State != store.StateWorking || got.LastTurnErrored != nil {
				t.Fatalf("unqualified evidence = %s, last_turn_errored %v, %v; want working/null", got.State, got.LastTurnErrored, err)
			}
			if got := mustGetSpawnState(t, e.st, r.ID); got != store.StateWorking {
				t.Fatalf("unqualified evidence changed raw state to %s", got)
			}
		})
	}
}

// b.x5p: the cap bounds the tail, not the whole file. Old history can exceed
// 1 MiB when the current prompt and complete terminal chain still fit in it.
func TestClaudeTurnLargeHistory(t *testing.T) {
	t.Parallel()
	history, err := json.Marshal(map[string]any{"type": "progress", "padding": strings.Repeat("x", 2<<20)})
	if err != nil {
		t.Fatal(err)
	}
	data := append(append(history, '\n'), claudeTurnFixture(t, nil)...)
	e := newKillEnv(t)
	r, _ := seedClaudeTurn(t, e, data, claudeTurnPrompt)
	c, _ := e.client(t)
	got, err := c.Get(r.ID)
	if err != nil || got.State != store.StateWaiting || got.Confirmations.State.Source == nil || *got.Confirmations.State.Source != "transcript" {
		t.Fatalf("bounded tail in large history = %s, %+v, %v; want waiting/transcript", got.State, got.Confirmations.State, err)
	}
}

// b.x5p: list selection is fixed before checks, and selecting only a parent
// must not inspect or recover its children's transcripts.
func TestClaudeTurnListFixedSelection(t *testing.T) {
	t.Parallel()
	e := newKillEnv(t)
	parent, _ := seedClaudeTurn(t, e, claudeTurnFixture(t, nil), claudeTurnPrompt)
	child, _ := seedClaudeTurn(t, e, claudeTurnFixture(t, nil), claudeTurnPrompt)
	other, _ := seedClaudeTurn(t, e, claudeTurnFixture(t, nil), claudeTurnPrompt)
	if err := apitest.SeedParentChild(e.dbPath, parent.ID, child.ID); err != nil {
		t.Fatal(err)
	}
	c, _ := e.client(t)
	got, err := c.List(api.ListParams{TmuxSessionName: parent.Name, State: []string{store.StateWorking}, Limit: 1})
	if err != nil || len(got.Spawns) != 1 || got.Spawns[0].InstanceID != parent.ID || got.Spawns[0].State != store.StateWaiting {
		t.Errorf("parent-only list = %+v, %v; want recovered parent alone", got, err)
	}
	for _, id := range []string{child.ID, other.ID} {
		if got := mustGetSpawnState(t, e.st, id); got != store.StateWorking {
			t.Errorf("unselected %s state = %s; want working", id, got)
		}
	}
	// The selected working row stays in this limited result after recovery;
	// the other working row cannot be pulled in to fill the limit afterward.
	selected, err := e.st.ListSpawns(store.ListFilters{State: []string{store.StateWorking}, Limit: 1})
	if err != nil || len(selected) != 1 {
		t.Fatalf("select limited row: %+v, %v", selected, err)
	}
	got, err = c.List(api.ListParams{State: []string{store.StateWorking}, Limit: 1})
	if err != nil || len(got.Spawns) != 1 || got.Spawns[0].InstanceID != selected[0].InstanceID || got.Spawns[0].State != store.StateWaiting {
		t.Errorf("limited fixed membership = %+v, %v; selected %+v", got, err, selected)
	}
	for _, id := range []string{child.ID, other.ID} {
		if id != selected[0].InstanceID && mustGetSpawnState(t, e.st, id) != store.StateWorking {
			t.Errorf("limited list recovered unselected %s", id)
		}
	}
}
