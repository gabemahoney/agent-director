package main_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/layout"
	"github.com/gabemahoney/agent-director/internal/resumedelegate"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/codexfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/faketmuxfix"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
	"github.com/gabemahoney/agent-director/pkg/api/manifest"
	"github.com/google/uuid"
)

// holdRuntimeInstallationLock holds the real advisory inode in a test process,
// with pipe readiness/release barriers, while runtime openers execute. No
// publication/recovery work is needed to hold the administrator's lock.
func holdRuntimeInstallationLock(t *testing.T, home string) {
	t.Helper()
	root := directorDir(home)
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), "AD_IP_LOCK_FILE="+filepath.Join(root, layout.InstallLock))
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		if err := cmd.Wait(); err != nil {
			t.Errorf("lock holder: %v", err)
		}
	})
	if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || line != "held\n" {
		t.Fatalf("lock holder readiness %q, %v", line, err)
	}
}

// Reuse privateResumeRequest for a format-1 call and its unique Target ID.
// An empty path picks a custom DB outside the request home.
func privateResumeRequest(t *testing.T, path string) (resumedelegate.Request, string) {
	t.Helper()
	home, dir := t.TempDir(), t.TempDir()
	if path == "" {
		path = filepath.Join(dir, "custom.db")
	}
	apitest.SeedStore(t, path)
	id, err := apitest.ReadStoreID(path)
	if err != nil {
		t.Fatal(err)
	}
	target := "recipient-" + uuid.NewString()
	return resumedelegate.Request{RequestFormat: 1, ResponseFormat: 1, Params: json.RawMessage(`{"instance_id":"` + target + `"}`), Home: home, StorePath: path, StoreID: id,
		ConfigPath: filepath.Join(dir, "config.toml"), TmuxCommand: filepath.Join(buildFakeTmux(t), "tmux"),
		Caller: resumedelegate.Caller{Process: "original-caller", PID: 4242, Hostname: "caller-host", User: "caller-user", ParentInstanceID: "parent-" + uuid.NewString()}, Deadline: time.Now().Add(10 * time.Second)}, target
}

// Reuse privateResumeForbidden for request values that must stay out of recipient descriptions.
func privateResumeForbidden(r resumedelegate.Request) []string {
	return []string{r.Home, r.StorePath, r.StoreID, r.ConfigPath, r.TmuxCommand,
		r.Caller.ParentInstanceID, r.Caller.Process, strconv.Itoa(r.Caller.PID), r.Caller.Hostname, r.Caller.User}
}

// Reuse runPrivateResume for the compiled recipient with a hostile inherited
// home and parent. Only the request's references should be used.
func runPrivateResume(t *testing.T, request resumedelegate.Request) (resumedelegate.Response, string, int) {
	t.Helper()
	var input bytes.Buffer
	if err := resumedelegate.Encode(&input, request); err != nil {
		t.Fatal(err)
	}
	poison := newOldLayout(t)
	env := homeEnv(poison.home, map[string]string{
		"FAKE_TMUX_LOG":              filepath.Join(request.Home, "fake-tmux.log"),
		"TMUX_TMPDIR":                spawnTmuxTmpdir(t, request.Home),
		"AGENT_DIRECTOR_INSTANCE_ID": "wrong-parent",
	})
	out, stderr, code := mustRun(t, cliOpts{env: env, stdin: input.String(), deadline: 12 * time.Second}, resumedelegate.Argument)
	poison.assertUntouched(t)
	if code != 0 {
		if out != "" {
			t.Fatalf("transport refusal emitted stdout %q", out)
		}
		return resumedelegate.Response{}, stderr, code
	}
	response, err := resumedelegate.DecodeResponse(strings.NewReader(out), 1)
	if err != nil || stderr != "" {
		t.Fatalf("private stdout must contain one protocol value: %q; stderr %q; %v", out, stderr, err)
	}
	return response, stderr, code
}

