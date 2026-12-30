package tmux_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/launchenv"
	"github.com/gabemahoney/agent-director/internal/spawn"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/clibuild"
	"github.com/gabemahoney/agent-director/internal/testsupport/codexfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/internal/tmux"
)

// b.xdb/b.9zc/b.muh: real environment selection classifies cold absence and
// decodes real tmux output, rather than replacing the entire goal checker with
// a passing mock or a database.
func TestCodexGoalEnvironmentNoServer(t *testing.T) {
	// Serial: supplies the process-wide built CLI adapter for pinned composition.
	adapter := filepath.Join(t.TempDir(), "agent-director")
	if err := clibuild.Build(adapter); err != nil {
		t.Fatalf("build adapter failed (%T)", err)
	}
	t.Cleanup(launchenv.SetAdapterExecutableForTest(adapter))
	type goalCase struct {
		name        string
		script      []tmux.RunResult
		watched     bool
		environment map[string]string
	}
	var cases []goalCase
	for _, stage := range []string{"options", "globals"} {
		for _, tc := range []struct {
			name    string
			result  tmux.RunResult
			watched bool
		}{
			{"no server", exited(1, "", "no server running on "+testSocket+"\n"), true},
			{"no socket", exited(1, "", "error connecting to "+testSocket+" (No such file or directory)\n"), true},
			{"denied", exited(1, "", "error connecting to "+testSocket+" (Permission denied)\n"), false},
			{"timeout", timedOut(), false},
			{"unknown", exited(1, "", "synthetic-private-unknown"), false},
		} {
			script := []tmux.RunResult{tc.result}
			if stage == "globals" {
				script = append([]tmux.RunResult{exitZero("update-environment\n")}, script...)
			}
			cases = append(cases, goalCase{name: stage + "/" + tc.name, script: script, watched: tc.watched})
		}
	}
	// b.muh: tmux 3.4 prints \\$ for an escaped $ before a name character. It
	// must reach the getter with the exact value and the unchanged BASH_ENV
	// policy, while a lone $ no tmux prints still fails closed before it.
	cases = append(cases,
		goalCase{name: "globals/tmux 3.4 dollar", script: []tmux.RunResult{exitZero("update-environment\n"), exitZero(`BASH_ENV="\\$HOME/.synthetic-bash-env"; export BASH_ENV;` + "\n" + `SELECTED_ACCOUNT="\\$SYNTHETIC/path"; export SELECTED_ACCOUNT;` + "\n")},
			watched: true, environment: map[string]string{"BASH_ENV": "", "SELECTED_ACCOUNT": "$SYNTHETIC/path"}},
		goalCase{name: "globals/lone dollar", script: []tmux.RunResult{exitZero("update-environment\n"), exitZero(`BASH_ENV="$SYNTHETIC/path"; export BASH_ENV;` + "\n")}},
	)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := codexfix.NewGoalProgram(t, "result", "none")
			root := t.TempDir()
			script := tc.script
			client, runner := newScripted(t, script...)
			cfg := config.Default()
			cfg.Launch.CodexPath = p.Path
			in := spawn.RelaunchInput{Row: store.Spawn{Agent: store.AgentCodex, CWD: root, NoPreTrust: true, ExtraEnv: map[string]string{"HOME": root, "CODEX_HOME": root}}, SessionID: "019f0000-0000-7000-8000-0000000000aa", StoreID: "0123456789abcdef", Token: "fedcba9876543210", Socket: testSocket}
			prepared := spawn.ResolveCodexResumeReadiness(in, cfg, client, nil)
			composed, err := spawn.ComposeRelaunch(prepared, cfg)
			if err != nil {
				t.Fatal(err)
			}
			var record spawn.CodexReadinessRecord
			found := false
			for _, file := range composed.Files {
				if filepath.Base(file.Path) == "codex-readiness.json" {
					found = true
					if err := json.Unmarshal(file.Content, &record); err != nil {
						t.Fatal(err)
					}
				}
			}
			want := spawn.CodexReadinessRecord{Watched: true}
			if !tc.watched {
				want = spawn.CodexReadinessRecord{Reason: "resume_goal"}
			}
			if !found || record != want {
				t.Fatal("resume readiness preparation differs (values withheld)")
			}
			if len(runner.Calls()) != len(script) {
				t.Fatal("selection made unexpected tmux calls")
			}
			if tc.watched {
				got := p.Observations(t)
				if len(got) != 4 {
					t.Fatalf("no-goal getter exchange has %d records", len(got))
				}
				for key, want := range tc.environment {
					if value, set := got[0].Environment[key]; !set || value != want {
						t.Fatalf("getter environment differs for name %s (values withheld)", key)
					}
				}
			} else if _, err := os.Stat(p.Record); !os.IsNotExist(err) {
				t.Fatal("uncertain environment invoked the getter")
			}
			if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
				t.Fatal("goal query wrote provider files")
			}
		})
	}
}

