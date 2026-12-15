package installsh_test

// What install.sh does, after it moves ~/.agent-director to
// ~/.config/agent-director (SR-11.7), to the entries it owns outside that
// directory: the help hooks in ~/.claude/settings.json, AD's MCP registration
// (read with `claude mcp get`, through a stand-in claude that records every
// call and replays captures from testdata/claude-mcp/) and the PATH links.
// Assertions read the stand-in's recorded calls and the files the install
// leaves, and the lines it prints.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

const ownedClaudeDir = "testdata/claude-mcp"

// ownedCase is one `mcp get agent-director` capture, named as in the index,
// and what the installer must make of it.
type ownedCase struct {
	name string
	// kind: none (not found), oldPlain (the old binary, Args exactly
	// `serve --stdio`, no Environment: entry (a bare Environment: line is
	// none), a scope), oldOther (the old directory
	// but another form, args, environment or no scope), current (this install's
	// binary, Args exactly `serve --stdio`: already registered) or other (another
	// command).
	kind string
	// scope is the `-s` value the capture's remove line holds ("" when it has none).
	scope string
}

// ownedCases is every case each capture set must hold.
var ownedCases = []ownedCase{
	{"none-found-many-others", "none", ""},
	{"old-plain-local", "oldPlain", "local"},
	{"old-plain-project", "oldPlain", "project"},
	{"old-plain-user", "oldPlain", "user"},
	{"old-plain-extras", "oldPlain", "local"},
	// A bare `Environment:` line (nothing under it) is how Claude Code prints an
	// empty env: it is still a plain registration and is re-pointed.
	{"old-plain-empty-env", "oldPlain", "user"},
	{"old-env", "oldOther", "user"},
	{"old-args", "oldOther", "project"},
	// An http server: no Command:, so it cannot be read as one to re-point; its
	// remove line names scope local.
	{"old-other-form", "oldOther", "local"},
	{"old-no-scope", "oldOther", ""},
	{"other-command", "other", "local"},
	{"other-command-near-old-dir", "other", "user"},
	{"other-command-extras", "other", "user"},
	{"current-local", "current", "local"},
	{"current-project", "current", "project"},
	{"current-user", "current", "user"},
}

// ownedExtras are the other captures every set holds: what Claude Code answers
// an `mcp add` and an `mcp remove` with, which claude.sh must answer alike
// (TestOwnedStandInAnswersLikeClaudeCode), and the exit status each has.
var ownedExtras = []struct{ name, exit string }{
	{"add-no-dashes", "1"},
	{"add-with-dashes", "0"},
	{"remove-noscope-multi", "1"},
}

// ownedSets lists the capture sets (a directory per Claude Code version).
func ownedSets(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(ownedClaudeDir)
	if err != nil {
		t.Fatal(err)
	}
	var sets []string
	for _, e := range entries {
		if e.IsDir() {
			sets = append(sets, e.Name())
		}
	}
	if len(sets) == 0 {
		t.Fatalf("%s holds no capture set", ownedClaudeDir)
	}
	return sets
}

// ownedIndex reads INDEX.tsv: set/case to kind, and to the exit status it names.
func ownedIndex(t *testing.T) (kind, exit map[string]string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(ownedClaudeDir, "INDEX.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	kind, exit = map[string]string{}, map[string]string{}
	for _, line := range strings.Split(string(b), "\n") {
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "file\t") {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) != 5 {
			t.Fatalf("INDEX.tsv row has %d columns, want 5: %q", len(f), line)
		}
		kind[f[0]], exit[f[0]] = f[3], f[2]
	}
	return kind, exit
}

// TestOwnedCaptureSets checks the capture sets and their index: every set
// holds every case with its exit status, every file is indexed as synthetic or
// captured, and the index names no file that is not there. A real capture
// replacing a placeholder keeps the same names, so it passes unchanged.
func TestOwnedCaptureSets(t *testing.T) {
	kind, exit := ownedIndex(t)
	seen := map[string]bool{}
	for _, set := range ownedSets(t) {
		for _, x := range ownedExtras {
			key := set + "/" + x.name
			seen[key] = true
			for _, ext := range []string{".stdout", ".stderr", ".exit"} {
				if _, err := os.Stat(filepath.Join(ownedClaudeDir, key+ext)); err != nil {
					t.Errorf("%s: %v", key, err)
				}
			}
			if k := kind[key]; k != "synthetic" && k != "captured" {
				t.Errorf("%s: index kind = %q, want synthetic or captured", key, k)
			}
			if got := exit[key]; got != x.exit {
				t.Errorf("%s: index exit = %q, want %q", key, got, x.exit)
			}
		}
		for _, c := range ownedCases {
			key := set + "/" + c.name
			seen[key] = true
			base := filepath.Join(ownedClaudeDir, key)
			for _, ext := range []string{".stdout", ".exit"} {
				if _, err := os.Stat(base + ext); err != nil {
					t.Errorf("%s: %v", key, err)
				}
			}
			if k := kind[key]; k != "synthetic" && k != "captured" {
				t.Errorf("%s: index kind = %q, want synthetic or captured", key, k)
			}
			code, err := os.ReadFile(base + ".exit")
			if err != nil {
				continue
			}
			if got := strings.TrimSpace(string(code)); got != exit[key] {
				t.Errorf("%s: .exit holds %q, index says %q", key, got, exit[key])
			}
			if n, err := strconv.Atoi(strings.TrimSpace(string(code))); err != nil || (n != 0) != (c.kind == "none") {
				t.Errorf("%s: exit status %q does not fit a %s case", key, code, c.kind)
			}
		}
		files, _ := filepath.Glob(filepath.Join(ownedClaudeDir, set, "*"))
		for _, f := range files {
			base := strings.TrimSuffix(f, filepath.Ext(f))
			rel, _ := filepath.Rel(ownedClaudeDir, base)
			if !seen[rel] {
				t.Errorf("%s is not a known case (add it to ownedCases or remove it)", f)
			}
		}
	}
	for key := range kind {
		if !seen[key] {
			t.Errorf("index names %s, which has no case in a set", key)
		}
	}
}

// ownedCall is one recorded call of the stand-in claude.
type ownedCall struct {
	Pwd          string
	NewBin, Kept bool
	Args         []string
}

