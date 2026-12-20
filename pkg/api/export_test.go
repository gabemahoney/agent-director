package api

import (
	"context"
	"database/sql/driver"
	"github.com/gabemahoney/agent-director/internal/config"
	"log"
	"time"

	"github.com/gabemahoney/agent-director/internal/adminapi"
	"github.com/gabemahoney/agent-director/internal/probe"
	"github.com/gabemahoney/agent-director/internal/spawn"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/tmux"
)

// b.p85: only this test binary enlarges incidental public-read work.
func init() { defaultReadBudgetForTest = 30 * time.Second }

// SpawnWithCollisionReader runs the spawn verb path on c (its store for the
// insert, its tmux client and its config) with collisions in place of c's
// store for the collision pre-check. It exists for the pre-check
// store-failure tests: a test passes a failing wrapper of
// spawn.CollisionChecker to show that a failed read returns ErrInternal, not
// ErrInstanceIdCollision, with no inline SQL and no store tricks (SR-9.3,
// SR-20.2). External callers use (c *Client).Spawn instead.
func SpawnWithCollisionReader(c *Client, collisions spawn.CollisionChecker, params SpawnParams) (SpawnResult, error) {
	if err := c.checkClosed(); err != nil {
		return SpawnResult{}, err
	}
	return runSpawn(c.st, collisions, c.tmuxClient, c.procChecker, c.cfg, c.now, c.logger, params)
}

// ReuseStore is the reuse path's store surface (reuseStore), so package
// api_test can wrap the store to inject failures and interleavings.
type ReuseStore = reuseStore

// SpawnWithReuseStore runs the spawn verb path on c, as Client.Spawn does,
// with rs as the reuse path's store (its pre-check read, change, restore and
// identity write). External callers use (c *Client).Spawn instead.
func SpawnWithReuseStore(c *Client, rs ReuseStore, params SpawnParams) (SpawnResult, error) {
	if err := c.checkClosed(); err != nil {
		return SpawnResult{}, err
	}
	return runSpawnWithReuseStore(c.st, c.st, rs, c.tmuxClient, c.procChecker, c.cfg, c.now, c.logger, params)
}

// ForceDeliveryStore is a force's store surface (forceDeliveryStore), so
// package api_test can wrap a real store to observe each step's context.
type ForceDeliveryStore = forceDeliveryStore

// ForceDeliveryForTest runs force-delivery's flow on s with the force call's
// existing injection points (forceCallEnv): the caller's context, clock,
// pause and wake notification. External callers use (c *Client).ForceDelivery.
func ForceDeliveryForTest(s ForceDeliveryStore, ctx context.Context, now func() time.Time, sleep func(time.Duration),
	touch func(string) error, params ForceDeliveryParams) (ForceDeliveryResult, error) {
	return forceDelivery(s, forceCallEnv{ctx: ctx, now: now, sleep: sleep, touch: touch}, params)
}

// SetClockForTest replaces c's clock (time.Now in production) for this Client only (Appendix F.5).
func SetClockForTest(c *Client, now func() time.Time) { c.now = now }

// SetProcCheckerForTest replaces c's start-time reader (SR-3.8) for this Client only.
func SetProcCheckerForTest(c *Client, pc ProcChecker) { c.procChecker = pc }

// SetSleepForTest replaces c's sleep (time.Sleep in production), the pause of Client.Kill's process wait (SR-6.1)
// and of Client.Decide's waits for its verdict's ack (b.146 rule 16) and for a pre-v7 request's relay hook (b.pzy),
// for this Client only.
func SetSleepForTest(c *Client, sleep func(time.Duration)) { c.sleep = sleep }

// SetSelfPIDNSForTest replaces c's reader of its own pid namespace (probe.SelfPIDNamespace in production), the
// namespace a recorded relay hook is judged in (b.146 rule 14), for this Client only.
func SetSelfPIDNSForTest(c *Client, read func() (string, bool)) { c.selfPIDNS = read }

// SetPaneSelfForTest replaces c's reader of its own identity, which a pane answer records as its sender (b.146
// rule 8, problem 2), for this Client only.
func SetPaneSelfForTest(c *Client, self func() ProcessIdentity) { c.paneSelf = self }

// SetCursorMissingDeferredForTest sets c's observer of each deferred missing-row save of a lost Cursor launch (nil in
// production), called with the launch's instance id and the deferred error (b.6uf), for this Client only. It is
// reusable: a get, status or list test that must tell a deferred save from a save that never ran must use it rather
// than add another deferral observer (docs/architecture.md).
func SetCursorMissingDeferredForTest(c *Client, observe func(instanceID string, err error)) {
	c.cursorMissingDeferred = observe
}

// DecideWithSleep is Decide with the sleep of its waits given (its verdict's
// ack, b.146 rule 16; a pre-v7 request's relay hook, b.pzy), so a test stands
// in for the hook on its own clock. External callers use Decide or
// (c *Client).Decide instead.
var DecideWithSleep = decide

// StatusSettledForTest exercises optional custom-store dispatch with settling enabled.
var StatusSettledForTest = statusSettledWithRelay

