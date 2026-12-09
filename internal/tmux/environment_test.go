package tmux_test

import (
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/internal/tmux"
)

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
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, rec := newScripted(t, exitZero(tc.options), exitZero(tc.globals))
			extra, environ := maps.Clone(tc.extra), slices.Clone(tc.client)
			got, err := client.LaunchEnvironment(testSocket, tc.client, tc.extra, []string{"HOME", "CODEX_HOME", "CODEX_SQLITE_HOME"})
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("environment = %#v, %v; want %#v", got, err, tc.want)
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
					t.Fatalf("failed read returned evidence: %#v", got)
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
				t.Fatalf("malformed output returned evidence: %#v", got)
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
		t.Fatalf("filtered selected variables = %#v, %v", got, err)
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