// b.nnp: neither a probe nor an unsupported extra argument has a request.
// Keep stdin open and leave the config and trust FIFOs without writers.
func TestPrivateResumeAcceptedFeatures(t *testing.T) {
	legacy := newOldLayout(t)
	home, traps := t.TempDir(), t.TempDir()
	apitest.SeedStore(t, stateDB(home))
	// Opening the store would repair this mode to 0600.
	if err := os.Chmod(stateDB(home), 0640); err != nil {
		t.Fatal(err)
	}
	blocked := []string{filepath.Join(directorDir(home), "config.toml"), filepath.Join(home, ".claude.json")}
	for _, path := range blocked {
		if err := syscall.Mkfifo(path, 0600); err != nil {
			t.Fatal(err)
		}
	}
	before := homeTree(t, home)
	for _, name := range []string{"claude", "codex", "agent", "cursor-agent", "droid", "opencode"} {
		if err := os.WriteFile(filepath.Join(traps, name), []byte("#!/bin/sh\n: > \"$0.called\"\necho probe-canary >&2\nexit 91\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	env := fakeTmuxEnv(t, traps, traps+":"+buildFakeTmux(t))
	trapFiles := homeTree(t, traps)
	for _, inherited := range []string{legacy.home, home} {
		opts := cliOpts{env: append(env, "HOME="+inherited), dir: traps, holdOpen: true, deadline: surfaceDeadline}
		out, stderr, code := mustRun(t, opts, "--resume-delegation-job", "--accepted-features")
		if code != 0 || stderr != "" || out != "[\"resume_from\"]\n" || !resumedelegate.AcceptsResumeFrom(strings.NewReader(out)) {
			t.Fatalf("feature probe: exit=%d stdout=%q stderr=%q", code, out, stderr)
		}
		for _, extra := range [][]string{{"--accepted-features=probe-canary"}, {"--accepted-features", "--home", traps}, {"--unknown", "--accepted-features"}} {
			out, stderr, code := mustRun(t, opts, append([]string{resumedelegate.Argument}, extra...)...)
			if code != 1 || out != "" || stderr != "resume delegation: unexpected arguments\n" {
				t.Errorf("extras %q: exit=%d stdout=%q stderr=%q", extra, code, out, stderr)
			}
		}
	}
	legacy.assertUntouched(t)
	assertHomeTree(t, home, before...)
	for _, path := range blocked {
		if info, err := os.Lstat(path); err != nil || info.Mode()&os.ModeNamedPipe == 0 {
			t.Errorf("probe replaced %s: %v, %v", path, info, err)
		}
	}
	if got := statMode(t, stateDB(home)); got != 0640 {
		t.Errorf("probe changed store mode to %o", got)
	}
	assertHomeTree(t, traps, trapFiles...)
	if calls := fakeTmuxInvocations(t, traps); len(calls) != 0 {
		t.Errorf("probe invoked tmux: %q", calls)
	}
}

// b.kii: private dispatch must precede default setup. Config is reloaded from
// the reference, exact store wins over db_path, and caller identity survives
// into the resumed row/trail instead of becoming the delegate's identity.
func TestPrivateResumeRecipient(t *testing.T) {
	for _, scenario := range []string{"explicit config", "default marker", "resume from"} {
		t.Run(scenario, func(t *testing.T) {
			var storeHome, storePath string
			if scenario == "resume from" {
				storeHome = t.TempDir()
				storePath = stateDB(storeHome) // reuse the direct CLI's row/history/busy-send observations
			}
			r, recipientID := privateResumeRequest(t, storePath)
			parentID := r.Caller.ParentInstanceID
			cfg := r.ConfigPath
			if scenario == "default marker" {
				r.ConfigPath, r.DefaultConfig = "", true
				cfg = filepath.Join(directorDir(r.Home), "config.toml")
			}
			if err := os.MkdirAll(filepath.Dir(cfg), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(cfg, []byte("[store]\ndb_path = '"+filepath.Join(r.Home, "must-not-create.db")+"'\n[relay]\ntimeout_seconds = 37\n"), 0600); err != nil {
				t.Fatal(err)
			}
			socket, cwd := spawnSocket(t, r.Home), t.TempDir()
			seed := func(id, agent, dir string) string {
				t.Helper()
				var path string
				if agent == store.AgentCodex {
					path = codexfix.TempRolloutPath(t, "saved-session-"+id, true)
				} else {
					path = apitest.SeedJsonlUnder(t, filepath.Join(r.Home, ".claude"), dir, "saved-session-"+id)
				}
				if _, err := apitest.SeedSpawn(r.StorePath, id, store.StateEnded, dir, "off", "saved-session-"+id, false,
					apitest.WithAgent(agent), apitest.WithNoPreTrust(), apitest.WithJsonlPath(path), apitest.WithTmuxSocket(socket)); err != nil {
					t.Fatal(err)
				}
				if agent == store.AgentClaude { // a Codex Launch records no home
					if err := apitest.SeedClaudeLaunchRoute(r.StorePath, id, r.Home); err != nil {
						t.Fatal(err)
					}
				}
				return path
			}
			seed(parentID, store.AgentCodex, t.TempDir())
			holdRuntimeInstallationLock(t, r.Home)
			selected := recipientID
			var sourceBefore []any
			var path string
			timeoutArg := "--timeout 37"
			if scenario == "resume from" {
				seed(recipientID, store.AgentClaude, cwd)
				selected = "source-" + uuid.NewString()
				path = seed(selected, store.AgentClaude, cwd)
				sourceBefore = resumeCLIFacts(t, storeHome, selected)
				r.Params = json.RawMessage(`{"instance_id":"` + recipientID + `","resume_from":"` + selected + `","delivery":"typed"}`)
				timeoutArg = `"--timeout","37"`
			} else {
				path = seed(recipientID, store.AgentCodex, cwd)
			}
			response, stderr, code := runPrivateResume(t, r)
			if code != 0 || response.Error != nil {
				t.Fatalf("recipient: %+v, exit %d, %s", response, code, stderr)
			}
			if string(response.Result) != `{"instance_id":"`+recipientID+`","pre_trust":"skipped"}` {
				t.Fatalf("result %s", response.Result)
			}
			cols, err := apitest.ReadSpawnColumns(r.StorePath, recipientID)
			if err != nil || cols.State != store.StatePending || cols.ParentID != parentID || cols.SessionID != "saved-session-"+selected || cols.JSONLPath != path {
				t.Fatalf("resumed row %+v, %v", cols, err)
			}
			if selected != recipientID {
				if after := resumeCLIFacts(t, storeHome, selected); !reflect.DeepEqual(after, sourceBefore) {
					t.Error("adoption changed Source row, history or busy-send records")
				}
			}
			creates := 0
			for _, argv := range faketmuxfix.ReadLog(t, filepath.Join(r.Home, "fake-tmux.log")) {
				if slices.Contains(argv, "new-session") {
					creates++
					if !strings.Contains(strings.Join(argv, " "), timeoutArg) {
						t.Errorf("referenced relay config not used in %q", argv)
					}
					if selected != recipientID {
						if !slices.Equal(apitest.ResumeSelectors(argv), []string{"saved-session-" + selected}) || !slices.Contains(argv, "AGENT_DIRECTOR_INSTANCE_ID="+recipientID) {
							t.Errorf("wrong adopted session or Target in %q", argv)
						}
					}
				}
			}
			if creates != 1 {
				t.Errorf("created %d sessions; want exactly one", creates)
			}
			if _, err := os.Stat(filepath.Join(r.Home, "must-not-create.db")); !os.IsNotExist(err) {
				t.Fatalf("config store path was used: %v", err)
			}
			// A conflicting ownership scope emits the original caller identity.
			// It also proves request.Caller, not the inherited environment or the
			// recipient's PID, is used for a later one-shot call.
			tables := faketmuxfix.Tables{}
			tables.Update(t, socket, func(table *faketmuxfix.Table) {
				table.Scope.Global = "unexpected-owner"
			})
			r.Params = json.RawMessage(`{"instance_id":"` + parentID + `"}`)
			if selected != recipientID {
				r.Params = json.RawMessage(`{"instance_id":"` + parentID + `","resume_from":"` + selected + `"}`)
			}
			response, stderr, code = runPrivateResume(t, r)
			if code != 0 || response.Error == nil {
				t.Fatalf("conflicting scope was resumed: %+v exit %d %s", response, code, stderr)
			}
			disagreements := eventsOf(readTrailLines(t, r.Home), "ad.provenance.disagree")
			if len(disagreements) != 1 || disagreements[0]["reason"] != "scope_value" {
				t.Fatalf("scope disagreement trail: %+v", disagreements)
			}
			for _, event := range disagreements {
				if event["caller_process"] != "original-caller" || event["caller_pid"] != float64(4242) || event["caller_hostname"] != "caller-host" || event["caller_user"] != "caller-user" {
					t.Fatalf("caller replaced: %+v", event)
				}
			}
		})
	}
}

// Both refusals permit the Target lookup. A recipient cannot rediscover a
// delegate, even when the binding would make a direct caller look for one.
func TestPrivateResumeRecipientAdoptionRefusals(t *testing.T) {
	for _, scenario := range []string{"different cwd", "cannot cover binding"} {
		t.Run(scenario, func(t *testing.T) {
			storeHome := t.TempDir()
			r, target := privateResumeRequest(t, stateDB(storeHome))
			source := "source-" + uuid.NewString()
			socket := spawnSocket(t, r.Home)
			agent := store.AgentClaude
			params := map[string]string{"instance_id": target, "resume_from": source}
			if scenario == "cannot cover binding" {
				agent = store.AgentCodex
			} else {
				params["delivery"] = "typed"
			}
			r.Params = json.RawMessage(jsonOf(t, params))
			forbid := append(privateResumeForbidden(r), socket)
			for _, id := range []string{target, source} {
				cwd, secret := t.TempDir(), "private-credential-"+uuid.NewString()
				if _, err := apitest.SeedSpawn(r.StorePath, id, store.StateEnded, cwd, "off", "saved-"+id, false,
					apitest.WithAgent(agent), apitest.WithTmuxSocket(socket), apitest.WithNoPreTrust(),
					apitest.WithExtraEnv(map[string]string{"PRIVATE_TOKEN": secret})); err != nil {
					t.Fatal(err)
				}
				if agent == store.AgentClaude { // a Codex Launch records no home
					if err := apitest.SeedClaudeLaunchRoute(r.StorePath, id, r.Home); err != nil {
						t.Fatal(err)
					}
				}
				token, _, _ := launchIdentity(t, storeHome, id)
				forbid = append(forbid, id, token, cwd, secret)
			}
			if scenario == "cannot cover binding" {
				if err := apitest.SeedBusySendCoverage(r.StorePath, target, store.BusySendCovered, store.BusySendCovered); err != nil {
					t.Fatal(err)
				}
			}
			facts := func() []any {
				return append(resumeCLIFacts(t, storeHome, target), resumeCLIFacts(t, storeHome, source)...)
			}
			before := facts()
			response, stderr, code := runPrivateResume(t, r)
			got := response.Error
			if code != 0 || got == nil {
				t.Fatalf("expected a structured refusal, got %+v exit %d %s", response, code, stderr)
			}
			if scenario == "cannot cover binding" {
				apitest.AssertDescription(t, got.Description, apitest.DescResumeCannotServeProvider(), forbid...)
				if got.Name != "ErrInternal" || len(got.Details) != 0 {
					t.Errorf("expected local binding refusal, got %+v", got)
				}
			} else {
				var details map[string]any
				want := map[string]any{"resume_from": source, "differs": []any{"cwd"}}
				apitest.AssertDescription(t, got.Description, apitest.DescResumeFromMismatch("cwd"), forbid...)
				if got.Name != "ErrResumeFromMismatch" || json.Unmarshal(got.Details, &details) != nil || !reflect.DeepEqual(details, want) {
					t.Errorf("adoption refusal = %+v details=%s", got, got.Details)
				}
			}
			if !reflect.DeepEqual(facts(), before) {
				t.Error("refusal changed a row, history or busy-send records")
			}
			assertInvocationKinds(t, r.Home, "list-sessions")
		})
	}
}

func TestPrivateResumeRecipientOriginalDeadline(t *testing.T) {
	r, target := privateResumeRequest(t, "")
	r.Params = json.RawMessage(`{"instance_id":"` + target + `","resume_from":"source-` + uuid.NewString() + `"}`)
	// A FIFO config blocks the recipient during referenced setup. The original
	// deadline must still terminate it; a sender timeout is not doing the work.
	if err := syscall.Mkfifo(r.ConfigPath, 0600); err != nil {
		t.Fatal(err)
	}
	r.Deadline = time.Now().Add(500 * time.Millisecond)
	var input bytes.Buffer
	if err := resumedelegate.Encode(&input, r); err != nil {
		t.Fatal(err)
	}
	out, stderr, code, timedOut := execCLI(t, cliOpts{env: homeEnv(t.TempDir(), nil), stdin: input.String(), deadline: 3 * time.Second}, resumedelegate.Argument)
	if timedOut || code != 1 || out != "" || stderr != "" || time.Now().Before(r.Deadline) {
		t.Fatalf("blocked setup deadline: exit=%d timedOut=%v out=%q stderr=%q", code, timedOut, out, stderr)
	}
}

func TestPrivateResumeEntryStaysPrivate(t *testing.T) {
	help, stderr, code := runCLI(t, "help")
	if code != 0 || stderr != "" {
		t.Fatalf("help: %d %s", code, stderr)
	}
	resumeHelp, stderr, code := runCLI(t, "resume", "--help")
	if code != 0 || stderr != "" || !strings.Contains(resumeHelp, "resume_from") {
		t.Fatalf("resume help: %d %s %s", code, resumeHelp, stderr)
	}
	tools, stderr, code := mustRun(t, cliOpts{env: homeEnv(t.TempDir(), nil), deadline: surfaceDeadline,
		stdin: `{"jsonrpc":"2.0","id":1,"method":"tools/list"}` + "\n"}, "serve", "--stdio")
	if code != 0 || stderr != "" || !json.Valid([]byte(tools)) || !strings.Contains(tools, `"resume_from"`) {
		t.Fatalf("tools/list: %d %s %s", code, tools, stderr)
	}
	for name, surface := range map[string]string{"help": help, "resume help": resumeHelp, "manifest": jsonOf(t, manifest.Verbs), "tools/list": tools} {
		for _, private := range []string{"resume-delegation-job", "accepted-features", "request-format", "response-format", "config-path", "delegation-unconfirmed"} {
			if strings.Contains(surface, private) || strings.Contains(surface, strings.ReplaceAll(private, "-", "_")) {
				t.Errorf("private transport leaked %q in %s", private, name)
			}
		}
	}
}

func TestPrivateResumeRecipientRefusesBeforeMutation(t *testing.T) {
	for _, scenario := range []string{"wrong store", "missing store", "malformed params", "unsupported format", "expired", "codex allow", "null source", "wrong source type"} {
		t.Run(scenario, func(t *testing.T) {
			r, recipientID := privateResumeRequest(t, "")
			cwd := t.TempDir()
			var source, path string
			opts, session := []apitest.SpawnOption{}, ""
			switch scenario {
			case "null source", "wrong source type":
				// Dropping the invalid selector would successfully resume the Target.
				session = "saved-session-" + recipientID
				path = apitest.SeedJsonlUnder(t, filepath.Join(r.Home, ".claude"), cwd, session)
				opts = append(opts, apitest.WithJsonlPath(path), apitest.WithNoPreTrust(), apitest.WithTmuxSocket(spawnSocket(t, r.Home)))
				value := map[string]string{"null source": "null", "wrong source type": "42"}[scenario]
				r.Params = json.RawMessage(`{"instance_id":"` + recipientID + `","delivery":"typed","resume_from":` + value + `}`)
			case "wrong store", "missing store":
				source = "source-" + uuid.NewString()
				r.Params = json.RawMessage(`{"instance_id":"` + recipientID + `","delivery":"typed","resume_from":"` + source + `"}`)
			case "codex allow":
				session = "saved-session"
				opts = append(opts, apitest.WithAgent(store.AgentCodex), apitest.WithExtraEnv(map[string]string{"HOME": "/invalid/saved"}))
				r.Params = json.RawMessage(`{"instance_id":"` + recipientID + `","allow":["Read(/notes/**)"]}`)
				if err := os.WriteFile(r.ConfigPath, nil, 0600); err != nil {
					t.Fatal(err)
				}
				holdRuntimeInstallationLock(t, r.Home)
			}
			if _, err := apitest.SeedSpawn(r.StorePath, recipientID, store.StateEnded, cwd, "off", session, false, opts...); err != nil {
				t.Fatal(err)
			}
			before, err := apitest.ReadSpawnColumns(r.StorePath, recipientID)
			if err != nil {
				t.Fatal(err)
			}
			originalStore, originalID := r.StorePath, r.StoreID
			switch scenario {
			case "wrong store":
				r.StoreID = apitest.OtherStoreID(r.StoreID)
			case "missing store":
				r.StorePath = filepath.Join(t.TempDir(), "absent.db")
			case "malformed params":
				r.Params = json.RawMessage(`{"instance_id":null}`)
			case "unsupported format":
				r.RequestFormat = 2
			case "expired":
				r.Deadline = time.Now().Add(-time.Second)
			}
			response, _, code := runPrivateResume(t, r)
			if scenario == "unsupported format" || scenario == "expired" {
				if code == 0 {
					t.Fatal("accepted invalid outer request")
				}
			} else if code != 0 || response.Error == nil {
				t.Fatalf("want structured refusal, got %+v exit %d", response, code)
			}
			switch scenario {
			case "wrong store", "null source", "wrong source type":
				desc := apitest.DescResumeInvalidFrom()
				if scenario == "wrong store" {
					desc = apitest.DescResumeStoreMismatch()
				}
				token, _ := before.LaunchToken.(string)
				socket, _ := before.TmuxSocket.(string)
				forbid := append(privateResumeForbidden(r), originalID, recipientID, source, token, socket, cwd, session, path)
				apitest.AssertDescription(t, response.Error.Description, desc, forbid...)
				if response.Error.Name != "ErrInternal" || len(response.Error.Details) != 0 {
					t.Fatalf("unexpected recipient refusal: %+v", response.Error)
				}
			case "codex allow":
				if response.Error.Name != "ErrPermissionsUnsupported" || len(response.Error.Details) != 0 {
					t.Fatalf("recipient permission guard: %+v", response.Error)
				}
			}
			after, err := apitest.ReadSpawnColumns(originalStore, recipientID)
			if err != nil || !reflect.DeepEqual(before, after) {
				t.Fatalf("refusal mutated row: %+v, %v", after, err)
			}
			if scenario == "missing store" {
				if _, err := os.Stat(r.StorePath); !os.IsNotExist(err) {
					t.Fatalf("missing store created: %v", err)
				}
			}
			if calls := faketmuxfix.ReadLog(t, filepath.Join(r.Home, "fake-tmux.log")); len(calls) != 0 {
				t.Fatalf("refusal called tmux: %v", calls)
			}
		})
	}
}

func TestRuntimeOpenersIndependentOfInstall(t *testing.T) {
	home := t.TempDir()
	apitest.SeedStore(t, stateDB(home))
	holdRuntimeInstallationLock(t, home)
	for _, tc := range []struct {
		name  string
		args  []string
		input string
	}{
		{"CLI", []string{"list"}, ""},
		{"MCP", []string{"serve", "--stdio"}, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list","arguments":{}}}` + "\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, stderr, code := mustRun(t, cliOpts{env: homeEnv(home, nil), stdin: tc.input, deadline: 5 * time.Second}, tc.args...)
			if code != 0 || stderr != "" || !strings.Contains(out, `"spawns"`) && !strings.Contains(out, `\"spawns\"`) {
				t.Fatalf("runtime opener: exit %d out=%s stderr=%s", code, out, stderr)
			}
		})
	}
	for _, name := range []string{layout.InstallContract, layout.InstallInitialization, layout.VersionsDir, layout.PublicationsDir} {
		if _, err := os.Lstat(filepath.Join(directorDir(home), name)); !os.IsNotExist(err) {
			t.Errorf("runtime created install resource %s: %v", name, err)
		}
	}
}
