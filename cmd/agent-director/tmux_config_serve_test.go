package main_test

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// serveSession is a running `serve --stdio` whose stdin stays open between
// requests; stdout is read line by line so each request gets its reply.
type serveSession struct {
	cmd    *exec.Cmd
	in     io.WriteCloser
	lines  chan string
	stderr strings.Builder
	nextID int
	done   bool
}

// startServe starts `serve --stdio` in home, env replacing or adding entries
// (PATH included); the caller registers kill as cleanup.
func startServe(t *testing.T, home string, env ...string) *serveSession {
	t.Helper()
	return startServeBin(t, binaryPath, home, env...)
}

// startServeBin is startServe for the binary at bin.
func startServeBin(t *testing.T, bin, home string, env ...string) *serveSession {
	t.Helper()
	return startServeFlags(t, bin, home, nil, env...)
}

// startServeFlags is startServeBin with the global flags put before `serve --stdio`.
func startServeFlags(t *testing.T, bin, home string, flags []string, env ...string) *serveSession {
	t.Helper()
	argv := append(slices.Clone(flags), "serve", "--stdio")
	return startServeArgs(t, bin, home, argv, env...)
}

// startServeArgs starts an MCP session with the supplied complete CLI argv.
func startServeArgs(t *testing.T, bin, home string, argv []string, env ...string) *serveSession {
	t.Helper()
	s := &serveSession{cmd: exec.Command(bin, argv...), lines: make(chan string, 8), nextID: 1}
	s.cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + home}, env...)
	s.cmd.Stderr = &s.stderr
	var err error
	if s.in, err = s.cmd.StdinPipe(); err != nil {
		t.Fatalf("StdinPipe: %v", err)
	}
	out, err := s.cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	if err := s.cmd.Start(); err != nil {
		t.Fatalf("start serve: %v", err)
	}
	go func() {
		sc := bufio.NewScanner(out)
		sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		for sc.Scan() {
			s.lines <- sc.Text()
		}
		close(s.lines)
	}()
	return s
}

// kill stops a session that was not stopped cleanly.
func (s *serveSession) kill() {
	if s != nil && !s.done {
		s.done = true
		_ = s.in.Close()
		_ = s.cmd.Process.Kill()
		_ = s.cmd.Wait()
	}
}

// mcpReply is the part of a JSON-RPC reply the steps assert on.
type mcpReply struct {
	Result *struct {
		ProtocolVersion string `json:"protocolVersion"`
		Content         []struct {
			Text string `json:"text"`
		} `json:"content"`
	} `json:"result"`
	Error *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    struct {
			ErrName        string          `json:"err_name"`
			ErrDescription string          `json:"err_description"`
			ErrDetails     json.RawMessage `json:"err_details"`
		} `json:"data"`
	} `json:"error"`
}

// request writes one request line and decodes its reply.
func (s *serveSession) request(t *testing.T, line string) mcpReply {
	t.Helper()
	return decodeMCPReply(t, s.requestLine(t, line))
}

// requestLine writes one request and waits for the full reply line, bounded by surfaceDeadline.
func (s *serveSession) requestLine(t *testing.T, line string) string {
	t.Helper()
	if _, err := io.WriteString(s.in, line); err != nil {
		t.Fatalf("write request: %v", err)
	}
	select {
	case raw, ok := <-s.lines:
		if !ok {
			t.Fatalf("serve closed stdout before replying to %q", line)
		}
		return raw
	case <-time.After(surfaceDeadline):
		t.Fatalf("no reply within %v to %q", surfaceDeadline, line)
	}
	return ""
}

// decodeMCPReply parses the reply fields used by typed assertions.
func decodeMCPReply(t *testing.T, raw string) mcpReply {
	t.Helper()
	var r mcpReply
	if err := json.Unmarshal([]byte(raw), &r); err != nil {
		t.Fatalf("parse reply %q: %v", raw, err)
	}
	return r
}

// initialize checks the MCP initialize request is answered.
func (s *serveSession) initialize(t *testing.T) {
	t.Helper()
	if r := s.request(t, mcpInitialize); r.Error != nil || r.Result == nil || r.Result.ProtocolVersion == "" {
		t.Fatalf("initialize reply = %+v; want a result with a protocolVersion", r)
	}
}

// callTool calls the MCP tool name with args, a JSON object, and returns its reply.
func (s *serveSession) callTool(t *testing.T, name, args string) mcpReply {
	t.Helper()
	return decodeMCPReply(t, s.callToolLine(t, name, args))
}

// callToolLine returns the original tool reply line for disclosure checks.
func (s *serveSession) callToolLine(t *testing.T, name, args string) string {
	t.Helper()
	s.nextID++
	return s.requestLine(t, fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":%q,"arguments":%s}}`+"\n",
		s.nextID, name, args))
}

// callToolOK is callTool failing the test unless the call succeeds with one
// text part; it returns that text.
func (s *serveSession) callToolOK(t *testing.T, name, args string) string {
	t.Helper()
	r := s.callTool(t, name, args)
	if r.Error != nil {
		t.Fatalf("%s tool err_name=%q message=%q; want success", name, r.Error.Data.ErrName, r.Error.Message)
	}
	if r.Result == nil || len(r.Result.Content) != 1 {
		t.Fatalf("%s tool result = %+v; want one text part", name, r.Result)
	}
	return r.Result.Content[0].Text
}