// GetSettledForTest and ListSettledForTest exercise the same non-sampling
// projections as Get and List, with the Client's explicit settle clock.
var GetSettledForTest = getSettled
var ListSettledForTest = listSettled

// DecideWithinForTest exercises policy with an explicit controlled context;
// physical deadline tests continue to use DecideWithSleep or the public API.
var DecideWithinForTest = decideWithin

// CreatedAtResolution is the storage resolution of a permission request's
// created_at (createdAtResolution), which relayGuardHold adds to both the send-keys guard's release and
// Decide's wait (b.pzy, b.z6g), so no test spells it.
const CreatedAtResolution = createdAtResolution

// KillPollInterval is kill's poll interval (killPollInterval, SR-6.1), so no test spells it.
const KillPollInterval = killPollInterval

// RecoveryTrailWait bounds a recovery check's wait for each trail record's
// write (recoveryTrailWait, SR-1, SR-3), so no test spells it.
const RecoveryTrailWait = recoveryTrailWait

// SetPauseTestKnobs lets pause_test override the polling cadence and
// sleeper without exporting them broadly. Tests pair this with
// t.Cleanup to restore production defaults.
func SetPauseTestKnobs(interval time.Duration, sleeper func(time.Duration)) {
	pausePollInterval = interval
	pauseSleep = sleeper
}

// PauseTestKnobs returns the pause wait's current poll interval and sleeper,
// so a SetPauseTestKnobs caller restores them without spelling the default.
func PauseTestKnobs() (time.Duration, func(time.Duration)) { return pausePollInterval, pauseSleep }

// SetPauseTerminateForTest replaces keyless pause's identity-checked SIGTERM
// (probe.TerminateIdentity) with terminate until restore; process-wide.
func SetPauseTerminateForTest(terminate func(pid int, start string) error) (restore func()) {
	prev := pauseTerminate
	pauseTerminate = terminate
	return func() { pauseTerminate = prev }
}

// SetPauseNowForTest replaces keyless pause's budget and poll clock
// (pauseNow) with now until restore; process-wide.
func SetPauseNowForTest(now func() time.Time) (restore func()) {
	prev := pauseNow
	pauseNow = now
	return func() { pauseNow = prev }
}

// SetBusySendExitNamespaceForTest replaces the exit judgement's reader of
// this process's own pid namespace with read until restore; process-wide.
func SetBusySendExitNamespaceForTest(read func() (string, bool)) (restore func()) {
	prev := busySendExitNamespace
	busySendExitNamespace = read
	return func() { busySendExitNamespace = prev }
}

// KillFinished and DeleteRows expose the operator-only actions that only
// agent-director-admin reaches, through internal/adminapi (b.vqr).
var KillFinished = killFinished

// DeleteRows is deleteRows judging covered rows' owned processes with the
// production start-time reader.
func DeleteRows(s deleteStore, ids []string) (adminapi.DeleteResult, error) {
	return deleteRows(s, probe.NewProcChecker(), ids)
}

// DeleteRowsWith is DeleteRows judging covered rows' owned processes with pc.
var DeleteRowsWith = deleteRows

// TmuxClientOf returns the tmux client c was built with, so package api_test
// can drive the production client api.New wired from the [tmux] config.
func TmuxClientOf(c *Client) TmuxClient { return c.tmuxClient }

// Resume exposes the unexported resumeImpl for white-box unit tests in
// package api_test. External callers use (c *Client).Resume instead.
var Resume = resumeImpl

// ResumeWithCodexGoal replaces only the per-call goal check. The production
// executable/version probe, preparation, store guards and launch still run.
func ResumeWithCodexGoal(s ResumeStore, t ResumeTmux, pc ProcChecker, cfg config.Config, storeID string, now func() time.Time, lg *log.Logger, params ResumeParams, check func(spawn.CodexGoalEnvironment, spawn.CodexGoalInput) spawn.CodexGoalResult) (ResumeResult, error) {
	return resumeImpl(s, t, pc, cfg, storeID, now, lg, params, resumeCall{
		who: callerIdentity(), parent: spawn.ParentIDFromEnv(), codexGoal: check,
	})
}

// ExpandTildeForTest exposes expandTilde for the b.6k1 regression test.
var ExpandTildeForTest = expandTilde

// GuardErrorEval re-exports the guardError sentinel string so package api_test
// can assert the exact guard_evaluation value recorded when the relay guard's
// store read fails, without hardcoding the literal in the test.
const GuardErrorEval = guardError

// EvaluateRelayGuardForTest exposes the unexported evaluateRelayGuard so
// package api_test can assert the guard-evaluation outcome string (in
// particular guardError) that Client.SendKeys records on ad.send_keys.called —
// a value the pure exported SendKeys discards. It flattens the unexported
// sendKeysGuard result into (eval, refusal, err) so the test needs no access
// to the struct's unexported fields; hold is the pane-answer intent hold.
func EvaluateRelayGuardForTest(s SendKeysStore, v RelayView, hold time.Duration, row Spawn, params SendKeysParams) (eval string, refusal error, err error) {
	g, err := evaluateRelayGuard(s, newRelayJudge(v), hold, row, params)
	return g.eval, g.refusal, err
}

