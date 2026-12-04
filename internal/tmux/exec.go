package tmux

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"time"
)

// execRunner directly executes and reaps the client. Output collection has the
// configured pipe wait from exit or cancellation, with no new grace period.
func execRunner(inv Invocation) RunResult {
	return execRunnerWithOutputWrapper(inv, nil)
}

// execRunnerWithOutputWrapper decorates collection while retaining the actual
// read streams, so tests can park before reading or after reaching real EOF.
func execRunnerWithOutputWrapper(inv Invocation, wrap func(io.Writer) io.Writer) RunResult {
	ctx, cancel := context.WithTimeout(context.Background(), inv.Timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, inv.Binary, inv.Args...)
	cmd.Env = inv.Env
	cmd.WaitDelay = max(inv.WaitDelay, time.Nanosecond)
	stdout, err := newOutputPipe(wrap)
	if err != nil {
		return RunResult{Status: RunNotStarted, ExitStatus: -1}
	}
	defer stdout.close()
	stderr, err := newOutputPipe(wrap)
	if err != nil {
		return RunResult{Status: RunNotStarted, ExitStatus: -1}
	}
	defer stderr.close()
	cmd.Stdout, cmd.Stderr = stdout.writer, stderr.writer
	// Own stdin too: Cmd.Wait must observe process exit without waiting for an
	// os/exec copier and inadvertently starting a second output-wait window.
	var stdinReader, stdinWriter *os.File
	if inv.Stdin != nil {
		stdinReader, stdinWriter, err = os.Pipe()
		if err != nil {
			return RunResult{Status: RunNotStarted, ExitStatus: -1}
		}
		defer stdinReader.Close()
		defer stdinWriter.Close()
		cmd.Stdin = stdinReader
	}
	if err = cmd.Start(); err != nil {
		status := RunNotStarted
		if ctx.Err() != nil && !isExecError(err) {
			status = RunTimedOut
		}
		return RunResult{Status: status, ExitStatus: -1}
	}
	// Only the child retains write ends. Parent duplicates would suppress EOF.
	_ = stdout.writer.Close()
	_ = stderr.writer.Close()
	var copies sync.WaitGroup
	copies.Add(2)
	go stdout.collect(&copies)
	go stderr.collect(&copies)
	if stdinReader != nil {
		_ = stdinReader.Close()
		copies.Add(1)
		go func() {
			defer copies.Done()
			defer stdinWriter.Close()
			// Child exit may stop stdin consumption early. As before, that
			// supplies neither missing output nor evidence of a failed exit.
			_, _ = io.Copy(stdinWriter, bytes.NewReader(inv.Stdin))
		}()
	}
	complete := make(chan struct{})
	go func() { copies.Wait(); close(complete) }()
	exited := make(chan time.Time, 1)
	supervised := make(chan struct{})
	var cut atomic.Bool
	go func() {
		defer close(supervised)
		var from time.Time
		select {
		case from = <-exited:
		case <-ctx.Done():
			from, _ = ctx.Deadline()
		case <-complete:
			return
		}
		// Charge descheduling after the first event to the original wait.
		if deadline, ok := ctx.Deadline(); ok && deadline.Before(from) {
			from = deadline
		}
		timer := time.NewTimer(time.Until(from.Add(max(inv.WaitDelay, 0))))
		defer timer.Stop()
		select {
		case <-complete:
		case <-timer.C:
			cut.Store(true)
			_ = stdout.reader.Close()
			_ = stderr.reader.Close()
			if stdinWriter != nil {
				_ = stdinWriter.Close()
			}
		}
	}()
	err = cmd.Wait() // Always reap the directly executed process.
	exited <- time.Now()
	<-complete
	<-supervised

	state := cmd.ProcessState
	res := RunResult{ExitStatus: -1}
	switch {
	case state == nil:
		if ctx.Err() != nil && !isExecError(err) {
			res.Status = RunTimedOut
		} else {
			res.Status = RunNotStarted
		}
	case !state.Exited() && ctx.Err() != nil:
		res.Status = RunTimedOut
	case state.ExitCode() == 0:
		allowDrain := cut.Load() && inv.WaitDelay > 0
		outComplete := stdout.finish(allowDrain)
		errComplete := stderr.finish(allowDrain)
		if outComplete && errComplete {
			res.Status, res.ExitStatus = RunExited, 0
		} else {
			res.Status, res.ExitStatus = RunPipesCut, 0
		}
	default:
		res.Status, res.ExitStatus = RunExited, state.ExitCode()
	}
	res.Stdout, res.Stderr = stdout.buffer.data.Bytes(), stderr.buffer.data.Bytes()
	return res
}

// outputBuffer preserves actual read errors through wrappers and forced close.
// It has one writer; finalization inspects it only after collection joins.
type outputBuffer struct {
	data     bytes.Buffer
	cleanEOF bool
	readErr  error
}

func (b *outputBuffer) Write(p []byte) (int, error) { return b.data.Write(p) }
func (b *outputBuffer) ReadFrom(r io.Reader) (int64, error) {
	n, err := b.data.ReadFrom(r)
	b.cleanEOF, b.readErr = err == nil, err
	return n, err
}

// outputPipe retains a close-on-exec read capability before launch. A late
// collector cannot lose buffered bytes merely because its reader was closed.
type outputPipe struct {
	reader, writer, retained *os.File
	buffer                   outputBuffer
	dst                      io.Writer
	copyErr                  error
}

func newOutputPipe(wrap func(io.Writer) io.Writer) (*outputPipe, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	p := &outputPipe{reader: r, writer: w}
	p.retained, err = retainPipeReader(r)
	if err != nil {
		p.close()
		return nil, err
	}
	p.dst = &p.buffer
	if wrap != nil {
		p.dst = wrap(p.dst)
	}
	return p, nil
}

func (p *outputPipe) close() {
	_ = p.reader.Close()
	_ = p.writer.Close()
	if p.retained != nil {
		_ = p.retained.Close()
	}
}

func (p *outputPipe) collect(copies *sync.WaitGroup) {
	defer copies.Done()
	_, p.copyErr = io.Copy(p.dst, p.reader)
}

func (p *outputPipe) finish(allowDrain bool) bool {
	if p.copyErr == nil {
		return p.buffer.readErr == nil
	}
	// Recover only forced closure, never a real collection error or zero wait.
	if !allowDrain || !errors.Is(p.copyErr, os.ErrClosed) ||
		p.buffer.readErr != nil && !errors.Is(p.buffer.readErr, os.ErrClosed) ||
		p.retained == nil || !pipeWritersGone(p.retained) {
		return false
	}
	// HUP proves that no writer can add bytes. After joining the old reader,
	// the remaining finite buffer drains through EOF without another wait.
	_, err := io.Copy(p.dst, p.retained)
	return err == nil && p.buffer.readErr == nil && p.buffer.cleanEOF
}

func isExecError(err error) bool {
	var execErr *exec.Error
	var pathErr *os.PathError
	return errors.As(err, &execErr) || errors.As(err, &pathErr)
}
