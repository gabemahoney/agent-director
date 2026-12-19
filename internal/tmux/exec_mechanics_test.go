package tmux_test

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/internal/tmux"
)

// Call-mechanics tests of the production exec runner (SR-2.3, SR-2.4,
// SR-3.12): each test runs a small sh script as the tmux binary, never tmux.

// execTolerance bounds scheduling slack on top of a call's timeout and wait.
const execTolerance = 500 * time.Millisecond

// Fixture progress is separate from the short product timeouts under test.
const execProgressWatchdog = 30 * time.Second

// execCutShort is the FirstLine of a data call whose pipes the wait closed.
const execCutShort = "output cut short: its pipes stayed open past the pipe-close wait"

// execToken is a well-formed 16-hex label token for the create.
const execToken = "0123456789abcdef"

// execFake writes an sh script run as the tmux binary; in body, $D is its
// private dir holding "out" and "err"; pids appended to $D/gc die at cleanup.
func execFake(t *testing.T, stdout, stderr, body string) (bin, dir string) {
	t.Helper()
	return execFakeInput(t, stdout, stderr, "cat >/dev/null", body)
}

// execFakeInput selects how the same helper handles a source-file stdin.
func execFakeInput(t *testing.T, stdout, stderr, input, body string) (bin, dir string) {
	t.Helper()
	dir = t.TempDir()
	for name, data := range map[string]string{"out": stdout, "err": stderr} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	bin = filepath.Join(dir, "tmux")
	script := "#!/bin/sh\nD='" + dir + "'\n" + `IFS= read -r identity < "/proc/$$/stat"
printf "%s\n" "$identity" > "$D/client-$$"` + "\n" + execCollectorHandshake + "\ncase \" $* \" in *' source-file - '*) " + input + " ;; esac\n" + body + "\n"
	// b.xdb: exclude fork until the executable writer has closed.
	syscall.ForkLock.RLock()
	writeErr := os.WriteFile(bin, []byte(script), 0o755)
	syscall.ForkLock.RUnlock()
	if writeErr != nil {
		t.Fatal(writeErr)
	}
	t.Cleanup(func() {
		for _, pid := range execPids(filepath.Join(dir, "gc")) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	return bin, dir
}

// execOutputPipes tracks this invocation by pipe identity, so parallel calls
// cannot hide leaked read duplicates or write ends behind a global FD count.
type execOutputPipes struct {
	handles []*execOutputPipe
	ready   *os.File
}

type execOutputPipe struct {
	ready *os.File
	dst   io.Writer
	pipe  os.FileInfo
	err   error
}

func (p *execOutputPipes) wrap(dst io.Writer) io.Writer {
	h := &execOutputPipe{dst: dst, ready: p.ready}
	p.handles = append(p.handles, h)
	return h
}

func (p *execOutputPipe) Write(b []byte) (int, error) { return p.dst.Write(b) }

func (p *execOutputPipe) ReadFrom(r io.Reader) (int64, error) {
	if p.pipe == nil && p.err == nil {
		if file, ok := r.(interface{ Stat() (os.FileInfo, error) }); ok {
			p.pipe, p.err = file.Stat()
		} else {
			p.err = fmt.Errorf("output reader %T has no Stat method", r)
		}
		if p.ready != nil {
			if _, err := p.ready.Write([]byte("ready\n")); err != nil && p.err == nil {
				p.err = err
			}
		}
	}
	return io.Copy(p.dst, r)
}

// A child cannot close its output until both collectors have saved identity.
const execCollectorHandshake = `if [ -p "$D/collectors" ]; then
  exec 5< "$D/collectors"
  IFS= read -r first <&5
  IFS= read -r second <&5
  exec 5<&-
fi`

func (p *execOutputPipes) arm(t *testing.T, dir string) {
	t.Helper()
	path := filepath.Join(dir, "collectors")
	if err := syscall.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	var err error
	p.ready, err = os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.ready.Close() })
}

func (p *execOutputPipes) assertClosed(t *testing.T) {
	t.Helper()
	if len(p.handles) == 0 || len(p.handles)%2 != 0 {
		t.Fatalf("tracked %d output pipes, want stdout/stderr pairs", len(p.handles))
	}
	open := execOpenPipes(t)
	for i, h := range p.handles {
		if h.err != nil || h.pipe == nil {
			t.Fatalf("output pipe %d was not observed: %v", i, h.err)
		}
		for _, info := range open {
			if os.SameFile(h.pipe, info) {
				t.Errorf("output pipe %d still open after return", i)
			}
		}
	}
}

func execOpenPipes(t *testing.T) []os.FileInfo {
	t.Helper()
	fdDir := "/proc/self/fd"
	entries, err := os.ReadDir(fdDir)
	if os.IsNotExist(err) {
		fdDir = "/dev/fd"
		entries, err = os.ReadDir(fdDir)
	}
	if err != nil {
		t.Fatal(err)
	}
	var pipes []os.FileInfo
	for _, entry := range entries {
		info, err := os.Stat(filepath.Join(fdDir, entry.Name()))
		if os.IsNotExist(err) || errors.Is(err, syscall.EBADF) {
			continue // the directory reader or another invocation closed it
		}
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode()&os.ModeNamedPipe != 0 {
			pipes = append(pipes, info)
		}
	}
	return pipes
}

// Only serial cases use this snapshot, including startup failures whose
// collectors never run and stdin pipes absent from the output wrapper.
func execAssertNoNewPipes(t *testing.T, before []os.FileInfo) {
	t.Helper()
	for _, after := range execOpenPipes(t) {
		if !slices.ContainsFunc(before, func(old os.FileInfo) bool { return os.SameFile(old, after) }) {
			t.Errorf("new pipe still open after return: %s", after.Name())
		}
	}
}

