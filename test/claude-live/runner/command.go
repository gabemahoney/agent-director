package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

type Command struct {
	Sequence   int       `json:"sequence,omitempty"`
	PID        int       `json:"pid,omitempty"`
	DurationNS int64     `json:"duration_ns,omitempty"`
	ClockJump  bool      `json:"clock_jump,omitempty"`
	Name       string    `json:"name"`
	Argv       []string  `json:"argv"`
	Started    time.Time `json:"started"`
	Ended      time.Time `json:"ended"`
	ExitCode   int       `json:"exit_code"`
	Timeout    bool      `json:"timeout"`
	SpawnError string    `json:"spawn_error,omitempty"`
	Stdout     string    `json:"stdout"`
	Stderr     string    `json:"stderr"`
}

// Execute is the only subprocess seam. Implementations must honor cancellation
// and return only when their process and output readers have stopped.
type Execute func(context.Context, []string, []string, io.Writer, io.Writer) (int, error)

type processObserverKey struct{}

// RecordCommandPID lets the existing executor seam retain invoking-process
// identity, without changing its signature or reading process environments.
func RecordCommandPID(ctx context.Context, pid int) {
	if observe, ok := ctx.Value(processObserverKey{}).(func(int)); ok {
		observe(pid)
	}
}

func Exec(ctx context.Context, argv, environment []string, out, errout io.Writer) (int, error) {
	if len(argv) == 0 {
		return -1, errors.New("empty command")
	}
	c := exec.CommandContext(ctx, argv[0], argv[1:]...)
	c.Env, c.Stdout, c.Stderr = environment, out, errout
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.Cancel = func() error { return syscall.Kill(-c.Process.Pid, syscall.SIGKILL) }
	c.WaitDelay = time.Second
	err := c.Start()
	if err == nil {
		RecordCommandPID(ctx, c.Process.Pid)
		err = c.Wait()
	}
	if c.ProcessState == nil {
		return -1, err
	}
	return c.ProcessState.ExitCode(), err
}

type Commands struct {
	Evidence    *Evidence
	Execute     Execute
	Environment []string
	Now         func() time.Time
	mu          sync.Mutex
	seq         int
	rows        []Command
}

type limitedBuffer struct{ b []byte }

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if len(b.b)+len(p) > MaxArtifactBytes {
		return 0, errors.New("command output size limit")
	}
	b.b = append(b.b, p...)
	return len(p), nil
}

func (c *Commands) Run(ctx context.Context, name string, limit time.Duration, argv ...string) (Command, []byte, error) {
	return c.run(ctx, name, limit, false, argv...)
}

// RunStatus records no credential/account/configuration output from provider
// authentication commands. Exit, lengths and hashes are the only retained data.
func (c *Commands) RunStatus(ctx context.Context, name string, limit time.Duration, argv ...string) (Command, error) {
	row, _, err := c.run(ctx, name, limit, true, argv...)
	return row, err
}

func (c *Commands) run(ctx context.Context, name string, limit time.Duration, redact bool, argv ...string) (Command, []byte, error) {
	return c.runChecked(ctx, name, limit, redact, nil, argv...)
}

// CheckStatus examines provider status in memory and retains only the verdict
// and output hashes. The predicate must not return account or credential data.
func (c *Commands) CheckStatus(ctx context.Context, name string, limit time.Duration, check func([]byte, []byte) bool, argv ...string) (Command, error) {
	row, _, err := c.runChecked(ctx, name, limit, true, check, argv...)
	return row, err
}

func (c *Commands) runChecked(ctx context.Context, name string, limit time.Duration, redact bool, check func([]byte, []byte) bool, argv ...string) (Command, []byte, error) {
	if limit <= 0 || limit > 5*time.Minute {
		return Command{}, nil, errors.New("command requires a limit at most five minutes")
	}
	c.mu.Lock()
	c.seq++
	seq := c.seq
	c.mu.Unlock()
	started := c.Now()
	row := Command{Sequence: seq, Name: name, Argv: append([]string(nil), argv...), Started: started.UTC(), ExitCode: -1,
		Stdout: fmt.Sprintf("raw/commands/%04d.stdout", seq), Stderr: fmt.Sprintf("raw/commands/%04d.stderr", seq)}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	ctx = context.WithValue(ctx, processObserverKey{}, func(pid int) { row.PID = pid })
	var out, errout limitedBuffer
	exit, err := c.Execute(ctx, argv, c.Environment, &out, &errout)
	ended := c.Now()
	// Each time.Time supplies both endpoints from the same instant. Keep its
	// monotonic reading for duration before UTC strips it for recorded times.
	row.DurationNS = ended.Sub(started).Nanoseconds()
	row.Ended, row.ExitCode, row.Timeout = ended.UTC(), exit, ctx.Err() != nil
	delta := row.Ended.Sub(row.Started) - time.Duration(row.DurationNS)
	row.ClockJump = delta > 10*time.Millisecond || delta < -10*time.Millisecond || row.Ended.Before(row.Started)
	if exit == -1 && err != nil {
		row.SpawnError = err.Error()
	}
	var accepted *bool
	if check != nil {
		ok := check(out.b, errout.b) && err == nil && exit == 0 && !row.Timeout
		accepted = &ok
		if !ok {
			err = errors.Join(err, errors.New("provider subscription status unavailable; stop for intelligence"))
		}
	}
	if redact {
		facts := map[string]any{"redacted": true, "stdout_bytes": len(out.b), "stdout_sha256": Digest(out.b), "stderr_bytes": len(errout.b), "stderr_sha256": Digest(errout.b)}
		if accepted != nil {
			facts["accepted"] = *accepted
		}
		projection, encodeErr := json.Marshal(facts)
		if encodeErr != nil {
			return row, nil, encodeErr
		}
		out.b = append(projection, '\n')
		errout.b = nil
	}
	logErr := errors.Join(c.Evidence.Put(row.Stdout, out.b), c.Evidence.Put(row.Stderr, errout.b))
	c.mu.Lock()
	c.rows = append(c.rows, row)
	c.mu.Unlock()
	if err == nil && exit != 0 {
		err = fmt.Errorf("%s exited %d", name, exit)
	}
	return row, out.b, errors.Join(err, logErr)
}

func (c *Commands) Finish() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	var b []byte
	for _, r := range c.rows {
		line, err := json.Marshal(r)
		if err != nil {
			return err
		}
		b = append(b, append(line, '\n')...)
	}
	return c.Evidence.Put("commands.jsonl", b)
}

// Environment does not record inherited values. Identity and tmux routing
// belong to this invocation, never the worker which happens to launch it.
func Environment(socket string) []string {
	var out []string
	for _, v := range os.Environ() {
		key := v
		for i, ch := range key {
			if ch == '=' {
				key = key[:i]
				break
			}
		}
		if len(key) >= 15 && key[:15] == "AGENT_DIRECTOR_" {
			continue
		}
		if key == "TMUX" || key == "TMUX_PANE" {
			continue
		}
		out = append(out, v)
	}
	return append(out, "TMUX="+socket+",0,0")
}