// b.xdb: a complete snapshot retains explicit empty values and selected unsets.
func TestLaunchEnvironmentCompleteSnapshot(t *testing.T) {
	t.Parallel()
	client, rec := newScripted(t, exitZero("update-environment[0] REMOVED_SELECTOR\nupdate-environment[1] EMPTY_SELECTOR\n"), exitZero("HOME=\"/server\"; export HOME;\nSELECTED_ACCOUNT=\"synthetic-private-account\"; export SELECTED_ACCOUNT;\nREMOVED_SELECTOR=\"stale\"; export REMOVED_SELECTOR;\nEMPTY_SELECTOR=\"stale\"; export EMPTY_SELECTOR;\n"))
	got, err := client.LaunchEnvironment(testSocket, []string{"EMPTY_SELECTOR="}, map[string]string{"CODEX_HOME": "/explicit"}, nil)
	want := map[string]string{"HOME": "/server", "SELECTED_ACCOUNT": "synthetic-private-account", "EMPTY_SELECTOR": "", "CODEX_HOME": "/explicit"}
	if err != nil || !maps.Equal(got, want) {
		t.Fatalf("complete snapshot differs (names=%d, error type %T)", len(got), err)
	}
	if len(rec.Calls()) != 2 {
		t.Fatal("unexpected environment calls")
	}
}

// b.xdb/2b: the names-only adapter transform preserves '=' paths and argv,
// keeps all values on private stdin, and neutralizes bootstrap runtime controls.
func TestPinLaunchEnvironment(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, program, first string }{
		{"ordinary executable", "/provider/codex", "resume"},
		{"equals in executable path", "/provider/warm=false/codex", "resume"},
		{"equals in first argument", "/provider/codex", "FIRST=value"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, rec := newScripted(t, exitZero(tmuxfix.CreateReplyLine(tmuxfix.RecordedCreate)))
			const secret = "b-xdb-synthetic-secret-11"
			const adapter = "/adapter/agent-director"
			selected := map[string]string{"OPENAI_API_KEY": secret, "EMPTY": "", "GOMEMLIMIT": "selected-original"}
			before := maps.Clone(selected)
			provider := []string{tc.program, tc.first, "", "a=b", "two words", "$literal; value"}
			_, err := client.NewSessionWithPinnedEnvironment(testSocket, "private", "/work", selected, provider, adapter, tmuxfix.Token, "row", tmuxfix.StoreID, nil, nil, nil)
			if err != nil {
				t.Fatalf("pinned create failed (%T)", err)
			}
			calls := rec.Calls()
			if len(calls) != 1 {
				t.Fatalf("create calls=%d", len(calls))
			}
			inv := calls[0]
			if strings.Contains(strings.Join(inv.Args, "\x00"), secret) || strings.Contains(strings.Join(inv.Env, "\x00"), secret) || !slices.Contains(inv.Args, "source-file") {
				t.Fatal("selected value entered client argv or private stdin was bypassed")
			}
			logical := maps.Clone(selected)
			logical["AGENT_DIRECTOR_INSTANCE_ID"] = "row"
			argv, wire, err := launchenv.Build(adapter, slices.Clone(provider), logical)
			if err != nil {
				t.Fatalf("expected adapter vector failed (%T)", err)
			}
			// This table uses no quotes/control bytes: existing serialization
			// tests own the general tmux grammar and injection boundaries.
			pane := "'" + strings.Join(argv, "' '") + "'"
			input := string(inv.Stdin)
			if !strings.Contains(input, "'--' "+pane+" ; ") || strings.Contains(pane, secret) {
				t.Fatal("pane/adapter command changed argv or exposed a selected value")
			}
			for name, value := range wire {
				if !strings.Contains(input, "'-e' '"+name+"="+value+"'") {
					t.Fatalf("private environment entry missing for name %s", name)
				}
			}
			if strings.Count(input, secret) != 1 || strings.Contains(input, "'OPENAI_API_KEY="+secret+"'") || !maps.Equal(selected, before) {
				t.Fatal("selection was not aliased or caller map changed")
			}
		})
	}
}