func (c ownedCall) line() string { return strings.Join(c.Args, " ") }

// ownedClaude puts the stand-in claude first on PATH, replaying the capture
// set/name for `mcp get agent-director` ("" set: none-found-many-others of the
// first set).
func ownedClaude(t *testing.T, h *moveHome, set, name string) {
	t.Helper()
	script, err := filepath.Abs(filepath.Join(ownedClaudeDir, "claude.sh"))
	if err != nil {
		t.Fatal(err)
	}
	h.Copy(script, filepath.Join(h.Tools, "claude"), 0o755)
	h.Env["CLAUDE_STANDIN_LOG"] = filepath.Join(h.Root, "claude-calls.log")
	if set == "" {
		set = ownedSets(t)[0]
	}
	capture, err := filepath.Abs(filepath.Join(ownedClaudeDir, set, name))
	if err != nil {
		t.Fatal(err)
	}
	h.Env["CLAUDE_STANDIN_CAPTURE"] = capture
}

// ownedCalls reads the calls the stand-in recorded.
func ownedCalls(t *testing.T, h *moveHome) []ownedCall {
	t.Helper()
	b, err := os.ReadFile(h.Env["CLAUDE_STANDIN_LOG"])
	if os.IsNotExist(err) {
		return nil
	} else if err != nil {
		t.Fatal(err)
	}
	var calls []ownedCall
	for _, line := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		f := strings.SplitN(line, "\t", 4)
		switch f[0] {
		case "CALL":
			calls = append(calls, ownedCall{Pwd: f[1], NewBin: f[2] == "1", Kept: f[3] == "1"})
		case "ARG":
			calls[len(calls)-1].Args = append(calls[len(calls)-1].Args, f[1])
		default:
			t.Fatalf("claude call log: unexpected line %q", line)
		}
	}
	return calls
}

// ownedMCPCalls is the lines of the calls that are not `--version`.
func ownedMCPCalls(calls []ownedCall) []ownedCall {
	var out []ownedCall
	for _, c := range calls {
		if len(c.Args) > 0 && c.Args[0] == "mcp" {
			out = append(out, c)
		}
	}
	return out
}

func ownedLines(calls []ownedCall) []string {
	out := []string{}
	for _, c := range calls {
		out = append(out, c.line())
	}
	return out
}

// ownedWorkDir gives the case a working directory of its own, which the
// install runs in and `mcp get` must run in.
func ownedWorkDir(t *testing.T, h *moveHome) {
	t.Helper()
	h.Cwd = filepath.Join(h.Home, "work", "project")
	if err := os.MkdirAll(h.Cwd, 0o755); err != nil {
		t.Fatal(err)
	}
}

func ownedCanonical(h *moveHome) string { return filepath.Join(h.New, "bin", "agent-director") }

// ownedPlainAdd is the `mcp add` an install makes with no registration to
// re-point: the `--` before the command is what Claude Code 2.1.280 and later
// needs (b.fom).
func ownedPlainAdd(canon string) string {
	return fmt.Sprintf("mcp add agent-director -- %s serve --stdio", canon)
}

// ownedExpect is what an install shows for a capture of the given kind, with
// and without --register-mcp: the calls after `mcp get agent-director`, and
// what stdout holds and lacks.
func ownedExpect(h *moveHome, c ownedCase, register bool) (calls []string, want moveWant) {
	canon := ownedCanonical(h)
	scope := c.scope
	if c.kind == "oldOther" && scope == "" {
		scope = "<scope>"
	}
	remove := "mcp remove agent-director -s " + scope
	add := fmt.Sprintf("mcp add agent-director -s %s -- %s serve --stdio", scope, canon)
	plain := ownedPlainAdd(canon)
	switch c.kind {
	case "none":
		want.NoStdout = []string{"mcp remove", "could not read"}
	case "oldPlain":
		if register {
			calls = []string{remove, add}
			want.Stdout = []string{"re-registered with claude mcp (scope " + scope + ")"}
			want.NoStdout = []string{"could not read", "registered with claude mcp\n"}
		} else {
			want.Stdout = []string{remove, add}
			want.NoStdout = []string{"could not read"}
		}
	case "oldOther":
		// E6-F1 selects SR-11.7 preservation over its conflicting plain-add sentence.
		want.NoStdout = []string{"mcp     : registered with claude mcp"}
		want.Stdout = []string{"could not read the registration", remove, add}
	case "current":
		// Claude Code refuses a name already registered in its scope, so no add runs.
		want.NoStdout = []string{"mcp remove", "could not read", "found from this directory", "re-point", "Re-point", "mcp     : registered with claude mcp"}
		if register {
			want.Stdout = []string{"  mcp     : already registered with claude mcp for this binary; nothing to add"}
		} else {
			want.NoStdout = append(want.NoStdout, "  mcp     :")
		}
	case "other":
		want.NoStdout = []string{"mcp remove", "could not read", "found from this directory", "re-point", "Re-point"}
		if !register {
			want.NoStdout = append(want.NoStdout, "  mcp     :")
		}
	}
	if register && c.kind != "oldPlain" && c.kind != "oldOther" && c.kind != "current" {
		calls = []string{plain}
		want.Stdout = append(want.Stdout, "mcp     : registered with claude mcp")
	}
	return calls, want
}

// ownedInstall builds an old install and runs install.sh against the stand-in
// claude with the capture set/name. It returns the home and the result.
func ownedInstall(t *testing.T, set, name string, register bool, env map[string]string) (*moveHome, moveResult) {
	t.Helper()
	h := newMoveHome(t)
	ownedClaude(t, h, set, name)
	ownedWorkDir(t, h)
	for k, v := range env {
		h.Env[k] = v
	}
	h.BuildOld(withMoveNoStore())
	var args []string
	if register {
		args = append(args, "--register-mcp")
	}
	return h, h.Install(args...)
}

