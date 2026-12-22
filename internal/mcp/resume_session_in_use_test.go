package mcp_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
	"github.com/google/uuid"
)

// b.rdy: MCP uses the same ErrSessionInUse details as the CLI at -32000.
func TestResumeSessionInUseMCP(t *testing.T) {
	e := newEnv(t)
	id, holder, session := "resume-"+uuid.NewString(), "holder-"+uuid.NewString(), "session-"+uuid.NewString()
	for _, row := range []struct{ id, state string }{{id, store.StateEnded}, {holder, store.StateWorking}} {
		if _, err := apitest.SeedSpawn(e.storePath, row.id, row.state, t.TempDir(), "off", session, false); err != nil {
			t.Fatal(err)
		}
	}
	before := readColumns(t, e.storePath, id)
	resp := callTool(t, e.d, "resume", paramJSON(t, map[string]any{"instance_id": id, "delivery": "typed"}))
	data := toolErrorData(t, resp)
	if resp.Error.Code != -32000 || data.ErrName != "ErrSessionInUse" {
		t.Errorf("error=%+v; want -32000 ErrSessionInUse", resp.Error)
	}
	raw, err := json.Marshal(data.ErrDetails)
	if err != nil {
		t.Fatal(err)
	}
	var details map[string]string
	if err := json.Unmarshal(raw, &details); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"session_id": session, "holder_instance_id": holder, "holder_state": store.StateWorking}
	if !reflect.DeepEqual(details, want) {
		t.Errorf("err_details=%s; want %v", raw, want)
	}
	if after := readColumns(t, e.storePath, id); !reflect.DeepEqual(after, before) {
		t.Errorf("refusal changed target: %+v", after)
	}
	if len(e.rec.Calls())+len(e.rec.SocketCalls()) != 0 {
		t.Error("early refusal reached tmux")
	}
}

// b.nnp: real tools/call dispatch must select the Source, preserving Target options.
func TestResumeFromMCP(t *testing.T) {
	for _, selection := range []string{"adopt", "absent", "empty", "self"} {
		t.Run(selection, func(t *testing.T) {
			e := newEnv(t)
			cwd := t.TempDir()
			id, source := "target-"+uuid.NewString(), "source-雪 "+uuid.NewString()
			paths := map[string]string{}
			for _, row := range []string{id, source} {
				paths[row] = apitest.SeedJsonlUnder(t, filepath.Join(os.Getenv("HOME"), ".claude"), cwd, "session-"+row)
				if _, err := apitest.SeedSpawn(e.storePath, row, store.StateEnded, cwd, "off", "session-"+row, false,
					apitest.WithTmuxSocket(e.socket), apitest.WithNoPreTrust(), apitest.WithJsonlPath(paths[row])); err != nil {
					t.Fatal(err)
				}
				if err := apitest.SeedClaudeLaunchRoute(e.storePath, row, os.Getenv("HOME")); err != nil {
					t.Fatal(err)
				}
			}
			before := resumeMCPFacts(t, e, source)
			params := map[string]any{"instance_id": id, "delivery": "busy_send", "allow": []string{"Read(./雪 space/**)"}, "send_mode": "steer_turn", "confirmed_delivery": false, "confirm_from_transcripts": true}
			selected := id
			switch selection {
			case "adopt":
				selected = source
				params["resume_from"] = source
				// Omitted defaults retain the Target's conversation settings;
				// the other selections exercise explicit per-call transport.
				if err := apitest.SeedBusySendDefaults(e.storePath, id, store.BusySendAgentDefaults{SendMode: "steer_turn", ConfirmFromTranscripts: true}); err != nil {
					t.Fatal(err)
				}
				delete(params, "send_mode")
				delete(params, "confirmed_delivery")
				delete(params, "confirm_from_transcripts")
			case "empty":
				params["resume_from"] = ""
			case "self":
				params["resume_from"] = id
			}
			obj := callToolText(t, e.d, "resume", paramJSON(t, params))
			if len(obj) != 2 || string(obj["instance_id"]) != fmt.Sprintf("%q", id) || string(obj["pre_trust"]) != `"skipped"` {
				t.Fatalf("result=%v", obj)
			}
			row := readColumns(t, e.storePath, id)
			if row.State != store.StatePending || row.SessionID != "session-"+selected || row.JSONLPath != paths[selected] {
				t.Fatalf("selected row=%+v", row)
			}
			if after := resumeMCPFacts(t, e, source); !reflect.DeepEqual(after, before) {
				t.Fatal("resume changed Source")
			}
			creates := e.rec.SocketCallsOf(tmux.CallCreate)
			if len(creates) != 1 {
				t.Fatalf("got %d creates; want 1 (calls withheld: they name the Account Folder)", len(creates))
			}
			argv := creates[0].Command
			if got := apitest.ResumeSelectors(argv); !slices.Equal(got, []string{"session-" + selected}) {
				t.Fatalf("resume selectors=%q; want only session-%s (argv withheld)", got, selected)
			}
			at := slices.Index(argv, "--settings")
			var settings struct{ Permissions struct{ Allow []string } }
			if at < 0 || at+1 >= len(argv) || json.Unmarshal([]byte(argv[at+1]), &settings) != nil || !slices.Equal(settings.Permissions.Allow, []string{"Read(./雪 space/**)"}) {
				t.Fatalf("settings allow=%q; want the selected CWD only (argv withheld)", settings.Permissions.Allow)
			}
			busy, err := apitest.ReadBusySendFacts(e.storePath, id)
			if err != nil {
				t.Fatal(err)
			}
			if busy.Coverage != store.BusySendCovered || len(busy.Conversations) != 1 || busy.Conversations[0].Defaults != (store.BusySendAgentDefaults{SendMode: "steer_turn", ConfirmFromTranscripts: true}) {
				t.Fatalf("Target defaults=%+v", busy)
			}
		})
	}
}