// b.xdb/2b: an individually valid provider entry can exceed the entry cap
// after alias expansion; early sizing and the final create must both refuse.
func TestPinnedLaunchSizeAliasExpansion(t *testing.T) {
	t.Parallel()
	client, rec := newScripted(t)
	const secret = "b-xdb-synthetic-secret-12"
	env := map[string]string{"KEY": secret + strings.Repeat("x", 131067-len(secret))}
	command := []string{"/provider/codex"}
	if err := client.CheckNewSessionSize(testSocket, "private", "/work", env, command, tmuxfix.Token, "row", tmuxfix.StoreID, nil, nil, nil, 1<<30); err != nil {
		t.Fatalf("ordinary entry boundary control refused (%T)", err)
	}
	err := client.CheckPinnedNewSessionSize(testSocket, "private", "/work", env, command, "/adapter/agent-director", tmuxfix.Token, "row", tmuxfix.StoreID, nil, nil, nil, 1<<30)
	var size *tmux.LaunchSizeError
	if !errors.As(err, &size) || size.Component != "environment entry" || size.Size <= size.Limit || strings.Contains(err.Error(), secret) {
		t.Fatalf("alias expansion was not sized with a redacted typed refusal (%T)", err)
	}
	_, err = client.NewSessionWithPinnedEnvironment(testSocket, "private", "/work", env, command, "/adapter/agent-director", tmuxfix.Token, "row", tmuxfix.StoreID, nil, nil, nil)
	var refused *tmux.CallError
	if !errors.As(err, &refused) || !refused.BeforeCreate || strings.Contains(err.Error(), secret) || len(rec.Calls()) != 0 {
		t.Fatalf("oversized final adapter vector reached tmux or lost refusal (%T)", err)
	}
}