// ownedCheckGets checks what every run of an upgrade must show of its claude
// calls: exactly one `mcp get agent-director`, first of the mcp calls, made in
// the install's working directory and after the move, and none naming another
// server; then the calls after it are want.
func ownedCheckGets(t *testing.T, h *moveHome, want []string) {
	t.Helper()
	mcp := ownedMCPCalls(ownedCalls(t, h))
	if len(mcp) == 0 || mcp[0].line() != "mcp get agent-director" {
		t.Fatalf("claude mcp calls = %v, want `mcp get agent-director` first", ownedLines(mcp))
	}
	for _, c := range mcp {
		if !c.NewBin || !c.Kept {
			t.Errorf("`claude %s` ran before the move was done (new bin %v, kept dir %v)", c.line(), c.NewBin, c.Kept)
		}
		if strings.Contains(c.line(), "agent_director") {
			t.Errorf("`claude %s` names the near-name server", c.line())
		}
		if strings.HasPrefix(c.line(), "mcp list") {
			t.Errorf("`claude %s`: the installer reads one server, not the list", c.line())
		}
	}
	if mcp[0].Pwd != h.Cwd {
		t.Errorf("mcp get ran in %q, want the install's working directory %q", mcp[0].Pwd, h.Cwd)
	}
	if got := ownedLines(mcp[1:]); !reflect.DeepEqual(got, append([]string{}, want...)) && !(len(got) == 0 && len(want) == 0) {
		t.Errorf("claude mcp calls after `mcp get` = %q, want %q", got, want)
	}
}

// TestOwnedMCPOutcomes is SR-11.7's table of MCP registration outcomes: each
// capture, with and without --register-mcp, in every capture set.
func TestOwnedMCPOutcomes(t *testing.T) {
	for _, set := range ownedSets(t) {
		for _, c := range ownedCases {
			for _, register := range []bool{false, true} {
				name := fmt.Sprintf("%s/%s/register=%v", set, c.name, register)
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					h, res := ownedInstall(t, set, c.name, register, nil)
					calls, want := ownedExpect(h, c, register)
					want.Code = 0
					want.Stdout = append(want.Stdout, "kept    :")
					want.Check(t, h, res)
					ownedCheckGets(t, h, calls)
					if n := strings.Count(res.Stdout, "found from this directory"); n > 1 {
						t.Errorf("stdout says no registration was found %d times, want at most one:\n%s", n, res.Stdout)
					}
				})
			}
		}
	}
}

// ownedFailLast is the last line of an install whose MCP registration failed.
const ownedFailLast = "install.sh: installed, but the MCP registration failed (see above); exit 6"

// ownedCheckInstalled checks what a failed MCP step leaves alone: the binaries
// are in place, the move is done, and the steps after the MCP one ran (the
// admin line it ends on, and the old directory's kept note).
func ownedCheckInstalled(t *testing.T, h *moveHome, res moveResult) {
	t.Helper()
	for _, f := range []string{
		ownedCanonical(h),
		filepath.Join(h.New, "admin", "agent-director-admin"),
	} {
		if _, err := os.Stat(f); err != nil {
			t.Errorf("%s after a failed MCP registration: %v; want it installed", f, err)
		}
	}
	for _, line := range []string{"kept    :", "  admin   : "} {
		if !strings.Contains(res.Stdout, line) {
			t.Errorf("stdout lacks %q, so a step did not run after the MCP one:\n%s", line, res.Stdout)
		}
	}
	if res.Last() != ownedFailLast {
		t.Errorf("last stderr line = %q, want %q", res.Last(), ownedFailLast)
	}
}

// TestOwnedMCPCustomScopes preserves custom registrations with --register-mcp
// (E6-F1), including native unreadable HTTP registrations with no Command line.
func TestOwnedMCPCustomScopes(t *testing.T) {
	for _, set := range ownedSets(t) {
		for _, scope := range []string{"user", "project", "local"} {
			for _, capture := range []string{"old-args", "old-env", "old-other-form"} {
				if scope == map[string]string{"old-args": "project", "old-env": "user", "old-other-form": "local"}[capture] {
					continue // Already covered by TestOwnedMCPOutcomes.
				}
				t.Run(set+"/"+scope+"/"+capture, func(t *testing.T) {
					t.Parallel()
					h := newMoveHome(t)
					ownedClaude(t, h, set, capture)
					ownedWorkDir(t, h)
					original := ownedReadCapture(t, set, capture, ".stdout", h.Home)
					// Scope variants are synthetic; retain the original captured family.
					original = regexp.MustCompile(`-s (user|project|local)`).ReplaceAllString(original, "-s "+scope)
					original = regexp.MustCompile(`(?m)^  Scope: .*`).ReplaceAllString(original, "  Scope: "+map[string]string{"user": "User config (available in all your projects)", "project": "Project config (shared via .mcp.json)", "local": "Local config (private to you in this project)"}[scope])
					cap := filepath.Join(h.Root, "custom-registration")
					h.Write(cap+".stdout", original, 0o600)
					h.Write(cap+".exit", "0\n", 0o600)
					h.Env["CLAUDE_STANDIN_CAPTURE"] = cap
					// Any unintended mutation would fail rather than quietly pass.
					h.Env["CLAUDE_STANDIN_ADD_FAIL"] = "1"
					h.Env["CLAUDE_STANDIN_REMOVE_FAIL"] = "1"
					h.BuildOld(withMoveNoStore())

					res := h.Install("--register-mcp")

					calls, want := ownedExpect(h, ownedCase{capture, "oldOther", scope}, true)
					want.Check(t, h, res)
					ownedCheckGets(t, h, calls)
				})
			}
		}
	}
}

