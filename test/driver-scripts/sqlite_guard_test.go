package driverscripts_test

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// sqlite3Word is sqlite3 as a whole word, path-prefixed or not
// (/usr/bin/sqlite3), but not inside a longer name (sqlite3_analyzer,
// libsqlite3, state.sqlite3).
var sqlite3Word = regexp.MustCompile(`(?:^|[^\w.])sqlite3(?:\W|$)`)

var (
	fenceOpen  = regexp.MustCompile("^\\s*```+\\s*([A-Za-z]*)")
	fenceClose = regexp.MustCompile("^\\s*```+\\s*$")
)

// numbered is one source line and its 1-based line number.
type numbered struct {
	n    int
	text string
}

// shellCodeOf is the lines inside a markdown file's bash/sh/shell fences.
func shellCodeOf(md string) (code []numbered, blocks int) {
	return fencedCodeOf(md, "bash", "sh", "shell")
}

func fencedCodeOf(md string, languages ...string) (code []numbered, blocks int) {
	lang, inFence := "", false
	for i, line := range strings.Split(md, "\n") {
		switch {
		case !inFence && fenceOpen.MatchString(line):
			inFence, lang = true, fenceOpen.FindStringSubmatch(line)[1]
			if slices.Contains(languages, lang) {
				blocks++
			}
		case inFence && fenceClose.MatchString(line):
			inFence = false
		case inFence && slices.Contains(languages, lang):
			code = append(code, numbered{i + 1, line})
		}
	}
	return code, blocks
}

// bareSqlite3Lines is the line numbers of shell code naming sqlite3. Only
// full-line comments are skipped: strings and trailing comments count.
func bareSqlite3Lines(code []numbered) []int {
	var hits []int
	for _, l := range code {
		if !strings.HasPrefix(strings.TrimSpace(l.text), "#") && sqlite3Word.MatchString(l.text) {
			hits = append(hits, l.n)
		}
	}
	return hits
}

func asLines(src string) []numbered {
	var out []numbered
	for i, line := range strings.Split(src, "\n") {
		out = append(out, numbered{i + 1, line})
	}
	return out
}

func walkGuardFiles(t *testing.T, dir string, visit func(path, body string)) {
	t.Helper()
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		visit(path, string(b))
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", dir, err)
	}
}

// TestNoBareSqlite3InCasesOrDriver: no testplan shell block and no driver
// script but sql.sh names sqlite3 outside a comment; a bare sqlite3 has no
// busy timeout and fails at once with "database is locked" (b.ai5).
func TestNoBareSqlite3InCasesOrDriver(t *testing.T) {
	root := repoRoot(t)
	var offences []string
	report := func(path string, src []numbered) {
		rel, _ := filepath.Rel(root, path)
		text := map[int]string{}
		for _, l := range src {
			text[l.n] = l.text
		}
		for _, n := range bareSqlite3Lines(src) {
			offences = append(offences, fmt.Sprintf("%s:%d: %s", rel, n, strings.TrimSpace(text[n])))
		}
	}
	var blocks, scripts int
	markdown := func(path, body string) {
		if strings.HasSuffix(path, ".md") {
			code, n := shellCodeOf(body)
			blocks += n
			report(path, code)
		}
	}
	walkGuardFiles(t, filepath.Join(root, "tickets", "testplans"), markdown)
	walkGuardFiles(t, filepath.Join(root, "test", "driver"), func(path, body string) {
		switch {
		case path == filepath.Join(root, "test", "driver", "sql.sh"): // the one allowed sqlite3 caller
		case strings.HasSuffix(path, ".md"):
			markdown(path, body)
		case strings.HasPrefix(body, "#!"):
			scripts++
			report(path, asLines(body))
		}
	})
	if blocks == 0 || scripts == 0 {
		t.Fatalf("scanned %d testplan shell blocks and %d driver scripts: want both > 0 (did the layout move?)", blocks, scripts)
	}
	if len(offences) > 0 {
		shown := offences
		if len(shown) > 20 {
			shown = append(shown[:20:20], fmt.Sprintf("... and %d more", len(offences)-20))
		}
		t.Errorf("%d shell lines name sqlite3 outside a full-line comment; run /opt/driver/sql.sh (test/driver/sql.sh beside a driver script) instead:\n%s",
			len(offences), strings.Join(shown, "\n"))
	}
}

const guardedReadVerb = `(?:get-many|get-delivery|get-force|get|status|list)`