func TestLaunchEnvironmentDecoding(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, options, globals string
		client                 []string
		extra, want            map[string]string
	}{
		{
			name: "empty versus unset", options: "update-environment\n",
			globals: "HOME=\"\"; export HOME;\nunset CODEX_HOME;\nIGNORED=\"private\"; export IGNORED;\n",
			want:    map[string]string{"HOME": ""},
		},
		{
			name: "quoted delimiters and newlines", options: "update-environment\n",
			globals: "CODEX_HOME=\"a=b; 'quote' \\\"double\\\" \\\\ \\$ \\`\nλ\"; export CODEX_HOME;\n",
			want:    map[string]string{"CODEX_HOME": "a=b; 'quote' \"double\" \\ $ `\nλ"},
		},
		{
			name: "option array selected absence", options: "update-environment[0] HOME\nupdate-environment[3] \"CODEX_HOME\"\nupdate-environment[5] 'CODEX_SQLITE_HOME'\n",
			globals: "HOME=\"global\"; export HOME;\nCODEX_HOME=\"global-codex\"; export CODEX_HOME;\nCODEX_SQLITE_HOME=\"global-sqlite\"; export CODEX_SQLITE_HOME;\n",
			client:  []string{"HOME=client", "CODEX_HOME="},
			want:    map[string]string{"HOME": "client", "CODEX_HOME": ""},
		},
		{
			name: "extra wins including empty", options: "update-environment[0] HOME\nupdate-environment[1] CODEX_HOME\n",
			globals: "HOME=\"global\"; export HOME;\nCODEX_SQLITE_HOME=\"inherited\"; export CODEX_SQLITE_HOME;\n",
			client:  []string{"HOME=client", "CODEX_HOME=client-codex"},
			extra:   map[string]string{"HOME": "saved", "CODEX_HOME": ""},
			want:    map[string]string{"HOME": "saved", "CODEX_HOME": "", "CODEX_SQLITE_HOME": "inherited"},
		},
		// b.muh: tmux 3.4's printer adds a backslash before an escaped $ that
		// precedes a letter, _ or {, so a real $HOME arrives as \\$HOME.
		{
			name: "tmux 3.4 dollar", options: "update-environment\n",
			globals: `CODEX_HOME="\\$HOME/a \\${X} \\$_U \$1 \\\\$B \$\\$C x\$"; export CODEX_HOME;` + "\n",
			want:    map[string]string{"CODEX_HOME": `$HOME/a ${X} $_U $1 \$B $$C x$`},
		},
		// b.muh: tmux 3.4 and 3.5 print control and non-UTF-8 bytes as vis
		// C-style or octal escapes; tab, newline and real backslashes stay as is.
		{
			name: "tmux 3.4 and 3.5 vis escapes", options: "update-environment\n",
			globals: "CODEX_SQLITE_HOME=\"" + `\r\b\a\v\f\033\001\037\177\200\377 \\r` + "\t\nλ\"; export CODEX_SQLITE_HOME;\n",
			want:    map[string]string{"CODEX_SQLITE_HOME": "\r\b\a\v\f\x1b\x01\x1f\x7f\x80\xff \\r\t\nλ"},
		},
		// b.muh: tmux 3.4 tests the byte after a $ before printing it, so a
		// Latin-1 letter (isalpha on macOS) that isn't valid UTF-8 follows \\$
		// as an octal escape; a control after a $ gets no extra backslash.
		{
			name: "tmux 3.4 dollar before octal", options: "update-environment\n",
			globals: `HOME="\\$\303\\$\302\200 \$\033 \\$é \\$\377"; export HOME;` + "\nCODEX_HOME=\"\\$\xff\"; export CODEX_HOME;\n",
			want:    map[string]string{"HOME": "$\xc3$\xc2\x80 $\x1b $é $\xff", "CODEX_HOME": "$\xff"},
		},
		{
			name: "tmux 3.6 raw controls", options: "update-environment\n",
			globals: "HOME=\"\r\x1b\x7f\xff\"; export HOME;\n",
			want:    map[string]string{"HOME": "\r\x1b\x7f\xff"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, rec := newScripted(t, exitZero(tc.options), exitZero(tc.globals))
			extra, environ := maps.Clone(tc.extra), slices.Clone(tc.client)
			got, err := client.LaunchEnvironment(testSocket, tc.client, tc.extra, []string{"HOME", "CODEX_HOME", "CODEX_SQLITE_HOME"})
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("selected environment differs (names=%d, error type %T)", len(got), err)
			}
			if !reflect.DeepEqual(tc.extra, extra) || !reflect.DeepEqual(tc.client, environ) {
				t.Fatal("inputs changed")
			}
			for _, inv := range rec.Calls() {
				if inv.Stdin != nil {
					t.Fatal("environment read supplied input")
				}
			}
		})
	}
}