// PaneSHA256 exposes paneSHA256, the hash read-pane returns and send-keys and record-pane-answer compare (b.146
// rule 7), so no test spells the algorithm.
var PaneSHA256 = paneSHA256

// StartingSessionLimits and StartingSessionRow expose the starting-session
// rule's inputs (starting_session.go) to package api_test.
type (
	StartingSessionLimits = startingSessionLimits
	StartingSessionRow    = startingSessionRow
)

// StartingSessionLimitsOf exposes startingSessionLimitsOf, the bound and window
// read through config.Tmux's accessors.
var StartingSessionLimitsOf = startingSessionLimitsOf

// StartingSessionCheck exposes a classified row's classification and its
// refusal builders to package api_test.
type StartingSessionCheck struct{ c startingSessionCheck }

// CheckStartingSession runs checkStartingSession.
func CheckStartingSession(lim StartingSessionLimits, now time.Time, row StartingSessionRow, session *tmux.Session) StartingSessionCheck {
	return StartingSessionCheck{checkStartingSession(lim, now, row, session)}
}

// Class returns the rule's classification.
func (s StartingSessionCheck) Class() tmux.StartingSessionClass { return s.c.class }

// Refusal returns the refusal for every outcome.
func (s StartingSessionCheck) Refusal() error { return s.c.refusal() }

// UnavailableError returns steps 1 and 2's error, nil past both.
func (s StartingSessionCheck) UnavailableError() error { return s.c.unavailableError() }

// OwnIDConflictError returns step 3's own-id conflict.
func (s StartingSessionCheck) OwnIDConflictError() error { return s.c.ownIDConflictError() }

// SetClaudePacedTypingForTest sets the macOS Claude pacing policy override
// (claudePacedTyping, b.vr5, b.n9u) for the whole test binary. True forces that
// policy, including its oversize refusal; false leaves Linux's bounded policy
// enabled. Restore puts back the previous value. Callers are serial.
// TestMain clears the override, including on macOS.
func SetClaudePacedTypingForTest(on bool) (restore func()) {
	previous := claudePacedTyping
	claudePacedTyping = on
	return func() { claudePacedTyping = previous }
}

// SetStoreContextForTest scopes this Client's existing store until restore is called.
func SetStoreContextForTest(c *Client, ctx context.Context) (restore func()) {
	original := c.st
	c.st = original.WithContext(ctx)
	return func() { c.st = original }
}

// SetImmediateWorkBudgetForTest sets c's Get/GetMany/List/Status/GetPermission incidental read
// budget; d <= 0 uses production. Public Client tests must reuse it, and tests
// pinning the production allowance must opt out with d <= 0 (b.p85).
// Configure before any call, observer or worker; restore only after joining work.
func SetImmediateWorkBudgetForTest(c *Client, d time.Duration) (restore func()) {
	original := c.readBudgetForTest
	c.readBudgetForTest = d
	return func() { c.readBudgetForTest = original }
}

// ObserveClientSQLiteForTest reuses the registered real-driver boundary on
// this Client's owning store; no global observer or replacement store is used.
// Must use: a public Client boundary test observes SQLite through this seam,
// never another observer or connection pool.
func ObserveClientSQLiteForTest(c *Client, wrap func(driver.Driver) driver.Driver) (func(context.Context) error, error) {
	return store.ObserveSQLiteForTest(c.st, wrap)
}

// WaitClientStoreForTest waits up to wait for this Client's own store to admit
// a read of id (GetSpawnWithin; nothing is written), so an operation an earlier
// call abandoned at its deadline has released the store. Must use: a test whose
// next zero-wait call on c follows a WriteFailMissingDeadlineOverrun write waits
// here, never on another Store's pool and never by sleeping.
func WaitClientStoreForTest(c *Client, id string, wait time.Duration) error {
	_, err := c.st.GetSpawnWithin(id, wait)
	return err
}

// ActiveCheckOutcomesForTest runs the shared checks over rows as a checked
// read does, with no final projection, and returns each row's outcome log in
// order as "adapter=result" entries (b.x9o cw deferral S3).
func ActiveCheckOutcomesForTest(ctx context.Context, source any, view RelayView, rows []Spawn) map[string][]string {
	run := checkActiveRows(ctx, source, view, store.SettleRead{}, rows, nil, false, nil)
	out := map[string][]string{}
	for _, checked := range run.rows {
		for _, o := range checked.outcomes {
			out[checked.row.InstanceID] = append(out[checked.row.InstanceID], o.Adapter+"="+o.Result)
		}
	}
	return out
}

// CheckOutcomeForTest is the outcome result a checked write's error (or, with
// none, whether it applied) records, and the SR-4.5 reason a failed one gives
// its field's attempt.
func CheckOutcomeForTest(err error, applied bool) (result, reason string) {
	o := activeOutcome("test", applied, err)
	return o.Result, outcomeReason(o.Result)
}
