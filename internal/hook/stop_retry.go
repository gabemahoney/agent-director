package hook

import (
	"context"
	"time"

	"github.com/gabemahoney/agent-director/internal/store"
)

// stopWriteWaitCap leaves 60 s of headroom under both Claude's default command
// hook timeout and Codex's default Stop timeout (600 s). With Now supplied,
// count from hook entry, including parsing and sampling. Otherwise anchor once
// at this wrapper's entry on time.Now. A retry never renews either lifetime.
const stopWriteWaitCap = 540 * time.Second

// Cursor's gateway owns a five-second report deadline (cursorhost/report.go).
// Its verified Stop reaches this writer too, but cannot borrow the other
// providers' lifetime. Leave one second for final reporting and process exit.
const cursorStopWriteWaitCap = 4 * time.Second

// Back off even when a store's busy handler returns immediately. This wait is
// invocation-owned, uses the existing hook clock and adds no recovery process.
const stopWriteRetryInterval = 25 * time.Millisecond

func applyOrdinaryHookWithStopRetry(ctx context.Context, st HookStore, hc HandleConfig, start time.Time, id string, gate store.HookGate, res ClassifyResult, path string, present bool) (store.UpsertOutcome, store.HookApplied, error) {
	if res.EventName != EventNameStop || res.AgentID != "" || res.SoftRefresh ||
		(res.Agent != store.AgentClaude && res.Agent != store.AgentCodex && res.Agent != store.AgentCursor) {
		return applyOrdinaryHook(st, id, gate, res, path, present)
	}
	clock := hc.Clock
	if clock == nil {
		clock = DefaultPollClock()
	}
	now := hc.clock()
	if hc.Now == nil {
		// Start can be an independent receipt timestamp without an injected
		// clock; use the same real clock for both ends of this budget instead.
		start = now()
	}
	cap := stopWriteWaitCap
	if res.Agent == store.AgentCursor {
		cap = cursorStopWriteWaitCap
	}
	end := start.Add(cap)
	// Also bound attempts if a broken test clock never advances.
	for attempts := 0; ; attempts++ {
		left := max(end.Sub(now()), 0)
		attemptCtx, cancel := context.WithTimeout(ctx, left)
		// gate (including ClaudeEndSample) and res are the entry values on
		// every attempt. Each successful BEGIN rechecks them under the lock.
		outcome, applied, err := applyOrdinaryHook(st, id, gate.WithWriteContext(attemptCtx), res, path, present)
		cancel()
		if !store.BeginImmediateBusy(err) || ctx.Err() != nil || attempts >= int(cap/stopWriteRetryInterval) {
			return outcome, applied, err
		}
		delay := min(stopWriteRetryInterval, end.Sub(now()))
		if delay <= 0 {
			return outcome, applied, err
		}
		clock.Sleep(ctx, delay)
		if ctx.Err() != nil || !now().Before(end) {
			return outcome, applied, err
		}
	}
}
