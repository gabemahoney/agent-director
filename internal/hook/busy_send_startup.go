package hook

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/gabemahoney/agent-director/internal/store"
)

const (
	claudeStartupWakeBudget  = 5 * time.Second
	claudeStartupWatchSettle = 250 * time.Millisecond
	claudeStartupExitPoll    = 25 * time.Millisecond
	claudeStartupRetryBase   = 100 * time.Millisecond
	claudeStartupRetryCap    = 500 * time.Millisecond
	// Finish observation and attempt diagnostics before the executable's
	// final-250 ms watchdog notice; its separate hard exit stays at five seconds.
	claudeStartupFinishReserve = 500 * time.Millisecond
	claudeStartupFinalWait     = 100 * time.Millisecond
	claudeStartupFinalRead     = 100 * time.Millisecond
)

// ClaudeStartupWake is the private SessionStart job, containing only its
// Launch binding and finite deadline, never a Message or permission answer.
// The executable adds its own hook pid and actual store path when detaching.
type ClaudeStartupWake struct {
	InstanceID, LaunchToken, SessionID string
	ParentPID                          int
	ParentStart                        string
	Deadline                           time.Time
}

// RunClaudeStartupWake waits only for the scheduling SessionStart's exit,
// then repeats content-free touches while Held Messages remain, allowing
// for a watchPaths registration that can lag the first touch. It is
// finite work already in flight, never idle polling or delivery authority.
// The detached executable supplies hookExited by observing reparenting;
// tests supply a barrier and a virtual PollClock/Now. Failure keeps custody
// in SQLite; only the executable logs the error. Retries leave room inside
// the hard deadline for a final callback wait, fresh read and diagnostic.
func RunClaudeStartupWake(ctx context.Context, st HookStore, job ClaudeStartupWake, hookExited func() bool,
	clock PollClock, now func() time.Time, _ *log.Logger) error {
	if now == nil {
		now = time.Now
	}
	if clock == nil {
		clock = DefaultPollClock()
	}
	deadline := job.Deadline
	if cap := now().Add(claudeStartupWakeBudget); deadline.After(cap) {
		deadline = cap
	}
	wakeDeadline := deadline.Add(-claudeStartupFinishReserve)
	observeDeadline := wakeDeadline.Add(claudeStartupFinalWait + claudeStartupFinalRead)
	// Use a duration so injected clocks need not share wall time with the
	// process, while store reads still get a real cancellation deadline.
	ctx, cancel := context.WithTimeout(ctx, max(0, observeDeadline.Sub(now())))
	defer cancel()
	remaining := func() bool { return ctx.Err() == nil && now().Before(wakeDeadline) }
	if hookExited == nil {
		return fmt.Errorf("startup wake has no hook-exit observer")
	}
	for remaining() && !hookExited() {
		clock.Sleep(ctx, min(claudeStartupExitPoll, wakeDeadline.Sub(now())))
	}
	if !remaining() || wakeDeadline.Sub(now()) <= claudeStartupWatchSettle {
		return fmt.Errorf("startup wake budget exhausted waiting for SessionStart exit")
	}
	clock.Sleep(ctx, claudeStartupWatchSettle)
	if !remaining() {
		return fmt.Errorf("startup wake budget exhausted waiting for watch registration")
	}
	gate := store.HookGate{ParentPID: job.ParentPID, ParentStart: job.ParentStart}
	res := ClassifyResult{Agent: store.AgentClaude, EventName: "SessionStart", SessionID: job.SessionID}
	pendingWake := func() (string, error) {
		f, ok, err := readClaudeRouteFacts(ctx, st, job.InstanceID, gate, res)
		if err != nil && !errors.Is(err, store.ErrSpawnNotFound) {
			return "", fmt.Errorf("read startup wake Launch facts: %w", err)
		}
		if !ok || f.Destination.LaunchToken != job.LaunchToken || f.State == store.StateEnded || f.State == store.StateMissing {
			return "", nil // changed, ended or uncovered: this job no longer has a wake
		}
		if f.Held == 0 || claudeForceCallRunning(f, now()) {
			return "", nil // custody moved, or the force call owns further touches
		}
		return f.WakePath, nil
	}
	for backoff := claudeStartupRetryBase; ctx.Err() == nil && !now().After(wakeDeadline); backoff = min(2*backoff, claudeStartupRetryCap) {
		path, err := pendingWake()
		if err != nil || path == "" {
			return err
		}
		if now().After(wakeDeadline) {
			break
		}
		// A touch grants no delivery authority. Each owned FileChanged reads
		// SQLite again and must claim eligible Held Messages before issuing.
		if err := store.TouchBusySendWake(path); err != nil {
			return fmt.Errorf("touch startup wake: %w", err)
		}
		if !remaining() {
			break
		}
		clock.Sleep(ctx, min(backoff, wakeDeadline.Sub(now())))
	}
	// The last touch may claim work asynchronously. Observe only after its
	// bounded callback wait, never assert custody from the pre-sleep snapshot.
	if ctx.Err() == nil && now().Before(observeDeadline) {
		clock.Sleep(ctx, min(claudeStartupFinalWait, observeDeadline.Sub(now())))
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("startup wake terminal observation: %w", err)
	}
	if !now().Before(observeDeadline) {
		return fmt.Errorf("startup wake terminal observation budget exhausted")
	}
	path, err := pendingWake()
	if err != nil || path == "" {
		return err
	}
	if ctx.Err() != nil || !now().Before(observeDeadline) {
		return fmt.Errorf("startup wake terminal observation budget exhausted")
	}
	return fmt.Errorf("startup wake budget exhausted with Held Messages")
}