func execCopyReady(t *testing.T, dir string) *os.File {
	t.Helper()
	path := filepath.Join(dir, "copied")
	if err := syscall.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

// Keep the child alive after closing its writers until selected collectors
// have actually copied EOF or the injected read error, before its exit timer.
func execCopyThenExit(n int) string {
	return `cat "$D/out"
cat "$D/err" >&2
exec 1>&- 2>&-
exec 6< "$D/copied"
for part in ` + strings.Repeat("copied ", n) + `; do
  IFS= read -r observed <&6
done
exec 6<&-
exit 0`
}

// execHeldEndpoint owns a descendant blocked on a release FIFO. Its selected
// inherited endpoint stays open until test cleanup explicitly releases it.
type execHeldEndpoint struct {
	dir     string
	release *os.File
}

func newExecHeldEndpoint(t *testing.T, dir string) *execHeldEndpoint {
	t.Helper()
	path := filepath.Join(dir, "release")
	if err := syscall.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	release, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	h := &execHeldEndpoint{dir: dir, release: release}
	script := "#!/bin/sh\nD='" + dir + "'\n" + `exec 3<&0
exec 4< "$D/release"
IFS= read -r identity < "/proc/$$/stat"
printf "%s\n" "$identity" > "$D/ready-$$"
IFS= read -r released <&4
exit 0
`
	// b.xdb: exclude fork until the executable writer has closed.
	syscall.ForkLock.RLock()
	writeErr := os.WriteFile(filepath.Join(dir, "hold"), []byte(script), 0755)
	syscall.ForkLock.RUnlock()
	if writeErr != nil {
		release.Close()
		t.Fatal(writeErr)
	}
	t.Cleanup(func() {
		pids := execPids(filepath.Join(dir, "gc"))
		for _, pid := range pids {
			if err := h.waitReady(pid); err != nil {
				t.Error(err)
				h.terminateOwned(t, pid)
			}
		}
		_ = release.Close()
		for _, pid := range pids {
			identity, identityErr := h.readyIdentity(pid)
			if identityErr != nil {
				t.Error(identityErr)
			}
			if err := execAwait("held descendant release", func() (bool, error) {
				state, start, err := execProcessIdentity(fmt.Sprintf("/proc/%d/stat", pid))
				if os.IsNotExist(err) {
					return true, nil
				}
				if os.IsPermission(err) {
					return false, nil
				}
				if err != nil {
					return false, err
				}
				if state == "Z" || state == "X" || identityErr == nil && start != identity {
					return true, nil
				}
				_, err = os.Stat(fmt.Sprintf("/proc/%d/fd/4", pid))
				if os.IsNotExist(err) {
					return true, nil
				}
				if os.IsPermission(err) {
					return false, nil
				}
				return false, err
			}); err != nil {
				h.terminateOwned(t, pid)
				t.Error(err)
			}
		}

		if err := os.WriteFile(filepath.Join(dir, "gc"), nil, 0600); err != nil {
			t.Error(err)
		}
	})
	return h
}

// /proc stat field 22 guards observations against PID reuse; comm may
// contain spaces and parentheses, so parse after its last closing parenthesis.
func execProcessIdentity(path string) (state, start string, err error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", "", err
	}
	end := strings.LastIndexByte(string(raw), ')')
	if end < 0 {
		return "", "", io.ErrUnexpectedEOF
	}
	fields := strings.Fields(string(raw[end+1:]))
	if len(fields) < 20 {
		return "", "", io.ErrUnexpectedEOF
	}
	return fields[0], fields[19], nil
}

func (h *execHeldEndpoint) readyIdentity(pid int) (string, error) {
	_, start, err := execProcessIdentity(filepath.Join(h.dir, fmt.Sprintf("ready-%d", pid)))
	return start, err
}

func (h *execHeldEndpoint) waitReady(pid int) error {
	return execAwait("held endpoint ready", func() (bool, error) {
		_, err := h.readyIdentity(pid)
		if os.IsNotExist(err) || errors.Is(err, io.ErrUnexpectedEOF) {
			return false, nil
		}
		return err == nil, err
	})
}

func (h *execHeldEndpoint) assertReaped(t *testing.T, pid int) {
	t.Helper()
	var original string
	if err := execAwait("client identity", func() (bool, error) {
		_, start, err := execProcessIdentity(filepath.Join(h.dir, fmt.Sprintf("client-%d", pid)))
		if os.IsNotExist(err) || errors.Is(err, io.ErrUnexpectedEOF) {
			return false, nil
		}
		original = start
		return err == nil, err
	}); err != nil {
		t.Fatal(err)
	}
	if err := execAwait("direct child reaped", func() (bool, error) {
		_, start, err := execProcessIdentity(fmt.Sprintf("/proc/%d/stat", pid))
		if os.IsNotExist(err) {
			return true, nil
		}
		if os.IsPermission(err) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return start != original, nil
	}); err != nil {
		t.Fatal(err)
	}
}

func (h *execHeldEndpoint) terminateOwned(t *testing.T, pid int) {
	t.Helper()
	state, start, err := execProcessIdentity(fmt.Sprintf("/proc/%d/stat", pid))
	if os.IsNotExist(err) || err == nil && (state == "Z" || state == "X") {
		return
	}
	if err != nil {
		t.Error(err)
		return
	}
	if original, err := h.readyIdentity(pid); err == nil && start != original {
		return
	}
	release, err := os.Stat(filepath.Join(h.dir, "release"))
	if err != nil {
		t.Error(err)
		return
	}
	gate, err := os.Stat(fmt.Sprintf("/proc/%d/fd/4", pid))
	if err != nil || !os.SameFile(release, gate) {
		t.Errorf("cannot prove ownership before terminating holder %d: %v", pid, err)
		return
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		t.Error(err)
	}
}