// bareReadCommand requires a command position, allowing shell control words,
// command/exec, timeout/env and assignments before the executable. Quotes and
// comments are masked first so messages mentioning a command are not calls (b.ssm).
var bareReadCommand = regexp.MustCompile(`(?:^|[|;&(){}])[ \t]*` +
	`(?:(?:if|elif|then|else|while|until|do|command|exec)[ \t]+|![ \t]*|` +
	`env[ \t]+(?:--?[A-Za-z-]+(?:=[^ \t;|&(){}]+)?[ \t]+)*|` +
	`[A-Za-z_][A-Za-z0-9_]*=[^ \t;|&(){}]*[ \t]+|` +
	`timeout[ \t]+(?:(?:-k|--kill-after)[ \t]+[0-9.]+[smhd]?[ \t]+|--?[A-Za-z-]+(?:=[^ \t;|&(){}]+)?[ \t]+)*[0-9.]+[smhd]?[ \t]+)*` +
	`(?:[A-Za-z0-9_./-]*/)?agent-director[ \t]+` + guardedReadVerb + `(?:[ \t;|&(){}<>]|$)`)

// literalReadCommand covers direct JS/Python process calls with literal program
// and verb arguments, including the driver's run(program, verb) helper (b.ssm).
var literalReadCommand = regexp.MustCompile(`\b(?:spawn(?:Sync)?|exec(?:File)?(?:Sync)?|run|Popen|call|check_output|check_call)\s*\(\s*(?:\[\s*)?["'](?:[^"'\s]*/)?agent-director["']\s*,\s*(?:\[\s*)?["']` + guardedReadVerb + `["']`)

var shellShebang = regexp.MustCompile(`^#![ \t]*(?:/[^ \t\r\n]*/)?(?:env[ \t]+(?:-S[ \t]+)?)?(?:bash|sh)(?:[ \t\r\n]|$)`)

// readCommandCode hides literal text but keeps command substitutions executable,
// including those inside double quotes. It recognizes literal command words,
// not dynamically constructed executable/verb names or shell code in strings.
func readCommandCode(line string) string {
	code := []byte(line)
	var quote byte
	var parens []byte
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case c == '\\' && quote != '\'':
			code[i] = '~'
			if i+1 < len(line) {
				i++
				code[i] = '~'
			}
		case quote != '\'' && c == '$' && i+1 < len(line) && line[i+1] == '(':
			parens = append(parens, quote)
			quote = 0
			i++ // Leave $( visible to the command-position pattern.
		case quote != 0:
			code[i] = '~'
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
			code[i] = '~'
		case c == '#' && (i == 0 || strings.ContainsRune(" \t;|&(){}", rune(line[i-1]))):
			return string(code[:i])
		case c == '(' && len(parens) > 0:
			parens = append(parens, 0)
		case c == ')' && len(parens) > 0:
			quote = parens[len(parens)-1]
			parens = parens[:len(parens)-1]
		}
	}
	return string(code)
}

func bareReadVerbLines(code []numbered) []int {
	var hits []int
	for _, l := range code {
		if bareReadCommand.MatchString(readCommandCode(l.text)) {
			hits = append(hits, l.n)
		}
	}
	return hits
}

func literalReadVerbLines(body string) []int {
	var hits []int
	for _, match := range literalReadCommand.FindAllStringIndex(body, -1) {
		start := strings.LastIndex(body[:match[0]], "\n") + 1
		prefix := strings.TrimSpace(body[start:match[0]])
		if strings.HasPrefix(prefix, "#") || strings.HasPrefix(prefix, "//") {
			continue
		}
		n := strings.Count(body[:match[0]], "\n") + 1
		if len(hits) == 0 || hits[len(hits)-1] != n {
			hits = append(hits, n)
		}
	}
	return hits
}

func literalFenceReadVerbLines(md string) []int {
	// Include shell fences because they can embed Python/JS heredocs. Keep
	// original line numbers and prevent a call from spanning separate fences.
	code, _ := fencedCodeOf(md, "bash", "sh", "shell", "python", "js", "ts", "mjs")
	lines := strings.Split(md, "\n")
	for i := range lines {
		lines[i] = ";"
	}
	for _, l := range code {
		lines[l.n-1] = l.text
	}
	return literalReadVerbLines(strings.Join(lines, "\n"))
}

func readGuardScript(path, body string) bool {
	return strings.HasSuffix(path, ".sh") || (filepath.Ext(path) == "" && shellShebang.MatchString(body))
}