func TestLaunchEnvironmentFailures(t *testing.T) {
	t.Parallel()
	const private = "synthetic-private-environment"
	for _, stage := range []string{"options", "globals"} {
		for _, tc := range []struct {
			name    string
			result  tmux.RunResult
			failure tmux.Failure
		}{
			{"nonzero", exited(1, private, private), tmux.FailUnrecognized},
			{"no server", exited(1, private, "no server running on "+testSocket+"\n"), tmux.FailNoServer},
			{"timeout", tmux.RunResult{Status: tmux.RunTimedOut, ExitStatus: -1, Stdout: []byte(private)}, tmux.FailTimeout},
			{"unavailable", notStarted(), tmux.FailUnavailable},
			{"pipes cut", tmux.RunResult{Status: tmux.RunPipesCut, Stdout: []byte(private)}, tmux.FailUnrecognized},
		} {
			t.Run(stage+"/"+tc.name, func(t *testing.T) {
				script := []tmux.RunResult{tc.result}
				if stage == "globals" {
					script = append([]tmux.RunResult{exitZero("update-environment\n")}, script...)
				}
				client, rec := newScripted(t, script...)
				got, err := client.LaunchEnvironment(testSocket, []string{"HOME=plausible"}, map[string]string{"HOME": "plausible"}, []string{"HOME"})
				ce := parseWantFailure(t, err, tmux.CallEnvironment, tc.failure)
				if got != nil {
					t.Fatalf("failed read returned %d environment names", len(got))
				}
				parseNoLeak(t, ce, []string{private})
				if len(rec.Calls()) != len(script) {
					t.Fatal("failed read did not stop")
				}
				if tc.failure == tmux.FailTimeout && ce.Timeout != testTimeouts.Query {
					t.Fatalf("timeout = %v", ce.Timeout)
				}
				if ce.QueryInterrupted() {
					t.Fatal("new environment read changed lookup recovery semantics")
				}
			})
		}
	}
}

func TestLaunchEnvironmentMalformed(t *testing.T) {
	t.Parallel()
	const private = "synthetic-private-environment"
	for _, tc := range []struct{ name, options, globals string }{
		{"empty options", "", ""},
		{"truncated options", "update-environment[0] HOME", ""},
		{"duplicate index", "update-environment[0] HOME\nupdate-environment[0] CODEX_HOME\n", ""},
		{"glob selector", "update-environment[0] CODEX_*\n", ""},
		{"invalid selector", "update-environment[0] " + private + "\n", ""},
		{"truncated value", "", "HOME=\"" + private},
		{"truncated record", "", "HOME=\"" + private + "\"; export HOME;"},
		{"wrong export", "", "HOME=\"" + private + "\"; export CODEX_HOME;\n"},
		{"duplicate variable", "", "HOME=\"\"; export HOME;\nunset HOME;\n"},
		{"unquoted expansion", "", "HOME=\"$" + private + "\"; export HOME;\n"},
		{"invalid escape", "", "HOME=\"\\n" + private + "\"; export HOME;\n"},
		{"malformed unrequested value", "", "IGNORED=\"" + private},
		// b.muh: no tmux version prints these forms.
		{"tmux 3.4 pair before digit", "", `HOME="\\$1` + private + `"; export HOME;` + "\n"},
		{"tmux 3.4 pair before octal control", "", `HOME="\\$\001` + private + `"; export HOME;` + "\n"},
		{"tmux 3.4 pair before octal DEL", "", `HOME="\\$\177` + private + `"; export HOME;` + "\n"},
		{"tmux 3.4 pair before C-style byte", "", `HOME="\\$\r` + private + `"; export HOME;` + "\n"},
		{"tmux 3.4 pair before escaped dollar", "", `HOME="\\$\\$` + private + `"; export HOME;` + "\n"},
		{"tmux 3.4 pair before short octal", "", `HOME="` + private + `\\$\37"; export HOME;` + "\n"},
		{"tmux 3.4 pair at value end", "", `HOME="` + private + `\\$"; export HOME;` + "\n"},
		{"dollar after escaped dollar", "", `HOME="\$$` + private + `"; export HOME;` + "\n"},
		{"bare backtick", "", "HOME=\"`" + private + "\"; export HOME;\n"},
		{"raw NUL", "", "HOME=\"\x00" + private + "\"; export HOME;\n"},
		{"octal NUL", "", `HOME="\000` + private + `"; export HOME;` + "\n"},
		{"octal printable", "", `HOME="\101` + private + `"; export HOME;` + "\n"},
		{"octal tab", "", `HOME="\011` + private + `"; export HOME;` + "\n"},
		{"octal C-style byte", "", `HOME="\015` + private + `"; export HOME;` + "\n"},
		{"short octal", "", `HOME="\01` + private + `"; export HOME;` + "\n"},
		{"octal out of range", "", `HOME="\400` + private + `"; export HOME;` + "\n"},
		{"unprinted C-style tab", "", `HOME="\t` + private + `"; export HOME;` + "\n"},
		{"unrequested octal printable", "", `IGNORED="\101"; export IGNORED;` + "\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			options := tc.options
			if tc.globals != "" {
				options = "update-environment\n"
			}
			script := []tmux.RunResult{exitZero(options)}
			if tc.globals != "" {
				script = append(script, exitZero(tc.globals))
			}
			client, rec := newScripted(t, script...)
			got, err := client.LaunchEnvironment(testSocket, nil, map[string]string{"HOME": "/plausible"}, []string{"HOME"})
			ce := parseWantFailure(t, err, tmux.CallEnvironment, tmux.FailUnrecognized)
			if got != nil {
				t.Fatalf("malformed output returned %d environment names", len(got))
			}
			parseNoLeak(t, ce, []string{private})
			if len(rec.Calls()) != len(script) {
				t.Fatal("malformed read did not stop")
			}
		})
	}
}