// FD 3 retains stdin while FD 4 waits for release; 1/2 are output writers.
// Inspect actual open endpoints, never kill(pid, 0), which also accepts zombies.
func (h *execHeldEndpoint) assertHeld(t *testing.T, streams string) {
	t.Helper()
	pids := execPids(filepath.Join(h.dir, "gc"))
	if len(pids) == 0 {
		t.Fatal("held descendant PID was not recorded")
	}
	release, err := h.release.Stat()
	if err != nil {
		t.Fatal(err)
	}
	for _, pid := range pids {
		if err := h.waitReady(pid); err != nil {
			t.Fatal(err)
		}
		original, err := h.readyIdentity(pid)
		if err != nil {
			t.Fatal(err)
		}
		state, start, err := execProcessIdentity(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil || state == "Z" || state == "X" || start != original {
			t.Fatalf("held descendant %d exited or was replaced: state=%s start=%s want=%s err=%v", pid, state, start, original, err)
		}
		gate, err := os.Stat(fmt.Sprintf("/proc/%d/fd/4", pid))
		if err != nil || !os.SameFile(release, gate) {
			t.Fatalf("descendant %d no longer owns its release gate: %v", pid, err)
		}
		fds := []int{1, 2}
		if streams == "stdout" {
			fds = []int{1}
		} else if streams == "stderr" {
			fds = []int{2}
		} else if streams == "stdin" {
			fds = []int{3}
		}
		for _, fd := range fds {
			endpoint, err := os.Stat(fmt.Sprintf("/proc/%d/fd/%d", pid, fd))
			if err != nil || endpoint.Mode()&os.ModeNamedPipe == 0 || os.SameFile(release, endpoint) {
				t.Fatalf("descendant %d does not own selected %s FD %d: %v", pid, streams, fd, err)
			}
		}
	}
}

func execHoldCommand(stream string) string {
	redirect := ""
	if stream == "stdout" {
		redirect = " 2>/dev/null"
	} else if stream == "stderr" {
		redirect = " >/dev/null"
	} else if stream == "stdin" {
		redirect = " >/dev/null 2>&1"
	}
	// Preserve stdin before the shells asynchronous-command /dev/null setup.
	return "exec 7<&0\n" + `"$D/hold" <&7 7<&-` + redirect + ` & echo $! >> "$D/gc"` + "\nexec 7<&-\n"
}

// execPids reads the pids written one per line to path (none if absent).
func execPids(path string) []int {
	data, _ := os.ReadFile(path)
	var pids []int
	for _, f := range strings.Fields(string(data)) {
		if pid, err := strconv.Atoi(f); err == nil {
			pids = append(pids, pid)
		}
	}
	return pids
}

// execCreate runs the create with fixed arguments.
func execCreate(c *tmux.Client, socket string, forward []string) (tmux.CreateReply, error) {
	return c.NewSessionWithEnvPolicy(socket, "agent-x", "/tmp", nil, []string{"true"}, execToken, "id-1", tmuxfix.StoreID, nil, nil, forward)
}

// roomyTimeouts gives every class 3 s, far past the wait, with pipe-close wait w.
func roomyTimeouts(w time.Duration) tmux.Timeouts {
	return tmux.Timeouts{Query: 3 * time.Second, Action: 3 * time.Second, Create: 3 * time.Second, WaitDelay: w}
}

// A hung client is killed at its class timeout and reaped; the error names
// the call and the timeout in seconds, and the wait bounds held pipes.
func TestExecTimeoutTerminatesAndReaps(t *testing.T) {
	t.Setenv("OPENROUTER_API_KEY", "synthetic-forwarded-key")
	to := tmux.Timeouts{Query: 100 * time.Millisecond, Action: 200 * time.Millisecond,
		Create: 300 * time.Millisecond, WaitDelay: 50 * time.Millisecond}
	calls := []struct {
		name    string
		call    tmux.Call
		timeout time.Duration
		seconds string
		run     func(c *tmux.Client, socket string) error
	}{
		{"lookup", tmux.CallLookup, to.Query, "0.1 s", func(c *tmux.Client, s string) error { _, err := c.Lookup(s); return err }},
		{"pane kill", tmux.CallKillPane, to.Action, "0.2 s", func(c *tmux.Client, s string) error { return c.KillPane(s, "%1") }},
		{"create/argv", tmux.CallCreate, to.Create, "0.3 s", func(c *tmux.Client, s string) error { _, err := execCreate(c, s, nil); return err }},
		{"create/stdin", tmux.CallCreate, to.Create, "0.3 s", func(c *tmux.Client, s string) error {
			_, err := execCreate(c, s, []string{"OPENROUTER_API_KEY"})
			return err
		}},
	}
	// Exact short bounds classify even an unscheduled child. These rows do
	// not claim that its program reached a PID/holder observation boundary.
	for _, tc := range calls {
		t.Run(tc.name+"/classification", func(t *testing.T) {
			bin, dir := execFake(t, "", "", `exec "$D/hold"`)
			newExecHeldEndpoint(t, dir)
			before := execOpenPipes(t)
			start := time.Now()
			err := tc.run(tmux.New(bin, to), testSocket)
			elapsed := time.Since(start)
			execAssertNoNewPipes(t, before)
			ce := callError(t, err)
			if ce.Failure != tmux.FailTimeout || ce.Call != tc.call || ce.Timeout != tc.timeout || ce.ExitStatus != -1 {
				t.Fatalf("short timeout = %+v; want %s/%s", ce, tc.call, tc.timeout)
			}
			if !strings.Contains(ce.Error(), "tmux "+string(tc.call)) || !strings.Contains(ce.Error(), "no answer within "+tc.seconds) {
				t.Fatalf("timeout wording: %s", ce.Error())
			}
			if elapsed < tc.timeout || elapsed > tc.timeout+to.WaitDelay+execTolerance {
				t.Fatalf("short timeout returned after %s; configured %s plus wait/tolerance", elapsed, tc.timeout)
			}
		})
	}
	// One representative exercises the shared physical terminate/reap and
	// held-output path with a progress allowance for real helper startup.
	t.Run("reported-client-and-held-pipes", func(t *testing.T) {
		bin, dir := execFake(t, "", "", `echo $$ > "$D/pid"`+"\n"+execHoldCommand("both")+`exec "$D/hold"`)
		hold := newExecHeldEndpoint(t, dir)
		progress := roomyTimeouts(to.WaitDelay)
		progress.Query = execProgressWatchdog
		before := execOpenPipes(t)
		_, err := tmux.New(bin, progress).Lookup(testSocket)
		execAssertNoNewPipes(t, before)
		ce := callError(t, err)
		if ce.Failure != tmux.FailTimeout || ce.Call != tmux.CallLookup || ce.Timeout != progress.Query || ce.ExitStatus != -1 {
			t.Fatalf("reported timeout = %+v", ce)
		}
		pids := execPids(filepath.Join(dir, "pid"))
		if len(pids) != 1 {
			t.Fatalf("reported client PID missing: %v", pids)
		}
		if err := hold.waitReady(pids[0]); err != nil {
			t.Fatal(err)
		}
		hold.assertReaped(t, pids[0])
		hold.assertHeld(t, "both")
	})
}

// An exit 0 whose pipes a grandchild holds returns after the pipe-close wait:
// success for actions, FailUnrecognized for data calls, reply-driven for create.
func TestExecPipeCloseWaitPerCallKind(t *testing.T) {
	t.Setenv("OPENROUTER_API_KEY", "synthetic-forwarded-key")
	const wait = 50 * time.Millisecond
	fullReply := tmux.CreateReply{SessionID: "$1", ServerPID: 123, ServerStart: 456, PaneID: "%2", PanePID: 789}
	lookupLine := tmuxfix.SessionLine("$1", 100, 200, 300, "agent-x", "") + "\n"
	paneLine := tmuxfix.PaneLine("$1", 0, 0, "%1", 42, "") + "\n"
	cutShort := tmuxfix.Find(tmuxfix.CreateReplies(), "create/reply-cut-short").Stdout
	noValue := func(err error) (any, error) { return nil, err }
	cases := []struct {
		name     string
		zeroWait bool
		stdout   string
		run      func(c *tmux.Client, socket string) (any, error)
		want     any  // the value on success, when checked
		wantCut  bool // FailUnrecognized with the cut-short FirstLine
	}{
		{name: "pane kill", run: func(c *tmux.Client, s string) (any, error) { return noValue(c.KillPane(s, "%1")) }},
		{name: "text and Enter", run: func(c *tmux.Client, s string) (any, error) { return noValue(c.SendKeysPane(s, "%1", "hi", true)) }},
		{name: "label by id", run: func(c *tmux.Client, s string) (any, error) {
			return noValue(c.SetLabel(s, "$1", "%1", execToken, "id-1", tmuxfix.StoreID))
		}},
		{name: "lookup", stdout: lookupLine, wantCut: true,
			run: func(c *tmux.Client, s string) (any, error) { return c.Lookup(s) }},
		{name: "pane listing", stdout: paneLine, wantCut: true,
			run: func(c *tmux.Client, s string) (any, error) { return c.ListPanes(s) }},
		{name: "capture", stdout: "pane text\n", wantCut: true,
			run: func(c *tmux.Client, s string) (any, error) { return c.CapturePaneID(s, "%1", 10, false) }},
		{name: "zero wait still returns/pane kill", zeroWait: true,
			run: func(c *tmux.Client, s string) (any, error) { return noValue(c.KillPane(s, "%1")) }},
		{name: "zero wait still returns/lookup", zeroWait: true, stdout: lookupLine, wantCut: true,
			run: func(c *tmux.Client, s string) (any, error) { return c.Lookup(s) }},
	}
	for _, route := range []string{"argv", "stdin"} {
		var forward []string
		if route == "stdin" {
			forward = []string{"OPENROUTER_API_KEY"}
		}
		for _, reply := range []struct {
			name, stdout string
			want         any
			cut          bool
		}{
			{"full", tmuxfix.CreateReplyLine(fullReply), fullReply, false},
			{"partial", cutShort, nil, true}, {"none", "", nil, true},
		} {
			cases = append(cases, struct {
				name     string
				zeroWait bool
				stdout   string
				run      func(*tmux.Client, string) (any, error)
				want     any
				wantCut  bool
			}{name: "create/" + route + "/" + reply.name, stdout: reply.stdout, want: reply.want, wantCut: reply.cut,
				run: func(c *tmux.Client, s string) (any, error) { return execCreate(c, s, forward) }})
		}
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := wait
			if tc.zeroWait {
				w = 0
			}
			to := roomyTimeouts(w)
			bin, dir := execFake(t, tc.stdout, "", execHoldCommand("both")+"cat \"$D/out\"\nexit 0")
			hold := newExecHeldEndpoint(t, dir)
			before := execOpenPipes(t)
			start := time.Now()
			got, err := tc.run(tmux.New(bin, to), "/tmp/tmux-1000/default")
			elapsed := time.Since(start)
			execAssertNoNewPipes(t, before)
			hold.assertHeld(t, "both")
			// Two invocations at most (text then Enter), each ending at its wait.
			if elapsed > 2*w+execTolerance {
				t.Errorf("returned after %v, want within the pipe-close wait %v (+ tolerance)", elapsed, w)
			}
			if !tc.wantCut {
				if err != nil {
					t.Fatalf("error = %v, want success", err)
				}
				if tc.want != nil && !reflect.DeepEqual(got, tc.want) {
					t.Errorf("reply = %+v, want %+v", got, tc.want)
				}
				return
			}
			ce := callError(t, err)
			if ce.Failure != tmux.FailUnrecognized || ce.FirstLine != execCutShort || ce.ExitStatus != 0 {
				t.Errorf("CallError = %+v, want FailUnrecognized, FirstLine %q, ExitStatus 0", *ce, execCutShort)
			}
		})
	}
}