// TestOwnedMCPFailures covers a remove or add that fails on the way (b.fom):
// every other step is done, and the install reports the command it ran, its
// exit status and stderr and the command to run by hand, then exits 6.
func TestOwnedMCPFailures(t *testing.T) {
	const canon = "{HOME}/.config/agent-director/bin/agent-director"
	const claudeErr = "      Error: could not write the MCP configuration"
	for _, set := range ownedSets(t) {
		rows := []struct {
			name, capture string
			env           map[string]string
			calls         func(h *moveHome) []string
			want          moveWant
		}{
			{
				name: "add-fails-after-the-remove", capture: "old-plain-user", env: map[string]string{"CLAUDE_STANDIN_ADD_FAIL": "1"},
				calls: func(h *moveHome) []string {
					return []string{"mcp remove agent-director -s user", fmt.Sprintf("mcp add agent-director -s user -- %s serve --stdio", ownedCanonical(h))}
				},
				want: moveWant{Code: 6,
					Stderr: []string{"was removed, but adding it again failed; nothing is registered now",
						"    command run: claude mcp add agent-director -s user -- " + canon + " serve --stdio\n    exit status: 1\n    stderr:\n" + claudeErr + "\n",
						"    claude mcp add agent-director -s user -- " + canon + " serve --stdio\n",
						// The schedule warning (b.wur) now sits between the command to run by hand
						// and the closing line; the order is pinned in schedule_test.go.
						ownedFailLast},
					NoStdout: []string{"re-registered"}},
			},
			{
				name: "remove-fails", capture: "old-plain-project", env: map[string]string{"CLAUDE_STANDIN_REMOVE_FAIL": "1"},
				calls: func(h *moveHome) []string { return []string{"mcp remove agent-director -s project"} },
				want: moveWant{Code: 6,
					Stderr: []string{"removing it failed; nothing was added",
						"    command run: claude mcp remove agent-director -s project\n    exit status: 1\n    stderr:\n" + claudeErr + "\n",
						"    claude mcp remove agent-director -s project\n    claude mcp add agent-director -s project -- " + canon + " serve --stdio\n"},
					NoStdout: []string{"re-registered"}},
			},
			{
				name: "the-plain-add-fails", capture: "none-found-many-others", env: map[string]string{"CLAUDE_STANDIN_ADD_FAIL": "1"},
				calls: func(h *moveHome) []string { return []string{ownedPlainAdd(ownedCanonical(h))} },
				want: moveWant{Code: 6,
					Stderr: []string{"registration failed; nothing was registered",
						"    command run: claude mcp add agent-director -- " + canon + " serve --stdio\n    exit status: 1\n    stderr:\n" + claudeErr + "\n",
						"    claude mcp add agent-director -- " + canon + " serve --stdio\n",
						// The schedule warning (b.wur) now sits between the command to run by hand
						// and the closing line; the order is pinned in schedule_test.go.
						ownedFailLast},
					NoStdout: []string{"registered with claude mcp"}},
			},
			{
				// A failed command that said nothing: the report says so, not an empty list.
				name: "the-plain-add-fails-silently", capture: "none-found-many-others", env: map[string]string{"CLAUDE_STANDIN_ADD_FAIL": "silent"},
				calls: func(h *moveHome) []string { return []string{ownedPlainAdd(ownedCanonical(h))} },
				want: moveWant{Code: 6,
					Stderr:   []string{"    exit status: 1\n    stderr:\n      (none)\n"},
					NoStdout: []string{"registered with claude mcp"}},
			},
			{
				// An install never runs `mcp remove` without -s, which Claude Code refuses
				// for a name in several scopes (remove-noscope-multi): the re-point names
				// its scope and succeeds.
				name: "a-name-in-several-scopes-is-removed-with-its-scope", capture: "old-plain-local", env: map[string]string{"CLAUDE_STANDIN_REMOVE_MULTI": "1"},
				calls: func(h *moveHome) []string {
					return []string{"mcp remove agent-director -s local", fmt.Sprintf("mcp add agent-director -s local -- %s serve --stdio", ownedCanonical(h))}
				},
				want: moveWant{Code: 0, Stdout: []string{"re-registered with claude mcp (scope local)"}, NoStderr: []string{"exists in multiple scopes"}},
			},
		}
		for _, row := range rows {
			t.Run(set+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				h, res := ownedInstall(t, set, row.capture, true, row.env)
				row.want.Check(t, h, res)
				ownedCheckGets(t, h, row.calls(h))
				if row.want.Code == 6 {
					ownedCheckInstalled(t, h, res)
				}
			})
		}
	}
}

// ownedReadCapture reads a capture file of a set, with @HOME@ filled in.
func ownedReadCapture(t *testing.T, set, name, ext, home string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(ownedClaudeDir, set, name+ext))
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(b), "@HOME@", home)
}

// TestOwnedStandInAnswersLikeClaudeCode ties claude.sh to the real Claude Code:
// given the argv the probe ran, it answers `mcp add` and `mcp remove` with the
// bytes the real one answered with (stdout, stderr and exit status), in every
// capture set. The old add form, without the `--` before the command, is
// refused as Claude Code 2.1.280 and later refuses it (b.fom), so an installer
// that still uses it fails against the stand-in.
func TestOwnedStandInAnswersLikeClaudeCode(t *testing.T) {
	script, err := filepath.Abs(filepath.Join(ownedClaudeDir, "claude.sh"))
	if err != nil {
		t.Fatal(err)
	}
	dir, err := filepath.Abs(ownedClaudeDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, set := range ownedSets(t) {
		rows := []struct {
			capture string
			env     []string
			argv    func(home string) []string
		}{
			// `claude mcp add agent-director ~/.agent-director/bin/agent-director serve --stdio`
			{"add-no-dashes", nil, func(home string) []string {
				return []string{"mcp", "add", "agent-director", home + "/.agent-director/bin/agent-director", "serve", "--stdio"}
			}},
			// `claude mcp add agent-director -- ~/.agent-director/bin/agent-director serve --stdio`
			{"add-with-dashes", nil, func(home string) []string {
				return []string{"mcp", "add", "agent-director", "--", home + "/.agent-director/bin/agent-director", "serve", "--stdio"}
			}},
			// `claude mcp remove agent-director`, the name being in the local and user scopes
			{"remove-noscope-multi", []string{"CLAUDE_STANDIN_REMOVE_MULTI=1", "CLAUDE_STANDIN_CAPTURE=" + filepath.Join(dir, set, "old-plain-local")}, func(string) []string {
				return []string{"mcp", "remove", "agent-director"}
			}},
		}
		for _, row := range rows {
			t.Run(set+"/"+row.capture, func(t *testing.T) {
				home := t.TempDir()
				work := filepath.Join(home, "w", "a")
				if err := os.MkdirAll(work, 0o755); err != nil {
					t.Fatal(err)
				}
				cmd := exec.Command("bash", append([]string{script}, row.argv(home)...)...)
				cmd.Dir = work
				cmd.Env = append([]string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "CLAUDE_STANDIN_LOG=" + filepath.Join(home, "calls.log")}, row.env...)
				var stdout, stderr strings.Builder
				cmd.Stdout, cmd.Stderr = &stdout, &stderr
				code := 0
				if err := cmd.Run(); err != nil {
					var ee *exec.ExitError
					if !errors.As(err, &ee) {
						t.Fatal(err)
					}
					code = ee.ExitCode()
				}
				if want := ownedReadCapture(t, set, row.capture, ".stdout", home); stdout.String() != want {
					t.Errorf("stdout = %q, want the real Claude Code's %q", stdout.String(), want)
				}
				if want := ownedReadCapture(t, set, row.capture, ".stderr", home); stderr.String() != want {
					t.Errorf("stderr = %q, want the real Claude Code's %q", stderr.String(), want)
				}
				if want := strings.TrimSpace(ownedReadCapture(t, set, row.capture, ".exit", home)); strconv.Itoa(code) != want {
					t.Errorf("exit status = %d, want the real Claude Code's %s", code, want)
				}
			})
		}
	}
	t.Run("the old re-point form is refused too", func(t *testing.T) {
		// What the installer ran before b.fom to re-point: -s before the name, no `--`.
		home := t.TempDir()
		cmd := exec.Command("bash", script, "mcp", "add", "-s", "user", "agent-director", home+"/bin/agent-director", "serve", "--stdio")
		cmd.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "CLAUDE_STANDIN_LOG=" + filepath.Join(home, "calls.log")}
		var stdout, stderr strings.Builder
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		var ee *exec.ExitError
		if err := cmd.Run(); !errors.As(err, &ee) || ee.ExitCode() != 1 {
			t.Fatalf("the old re-point form: %v, want exit 1", err)
		}
		if stderr.String() != "error: unknown option '--stdio'\n" || stdout.String() != "" {
			t.Errorf("stdout %q, stderr %q; want only error: unknown option '--stdio'", stdout.String(), stderr.String())
		}
	})
}