// E8/E9 wire observations complement the API's transactional/race coverage.
func TestResumeFromMCPRefusals(t *testing.T) {
	for _, kind := range []string{"holder", "mismatch", "session is not a row", "no source session", "empty source transcript", "source launch not gone", "target failure"} {
		t.Run(kind, func(t *testing.T) {
			e := newEnv(t)
			cwd := t.TempDir()
			id, source, session := "target-"+uuid.NewString(), "source-"+uuid.NewString(), uuid.NewString()
			opts := []apitest.SpawnOption{apitest.WithTmuxSocket(e.socket), apitest.WithNoPreTrust()}
			if _, err := apitest.SeedSpawn(e.storePath, id, store.StateEnded, cwd, "off", "", false, opts...); err != nil {
				t.Fatal(err)
			}
			if err := apitest.SeedClaudeLaunchRoute(e.storePath, id, os.Getenv("HOME")); err != nil {
				t.Fatal(err)
			}
			from, sourceCWD, sourceSession := source, cwd, session
			wantName := "ErrSpawnNotFound"
			want := map[string]any{"resume_from": source}
			sourceOpts := slices.Clone(opts)
			switch kind {
			case "holder":
				wantName = "ErrSessionInUse"
				want = map[string]any{"resume_from": source, "session_id": session, "holder_instance_id": "a-holder", "holder_state": "check_permission"}
				for _, holder := range []string{"z-holder", "a-holder"} {
					if _, err := apitest.SeedSpawn(e.storePath, holder, store.StateCheckPermission, cwd, "off", session, false); err != nil {
						t.Fatal(err)
					}
				}
			case "mismatch":
				wantName = "ErrResumeFromMismatch"
				want["differs"] = []any{"agent", "cwd", "account_folder"}
				sourceCWD = filepath.Join(cwd, "private-workspace")
				sourceOpts = append(sourceOpts, apitest.WithAgent("codex"), apitest.WithExtraEnv(map[string]string{"HOME": filepath.Join(cwd, "private-account"), "PRIVATE_TOKEN": "secret-canary"}))
			case "session is not a row":
				from = session
				want["resume_from"] = session
			case "no source session":
				wantName = "ErrNoSessionId"
				sourceSession = ""
			case "empty source transcript":
				wantName = "ErrJsonlMissing"
				want["cause"] = "transcript_empty"
				if err := os.Truncate(apitest.SeedJsonl(t, cwd, session), 0); err != nil {
					t.Fatal(err)
				}
			case "source launch not gone":
				wantName = "ErrSpawnNotResumable"
				want["cause"] = "resume_from_launch_not_gone"
				sourceOpts = append(sourceOpts, apitest.WithJsonlPath(apitest.SeedJsonl(t, cwd, session)), apitest.WithTmuxSessionName("invalid\nname"))
			case "target failure":
				id = "absent-target"
				want = nil
			}
			if _, err := apitest.SeedSpawn(e.storePath, source, store.StateEnded, sourceCWD, "off", sourceSession, false, sourceOpts...); err != nil {
				t.Fatal(err)
			}
			if kind != "mismatch" { // the mismatch Source is a Codex row, which records no home
				if err := apitest.SeedClaudeLaunchRoute(e.storePath, source, os.Getenv("HOME")); err != nil {
					t.Fatal(err)
				}
			}
			before := resumeMCPFacts(t, e, source)
			if kind != "target failure" {
				before = append(before, resumeMCPFacts(t, e, id)...)
			}
			resp := callTool(t, e.d, "resume", paramJSON(t, map[string]any{"instance_id": id, "resume_from": from, "delivery": "typed"}))
			data := toolErrorData(t, resp)
			if resp.Error.Code != -32000 || data.ErrName != wantName || data.ErrDescription == "" || (want == nil && data.ErrDetails != nil) || (want != nil && !reflect.DeepEqual(data.ErrDetails, want)) {
				t.Fatalf("response=%+v data=%+v; want %s %+v", resp, data, wantName, want)
			}
			raw, err := json.Marshal(resp.Error.Data)
			if err != nil {
				t.Fatal(err)
			}
			if want == nil && strings.Contains(string(raw), `"err_details"`) {
				t.Fatal("Target refusal acquired details")
			}
			if kind == "mismatch" {
				for _, private := range []string{cwd, "secret-canary", "PRIVATE_TOKEN"} {
					if strings.Contains(string(raw), private) {
						t.Fatalf("mismatch leaked %q", private)
					}
				}
			}
			after := resumeMCPFacts(t, e, source)
			if kind != "target failure" {
				after = append(after, resumeMCPFacts(t, e, id)...)
			}
			if !reflect.DeepEqual(after, before) {
				t.Fatal("refusal changed row/history/busy-send facts")
			}
			if len(e.rec.SocketCallsOf(tmux.CallCreate)) != 0 {
				t.Fatal("refusal created a launch")
			}
		})
	}
}