// Standard output and standard error are captured apart: replies are
// recognised from stderr only and data is read from stdout only.
func TestExecStreamsSeparate(t *testing.T) {
	to := roomyTimeouts(50 * time.Millisecond)
	noServer := tmuxfix.NoServer("/tmp/x")
	cases := []struct {
		name           string
		stdout, stderr string
		exit           int
		run            func(c *tmux.Client, socket string) (string, error)
		wantText       string
		wantFail       tmux.Failure
		wantSocket     string
		wantLine       string
	}{
		{name: "reply on stderr, data on stdout", stdout: tmuxfix.SessionLine("$1", 100, 200, 300, "agent-x", "") + "\n",
			stderr: noServer.Stderr, exit: noServer.Exit,
			run:      func(c *tmux.Client, s string) (string, error) { _, err := c.Lookup(s); return "", err },
			wantFail: tmux.FailNoServer, wantSocket: noServer.Socket},
		{name: "reply on stdout only", stdout: noServer.Stderr, stderr: "something else\n", exit: 1,
			run:      func(c *tmux.Client, s string) (string, error) { return "", c.KillPane(s, "%1") },
			wantFail: tmux.FailUnrecognized, wantLine: "something else"},
		{name: "exit 0 data excludes stderr", stdout: "pane text\n", stderr: "warning\n",
			run:      func(c *tmux.Client, s string) (string, error) { return c.CapturePaneID(s, "%1", 10, false) },
			wantText: "pane text\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bin, _ := execFake(t, tc.stdout, tc.stderr, "cat \"$D/out\"\ncat \"$D/err\" >&2\nexit "+strconv.Itoa(tc.exit))
			got, err := tc.run(tmux.New(bin, to), "/tmp/tmux-1000/default")
			if tc.wantFail == 0 {
				if err != nil || got != tc.wantText {
					t.Fatalf("got (%q, %v), want (%q, nil)", got, err, tc.wantText)
				}
				return
			}
			ce := callError(t, err)
			if ce.Failure != tc.wantFail || ce.Socket != tc.wantSocket || ce.FirstLine != tc.wantLine || ce.ExitStatus != tc.exit {
				t.Errorf("CallError = %+v, want %v, Socket %q, FirstLine %q, ExitStatus %d",
					*ce, tc.wantFail, tc.wantSocket, tc.wantLine, tc.exit)
			}
		})
	}
}

