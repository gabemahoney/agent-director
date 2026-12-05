// Package realtmuxfix provides the reusable real-tmux isolation, bounded command
// runner and verified process cleanup shared by test/realtmux and qualification.
// Tests needing real-tmux isolation, bounded raw tmux commands or verified process
// cleanup must reuse realtmuxfix, directly or through a suite wrapper.
// It is test support only; each caller must run inside the test sandbox.
package realtmuxfix

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// World is one test's private tmux world: its TMUX_TMPDIR, the per-user
// directory in it, and the socket the helpers use (see at and fresh).
type World struct {
	Dir     string // private TMUX_TMPDIR, as its real path
	UserDir string // Dir/tmux-<uid>, mode 0700
	Socket  string // socket path passed with -S; UserDir/default unless bound elsewhere
	tr      *tracker
}

// New skips when tmux is absent, points TMUX_TMPDIR at a fresh short
// directory, unsets TMUX and TMUX_PANE (restored after the test) and registers
// cleanup that ends every server and stub the test starts.
func New(t testing.TB, tmuxPath string) *World {
	t.Helper()
	if tmuxPath == "" {
		t.Skip("tmux is not on PATH; real-tmux tests need it (the sandbox image installs tmux 3.3a)")
	}
	// Unix socket paths are limited to about 107 bytes, so the directory is
	// made directly under a short temp base, never under t.TempDir().
	base := os.TempDir()
	if len(base) > 32 {
		base = "/tmp"
	}
	made, err := os.MkdirTemp(base, "rt")
	if err != nil {
		t.Fatalf("make private TMUX_TMPDIR: %v", err)
	}
	dir, err := filepath.EvalSymlinks(made)
	if err != nil {
		t.Fatalf("real path of %s: %v", made, err)
	}
	t.Cleanup(func() { removeTree(t, dir) }) // registered first, so it runs last
	t.Setenv("TMUX_TMPDIR", dir)
	UnsetEnv(t, "TMUX", "TMUX_PANE")
	userDir := filepath.Join(dir, "tmux-"+strconv.Itoa(os.Getuid()))
	if err := os.Mkdir(userDir, 0o700); err != nil {
		t.Fatalf("make per-user directory: %v", err)
	}
	tr := &tracker{dir: dir, binary: tmuxPath}
	t.Cleanup(func() { tr.cleanup(t) })
	return &World{Dir: dir, UserDir: userDir, Socket: filepath.Join(userDir, "default"), tr: tr}
}

// UnsetEnv removes each variable from the process environment for the rest
// of the test and restores its old value afterwards.
func UnsetEnv(t testing.TB, keys ...string) {
	t.Helper()
	for _, k := range keys {
		t.Setenv(k, "") // registers the restore
		os.Unsetenv(k)
	}
}

// At returns the same world bound to another socket path, which must lie
// under the private TMUX_TMPDIR.
func (r *World) At(t testing.TB, socket string) *World {
	t.Helper()
	if !Within(socket, r.Dir) {
		t.Fatalf("socket %s is outside the test's private TMUX_TMPDIR %s", socket, r.Dir)
	}
	c := *r
	c.Socket = socket
	return &c
}

// Fresh returns the world bound to a new, unused socket path in UserDir.
func (r *World) Fresh(t testing.TB) *World {
	t.Helper()
	return r.At(t, filepath.Join(r.UserDir, "s"+strconv.Itoa(r.tr.next())))
}

// TrackProcess records a server or pane started by a caller, by PID and start time.
func (r *World) TrackProcess(pid int) { r.tr.addProc(pid) }

// TrackSocket records a socket used by a caller for cleanup.
func (r *World) TrackSocket(socket string) { r.tr.addSocket(socket) }

// Within reports whether path is dir or lies under it (lexically).
func Within(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../") && !filepath.IsAbs(rel)
}

// Result is one tmux client run as observed: both streams and the exit
// status.
type Result struct {
	Stdout, Stderr string
	Exit           int
}

// Exec runs the tmux binary directly with env, bounded by timeout.
func Exec(parent context.Context, binary string, env []string, dir string, timeout time.Duration, argv []string) (Result, error) {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, argv...)
	cmd.Env, cmd.Dir, cmd.WaitDelay = env, dir, time.Second
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	res := Result{Stdout: stdout.String(), Stderr: stderr.String(), Exit: -1}
	var exitErr *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return res, errors.New("no answer within " + timeout.String())
	case err == nil:
		res.Exit = 0
	case errors.As(err, &exitErr):
		res.Exit = exitErr.ExitCode()
	default:
		return res, err
	}
	return res, nil
}

// Command runs a raw command on the private socket, with no AD environment.
func (r *World) Command(ctx context.Context, args ...string) (Result, error) {
	r.TrackSocket(r.Socket)
	return Exec(ctx, r.tr.binary, WithoutPrefix(os.Environ(), "AGENT_DIRECTOR_"), "", 30*time.Second, append([]string{"-u", "-S", r.Socket}, args...))
}

// Must runs Command and requires a successful exit with empty stderr.
func (r *World) Must(t testing.TB, ctx context.Context, args ...string) string {
	t.Helper()
	res, err := r.Command(ctx, args...)
	if err != nil || res.Exit != 0 || res.Stderr != "" {
		t.Fatalf("raw tmux %s: %v, exit %d, stderr %q", Redact(strings.Join(args, " ")), err, res.Exit, Redact(res.Stderr))
	}
	return res.Stdout
}