// Changed-source and delegated-runtime behavior is exercised by the API
// sibling; this mapper check owns only the complete JSON-RPC detail shapes.
func TestResumeFromMCPNotResumableEnvelope(t *testing.T) {
	for _, details := range []api.NotResumableDetails{
		{Cause: "covering_version_unavailable", Provider: "claude"},
		{Cause: "covering_version_lacks_resume_from", Provider: "claude", ResumeFrom: "source"},
		{Cause: "resume_from_changed", ResumeFrom: "source"},
		{Cause: "resume_from_launch_not_gone", ResumeFrom: "source"},
	} {
		t.Run(details.Cause, func(t *testing.T) {
			d := &fakeDispatcher{err: &api.DetailedError{Err: api.ErrSpawnNotResumable, Details: details}}
			resp := callTool(t, d, "resume", `{"instance_id":"target","resume_from":"source"}`)
			data := toolErrorData(t, resp)
			want := map[string]any{"cause": details.Cause}
			if details.Provider != "" {
				want["provider"] = details.Provider
			}
			if details.ResumeFrom != "" {
				want["resume_from"] = details.ResumeFrom
			}
			if resp.Error.Code != -32000 || data.ErrName != "ErrSpawnNotResumable" || !reflect.DeepEqual(data.ErrDetails, want) {
				t.Fatalf("error=%+v data=%+v", resp.Error, data)
			}
		})
	}
}

func resumeMCPFacts(t *testing.T, e *mcpEnv, id string) []any {
	t.Helper()
	history, err := apitest.ReadSessionHistoryAllLives(e.storePath, id)
	if err != nil {
		t.Fatal(err)
	}
	busy, err := apitest.ReadBusySendFacts(e.storePath, id)
	if err != nil {
		t.Fatal(err)
	}
	return []any{readColumns(t, e.storePath, id), history, busy}
}