// TestOwnedMCPOldAddFormIsCaught (b.fom): an install.sh that went back to the
// add forms without the `--` fails against the stand-in, as it does against
// Claude Code 2.1.280 and later: exit 6, with Claude Code's refusal in the
// report. Each row runs a copy of install.sh with one add rewritten to the old
// form (the real file is not touched); a row's text must be in install.sh, so
// a change to the add line has to be followed here.
func TestOwnedMCPOldAddFormIsCaught(t *testing.T) {
	rows := []struct {
		name, capture, from, to, headline string
	}{
		{"plain-add", "none-found-many-others",
			`mcp add agent-director -- "$CANONICAL" serve --stdio`, `mcp add agent-director "$CANONICAL" serve --stdio`,
			"registration failed; nothing was registered"},
		{"re-point-add", "old-plain-local",
			`mcp add agent-director -s "$MCP_SCOPE" -- "$CANONICAL" serve --stdio`, `mcp add -s "$MCP_SCOPE" agent-director "$CANONICAL" serve --stdio`,
			"was removed, but adding it again failed"},
	}
	for _, set := range ownedSets(t) {
		for _, row := range rows {
			t.Run(set+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				h := newMoveHome(t)
				ownedClaude(t, h, set, row.capture)
				ownedWorkDir(t, h)
				src, err := os.ReadFile(h.S.Install)
				if err != nil {
					t.Fatal(err)
				}
				if n := strings.Count(string(src), row.from); n != 1 {
					t.Fatalf("install.sh holds %q %d times, want once", row.from, n)
				}
				mutated := filepath.Join(h.Root, "old-form", "skills", "install-agent-director", "install.sh")
				h.Write(mutated, strings.Replace(string(src), row.from, row.to, 1), 0o755)
				shared := *h.S
				shared.Install = mutated
				h.S = &shared
				h.BuildOld(withMoveNoStore())

				res := h.Install("--register-mcp")

				moveWant{Code: 6, Stderr: []string{row.headline, "    exit status: 1\n    stderr:\n      error: unknown option '--stdio'\n"}, NoStdout: []string{"registered with claude mcp"}}.Check(t, h, res)
				ownedCheckInstalled(t, h, res)
			})
		}
	}
}

// TestOwnedMCPNotInPreflight: a refusal before the move records no claude
// mcp call (and the exit-5 ones no call at all), while an install that does
// not move reads the registration at the same step, in the working directory.
func TestOwnedMCPNotInPreflight(t *testing.T) {
	rows := []struct {
		name  string
		setup func(t *testing.T, h *moveHome)
		want  moveWant
		// anyCall is true when `claude --version` may have run (after pre-flight's refusals).
		anyCall bool
	}{
		{
			name: "both-directories-present",
			setup: func(t *testing.T, h *moveHome) {
				h.BuildOld()
				h.Write(filepath.Join(h.New, "config.toml"), "[defaults]\n", 0o600)
			},
			want: moveWant{Code: 5, Err: "ErrMoveConflict"},
		},
		{
			name:  "an-agent-is-live",
			setup: func(t *testing.T, h *moveHome) { h.BuildOld(withMoveLive("working")) },
			want:  moveWant{Code: 5, Err: "ErrAgentsLive"},
		},
		{
			name: "an-earlier-releases-pair",
			setup: func(t *testing.T, h *moveHome) {
				h.Pair = h.S.NoConfigDir
				h.BuildOld(withMoveNoStore())
			},
			want:    moveWant{Code: 3},
			anyCall: true,
		},
		{
			name: "the-copy-fails-on-a-full-disk",
			setup: func(t *testing.T, h *moveHome) {
				h.WriteTool("cp", "echo 'cp: No space left on device' >&2\nexit 1")
				h.BuildOld(withMoveNoStore())
			},
			want:    moveWant{Code: 5, Err: "ErrMoveFailed"},
			anyCall: true,
		},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			h := newMoveHome(t)
			ownedClaude(t, h, "", "old-plain-local")
			ownedWorkDir(t, h)
			row.setup(t, h)
			res := h.Install("--register-mcp")
			h.Release()
			row.want.Check(t, h, res)
			calls := ownedCalls(t, h)
			if m := ownedMCPCalls(calls); len(m) > 0 {
				t.Errorf("a refused install made mcp calls: %v", ownedLines(m))
			}
			if !row.anyCall && len(calls) > 0 {
				t.Errorf("a pre-flight refusal made claude calls: %v", ownedLines(calls))
			}
		})
	}

	t.Run("a-fresh-install-reads-it-at-the-register-step", func(t *testing.T) {
		h := newMoveHome(t)
		ownedClaude(t, h, "", "none-found-many-others")
		ownedWorkDir(t, h)
		res := h.Install("--register-mcp")
		moveWant{Code: 0}.Check(t, h, res)
		mcp := ownedMCPCalls(ownedCalls(t, h))
		if len(mcp) != 2 || mcp[0].line() != "mcp get agent-director" || mcp[1].line() != ownedPlainAdd(ownedCanonical(h)) {
			t.Fatalf("mcp calls = %v, want the get, then the plain add", ownedLines(mcp))
		}
		if mcp[0].Pwd != h.Cwd || !mcp[0].NewBin {
			t.Errorf("mcp get ran in %q with the new binary in place %v, want %q and true", mcp[0].Pwd, mcp[0].NewBin, h.Cwd)
		}
	})
}