// labelText matches an @ad_owner value (a chain's value included) so failure
// messages can hide it (SR-2.3: never print a label value).
var labelText = regexp.MustCompile(`ad1 [^\t\n]*`)

// Redact hides every label value in s.
func Redact(s string) string { return labelText.ReplaceAllString(s, "ad1 <label hidden>") }

// tracker records every socket and process a test's helpers start, for
// cleanup.
type tracker struct {
	mu      sync.Mutex
	dir     string
	binary  string
	n       int
	sockets []string
	procs   []procRef
}

// procRef identifies a process by pid and start time, so a reused pid is
// never signalled.
type procRef struct {
	pid   int
	start string
}

func (tr *tracker) next() int {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.n++
	return tr.n
}

func (tr *tracker) addSocket(s string) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	for _, have := range tr.sockets {
		if have == s {
			return
		}
	}
	tr.sockets = append(tr.sockets, s)
}

func (tr *tracker) addProc(pid int) {
	if st, ok := ReadStat(pid); ok && pid > 0 {
		tr.mu.Lock()
		defer tr.mu.Unlock()
		tr.procs = append(tr.procs, procRef{pid: pid, start: st.Start})
	}
}

// cleanupBudget bounds each wait of the cleanup.
const cleanupBudget = 5 * time.Second

// cleanup restores the modes a test took away under the private directory,
// sends kill-server to every tracked socket and every socket found there,
// then kills any tracked server or stub process still alive.
func (tr *tracker) cleanup(t testing.TB) {
	RestoreModes(tr.dir)
	env := append(WithoutPrefix(os.Environ(), "AGENT_DIRECTOR_", "TMUX=", "TMUX_PANE="), "TMUX_TMPDIR="+tr.dir)
	tr.mu.Lock()
	sockets := append(append([]string(nil), tr.sockets...), SocketsUnder(tr.dir)...)
	tr.mu.Unlock()
	for _, s := range sockets {
		if Within(s, tr.dir) {
			_, _ = Exec(context.Background(), tr.binary, env, "", cleanupBudget, []string{"-S", s, "kill-server"})
		}
	}
	alive := func() []procRef {
		var out []procRef
		for _, p := range tr.procs {
			if st, ok := ReadStat(p.pid); ok && st.Start == p.start && !st.Gone() {
				out = append(out, p)
			}
		}
		return out
	}
	deadline := time.Now().Add(cleanupBudget)
	for len(alive()) > 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	for _, p := range alive() {
		_ = syscall.Kill(p.pid, syscall.SIGKILL)
	}
	deadline = time.Now().Add(cleanupBudget)
	for len(alive()) > 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	for _, p := range alive() {
		t.Errorf("cleanup: process %d started by the test is still alive", p.pid)
	}
}

// WithoutPrefix drops every entry of environ whose text starts with one of
// the prefixes.
func WithoutPrefix(environ []string, prefixes ...string) []string {
	var out []string
next:
	for _, kv := range environ {
		for _, p := range prefixes {
			if strings.HasPrefix(kv, p) {
				continue next
			}
		}
		out = append(out, kv)
	}
	return out
}

// RestoreModes gives the owner back access to every directory and socket
// under dir (a test may set mode 000); symlinks are never followed.
func RestoreModes(dir string) {
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		switch {
		case d.IsDir() && info.Mode().Perm()&0o700 != 0o700:
			_ = os.Chmod(p, info.Mode().Perm()|0o700)
		case d.Type()&fs.ModeSocket != 0 && info.Mode().Perm()&0o600 != 0o600:
			_ = os.Chmod(p, info.Mode().Perm()|0o600)
		}
		return nil
	})
}

// SocketsUnder lists the socket files under dir.
func SocketsUnder(dir string) []string {
	var out []string
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Type()&fs.ModeSocket != 0 {
			out = append(out, p)
		}
		return nil
	})
	return out
}

// removeTree removes the private directory after restoring its modes.
func removeTree(t testing.TB, dir string) {
	RestoreModes(dir)
	if err := os.RemoveAll(dir); err != nil {
		t.Logf("cleanup: remove %s: %v", dir, err)
	}
}

// ProcStat is the part of /proc/<pid>/stat the harness reads.
type ProcStat struct {
	State byte   // field 3
	Start string // field 22, start time in clock ticks
}

// gone reports a zombie (or dead) process, which counts as gone.
func (s ProcStat) Gone() bool { return s.State == 'Z' || s.State == 'X' }

// ReadStat reads /proc/<pid>/stat; ok is false when the process does not
// exist (or the line cannot be parsed).
func ReadStat(pid int) (ProcStat, bool) {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return ProcStat{}, false
	}
	line := string(data)
	rparen := strings.LastIndexByte(line, ')')
	if rparen < 0 {
		return ProcStat{}, false
	}
	fields := strings.Fields(line[rparen+1:]) // field 3 onward
	if len(fields) < 20 || len(fields[0]) != 1 {
		return ProcStat{}, false
	}
	return ProcStat{State: fields[0][0], Start: fields[19]}, true
}