// execCompletionGate parks before the first read or after the actual copy.
// Its own reader must close before release; elapsed time never supplies the
// signal that the pipe-close path has fired.
type execCompletionGate struct {
	dst         io.Writer
	readError   bool
	beforeRead  bool
	copiedReady io.Writer
	called      bool
	copied      int64
	copyErr     error
	closed      bool
	gateErr     error
	closedErr   error
}

func execCompletionTimeouts() tmux.Timeouts {
	return tmux.Timeouts{Query: execProgressWatchdog, Action: execProgressWatchdog,
		Create: execProgressWatchdog, WaitDelay: 100 * time.Millisecond}
}

// Older Go versions report an internal closed-file sentinel from pipe Stat
// that errors.Is does not equate with os.ErrClosed. Obtain that same sentinel
// from our own closed pipe instead of matching version-specific error text.
func execClosedPipeStatError(t *testing.T) error {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	_, err = r.Stat()
	if err == nil || errors.Unwrap(err) == nil {
		t.Fatalf("closed pipe Stat returned %v, want wrapped closed-file error", err)
	}
	return errors.Unwrap(err)
}

func (g *execCompletionGate) Write(p []byte) (int, error) { return g.dst.Write(p) }

func (g *execCompletionGate) ReadFrom(r io.Reader) (int64, error) {
	first := !g.called
	g.called = true
	if g.beforeRead && first {
		g.gateErr = g.waitClosed(r)
		if g.gateErr != nil {
			return 0, g.gateErr
		}
	}
	input := r
	if g.readError {
		input = &execCopyErrorReader{reader: r}
	}
	g.copied, g.copyErr = io.Copy(g.dst, input)
	if first && g.copiedReady != nil {
		if _, err := g.copiedReady.Write([]byte("copied\n")); err != nil {
			return g.copied, err
		}
	}
	if !g.beforeRead {
		g.gateErr = g.waitClosed(r)
	}
	if g.gateErr != nil {
		return g.copied, g.gateErr
	}
	return g.copied, g.copyErr
}

func (g *execCompletionGate) waitClosed(r io.Reader) error {
	// os.File WriterTo can hide WriteTo while retaining Stat. Observing
	// closure never consumes the unread bytes or changes blocking mode.
	file, ok := r.(interface{ Stat() (os.FileInfo, error) })
	if !ok {
		return fmt.Errorf("copy reader %T has no Stat method", r)
	}
	return execAwait("copy reader closure", func() (bool, error) {
		_, err := file.Stat()
		if errors.Is(err, os.ErrClosed) || errors.Is(err, g.closedErr) {
			g.closed = true
			return true, nil
		}
		if err != nil {
			return false, fmt.Errorf("observe own copy reader: %w", err)
		}
		return false, nil
	})
}

// A final observation handles descheduling across the watchdog boundary.
func execAwait(label string, condition func() (bool, error)) error {
	deadline := time.Now().Add(execProgressWatchdog)
	for time.Now().Before(deadline) {
		if ready, err := condition(); ready || err != nil {
			return err
		}
		time.Sleep(time.Millisecond)
	}
	if ready, err := condition(); ready || err != nil {
		return err
	}
	return fmt.Errorf("%s did not complete within %s", label, execProgressWatchdog)
}

// execCopyErrorReader preserves a real byte from the helper, then injects a
// read failure before EOF. The production collector must not call this clean.
type execCopyErrorReader struct {
	reader io.Reader
	read   bool
}

func (r *execCopyErrorReader) Read(p []byte) (int, error) {
	if r.read {
		return 0, io.ErrUnexpectedEOF
	}
	r.read = true
	return r.reader.Read(p[:min(len(p), 1)])
}