// ownedSettings is a settings.json an old install left: help hooks naming the
// old directory's binary beside entries that are not AD's.
func ownedSettings(h *moveHome) string {
	old := filepath.Join(h.Old, "bin", "agent-director")
	help, _ := json.Marshal(moveHelpCommand(old))
	wrapper, _ := json.Marshal("/opt/wrapper " + old + " help")
	return fmt.Sprintf(`{
  "model": "opus",
  "hooks": {
    "SessionStart": [
      {"hooks": [{"type": "command", "command": %[1]s}]},
      {"matcher": "startup", "hooks": [{"type": "command", "command": "/usr/local/bin/my-start"}]},
      {"hooks": [{"type": "command", "command": %[2]s}]}
    ],
    "SessionEnd": [
      {"matcher": "compact", "hooks": [{"type": "command", "command": %[1]s}]},
      {"hooks": [{"type": "command", "command": "/usr/local/bin/my-end"}]}
    ]
  },
  "permissions": {"allow": ["Bash(ls:*)"]}
}
`, help, wrapper)
}

func ownedParse(t *testing.T, s string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, s)
	}
	return v
}

func ownedFileBytes(t *testing.T, path string) (string, os.FileMode) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b), fi.Mode().Perm()
}

func ownedDirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	return names
}

// TestOwnedSettingsHooks: after the move, hooks on drop the entries naming the
// old directory's binary and add the new ones, keeping every other entry and
// the file's mode, with no backup (b.f3n); --no-hooks leaves the file byte for
// byte and prints the fix. b.dut covers quoted old-directory paths and follows
// the exact quoted replacement advice by rerunning without --no-hooks.
func TestOwnedSettingsHooks(t *testing.T) {
	setup := func(t *testing.T, flags []string, leaf ...string) (*moveHome, string) {
		t.Helper()
		h := newMoveHome(t, leaf...)
		ownedClaude(t, h, "", "none-found-many-others")
		ownedWorkDir(t, h)
		h.Flags = flags
		h.BuildOld(withMoveNoStore())
		return h, filepath.Join(h.Home, ".claude", "settings.json")
	}

	checkMoved := func(t *testing.T, h *moveHome, path string, wantMode os.FileMode) {
		t.Helper()
		help := moveHelpCommand(ownedCanonical(h))
		old := filepath.Join(h.Old, "bin", "agent-director")
		wrapper, _ := json.Marshal("/opt/wrapper " + old + " help")
		helpJSON, _ := json.Marshal(help)
		want := ownedParse(t, fmt.Sprintf(`{
  "model": "opus",
  "hooks": {
    "SessionStart": [
      {"matcher": "startup", "hooks": [{"type": "command", "command": "/usr/local/bin/my-start"}]},
      {"hooks": [{"type": "command", "command": %s}]},
      {"hooks": [{"type": "command", "command": %s}]}
    ],
    "SessionEnd": [
      {"hooks": [{"type": "command", "command": "/usr/local/bin/my-end"}]},
      {"matcher": "compact", "hooks": [{"type": "command", "command": %s}]}
    ]
  },
  "permissions": {"allow": ["Bash(ls:*)"]}
}`, wrapper, helpJSON, helpJSON))
		got, mode := ownedFileBytes(t, path)
		if !reflect.DeepEqual(ownedParse(t, got), want) {
			t.Errorf("settings.json after the install:\n%s\nwant (as JSON):\n%v", got, want)
		}
		if mode != wantMode {
			t.Errorf("settings.json mode = %v, want %v", mode, wantMode)
		}
		if names := ownedDirNames(t, filepath.Dir(path)); !reflect.DeepEqual(names, []string{"settings.json"}) {
			t.Errorf("~/.claude holds %v, want settings.json alone (no backup, no temp file)", names)
		}
	}
	for _, leaf := range []string{"home", `h'"q`} {
		t.Run("hooks-on-replace-the-old-entries/"+leaf, func(t *testing.T) {
			h, path := setup(t, []string{"--no-symlink"}, leaf)
			h.Write(path, ownedSettings(h), 0o600)
			res := h.Install()
			moveWant{Code: 0, Stdout: []string{"hooks   : injected into " + path, "removed 2 hook entries that named the old directory's binary"}}.Check(t, h, res)
			checkMoved(t, h, path, 0o600)
		})
	}

	t.Run("hooks-on-with-no-old-entries-print-no-removal", func(t *testing.T) {
		h, path := setup(t, []string{"--no-symlink"})
		h.Write(path, `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"/usr/local/bin/my-start"}]}]}}`+"\n", 0o600)
		res := h.Install()
		moveWant{Code: 0, Stdout: []string{"hooks   : injected into " + path}, NoStdout: []string{"removed", "old directory's binary"}}.Check(t, h, res)
		got, _ := ownedFileBytes(t, path)
		help, _ := json.Marshal(moveHelpCommand(ownedCanonical(h)))
		if !strings.Contains(got, "/usr/local/bin/my-start") || !strings.Contains(got, string(help)) {
			t.Errorf("settings.json lacks the kept entry or the new ones:\n%s", got)
		}
	})

	for _, leaf := range []string{"home", `h'"q`} {
		t.Run("no-hooks-leaves-the-file-and-prints-the-fix/"+leaf, func(t *testing.T) {
			h, path := setup(t, []string{"--no-hooks", "--no-symlink"}, leaf)
			orig := ownedSettings(h)
			h.Write(path, orig, 0o640)
			res := h.Install()
			old := filepath.Join(h.Old, "bin", "agent-director")
			oldHelp := moveHelpCommand(old)
			const fixPrefix = "    Fix: re-run this install without --no-hooks (it removes them and adds the new ones), or edit each command to start with "
			const fixSuffix = " (or delete the entry)."
			advice := fixPrefix + strings.TrimSuffix(moveHelpCommand(ownedCanonical(h)), " help") + fixSuffix
			report := "  hooks   : " + path + " holds hook entries that name the old directory's binary (" + old + "), which this upgrade replaced; they were left as they are:\n" +
				"    SessionStart: " + oldHelp + "\n    SessionEnd: " + oldHelp + "\n" + advice + "\n"
			moveWant{Code: 0,
				Stdout: []string{
					"hooks   : skipped (--no-hooks)",
					report,
				},
				NoStdout: []string{"/opt/wrapper", "my-start", "my-end"},
			}.Check(t, h, res)
			got, mode := ownedFileBytes(t, path)
			if got != orig || mode != 0o640 {
				t.Errorf("settings.json changed (mode %v):\n%s", mode, got)
			}
			if names := ownedDirNames(t, filepath.Dir(path)); !reflect.DeepEqual(names, []string{"settings.json"}) {
				t.Errorf("~/.claude holds %v, want settings.json alone (no backup, no temp file)", names)
			}
			// Run the replacement path from the actual advice, with the help
			// argument retained as a caller editing the old command would do.
			for _, line := range strings.Split(res.Stdout, "\n") {
				if strings.HasPrefix(line, fixPrefix) && strings.HasSuffix(line, fixSuffix) {
					replacement := strings.TrimSuffix(strings.TrimPrefix(line, fixPrefix), fixSuffix)
					direct := h.Run(ownedCanonical(h), "help")
					moveWant{Code: 0}.Check(t, h, direct)
					for _, shell := range []string{"sh", "bash"} {
						run := h.Run(shell, "-c", replacement+" help")
						if run.Code != 0 || run.Stdout != direct.Stdout || run.Stderr != direct.Stderr {
							t.Errorf("%s running the advised replacement = %+v; want installed help %+v", shell, run, direct)
						}
					}
				}
			}
			// Follow the reported option literally, retaining the other install flags.
			h.Flags = []string{"--no-symlink"}
			follow := h.Install()
			moveWant{Code: 0, Stdout: []string{"removed 2 hook entries that named the old directory's binary"}}.Check(t, h, follow)
			checkMoved(t, h, path, 0o640)
		})
	}

	t.Run("no-hooks-with-no-old-entries-prints-nothing-about-hooks", func(t *testing.T) {
		h, path := setup(t, []string{"--no-hooks", "--no-symlink"})
		orig := `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"/usr/local/bin/my-start"}]}]}}` + "\n"
		h.Write(path, orig, 0o600)
		res := h.Install()
		moveWant{Code: 0, Stdout: []string{"hooks   : skipped (--no-hooks)"}, NoStdout: []string{"old directory's binary", "Fix:"}}.Check(t, h, res)
		if got, _ := ownedFileBytes(t, path); got != orig {
			t.Errorf("settings.json changed:\n%s", got)
		}
	})

	t.Run("no-hooks-with-no-settings-file-creates-none", func(t *testing.T) {
		h, path := setup(t, []string{"--no-hooks", "--no-symlink"})
		res := h.Install()
		moveWant{Code: 0, NoStdout: []string{"old directory's binary"}}.Check(t, h, res)
		if _, err := os.Stat(filepath.Dir(path)); !os.IsNotExist(err) {
			t.Errorf("~/.claude exists after an install with --no-hooks and no settings file (%v)", err)
		}
	})
}

