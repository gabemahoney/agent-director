package main_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
	"github.com/google/uuid"
)

// b.rdy: the real CLI must expose the definite refusal as exit 1 and the
// complete error envelope, even when the target transcript is unavailable.
func TestResumeSessionInUseCLI(t *testing.T) {
	home := t.TempDir()
	id, holder, session := "resume-"+uuid.NewString(), "holder-"+uuid.NewString(), "session-"+uuid.NewString()
	for i, row := range []struct{ id, state string }{{id, store.StateEnded}, {holder, store.StateWorking}} {
		if _, err := apitest.SeedSpawn(stateDB(home), row.id, row.state, t.TempDir(), "off", session, i == 0); err != nil {
			t.Fatal(err)
		}
	}
	before := rowColumns(t, home, id)
	got := cliErrorEnvelope(t, home, "resume", "--instance-id", id, "--delivery", "typed")
	if string(got["err_name"]) != `"ErrSessionInUse"` {
		t.Errorf("err_name=%s; want ErrSessionInUse", got["err_name"])
	}
	var details map[string]string
	if err := json.Unmarshal(got["err_details"], &details); err != nil {
		t.Fatalf("err_details=%s: %v", got["err_details"], err)
	}
	want := map[string]string{"session_id": session, "holder_instance_id": holder, "holder_state": store.StateWorking}
	if !reflect.DeepEqual(details, want) {
		t.Errorf("err_details=%v; want %v", details, want)
	}
	if after := rowColumns(t, home, id); !reflect.DeepEqual(after, before) {
		t.Errorf("refusal changed target: %+v", after)
	}
}

