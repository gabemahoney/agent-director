package realtmux_test

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/testsupport/realtmuxfix"
)

// Per-test tmux isolation, the raw tmux runner and server cleanup (SRD
// SR-20.4). Every socket a helper touches with -S lies under the test's
// private TMUX_TMPDIR, so no helper can reach the default socket path.

// realTmux adds this package's product helpers to the shared private tmux world.
type realTmux struct{ *realtmuxfix.World }

func newRealTmux(t testing.TB) *realTmux {
	t.Helper()
	return &realTmux{World: realtmuxfix.New(t, tmuxPath)}
}

func (r *realTmux) at(t testing.TB, socket string) *realTmux {
	t.Helper()
	return &realTmux{World: r.World.At(t, socket)}
}

func (r *realTmux) fresh(t testing.TB) *realTmux {
	t.Helper()
	return &realTmux{World: r.World.Fresh(t)}
}

func (r *realTmux) trackServer(pid int) { r.TrackProcess(pid) }
func (r *realTmux) trackPane(pid int)   { r.TrackProcess(pid) }

type rawResult = realtmuxfix.Result

var (
	unsetEnv      = realtmuxfix.UnsetEnv
	within        = realtmuxfix.Within
	withoutPrefix = realtmuxfix.WithoutPrefix
	restoreModes  = realtmuxfix.RestoreModes
	socketsUnder  = realtmuxfix.SocketsUnder
	redact        = realtmuxfix.Redact
)

// rawCmd is a raw tmux invocation being configured; run executes it. By
// default it passes -u and -S <socket>, runs in the process's working
// directory with the process environment minus every AGENT_DIRECTOR_*
// variable (the sandbox sets AGENT_DIRECTOR_TEST_SANDBOX).
type rawCmd struct {
	rt       *realTmux
	noS, noU bool
	bare     bool
	add      []string
	drop     []string
	dir      string
}

// raw starts a raw invocation on the bound socket.
func (r *realTmux) raw() *rawCmd { return &rawCmd{rt: r} }

// withoutS omits -S, so tmux resolves the socket from TMUX / TMUX_TMPDIR
// (RN-5 cases). A server-starting or -killing command is refused unless
// that resolution lies under the private TMUX_TMPDIR.
func (c *rawCmd) withoutS() *rawCmd { c.noS = true; return c }

// withoutU omits -u.
func (c *rawCmd) withoutU() *rawCmd { c.noU = true; return c }

// withEnv adds or overrides KEY=VALUE entries (AGENT_DIRECTOR_* included).
func (c *rawCmd) withEnv(kv ...string) *rawCmd { c.add = append(c.add, kv...); return c }

// withoutEnv removes the named variables.
func (c *rawCmd) withoutEnv(keys ...string) *rawCmd { c.drop = append(c.drop, keys...); return c }

// bareEnv starts from an empty environment (env -i); withEnv entries are
// still added.
func (c *rawCmd) bareEnv() *rawCmd { c.bare = true; return c }

// inDir sets the working directory of the tmux client.
func (c *rawCmd) inDir(dir string) *rawCmd { c.dir = dir; return c }

// rawTimeout bounds one raw tmux run.
const rawTimeout = 30 * time.Second

// run executes tmux with args and returns what it printed and its exit
// status; it fails the test only if tmux could not run or timed out.
func (c *rawCmd) run(t testing.TB, args ...string) rawResult {
	t.Helper()
	env := c.environ()
	if c.noS {
		c.guardDefault(t, env, args)
	} else {
		c.rt.TrackSocket(c.rt.Socket)
	}
	var argv []string
	if !c.noU {
		argv = append(argv, "-u")
	}
	if !c.noS {
		argv = append(argv, "-S", c.rt.Socket)
	}
	argv = append(argv, args...)
	res, err := realtmuxfix.Exec(context.Background(), tmuxPath, env, c.dir, rawTimeout, argv)
	if err != nil {
		t.Fatalf("raw tmux %s: %v", redact(strings.Join(args, " ")), err)
	}
	return res
}