// Parallel: prepare scripts before the barrier so concurrent forks cannot
// inherit writable executable descriptors. All subprocesses,
// gates, files and cleanup PIDs belong to this test. b.ftd: a late copier
// result must not turn clean EOF into a cut.
func TestExecCleanEOFBeforeCopierCompletion(t *testing.T) {
	closedErr := execClosedPipeStatError(t)
	const output, diagnostic = "complete capture\n", "separate diagnostic\n"
	cases := []struct {
		name           string
		stdout, stderr bool
	}{
		{name: "stdout", stdout: true},
		{name: "stderr", stderr: true},
		{name: "both", stdout: true, stderr: true},
	}
	bins := make([]string, len(cases))
	dirs := make([]string, len(cases))
	for i, streams := range cases {
		n := 1
		if streams.stdout && streams.stderr {
			n = 2
		}
		bins[i], dirs[i] = execFake(t, output, diagnostic, execCopyThenExit(n))
	}
	t.Parallel()
	for i, streams := range cases {
		t.Run(streams.name, func(t *testing.T) {
			bin := bins[i]
			copied := execCopyReady(t, dirs[i])
			var pipes execOutputPipes
			pipes.arm(t, dirs[i])
			var gates []*execCompletionGate
			index := 0
			client := tmux.NewWithOutputWrapper(bin, execCompletionTimeouts(), func(dst io.Writer) io.Writer {
				delay := []bool{streams.stdout, streams.stderr}[index]
				index++
				if !delay {
					return pipes.wrap(dst)
				}
				gate := &execCompletionGate{dst: dst, closedErr: closedErr, copiedReady: copied}
				gates = append(gates, gate)
				return pipes.wrap(gate)
			})
			got, err := client.CapturePaneID("/tmp/owned-synthetic-socket", "%1", 10, false)
			pipes.assertClosed(t)
			for _, gate := range gates {
				if !gate.called || !gate.closed || gate.copyErr != nil || gate.copied == 0 {
					t.Fatalf("gate did not observe complete actual copy then descriptor close: called=%v closed=%v bytes=%d copy error=%v gate error=%v got=%q err=%v err_detail=%#v", gate.called, gate.closed, gate.copied, gate.copyErr, gate.gateErr, got, err, err)
				}
			}
			if err != nil || got != output {
				t.Fatalf("capture after real EOF = %q, %v; want full output %q and success", got, err, output)
			}
		})
	}
}

// Parallel: each case owns its helper, collector gates and tracked pipe
// identities. b.gfx h7: EOF can be ready before a collector gets its first read.
func TestExecEOFReadyBeforeCollectorRead(t *testing.T) {
	closedErr := execClosedPipeStatError(t)
	const output, diagnostic = "complete capture with unread tail\n", "complete diagnostic\n"
	cases := []struct {
		name           string
		stdout, stderr bool
		zeroWait       bool
	}{
		{name: "stdout", stdout: true},
		{name: "stderr", stderr: true},
		{name: "both", stdout: true, stderr: true},
		{name: "zero-wait", stdout: true, stderr: true, zeroWait: true},
	}
	type helper struct{ bin, dir string }
	helpers := make([]helper, len(cases))
	for i := range cases {
		helpers[i].bin, helpers[i].dir = execFake(t, output, diagnostic, `cat "$D/out"
cat "$D/err" >&2
exec 1>&- 2>&-
printf "both writers closed\n" > "$D/closed"
exit 0`)
	}
	t.Parallel()
	for i, streams := range cases {
		t.Run(streams.name, func(t *testing.T) {
			var pipes execOutputPipes
			pipes.arm(t, helpers[i].dir)
			var gates []*execCompletionGate
			index := 0
			to := execCompletionTimeouts()
			if streams.zeroWait {
				to.WaitDelay = 0
			}
			client := tmux.NewWithOutputWrapper(helpers[i].bin, to, func(dst io.Writer) io.Writer {
				delay := []bool{streams.stdout, streams.stderr}[index]
				index++
				if delay {
					gate := &execCompletionGate{dst: dst, beforeRead: true, closedErr: closedErr}
					gates = append(gates, gate)
					dst = gate
				}
				return pipes.wrap(dst)
			})
			got, err := client.CapturePaneID("/tmp/owned-synthetic-socket", "%1", 10, false)
			pipes.assertClosed(t)
			if data, readErr := os.ReadFile(filepath.Join(helpers[i].dir, "closed")); readErr != nil || string(data) != "both writers closed\n" {
				t.Fatalf("child did not prove writer closure: marker=%q err=%v", data, readErr)
			}
			for _, gate := range gates {
				if !gate.called || !gate.closed || gate.gateErr != nil {
					t.Fatalf("collector did not wait before its first read for pipe-close: %+v", gate)
				}
			}
			if streams.zeroWait {
				ce := callError(t, err)
				if got != "" || ce.Failure != tmux.FailUnrecognized || ce.FirstLine != execCutShort {
					t.Fatalf("zero wait recovered unread output: capture=%q error=%+v", got, ce)
				}
				for _, gate := range gates {
					if gate.copied != 0 {
						t.Fatal("zero wait started a late drain")
					}
				}
				return
			}
			if err != nil || got != output {
				t.Fatalf("EOF-ready capture before collector read = %q, %v; want full output %q and success", got, err, output)
			}
		})
	}
}