// listIncludes calls the store-backed `list` tool and checks it succeeds and
// names the seeded row.
func (s *serveSession) listIncludes(t *testing.T, id string) {
	t.Helper()
	if text := s.callToolOK(t, "list", `{}`); !strings.Contains(text, id) {
		t.Fatalf("list tool text = %q; want it to name %s", text, id)
	}
}

// stop closes stdin and checks serve exits 0 within surfaceDeadline.
func (s *serveSession) stop(t *testing.T) {
	t.Helper()
	_ = s.in.Close()
	deadline := time.After(surfaceDeadline)
	for open := true; open; {
		select {
		case _, open = <-s.lines:
		case <-deadline:
			t.Fatalf("serve still running %v after stdin closed", surfaceDeadline)
		}
	}
	s.done = true
	if err := s.cmd.Wait(); err != nil {
		t.Fatalf("serve exit: %v (stderr=%q)", err, s.stderr.String())
	}
}

// refusalNamed returns the configRefusals row called name.
func refusalNamed(t *testing.T, name string) configRefusal {
	t.Helper()
	for _, rc := range configRefusals() {
		if rc.name == name {
			return rc
		}
	}
	t.Fatalf("no configRefusals row %q", name)
	return configRefusal{}
}

// killNamesTimeout calls the MCP kill tool on id and checks it fails on the
// hung lookup naming timeout.
func (s *serveSession) killNamesTimeout(t *testing.T, id string, timeout time.Duration) {
	t.Helper()
	r := s.callTool(t, "kill", fmt.Sprintf(`{"instance_id":%q}`, id))
	if r.Error == nil {
		t.Fatalf("kill tool result = %+v; want an error", r.Result)
	}
	assertHungLookup(t, r.Error.Data.ErrName, r.Error.Message, timeout)
}

// TestTmuxConfigServeReadsAtStartup pins that `serve --stdio` reads its config
// once at startup (SR-4.1): a running server keeps serving, with the query
// timeout it started with, after a valid rewrite and after a rewrite the CLI
// refuses; a restart refuses
// that file; and once fixed a restarted server uses the new timeout.
func TestTmuxConfigServeReadsAtStartup(t *testing.T) {
	const startup, rewritten = 300 * time.Millisecond, 500 * time.Millisecond
	rc := refusalNamed(t, "stopping_window_below_minimum")
	home, id, cfgPath := hungKillRow(t, startup)
	h := refusedHome{home: home, cfgPath: cfgPath, instanceID: id}
	env := []string{"PATH=" + buildFakeTmux(t) + ":" + os.Getenv("PATH"), "TMUX_TMPDIR=" + spawnTmuxTmpdir(t, home)}
	query := func(d time.Duration) apitest.TmuxSetting {
		return apitest.TmuxInt(config.TmuxQueryTimeoutMs, d.Milliseconds())
	}

	var srv *serveSession
	t.Cleanup(func() { srv.kill() })
	steps := []struct {
		name string
		run  func(t *testing.T)
	}{
		{"starts_and_serves", func(t *testing.T) {
			srv = startServe(t, home, env...)
			srv.initialize(t)
			srv.listIncludes(t, id)
			srv.killNamesTimeout(t, id, startup)
		}},
		{"keeps_startup_config_after_valid_rewrite", func(t *testing.T) {
			apitest.WriteTmuxConfig(t, cfgPath, append([]apitest.TmuxSetting{query(rewritten)}, rc.fix...)...)
			srv.killNamesTimeout(t, id, startup)
		}},
		{"keeps_startup_config_after_refused_rewrite", func(t *testing.T) {
			apitest.WriteTmuxConfig(t, cfgPath, append([]apitest.TmuxSetting{query(rewritten)}, rc.bad...)...)
			stdout, stderr, code := runCLIWithHome(t, home, "list")
			assertConfigRefused(t, rc, h, stdout, stderr, code)
			srv.listIncludes(t, id)
			srv.killNamesTimeout(t, id, startup)
		}},
		{"restart_refuses", func(t *testing.T) {
			srv.stop(t)
			stdout, stderr, code, timedOut := runBounded(t, home, nil, mcpInitialize, true, surfaceDeadline, "serve", "--stdio")
			if timedOut {
				t.Fatalf("restarted serve still running after %v; stdout=%q", surfaceDeadline, stdout)
			}
			assertConfigRefused(t, rc, h, stdout, stderr, code)
		}},
		{"new_config_after_fix_and_restart", func(t *testing.T) {
			apitest.WriteTmuxConfig(t, cfgPath, append([]apitest.TmuxSetting{query(rewritten)}, rc.fix...)...)
			srv = startServe(t, home, env...)
			srv.initialize(t)
			srv.listIncludes(t, id)
			srv.killNamesTimeout(t, id, rewritten)
			srv.stop(t)
		}},
	}
	for _, s := range steps {
		if !t.Run(s.name, s.run) {
			t.FailNow()
		}
	}
}