// must runs like run and fails the test unless tmux exits 0 with an empty
// standard error; it returns standard output.
func (c *rawCmd) must(t testing.TB, args ...string) string {
	t.Helper()
	res := c.run(t, args...)
	if res.Exit != 0 || res.Stderr != "" {
		t.Fatalf("raw tmux %s: exit %d, stderr %q", redact(strings.Join(args, " ")), res.Exit, redact(res.Stderr))
	}
	return res.Stdout
}

// run and must are the default raw runner on the bound socket.
func (r *realTmux) run(t testing.TB, args ...string) rawResult {
	t.Helper()
	return r.raw().run(t, args...)
}

func (r *realTmux) must(t testing.TB, args ...string) string {
	t.Helper()
	return r.raw().must(t, args...)
}

// format reads one format value for a target (a $N session, %N pane or
// name), e.g. "#{pid}", "#{pane_pid}", "#{pane_dead}" or "#{socket_path}".
func (r *realTmux) format(t testing.TB, target, f string) string {
	t.Helper()
	return strings.TrimSuffix(r.must(t, "display-message", "-p", "-t", target, f), "\n")
}

// formatInt reads one numeric format value for a target.
func (r *realTmux) formatInt(t testing.TB, target, f string) int {
	t.Helper()
	v := r.format(t, target, f)
	n, err := strconv.Atoi(v)
	if err != nil {
		t.Fatalf("format %s of %s is not a number: %q", f, target, v)
	}
	return n
}

// label reads a session's own @ad_owner value by id ("" when unset). The
// value is returned for comparison only; never print it.
func (r *realTmux) label(t testing.TB, sessionID string) string {
	t.Helper()
	return strings.TrimSuffix(r.must(t, "show-options", "-qv", "-t", sessionID, "@ad_owner"), "\n")
}

// environ builds the raw client's environment.
func (c *rawCmd) environ() []string {
	var base []string
	if !c.bare {
		base = os.Environ()
	}
	skip := map[string]bool{}
	for _, k := range c.drop {
		skip[k] = true
	}
	for _, kv := range c.add {
		k, _, _ := strings.Cut(kv, "=")
		skip[k] = true
	}
	out := make([]string, 0, len(base)+len(c.add))
	for _, kv := range base {
		k, _, _ := strings.Cut(kv, "=")
		if !skip[k] && !strings.HasPrefix(k, "AGENT_DIRECTOR_") {
			out = append(out, kv)
		}
	}
	return append(out, c.add...)
}

// serverCommands start or end a server; without -S they are allowed only
// when tmux would resolve a socket under the private TMUX_TMPDIR.
var serverCommands = map[string]bool{"new-session": true, "new": true, "start-server": true, "start": true, "kill-server": true}

// guardDefault fails the test before a -S-less run could start or kill a
// server outside the private TMUX_TMPDIR (the default path above all).
func (c *rawCmd) guardDefault(t testing.TB, env, args []string) {
	t.Helper()
	touches := false
	for _, a := range args {
		touches = touches || serverCommands[a]
	}
	if !touches {
		return
	}
	tmuxVar, _ := envValue(env, "TMUX")
	target, _, _ := strings.Cut(tmuxVar, ",")
	if target == "" {
		target, _ = envValue(env, "TMUX_TMPDIR")
		if target != "" && !filepath.IsAbs(target) {
			wd := c.dir
			if wd == "" {
				wd, _ = os.Getwd()
			}
			target = filepath.Join(wd, target)
		}
		if real, err := filepath.EvalSymlinks(target); err == nil {
			target = real
		} else {
			target = "" // tmux falls back to /tmp
		}
	}
	if target == "" || !within(target, c.rt.Dir) {
		t.Fatalf("refusing a raw tmux server command without -S: it would resolve outside the private TMUX_TMPDIR %s", c.rt.Dir)
	}
}