func TestLaunchEnvironmentClientPolicy(t *testing.T) {
	// Serial: sets synthetic process environment for invocation-policy checks.
	t.Setenv("AGENT_DIRECTOR_INSTANCE_ID", "synthetic-private-director")
	t.Setenv("OPENROUTER_API_KEY", "synthetic-private-key")
	t.Setenv("CODEX_HOME", "/synthetic-client-home")
	client, rec := newScripted(t, exitZero("update-environment[0] OPENROUTER_API_KEY\nupdate-environment[1] AGENT_DIRECTOR_INSTANCE_ID\n"), exitZero("update=\"ignored\"; export update;\n"))
	got, err := client.LaunchEnvironment(testSocket, []string{"OPENROUTER_API_KEY=synthetic-private-key", "AGENT_DIRECTOR_INSTANCE_ID=synthetic-private-director"}, nil, []string{"OPENROUTER_API_KEY", "AGENT_DIRECTOR_INSTANCE_ID"})
	if err != nil || len(got) != 0 {
		t.Fatalf("filtered selected variables differ (names=%d, error type %T)", len(got), err)
	}
	for _, inv := range rec.Calls() {
		for _, kv := range inv.Env {
			if strings.HasPrefix(kv, "AGENT_DIRECTOR_") || strings.HasPrefix(kv, "OPENROUTER_API_KEY=") {
				t.Fatal("private client variable reached tmux")
			}
		}
		if !slices.Contains(inv.Env, "CODEX_HOME=/synthetic-client-home") {
			t.Fatal("ordinary client selector was filtered")
		}
		if inv.Stdin != nil {
			t.Fatal("environment read supplied input")
		}
	}
}

// b.xdb/TR1: both the entry guard and adapter preparation preserve the typed
// refusal; neither may turn it into a generic create failure or invoke tmux.
func TestPinnedLaunchAdapterUnavailable(t *testing.T) {
	t.Parallel()
	for _, adapter := range []string{"", "relative-adapter"} {
		t.Run(fmt.Sprintf("adapter=%q", adapter), func(t *testing.T) {
			client, rec := newScripted(t)
			env := map[string]string{"SELECTED_ACCOUNT": "synthetic-private-account"}
			command := []string{"/provider/codex"}
			preflight := client.CheckPinnedNewSessionSize(testSocket, "private", "/work", env, command, adapter, tmuxfix.Token, "row", tmuxfix.StoreID, nil, nil, nil, 0)
			reply, create := client.NewSessionWithPinnedEnvironment(testSocket, "private", "/work", env, command, adapter, tmuxfix.Token, "row", tmuxfix.StoreID, nil, nil, nil)
			for _, err := range []error{preflight, create} {
				var unavailable *launchenv.UnavailableError
				if !errors.As(err, &unavailable) || err.Error() != "private launch environment adapter unavailable" {
					t.Fatalf("adapter refusal was not typed and redacted (%T)", err)
				}
			}
			if reply != (tmux.CreateReply{}) || len(rec.Calls()) != 0 {
				t.Fatal("unavailable adapter reached tmux or returned a create reply")
			}
		})
	}
}