// Parallel: scripts are prepared before the barrier; helpers and their held
// writer PIDs belong only to this test.
// b.ftd: one clean stream cannot excuse the other stream's open writer.
func TestExecOneStreamHeldStillCutsOutput(t *testing.T) {
	closedErr := execClosedPipeStatError(t)
	cases := []struct {
		name, hold string
		recover    string
	}{
		{name: "stdout", hold: "stdout"},
		{name: "stderr", hold: "stderr"},
		{name: "recover-stdout-stderr-held", hold: "stderr", recover: "stdout"},
		{name: "recover-stderr-stdout-held", hold: "stdout", recover: "stderr"},
	}
	bins := make([]string, len(cases))
	dirs := make([]string, len(cases))
	holds := make([]*execHeldEndpoint, len(cases))
	for i, stream := range cases {
		bins[i], dirs[i] = execFake(t, "complete-looking capture\n", "diagnostic\n", execHoldCommand(stream.hold)+"cat \"$D/out\"\ncat \"$D/err\" >&2\nexit 0")
		holds[i] = newExecHeldEndpoint(t, dirs[i])
	}
	t.Parallel()
	for i, stream := range cases {
		t.Run(stream.name, func(t *testing.T) {
			bin := bins[i]
			var pipes execOutputPipes
			pipes.arm(t, dirs[i])
			var gate *execCompletionGate
			index := 0
			client := tmux.NewWithOutputWrapper(bin, execCompletionTimeouts(), func(dst io.Writer) io.Writer {
				selected := []string{"stdout", "stderr"}[index] == stream.recover
				index++
				if selected {
					gate = &execCompletionGate{dst: dst, beforeRead: true, closedErr: closedErr}
					dst = gate
				}
				return pipes.wrap(dst)
			})
			got, err := client.CapturePaneID("/tmp/owned-synthetic-socket", "%1", 10, false)
			pipes.assertClosed(t)
			holds[i].assertHeld(t, stream.hold)
			if stream.recover != "" && (gate == nil || !gate.closed || gate.gateErr != nil || gate.copied == 0 || gate.copyErr != nil) {
				t.Fatalf("unheld stream was not recovered through EOF: %+v", gate)
			}
			ce := callError(t, err)
			if got != "" || ce.Failure != tmux.FailUnrecognized || ce.FirstLine != execCutShort || ce.ExitStatus != 0 {
				t.Fatalf("held %s capture = %q, %+v; want cut-short refusal without partial output", stream.name, got, *ce)
			}
		})
	}
}

// Parallel: scripts are prepared before the barrier; both the failed reader
// and the helper belong only to this test.
// b.ftd: delayed completion after a partial/error read is not clean EOF.
func TestExecCopyErrorBeforeCompletionStillCutsOutput(t *testing.T) {
	closedErr := execClosedPipeStatError(t)
	streams := []string{"stdout", "stderr"}
	bins := make([]string, len(streams))
	dirs := make([]string, len(streams))
	for i := range streams {
		bins[i], dirs[i] = execFake(t, "complete capture\n", "diagnostic\n", execCopyThenExit(1))
	}
	t.Parallel()
	for i, stream := range streams {
		t.Run(stream, func(t *testing.T) {
			bin := bins[i]
			copied := execCopyReady(t, dirs[i])
			var pipes execOutputPipes
			pipes.arm(t, dirs[i])
			var gate *execCompletionGate
			index := 0
			client := tmux.NewWithOutputWrapper(bin, execCompletionTimeouts(), func(dst io.Writer) io.Writer {
				selected := []string{"stdout", "stderr"}[index] == stream
				index++
				if !selected {
					return pipes.wrap(dst)
				}
				gate = &execCompletionGate{dst: dst, readError: true, closedErr: closedErr, copiedReady: copied}
				return pipes.wrap(gate)
			})
			got, err := client.CapturePaneID("/tmp/owned-synthetic-socket", "%1", 10, false)
			pipes.assertClosed(t)
			if gate == nil || !gate.called || !gate.closed || gate.copied != 1 || !errors.Is(gate.copyErr, io.ErrUnexpectedEOF) {
				t.Fatalf("partial/error gate did not execute: %+v got=%q err=%v err_detail=%#v", gate, got, err, err)
			}
			ce := callError(t, err)
			if got != "" || ce.Failure != tmux.FailUnrecognized || ce.FirstLine != execCutShort || ce.ExitStatus != 0 {
				t.Fatalf("failed %s copy = %q, %+v; want cut-short refusal", stream, got, *ce)
			}
		})
	}
}