// TestNoBareReadVerbsInCasesOrDriver prevents b.ssm: direct reads can return
// ErrStoreBusy, so cases and drivers must use the bounded ad-read.sh helper.
func TestNoBareReadVerbsInCasesOrDriver(t *testing.T) {
	root := repoRoot(t)
	var offences []string
	report := func(path string, hits []int) {
		rel, err := filepath.Rel(root, path)
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range hits {
			offences = append(offences, fmt.Sprintf("%s:%d: use /opt/driver/ad-read.sh VERB ...", rel, n))
		}
	}
	var blocks, scripts, literalScripts int
	walkGuardFiles(t, filepath.Join(root, "tickets", "testplans"), func(path, body string) {
		if strings.HasSuffix(path, ".md") {
			code, n := shellCodeOf(body)
			blocks += n
			report(path, bareReadVerbLines(code))
			report(path, literalFenceReadVerbLines(body))
		}
	})
	walkGuardFiles(t, filepath.Join(root, "test", "driver"), func(path, body string) {
		switch {
		case readGuardScript(path, body):
			scripts++
			report(path, bareReadVerbLines(asLines(body)))
		case filepath.Ext(path) == ".cjs" || filepath.Ext(path) == ".mjs" || filepath.Ext(path) == ".py":
			literalScripts++
			report(path, literalReadVerbLines(body))
		}
	})
	if blocks == 0 || scripts == 0 || literalScripts == 0 {
		t.Fatalf("scanned %d testplan shell blocks, %d shell drivers and %d JS/Python drivers: want all > 0 (did the layout move?)", blocks, scripts, literalScripts)
	}
	if len(offences) > 0 {
		t.Errorf("%d source lines call a read verb directly (b.ssm):\n%s", len(offences), strings.Join(offences, "\n"))
	}
}

// TestBareReadVerbDetection pins b.ssm's command positions and literal messages.
func TestBareReadVerbDetection(t *testing.T) {
	for _, tc := range []struct {
		name string
		line string
		want bool
	}{
		{"plain get", `agent-director get --instance-id "$id"`, true},
		{"status", `  agent-director status --instance-id "$id"`, true},
		{"get-many", `agent-director get-many a b`, true},
		{"get-delivery", `agent-director get-delivery --delivery-request-id a`, true},
		{"get-force", `agent-director get-force --force-id a`, true},
		{"list", `agent-director list`, true},
		{"substitution", `row="$(agent-director get --instance-id "$id")"`, true},
		{"nested substitution", `echo "$(echo "$(agent-director status)")"`, true},
		{"pipeline", `printf x | agent-director list`, true},
		{"negation", `! agent-director get`, true},
		{"then", `if true; then agent-director list; fi`, true},
		{"do", `while true; do agent-director status; done`, true},
		{"condition", `if agent-director get; then :; fi`, true},
		{"function", `state() { agent-director get | jq -r '.state'; }`, true},
		{"command", `command agent-director get`, true},
		{"exec path", `exec /usr/local/bin/agent-director list`, true},
		{"assignment", `FOO=bar agent-director status`, true},
		{"timeout", `timeout 5 agent-director get`, true},
		{"timeout options", `timeout -k 1 5 /usr/bin/agent-director status`, true},
		{"env", `env -i K=V agent-director list`, true},
		{"after quoted message", `echo "get; agent-director list"; agent-director status`, true},
		{"wrapper", `/opt/driver/ad-read.sh get --instance-id "$id"`, false},
		{"local wrapper", `row="$(ad-read.sh status --instance-id "$id")"`, false},
		{"wrapper delegation", `agent-director "$@"`, false},
		{"comment", `  # agent-director get`, false},
		{"trailing comment", `echo ok # ; agent-director list`, false},
		{"other verbs", `agent-director spawn; agent-director kill; agent-director send-keys; agent-director read-pane; agent-director sweep; agent-director find-missing`, false},
		{"message", `fail "get exited non-zero"`, false},
		{"quoted command mention", `echo "agent-director get"`, false},
		{"quoted separator", `fail "bad; agent-director get"`, false},
		{"single-quoted substitution", `echo '$(agent-director get)'`, false},
		{"escaped substitution", `echo "\$(agent-director get)"`, false},
		{"escaped quotes", `echo "say \"; agent-director get\""`, false},
		{"longer executable", `other-agent-director get`, false},
		{"longer verb", `agent-director get-delivery-extra`, false},
		{"quoted other verb", `agent-director "spawn" get`, false},
		{"escaped separator", `echo \; agent-director get`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := bareReadVerbLines([]numbered{{7, tc.line}})
			want := []int(nil)
			if tc.want {
				want = []int{7}
			}
			if fmt.Sprint(got) != fmt.Sprint(want) {
				t.Errorf("flagged lines %v, want %v in %q", got, want, tc.line)
			}
		})
	}
}

func TestReadGuardSources(t *testing.T) {
	// b.ssm: the shell matcher applies only to shell driver files.
	for _, tc := range []struct {
		path, body string
		want       bool
	}{
		{"helper.sh", "agent-director get", true},
		{"helper", "#!/bin/bash\nagent-director get", true},
		{"helper", "#!/usr/bin/env sh\nagent-director get", true},
		{"helper", "#!/usr/bin/env -S bash -e\nagent-director get", true},
		{"helper", "#!/usr/bin/python3\n", false},
		{"helper", "agent-director get", false},
		{"helper.py", "#!/bin/sh\n", false},
		{"helper.cjs", "#!/usr/bin/env node\n", false},
		{"helper.mjs", "#!/usr/bin/env node\n", false},
	} {
		t.Run(tc.path+tc.body, func(t *testing.T) {
			if got := readGuardScript(tc.path, tc.body); got != tc.want {
				t.Errorf("readGuardScript(%q, %q) = %v, want %v", tc.path, tc.body, got, tc.want)
			}
		})
	}
}