// TestOwnedPathLinks: the link the install manages (in ~/.local/bin or
// --symlink-dir) leads to the new binary afterwards; another link into the old
// bin directory and an old $PATH entry are printed with their fix and left.
func TestOwnedPathLinks(t *testing.T) {
	oldBin := func(h *moveHome) string { return filepath.Join(h.Old, "bin", "agent-director") }
	leads := func(t *testing.T, link, want string) {
		t.Helper()
		got, err := os.Readlink(link)
		if err != nil {
			t.Errorf("%s: %v", link, err)
		} else if got != want {
			t.Errorf("%s -> %s, want %s", link, got, want)
		}
	}
	// printed checks that stdout names link as one still leading into the old
	// bin with the fix, leaves the link as it was, then runs the printed fix.
	printed := func(t *testing.T, h *moveHome, res moveResult, link, was string) {
		t.Helper()
		fix := fmt.Sprintf("    ln -sfn %s %s", ownedCanonical(h), link)
		moveWant{Code: 0, Stdout: []string{"old link: " + link + " still leads into the old directory's bin", fix}}.Check(t, h, res)
		leads(t, link, was)
		if r := h.Run(h.S.Bash, "-c", strings.TrimSpace(fix)); r.Code != 0 {
			t.Fatalf("the printed fix failed: %s %s", r.Stdout, r.Stderr)
		}
		leads(t, link, ownedCanonical(h))
	}
	notPrinted := moveWant{Code: 0, NoStdout: []string{"old link:", "old PATH:"}}
	rows := []struct {
		name  string
		flags []string
		setup func(t *testing.T, h *moveHome)
		check func(t *testing.T, h *moveHome, res moveResult)
	}{
		{
			name:  "the-managed-link-in-symlink-dir-is-re-pointed",
			flags: []string{"--no-hooks", "--symlink-dir", "{HOME}/bin"},
			setup: func(t *testing.T, h *moveHome) { h.Link(oldBin(h), filepath.Join(h.Home, "bin", "agent-director")) },
			check: func(t *testing.T, h *moveHome, res moveResult) {
				notPrinted.Check(t, h, res)
				leads(t, filepath.Join(h.Home, "bin", "agent-director"), ownedCanonical(h))
			},
		},
		{
			name:  "the-managed-link-with-a-relative-target-is-re-pointed",
			flags: []string{"--no-hooks", "--symlink-dir", "{HOME}/bin"},
			setup: func(t *testing.T, h *moveHome) {
				h.Link("../.agent-director/bin/agent-director", filepath.Join(h.Home, "bin", "agent-director"))
			},
			check: func(t *testing.T, h *moveHome, res moveResult) {
				notPrinted.Check(t, h, res)
				leads(t, filepath.Join(h.Home, "bin", "agent-director"), ownedCanonical(h))
			},
		},
		{
			name:  "the-managed-link-in-local-bin-is-re-pointed",
			flags: []string{"--no-hooks"},
			setup: func(t *testing.T, h *moveHome) {
				h.Link(oldBin(h), filepath.Join(h.Home, ".local", "bin", "agent-director"))
				// ~/.local/bin is the default link directory only while it is on PATH.
				h.Env["PATH"] = filepath.Join(h.Home, ".local", "bin") + ":" + h.Tools + ":" + h.S.Toolbox
			},
			check: func(t *testing.T, h *moveHome, res moveResult) {
				notPrinted.Check(t, h, res)
				leads(t, filepath.Join(h.Home, ".local", "bin", "agent-director"), ownedCanonical(h))
			},
		},
		{
			name:  "a-local-bin-link-is-printed-under-no-symlink",
			flags: []string{"--no-hooks", "--no-symlink"},
			setup: func(t *testing.T, h *moveHome) {
				h.Link(oldBin(h), filepath.Join(h.Home, ".local", "bin", "agent-director"))
			},
			check: func(t *testing.T, h *moveHome, res moveResult) {
				printed(t, h, res, filepath.Join(h.Home, ".local", "bin", "agent-director"), oldBin(h))
			},
		},
		{
			name:  "a-local-bin-link-is-printed-when-symlink-dir-is-elsewhere",
			flags: []string{"--no-hooks", "--symlink-dir", "{HOME}/bin"},
			setup: func(t *testing.T, h *moveHome) {
				if err := os.MkdirAll(filepath.Join(h.Home, "bin"), 0o755); err != nil {
					t.Fatal(err)
				}
				h.Link(oldBin(h), filepath.Join(h.Home, ".local", "bin", "agent-director"))
			},
			check: func(t *testing.T, h *moveHome, res moveResult) {
				printed(t, h, res, filepath.Join(h.Home, ".local", "bin", "agent-director"), oldBin(h))
				// The link the install manages was created and leads to the new binary.
				leads(t, filepath.Join(h.Home, "bin", "agent-director"), ownedCanonical(h))
			},
		},
		{
			name:  "a-link-found-on-PATH-is-printed",
			flags: []string{"--no-hooks", "--no-symlink"},
			setup: func(t *testing.T, h *moveHome) {
				h.Link("../.agent-director/bin/agent-director", filepath.Join(h.Home, "other", "agent-director"))
				h.Env["PATH"] = filepath.Join(h.Home, "other") + ":" + h.Tools + ":" + h.S.Toolbox
			},
			check: func(t *testing.T, h *moveHome, res moveResult) {
				printed(t, h, res, filepath.Join(h.Home, "other", "agent-director"), "../.agent-director/bin/agent-director")
			},
		},
		{
			name:  "a-link-to-another-binary-is-not-printed",
			flags: []string{"--no-hooks", "--no-symlink"},
			setup: func(t *testing.T, h *moveHome) {
				h.Link(h.S.Current.Main, filepath.Join(h.Home, ".local", "bin", "agent-director"))
			},
			check: func(t *testing.T, h *moveHome, res moveResult) {
				notPrinted.Check(t, h, res)
				leads(t, filepath.Join(h.Home, ".local", "bin", "agent-director"), h.S.Current.Main)
			},
		},
		{
			name:  "an-old-PATH-entry-is-printed",
			flags: []string{"--no-hooks", "--no-symlink"},
			setup: func(t *testing.T, h *moveHome) {
				h.Env["PATH"] = filepath.Join(h.Old, "bin") + ":" + h.Tools + ":" + h.S.Toolbox
			},
			check: func(t *testing.T, h *moveHome, res moveResult) {
				moveWant{Code: 0,
					Stdout:   []string{"old PATH: $PATH names " + filepath.Join(h.Old, "bin") + ", the old directory's bin", "replace it with " + filepath.Join(h.New, "bin") + ", then open a new shell"},
					NoStdout: []string{"old link:"}}.Check(t, h, res)
			},
		},
		{
			name:  "an-old-PATH-entry-with-a-trailing-slash-is-printed",
			flags: []string{"--no-hooks", "--no-symlink"},
			setup: func(t *testing.T, h *moveHome) {
				h.Env["PATH"] = filepath.Join(h.Old, "bin") + "/:" + h.Tools + ":" + h.S.Toolbox
			},
			check: func(t *testing.T, h *moveHome, res moveResult) {
				moveWant{Code: 0, Stdout: []string{"old PATH: $PATH names " + filepath.Join(h.Old, "bin") + "/"}}.Check(t, h, res)
			},
		},
		{
			name:  "other-PATH-entries-are-not-printed",
			flags: []string{"--no-hooks", "--no-symlink"},
			setup: func(t *testing.T, h *moveHome) {
				for _, d := range []string{"elsewhere", filepath.Join(".agent-director-tools", "bin")} {
					if err := os.MkdirAll(filepath.Join(h.Home, d), 0o755); err != nil {
						t.Fatal(err)
					}
				}
				h.Env["PATH"] = strings.Join([]string{filepath.Join(h.Home, "elsewhere"), filepath.Join(h.Home, ".agent-director-tools", "bin"),
					filepath.Join(h.New, "bin"), h.Tools, h.S.Toolbox}, ":")
			},
			check: func(t *testing.T, h *moveHome, res moveResult) { notPrinted.Check(t, h, res) },
		},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			h := newMoveHome(t)
			ownedClaude(t, h, "", "none-found-many-others")
			h.BuildOld(withMoveNoStore())
			h.Flags = nil
			for _, f := range row.flags {
				h.Flags = append(h.Flags, h.expand(f))
			}
			row.setup(t, h)
			row.check(t, h, h.Install())
		})
	}
}