// Serial: before/after pipe identities cover stdin and startup failures,
// whose collectors never start. b.gfx: guard coverage of owned stdin.
func TestExecOwnedStdin(t *testing.T) {
	command := []string{"true"}
	for range 64 {
		command = append(command, strings.Repeat("x", 24*1024)+"quote'雪\\\n")
	}
	reply := tmuxfix.CreateReplyLine(tmuxfix.RecordedCreate)
	run := func(c *tmux.Client) (tmux.CreateReply, error) {
		return c.NewSession(testSocket, "agent-input", "/tmp", nil, command, execToken, "id-input", tmuxfix.StoreID)
	}
	var want []byte
	probe := tmux.NewWithRunner("synthetic", execCompletionTimeouts(), func(inv tmux.Invocation) tmux.RunResult {
		want = append([]byte(nil), inv.Stdin...)
		return tmux.RunResult{Status: tmux.RunExited, ExitStatus: 0, Stdout: []byte(reply)}
	})
	if _, err := run(probe); err != nil || len(want) < 1024*1024 {
		t.Fatalf("large stdin route was not selected: bytes=%d err=%v", len(want), err)
	}
	for _, tc := range []struct {
		name, input string
		failure     tmux.Failure
		short       bool
	}{
		{name: "complete", input: `cat > "$D/in"`},
		{name: "exit-with-unread-input", input: strings.TrimSpace(execHoldCommand("stdin"))},
		{name: "timeout-with-unread-input", input: `echo $$ > "$D/pid"; exec "$D/hold"`, failure: tmux.FailTimeout},
		{name: "startup-failure", input: `cat > "$D/in"`, failure: tmux.FailUnavailable},
		{name: "timeout-classification", input: `exec "$D/hold"`, failure: tmux.FailTimeout, short: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin, dir := execFakeInput(t, reply, "", tc.input, `echo $$ > "$D/pid"`+"\ncat \"$D/out\"\nexit 0")
			hold := newExecHeldEndpoint(t, dir)
			to := execCompletionTimeouts()
			if tc.short {
				to.Create = 100 * time.Millisecond
			}
			if tc.failure == tmux.FailUnavailable {
				bin = filepath.Join(dir, "missing")
			}
			var gate *execCompletionGate
			closedErr := execClosedPipeStatError(t)
			index := 0
			c := tmux.NewWithOutputWrapper(bin, to, func(dst io.Writer) io.Writer {
				if index == 0 && (tc.name == "exit-with-unread-input" || tc.failure == tmux.FailTimeout && !tc.short) {
					gate = &execCompletionGate{dst: dst, closedErr: closedErr}
					dst = gate
				}
				index++
				return dst
			})
			before := execOpenPipes(t)
			got, err := run(c)
			execAssertNoNewPipes(t, before)
			if gate != nil && (!gate.closed || gate.gateErr != nil) {
				t.Fatalf("stdin cleanup did not reach the pipe-close gate: %+v", gate)
			}
			if tc.failure != 0 {
				ce := callError(t, err)
				if ce.Failure != tc.failure || ce.Call != tmux.CallCreate || ce.ExitStatus != -1 ||
					(tc.failure == tmux.FailTimeout && ce.Timeout != to.Create) {
					t.Fatalf("create stdin failure = %+v; want %v", ce, tc.failure)
				}
				if tc.short && !strings.Contains(ce.Error(), "no answer within 0.1 s") {
					t.Fatalf("short stdin timeout wording: %s", ce.Error())
				}
			} else if err != nil || got != tmuxfix.RecordedCreate {
				t.Fatalf("create stdin result = %+v, %v", got, err)
			}
			if tc.name == "complete" {
				data, err := os.ReadFile(filepath.Join(dir, "in"))
				if err != nil || string(data) != string(want) {
					t.Fatalf("stdin transport changed bytes: got %d, want %d; err=%v", len(data), len(want), err)
				}
			}
			if tc.name == "exit-with-unread-input" {
				hold.assertHeld(t, "stdin")
			}
			if tc.failure != tmux.FailUnavailable && !tc.short {
				pids := execPids(filepath.Join(dir, "pid"))
				if len(pids) != 1 {
					t.Fatalf("direct stdin child PID missing: %v", pids)
				}
				if tc.failure == tmux.FailTimeout {
					if err := hold.waitReady(pids[0]); err != nil {
						t.Fatal(err)
					}
				}
				hold.assertReaped(t, pids[0])
			}
		})
	}
}

// A binary that cannot be run, by any path shape, gives FailUnavailable.
func TestExecBinaryNotRunIsUnavailable(t *testing.T) {
	dir := t.TempDir()
	notExec := filepath.Join(dir, "not-executable")
	notProgram := filepath.Join(dir, "not-a-program")
	for path, mode := range map[string]os.FileMode{notExec: 0o644, notProgram: 0o755} {
		if err := os.WriteFile(path, []byte("no shebang, not a program\n"), mode); err != nil {
			t.Fatal(err)
		}
	}
	to := roomyTimeouts(50 * time.Millisecond)
	for name, bin := range map[string]string{
		"absolute path missing": filepath.Join(dir, "missing"),
		"relative path missing": "./no-such-tmux-binary",
		"bare name not on PATH": "no-such-tmux-binary-e4",
		"not executable":        notExec,
		"not a program":         notProgram,
		"a directory":           dir,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := tmux.New(bin, to).Lookup("/tmp/tmux-1000/default")
			ce := callError(t, err)
			if ce.Failure != tmux.FailUnavailable || ce.ExitStatus != -1 {
				t.Errorf("CallError = %+v, want FailUnavailable, ExitStatus -1", *ce)
			}
		})
	}
}

// The child's environment is the caller's minus every AGENT_DIRECTOR_*
// variable, with locale variables exactly as they were and nothing added.
func TestExecEnvironmentStripped(t *testing.T) {
	t.Setenv("OPENROUTER_API_KEY", "synthetic-forwarded-key")
	t.Setenv("AGENT_DIRECTOR_INSTANCE_ID", "id-parent")
	t.Setenv("AGENT_DIRECTOR_EXTRA", "x")
	t.Setenv("AGENT_DIRECTORX", "kept")
	t.Setenv("LANG", "C.UTF-8")
	t.Setenv("LC_ALL", "de_DE.UTF-8")
	t.Setenv("LC_CTYPE", "")
	os.Unsetenv("LC_CTYPE") // restored by t.Setenv's cleanup

	for name, run := range map[string]func(*tmux.Client) error{
		"socket call": func(c *tmux.Client) error { return c.KillPane(testSocket, "%1") },
		"HasSession":  func(c *tmux.Client) error { _, err := c.HasSession("agent-x"); return err },
		"create/argv": func(c *tmux.Client) error { _, err := execCreate(c, testSocket, nil); return err },
		"create/stdin": func(c *tmux.Client) error {
			_, err := execCreate(c, testSocket, []string{"OPENROUTER_API_KEY"})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			bin, dir := execFake(t, tmuxfix.CreateReplyLine(tmuxfix.RecordedCreate), "", `cat /proc/$$/environ > "$D/env"`+"\ncat \"$D/out\"")
			to := roomyTimeouts(50 * time.Millisecond)
			if err := run(tmux.New(bin, to)); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(filepath.Join(dir, "env"))
			if err != nil {
				t.Fatal(err)
			}
			got := strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")

			var want []string
			for _, kv := range os.Environ() {
				if !strings.HasPrefix(kv, "AGENT_DIRECTOR_") && !strings.HasPrefix(kv, "OPENROUTER_API_KEY=") {
					want = append(want, kv)
				}
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("child environment:\n got %q\nwant %q", got, want)
			}
			for _, kv := range []string{"AGENT_DIRECTORX=kept", "LANG=C.UTF-8", "LC_ALL=de_DE.UTF-8"} {
				if !slices.Contains(got, kv) {
					t.Errorf("child environment lacks %q", kv)
				}
			}
		})
	}
}