// TestLiteralReadVerbDetection pins direct JS/Python read calls for b.ssm.
func TestLiteralReadVerbDetection(t *testing.T) {
	for _, tc := range []struct {
		name, source string
		want         []int
		markdown     bool
	}{
		{"JS spawn", `spawnSync('agent-director', ['get', '--instance-id', id])`, []int{1}, false},
		{"JS exec", `cp.execFileSync("agent-director", ["status", "--instance-id", id])`, []int{1}, false},
		{"Python subprocess", `subprocess.run(["agent-director", "list"], check=True)`, []int{1}, false},
		{"Python Popen", `subprocess.Popen(['agent-director', 'get-many', 'a'])`, []int{1}, false},
		{"driver helper", `run('agent-director', 'get', instance)`, []int{1}, false},
		{"multiline call", "// read the row\nspawn(\n  '/usr/bin/agent-director',\n  ['get', id]);", []int{2}, false},
		{"wrapper", `spawnSync('/opt/driver/ad-read.sh', ['get', id])`, nil, false},
		{"other verbs", `execFileSync('agent-director', ['hook']); run('agent-director', 'sweep'); run('agent-director', 'find-missing')`, nil, false},
		{"not a call", `const pair = ['agent-director', 'get'];`, nil, false},
		{"comments", "# run('agent-director', 'get')\n// spawn('agent-director', ['list'])", nil, false},
		{"longer names", `spawn('other-agent-director', ['get']); run('agent-director', 'get-delivery-extra')`, nil, false},
		{"MCP and client", `tools.call('get', {id}); client.get(id); client.callTool({name:'get', arguments:{id}})`, nil, false},
		{"testplan languages", "```python\nrun('agent-director', 'get')\n```\n```js\nspawn('agent-director', ['get-delivery'])\n```\n```ts\nexecFileSync('agent-director', ['get-force'])\n```\n```mjs\nspawnSync('agent-director', ['list'])\n```\n```bash\npython3 - <<'PY'\nsubprocess.run(['agent-director', 'status'])\nPY\n```", []int{2, 5, 8, 11, 15}, true},
		{"prose and separate fences", "run('agent-director', 'get')\n```json\nrun('agent-director', 'get')\n```\n```python\nrun('agent-director',\n```\n```js\n'get')\n```", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := literalReadVerbLines(tc.source)
			if tc.markdown {
				got = literalFenceReadVerbLines(tc.source)
			}
			if fmt.Sprint(got) != fmt.Sprint(tc.want) {
				t.Errorf("flagged lines %v, want %v in:\n%s", got, tc.want, tc.source)
			}
		})
	}
}

// TestBareSqlite3Detection pins what the guard flags: sqlite3 anywhere in
// shell code but a full-line comment, and not in prose or other fences.
func TestBareSqlite3Detection(t *testing.T) {
	for _, tc := range []struct {
		name string
		md   string // a markdown body; its shell fences are scanned
		want []int
	}{
		{"plain command", "```bash\nsqlite3 \"$db\" .tables\n```", []int{2}},
		{"inside a quoted string", "```bash\nbash -c \"sqlite3 -readonly $db 'SELECT 1'\"\ntmux send-keys -t \"$p\" \"sqlite3 $db\" Enter\n```", []int{2, 3}},
		{"redirect first", "```sh\n2>/dev/null sqlite3 \"$db\" .tables\n```", []int{2}},
		{"wrapper with options", "```bash\ntimeout -k 1 5 /usr/bin/sqlite3 \"$db\" .tables\n```", []int{2}},
		{"full-line comment", "```bash\n# read it with sqlite3\n  # sqlite3 \"$db\" .tables\n```", nil},
		{"prose and other fences", "Read it with `sqlite3`.\nsqlite3 \"$db\"\n```json\nsqlite3 \"$db\"\n```", nil},
		{"sql.sh and longer names", "```bash\n/opt/driver/sql.sh \"$db\" .tables\nsqlite3_analyzer state.sqlite3 libsqlite3\n```", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, _ := shellCodeOf(tc.md)
			got := bareSqlite3Lines(code)
			if fmt.Sprint(got) != fmt.Sprint(tc.want) {
				t.Errorf("flagged lines %v, want %v in:\n%s", got, tc.want, tc.md)
			}
		})
	}
}