// b.nnp: observe the real CLI's selection, launch argv and durable rows.
func TestResumeFromCLI(t *testing.T) {
	for _, selection := range []string{"adopt", "absent", "empty", "self"} {
		t.Run(selection, func(t *testing.T) {
			home, cwd := t.TempDir(), t.TempDir()
			id, source := "target-"+uuid.NewString(), "source-雪 "+uuid.NewString()
			socket := spawnSocket(t, home)
			paths := map[string]string{}
			for i, row := range []string{id, source} {
				paths[row] = apitest.SeedJsonlUnder(t, filepath.Join(home, ".claude"), cwd, "session-"+row)
				_, err := apitest.SeedSpawn(stateDB(home), row, store.StateEnded, cwd, "off", "session-"+row, i == 0,
					apitest.WithTmuxSocket(socket), apitest.WithNoPreTrust(), apitest.WithJsonlPath(paths[row]))
				if err == nil {
					err = apitest.SeedClaudeLaunchRoute(stateDB(home), row, home)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			before := resumeCLIFacts(t, home, source)
			args := []string{"resume", "--instance-id", id, "--delivery", "busy_send", "--allow", "Read(./雪 space/**)", "--send-mode", "steer_turn", "--confirmed-delivery=false", "--confirm-from-transcripts=true"}
			selected := id
			switch selection {
			case "adopt":
				selected = source
				args = append(args, "--resume-from", source)
			case "empty":
				args = append(args, "--resume-from", "")
			case "self":
				args = append(args, "--resume-from", id)
			}
			stdout, stderr, code := runSpawnCLI(t, home, buildFakeTmux(t), args...)
			var result map[string]any
			if code != 0 || stderr != "" || json.Unmarshal([]byte(stdout), &result) != nil {
				t.Fatalf("resume: exit=%d stdout=%s stderr=%s", code, stdout, stderr)
			}
			if !reflect.DeepEqual(result, map[string]any{"instance_id": id, "pre_trust": "skipped"}) {
				t.Fatalf("result=%v", result)
			}
			row := rowColumns(t, home, id)
			if row.State != store.StatePending || row.SessionID != "session-"+selected || row.JSONLPath != paths[selected] {
				t.Fatalf("selected row=%+v", row)
			}
			if after := resumeCLIFacts(t, home, source); !reflect.DeepEqual(after, before) {
				t.Fatal("resume changed Source")
			}
			var creates [][]string
			for _, call := range fakeTmuxInvocations(t, home) {
				if slices.Contains(call, "new-session") {
					creates = append(creates, call)
				}
			}
			if len(creates) != 1 {
				t.Fatalf("got %d creates; want 1 (argv withheld: it names the Account Folder)", len(creates))
			}
			argv := creates[0]
			if got := apitest.ResumeSelectors(argv); !slices.Equal(got, []string{"session-" + selected}) {
				t.Fatalf("resume selectors=%q; want only session-%s (argv withheld)", got, selected)
			}
			at := slices.Index(argv, "--settings")
			var settings struct{ Permissions struct{ Allow []string } }
			if at < 0 || at+1 >= len(argv) || json.Unmarshal([]byte(argv[at+1]), &settings) != nil || !slices.Equal(settings.Permissions.Allow, []string{"Read(./雪 space/**)"}) {
				t.Fatalf("settings allow=%q; want the selected CWD only (argv withheld)", settings.Permissions.Allow)
			}
			busy, err := apitest.ReadBusySendFacts(stateDB(home), id)
			if err != nil {
				t.Fatal(err)
			}
			if busy.Coverage != store.BusySendCovered || len(busy.Conversations) != 1 || busy.Conversations[0].Defaults != (store.BusySendAgentDefaults{SendMode: "steer_turn", ConfirmFromTranscripts: true}) {
				t.Fatalf("Target defaults=%+v", busy)
			}
		})
	}
}

// E8/E9's wire observations: adopted-session details and no preparatory writes.
func TestResumeFromCLIRefusals(t *testing.T) {
	for _, kind := range []string{"holder", "mismatch", "session is not a row", "no source session", "empty source transcript", "source launch not gone", "target failure"} {
		t.Run(kind, func(t *testing.T) {
			home, cwd := t.TempDir(), t.TempDir()
			id, source, session := "target-"+uuid.NewString(), "source-"+uuid.NewString(), uuid.NewString()
			socket := spawnSocket(t, home)
			opts := []apitest.SpawnOption{apitest.WithTmuxSocket(socket), apitest.WithNoPreTrust()}
			if _, err := apitest.SeedSpawn(stateDB(home), id, store.StateEnded, cwd, "off", "", true, opts...); err != nil {
				t.Fatal(err)
			}
			if err := apitest.SeedClaudeLaunchRoute(stateDB(home), id, home); err != nil {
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
					if _, err := apitest.SeedSpawn(stateDB(home), holder, store.StateCheckPermission, cwd, "off", session, false); err != nil {
						t.Fatal(err)
					}
				}
			case "mismatch":
				wantName = "ErrResumeFromMismatch"
				want["differs"] = []any{"agent", "cwd", "account_folder"}
				sourceCWD = filepath.Join(cwd, "private-workspace")
				sourceOpts = append(sourceOpts, apitest.WithAgent("codex"), apitest.WithExtraEnv(map[string]string{"HOME": filepath.Join(home, "private-account"), "PRIVATE_TOKEN": "secret-canary"}))
			case "session is not a row":
				from = session
				want["resume_from"] = session
			case "no source session":
				wantName = "ErrNoSessionId"
				sourceSession = ""
			case "empty source transcript":
				wantName = "ErrJsonlMissing"
				want["cause"] = "transcript_empty"
				if err := os.Truncate(apitest.SeedJsonlUnder(t, filepath.Join(home, ".claude"), cwd, session), 0); err != nil {
					t.Fatal(err)
				}
			case "source launch not gone":
				wantName = "ErrSpawnNotResumable"
				want["cause"] = "resume_from_launch_not_gone"
				sourceOpts = append(sourceOpts, apitest.WithJsonlPath(apitest.SeedJsonlUnder(t, filepath.Join(home, ".claude"), cwd, session)), apitest.WithTmuxSessionName("invalid\nname"))
			case "target failure":
				id = "absent-target"
				want = nil
			}
			if _, err := apitest.SeedSpawn(stateDB(home), source, store.StateEnded, sourceCWD, "off", sourceSession, false, sourceOpts...); err != nil {
				t.Fatal(err)
			}
			if kind != "mismatch" { // the mismatch Source is a Codex row, which records no home
				if err := apitest.SeedClaudeLaunchRoute(stateDB(home), source, home); err != nil {
					t.Fatal(err)
				}
			}
			before := resumeCLIFacts(t, home, source)
			if kind != "target failure" {
				before = append(before, resumeCLIFacts(t, home, id)...)
			}
			stdout, stderr, code := runSpawnCLI(t, home, buildFakeTmux(t), "resume", "--instance-id", id, "--resume-from", from, "--delivery", "typed")
			var got struct {
				Name        string         `json:"err_name"`
				Description string         `json:"err_description"`
				Details     map[string]any `json:"err_details"`
			}
			if code != 1 || stdout != "" || json.Unmarshal([]byte(stderr), &got) != nil || got.Name != wantName || got.Description == "" || !reflect.DeepEqual(got.Details, want) {
				t.Fatalf("exit=%d stdout=%s stderr=%s; want %s %+v", code, stdout, stderr, wantName, want)
			}
			if want == nil {
				var raw map[string]json.RawMessage
				if err := json.Unmarshal([]byte(stderr), &raw); err != nil {
					t.Fatal(err)
				}
				if _, present := raw["err_details"]; present {
					t.Fatal("Target refusal acquired details")
				}
			}
			if kind == "mismatch" {
				for _, private := range []string{sourceCWD, home, "secret-canary", "PRIVATE_TOKEN"} {
					if strings.Contains(stderr, private) {
						t.Fatalf("mismatch leaked %q", private)
					}
				}
			}
			after := resumeCLIFacts(t, home, source)
			if kind != "target failure" {
				after = append(after, resumeCLIFacts(t, home, id)...)
			}
			if !reflect.DeepEqual(after, before) {
				t.Fatal("refusal changed row/history/busy-send facts")
			}
			for _, call := range fakeTmuxInvocations(t, home) {
				if slices.Contains(call, "new-session") {
					t.Fatalf("refusal created: %q", call)
				}
			}
		})
	}
}

func resumeCLIFacts(t *testing.T, home, id string) []any {
	t.Helper()
	history, err := apitest.ReadSessionHistoryAllLives(stateDB(home), id)
	if err != nil {
		t.Fatal(err)
	}
	busy, err := apitest.ReadBusySendFacts(stateDB(home), id)
	if err != nil {
		t.Fatal(err)
	}
	return []any{rowColumns(t, home, id), history, busy}
}
