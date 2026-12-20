package cursorhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/cursorenv"
	"github.com/gabemahoney/agent-director/internal/cursormcp"
	"github.com/gabemahoney/agent-director/internal/cursorpolicy"
	"github.com/gabemahoney/agent-director/internal/cursortranscript"
	"github.com/gabemahoney/agent-director/internal/layout"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/trail"
	"github.com/gabemahoney/agent-director/internal/version"
)

var errPromptRetired = errors.New("Cursor prompt retired before write")
var errACPOperationTimeout = errors.New("Cursor ACP operation timed out")

type Options struct {
	Runtime       string
	RuntimeArgs   []string
	InitialPrompt string
	LoadSession   string
	RequestedMode string

	// mcpExecutable selects an actual AD CLI binary for in-process session
	// fixtures, whose own executable is a Go test binary. Production leaves it
	// empty and registers the exact executable already owning the gateway.
	mcpExecutable string

	// verifyModeRuntime replaces only the mode writer's runtime verification.
	// Tests can delay a real VerifyRuntime result to order a control during its
	// verification window. Production leaves it nil and uses VerifyRuntime.
	verifyModeRuntime func(store.CursorRuntime, bool) error

	// afterStartupQueueEnabled observes successful epoch-owned startup admission.
	// It runs once on the session goroutine, outside mailbox locks, and must
	// return promptly. Production leaves it nil.
	afterStartupQueueEnabled func()

	// afterAwaitConsumedWake observes a terminal signal ("signal") or a retired
	// prompt ("prompt retired") that await consumed, after setting
	// awaitConsumedWake. It also fires in awaits outside the loop, where no
	// further pass follows. It runs on the session goroutine, outside locks, and
	// must return promptly. Production leaves it nil.
	afterAwaitConsumedWake func(string)

	// afterCancellationDeadline observes the first control's fixed snapshot.
	// Tests use it to check the count and absolute deadline at causal barriers.
	// It runs on the controller outside locks and must return promptly.
	// Production leaves it nil.
	afterCancellationDeadline func(int, time.Time, time.Time)

	// afterRepeatedCancellationControl observes a consumed control during an
	// existing cancellation, including an ignored rotation alias: its consumption
	// time, handling time and selected deadline. An ignored alias is skipped if
	// publication already cleared the cancellation deadline.
	// It runs outside locks and must return promptly; production leaves it nil.
	afterRepeatedCancellationControl func(time.Time, time.Time, time.Time)

	// afterIntentionalCancelDecision observes intentional cleanup's cancel decision
	// before deferred-proof flushing. It runs on the session goroutine and must
	// return promptly. Production leaves it nil.
	afterIntentionalCancelDecision func()

	// beforeInputSave observes each durable input save (held or admitted
	// capture, held promotion, prompt start) with the record it will write. It
	// runs in await's worker immediately before the store write, outside mailbox
	// locks, with control supervision active; any epoch check in that write runs
	// after it returns. It must return within the captured save deadline:
	// inputUntil uses the remaining composed allowance under a control and the
	// three-second transport allowance otherwise. A prompt start is also clipped
	// to its original frame deadline. Expiry fails with the save's context error.
	// Production leaves it nil.
	beforeInputSave func(store.CursorInput)

	// beforeInputDispositionWrite orders tests at a captured terminal write,
	// inside its supervised flush worker and before any store operation.
	// Production leaves it nil; it grants no durability or input authority.
	beforeInputDispositionWrite func(store.CursorInput)

	// beforeControllerCleanup observes the controller loop's result before any
	// deferred cleanup can delay or amend it. Setup returns before loop entry are
	// not observed. It runs on the session goroutine, outside locks, and must
	// return promptly. Production leaves it nil.
	beforeControllerCleanup func(error)

	// afterRuntimeRetired observes the durable retirement before the reporting
	// worker updates its local proof. Production leaves it nil.
	afterRuntimeRetired func()

	// configureRequests installs per-run request timing and storage observers
	// before any controller work or input callbacks. Production leaves it nil.
	configureRequests func(*requestController)

	// configureAdmission installs per-run check observers before input starts.
	// Production leaves it nil.
	configureAdmission func(*promptAdmission)

	// configureInputMailbox installs per-run capacity observers before input starts.
	// Production leaves it nil.
	configureInputMailbox func(*inputMailbox)
}

// Run owns a fresh or latest-loaded Cursor conversation. Follow-ups remain
// transient and conversation-bound; load replay never restores a local queue.
func Run(options Options, in *os.File, out io.Writer) error {
	return runWithTranscript(options, in, out, openTranscript)
}

// The opener retains protected file creation in production and permits a
// recorder with controlled I/O in tests of persistence supervision.
func runWithTranscript(options Options, in *os.File, out io.Writer, open func(string, store.CursorRuntime) (*transcript, error)) (err error) {
	return runWithInput(options, in, out, open, terminalLoop)
}

// Input starters receive the actual admission, mailbox and choice callbacks.
// Production always uses terminalLoop; tests can control completed-input timing
// without replacing the controller or decoding megabytes one rune at a time.
type inputStarter func(*os.File, io.Writer, func(terminalInput), func() bool, ...func(rune) (string, string, bool)) func()

// afterRecoveryReport optionally observes successful recovery reporting before
// epoch-owned finalization. It runs on the session goroutine, outside mailbox
// locks, so tests can order a real control after await has selected completion.
func runWithInput(options Options, in *os.File, out io.Writer, open func(string, store.CursorRuntime) (*transcript, error), startInput inputStarter, afterRecoveryReport ...func()) (err error) {
	return runWithLoadPublicationObserver(options, in, out, open, startInput, nil, afterRecoveryReport...)
}

// beforeLoadPublication is a per-run test observer of an accepted load response.
// It runs in await's worker immediately before binding, outside mailbox locks,
// with the publication's original context/deadline and control supervision active.
// Tests may acquire a real SQL writer here and observe cancellation through ctx;
// they must return promptly so the actual binding operation can proceed.
// Production always passes nil.
func runWithLoadPublicationObserver(options Options, in *os.File, out io.Writer, open func(string, store.CursorRuntime) (*transcript, error), startInput inputStarter, beforeLoadPublication func(context.Context), afterRecoveryReport ...func()) (err error) {
	if len(options.InitialPrompt) > maxFrameBytes/2 {
		return fmt.Errorf("Cursor input exceeds limit")
	}
	signals := make(chan os.Signal, 2)
	// Keep repeated terminal signals captured through runtime/store cleanup and
	// the final failure event, including after the terminal restores ISIG.
	defer signal.Stop(signals)
	ownedID := ""
	failureReason := ""
	defer func() {
		if err != nil && ownedID != "" {
			if failureReason == "" {
				failureReason = recordedFailureReason(err)
			}
			_ = trail.Emit(context.Background(), "ad.cursor.failed", map[string]any{"instance_id": ownedID, "reason": failureReason, "source": "ad_cursor_host"})
		}
	}()
	if runtime.GOOS != "linux" {
		return fmt.Errorf("Cursor protected lifetime is unsupported on this platform")
	}
	cfg, err := config.Load(layout.DisplayConfigPath)
	if err != nil {
		return fmt.Errorf("Cursor gateway config unavailable")
	}
	path, err := cfg.Store.EffectiveDbPath()
	if ownedPath := os.Getenv("AGENT_DIRECTOR_CURSOR_STORE_PATH"); ownedPath != "" {
		path = ownedPath
	}
	if err != nil {
		return fmt.Errorf("Cursor gateway store unavailable")
	}
	s, err := store.OpenWithBusyTimeout(path, cfg.Store.EffectiveBusyTimeoutMs())
	if err != nil {
		return fmt.Errorf("Cursor gateway store unavailable")
	}
	var guidanceVerificationAbandoned bool
	var guidanceVerificationStoreUse sync.Mutex
	var abandonedCleanupBinding *store.CursorRuntime
	defer func() {
		if guidanceVerificationAbandoned {
			// Runtime cleanup has already proved this binding dead. A canceled
			// read-only verifier may still hold the store's only connection;
			// serialize failed-launch cleanup and close after its final read
			// without extending admission's deadline.
			go func() {
				guidanceVerificationStoreUse.Lock()
				defer guidanceVerificationStoreUse.Unlock()
				defer s.Close()
				if abandonedCleanupBinding != nil {
					// The original failure has already been returned. This is
					// best-effort retirement under fresh conditional row guards.
					_ = closeFailedLaunch(s, *abandonedCleanupBinding, failureReason)
				}
			}()
			return
		}
		s.Close()
	}()
	s.SetSettleMs(int64(cfg.State.EffectiveSettleMs()))
	row, err := waitForOwnedPane(s, cfg)
	if err != nil {
		return err
	}
	ownedID = row.InstanceID
	if err := cursorenv.Validate(row.ExtraEnv); err != nil {
		return err
	}
	if options.LoadSession != "" {
		if row.SessionID != options.LoadSession || len(options.LoadSession) > 512 || strings.TrimSpace(options.LoadSession) != options.LoadSession || strings.ContainsAny(options.LoadSession, "\x00\r\n") || row.JSONLPath == "" {
			return fmt.Errorf("Cursor latest conversation changed")
		}
		if err = VerifyTranscriptPath(row.JSONLPath); err != nil {
			return err
		}
	}
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("Cursor reporting executable unavailable")
	}
	p, err := startProcess(options.Runtime, append(options.RuntimeArgs, "acp"), row.CWD, cursorenv.Runtime(os.Environ(), row.ExtraEnv))
	if err != nil {
		return err
	}
	// Only positive child exit evidence permits intentional end reporting.
	intentional := false
	var cleanupBinding *store.CursorRuntime
	defer func() {
		// Keep one initiating reason for the row and audit even when cleanup
		// appends an independent termination, verification or store error.
		if err != nil && failureReason == "" {
			failureReason = recordedFailureReason(err)
		}
		stopErr := p.terminate()
		if stopErr != nil {
			err = errors.Join(err, stopErr)
		}
		if err != nil && cleanupBinding != nil {
			if failureReason == "" {
				failureReason = recordedFailureReason(err)
			}
			if proofErr := VerifyRuntime(*cleanupBinding, true); proofErr != nil {
				err = errors.Join(err, proofErr)
			} else if guidanceVerificationAbandoned {
				binding := *cleanupBinding
				abandonedCleanupBinding = &binding
			} else if closeErr := closeFailedLaunch(s, *cleanupBinding, failureReason); closeErr != nil {
				err = errors.Join(err, closeErr)
			}
		}
		p.input.Close()
		p.output.Close()
	}()
	connection, err := randomID()
	if err != nil {
		return err
	}
	inputPipe, err := processPipe(p.pid, 0)
	if err != nil {
		return err
	}
	outputPipe, err := processPipe(p.pid, 1)
	if err != nil {
		return err
	}
	b := store.CursorRuntime{InstanceID: row.InstanceID, Token: row.Identity.Token, Life: row.LifeNumber, GatewayPID: os.Getpid(), GatewayStart: row.Identity.PaneStarttime, RuntimePID: p.pid, RuntimeStart: p.start, Connection: connection, InputPipe: inputPipe, OutputPipe: outputPipe, InputFD: int(p.input.Fd()), OutputFD: int(p.output.Fd())}
	if err = VerifyRuntime(b, false); err != nil {
		return err
	}
	applied, err := s.RegisterCursorRuntime(row, b)
	if err != nil || !applied {
		return fmt.Errorf("Cursor runtime binding was refused")
	}
	cleanupBinding = &b
	var tr *transcript
	if options.LoadSession != "" {
		tr, err = appendTranscript(row.JSONLPath, b)
	} else {
		home, homeErr := layout.HomeDir()
		if homeErr != nil {
			return homeErr
		}
		tr, err = open(home, b)
	}
	if err != nil {
		return err
	}
	defer tr.file.Close()
	rep := &reporter{store: s, cfg: cfg, binding: b, exe: exe, path: tr.path, afterRuntimeRetired: options.afterRuntimeRetired}
	cleanupBinding = &rep.binding
	protocolInput, err := p.protocolInput()
	if err != nil {
		return err
	}
	protocol := newProtocol(protocolInput, p.output)
	defer protocol.close()
	writer := newPaneDisplay(out)
	defer writer.stop()
	inputs := newInputMailbox()
	if options.configureInputMailbox != nil {
		options.configureInputMailbox(inputs)
	}
	initialInput := terminalInput{submission: "initial", text: options.InitialPrompt, at: time.Now(), epoch: inputs.epochValue()}
	if options.InitialPrompt != "" {
		inputs.mu.Lock()
		initialInput.finalization = inputs.observeLocked(initialInput.epoch)
		inputs.mu.Unlock()
	}
	// Initialization/load keeps its original authority even if a control is
	// queued before the controller consumes it or before publication starts.
	loadEpoch := inputs.epochValue()
	requests := newRequestController(rep, protocol, writer)
	defer requests.close()
	if options.configureRequests != nil {
		options.configureRequests(requests)
	}
	var admission promptAdmission
	if options.configureAdmission != nil {
		options.configureAdmission(&admission)
	}
	rep.admissionClock = admission.now
	defer admission.disable()
	inputs.onControl = func() { admission.disable(); requests.generation.Add(1) }
	// Capture cancellation authority before the potentially slow admission read.
	// Insertion must never grant an old admission the epoch of a later control.
	var admissionEpoch uint64
	var admissionHeld bool
	var admissionIdentity atomic.Value
	admissionIdentity.Store("")
	admissionSession := ""
	var admissionCheck *admissionReceipt
	admissionRefusal := ""
	var admissionOwners []*inputFinalization
	restore := startInput(in, writer, func(v terminalInput) {
		if v.accepted {
			if len(admissionOwners) != 0 {
				v.finalization = admissionOwners[0]
				admissionOwners[0] = nil
				admissionOwners = admissionOwners[1:]
			}
			v.epoch, v.epochBound = admissionEpoch, true
			v.sessionID = admissionSession
			v.held = admissionHeld
			v.admission = admissionCheck
			admissionCheck = nil
		}
		if v.refusal == "" && v.text != "" && !v.interrupt {
			v.refusal = admissionRefusal
		}
		admissionRefusal = ""
		inputs.put(v)
	}, func() bool {
		admissionCheck, admissionRefusal = nil, ""
		inputs.mu.Lock()
		admissionEpoch = inputs.epoch
		admissionSession = admissionIdentity.Load().(string)
		admissionHeld = inputs.rotating
		owner := inputs.observeLocked(admissionEpoch)
		inputs.mu.Unlock()
		if admissionHeld {
			admissionOwners = append(admissionOwners, owner)
			return true
		}
		observation := admission.take()
		admissionCheck, admissionRefusal = observation.receipt, observation.refusal
		if observation.accepted {
			admissionOwners = append(admissionOwners, owner)
		} else {
			inputs.finalized(owner)
		}
		return observation.accepted
	}, requests.key)
	defer restore()
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGINT)
	if options.LoadSession != "" {
		fmt.Fprint(writer, "Cursor gateway: loading the latest conversation\r\n")
	} else {
		fmt.Fprint(writer, "Cursor gateway: starting a fresh conversation\r\n")
	}
	if _, err = protocol.request("initialize", map[string]any{"protocolVersion": 1, "clientCapabilities": map[string]any{"fs": map[string]any{"readTextFile": false, "writeTextFile": false}, "terminal": false}, "clientInfo": map[string]any{"name": "agent-director", "version": version.Version}}); err != nil {
		return err
	}
	session := ""
	phase := "initialize"
	var loadUntil time.Time
	var sessionUntil time.Time
	var guidance *cursormcp.Observation
	defer func() { guidance.Close() }()
	configureGuidance := func(until time.Time) ([]cursormcp.Stdio, error) {
		servers := []cursormcp.Stdio{}
		if !cfg.Defaults.InjectHelpHook {
			return servers, nil
		}
		guidance.Close()
		guidance = nil
		var registration cursormcp.Stdio
		var e error
		mcpExe := exe
		if options.mcpExecutable != "" {
			mcpExe = options.mcpExecutable
		}
		home, homeErr := layout.HomeDir()
		if homeErr != nil {
			return nil, homeErr
		}
		guidance, registration, e = cursormcp.New(mcpExe, home, s, row, b, until)
		if e != nil {
			return nil, e
		}
		return append(servers, registration), nil
	}
	var modeResponse json.RawMessage
	var modePhase, modeSession string
	var modeEpoch uint64
	var modeUntil time.Time
	busy := false
	requestDeadlineHeld := false
	cancelled := false
	deadline := time.NewTimer(protocolWait)
	defer deadline.Stop()
	resetDeadline := func(d time.Duration) {
		if !deadline.Stop() {
			select {
			case <-deadline.C:
			default:
			}
		}
		deadline.Reset(d)
	}
	stopDeadline := func() {
		if !deadline.Stop() {
			select {
			case <-deadline.C:
			default:
			}
		}
	}
	var queue []terminalInput
	var held []terminalInput
	var consumingInput *terminalInput
	rotating := false
	// A rotation can be requested mid-turn; RotateCursorSession, not a proof,
	// then settles the row's state.
	requests.turnOpen = func() bool { return busy && !rotating }
	rotationEpoch := uint64(0)
	rotationOld := ""
	confirmedSessions := map[string]bool{}
	retiredSessions := map[string]bool{}
	var active *terminalInput
	activeRequest := ""
	type responseOrigin struct {
		first   uint64
		session string
	}
	// Session boundaries bound retirement attribution by the same conversation
	// cap as confirmedSessions, regardless of the number of completed prompts.
	var responseOrigins []responseOrigin
	promptFailures := make(chan error, 1)
	activeRetiredBeforeWrite := false
	persistenceFailed := false
	var cancelAt time.Time
	var cancelUntil time.Time
	runtimeEnded := false
	consecutivePromptFailures := 0
	// Controls may report Stop again for the same completed turn. Preserve its
	// failure until another prompt or conversation supplies a new outcome.
	turnFailureReason := ""
	activeCancellation := false
	idleControl := false
	var pendingControl map[string]any
	var pendingControlInput *terminalInput
	var cancelledInitial *terminalInput
	inputPrerequisitesChanged := false
	var stopPublication context.CancelFunc
	requestPrerequisiteCompleted := func() {
		inputPrerequisitesChanged = true
		if requestDeadlineHeld && !requests.open() {
			requestDeadlineHeld = false
			// A control's first deadline always wins over phase completion.
			if busy && !cancelled && cancelAt.IsZero() {
				resetDeadline(30 * time.Minute)
			}
		}
	}
	observeExecution := func(params json.RawMessage) error {
		before := requests.prerequisites
		e := requests.execution(params)
		if e == nil && before != requests.prerequisites {
			requestPrerequisiteCompleted()
		}
		return e
	}
	verifyModeRuntime := VerifyRuntime
	if options.verifyModeRuntime != nil {
		verifyModeRuntime = options.verifyModeRuntime
	}
	configureMode := func(raw json.RawMessage, target string) error {
		if err := requestedSessionMode(raw, options.RequestedMode); err != nil {
			return err
		}
		modeResponse, modePhase, modeSession = raw, phase, target
		modeEpoch, modeUntil = loadEpoch, sessionUntil
		if phase == "load" {
			modeUntil = loadUntil
		}
		if phase == "rotate_new" {
			modeEpoch, modeUntil = rotationEpoch, cancelUntil
		}
		epoch, until := modeEpoch, modeUntil
		if _, err := protocol.requestGuarded("session/set_mode", map[string]any{"sessionId": target, "modeId": options.RequestedMode}, func() error {
			if !inputs.current(epoch) || !time.Now().Before(until) {
				return errPromptRetired
			}
			if err := verifyModeRuntime(rep.binding, false); err != nil {
				return err
			}
			// Kernel reads cannot renew authority retired during verification.
			if !inputs.current(epoch) || !time.Now().Before(until) {
				return errPromptRetired
			}
			return nil
		}); err != nil {
			return err
		}
		phase = modePhase + "_mode"
		return nil
	}
	handleControl := func(input terminalInput) error {
		if runtimeEnded {
			return nil
		}
		if input.submission == "" {
			inputs.put(input)
			if v := inputs.takeControl(); v != nil {
				input = *v
			}
		}
		kind := "interrupt"
		rotationControl := input.text == "/new" || input.text == "/clear"
		if rotationControl {
			kind = "rotation"
			if rotating || input.repeatOnly {
				fmt.Fprint(writer, "Cursor rotation already pending; repeated control ignored\r\n")
				if pendingControl == nil {
					pendingControlInput = &input
					pendingControl = map[string]any{"control": "rotation_repeated", "input_id": input.submission, "count": 1 + input.repeats}
				}
				if !cancelAt.IsZero() && options.afterRepeatedCancellationControl != nil {
					options.afterRepeatedCancellationControl(input.at, time.Now(), cancelUntil)
				}
				return nil
			}
			if session == "" {
				return fmt.Errorf("Cursor rotation refused before session confirmation")
			}
			rotating, rotationOld, rotationEpoch = true, session, inputs.epochValue()
			fmt.Fprint(writer, "Cursor rotation requested; new input is held until publication\r\n")
		} else if rotating && input.text != "/exit" {
			return fmt.Errorf("Cursor rotation interrupted; held input refused to both conversations")
		}
		if input.text == "/exit" {
			kind = "exit"
		}
		if input.err != nil {
			kind = "input_closed"
		}
		if pendingControl == nil {
			pendingControlInput = &input
			pendingControl = map[string]any{"control": kind, "input_id": input.submission, "input_epoch": input.epoch, "consumed_at": input.at, "count": 1 + input.repeats}
			if active != nil {
				pendingControl["submission_id"] = active.submission
				pendingControl["request_id"] = activeRequest
			}
		} else {
			pendingControl["count"] = pendingControl["count"].(uint64) + 1
			pendingControl["last_input_id"] = input.submission
		}

		admission.disable()
		requests.cancel()
		if options.LoadSession != "" && stopPublication != nil {
			stopPublication()
		}
		if !busy && !rotating {
			idleControl = true
		}
		if session == "" && options.InitialPrompt != "" {
			initial := initialInput
			cancelledInitial = &initial
			options.InitialPrompt = ""
			pendingControl["initial_prompt_cancelled"] = true
			fmt.Fprint(writer, "Cursor initial prompt cancelled before session confirmation\r\n")
		}
		if input.err != nil {
			return fmt.Errorf("Cursor pane input closed")
		}
		if input.text == "/exit" {
			intentional = true
			if stopPublication != nil {
				stopPublication()
			}
		}
		if cancelAt.IsZero() {
			cancelAt = input.at
			if cancelAt.IsZero() {
				cancelAt = time.Now()
			}
			// Snapshot once: later controls and newly observed inputs cannot
			// renew the first control's finite persistence/recovery allowance.
			retired := inputs.retiredCount(input.epoch + 1)
			cancelUntil = cancelAt.Add(min(cancelWait+time.Duration(retired)*cancelInputWait, cursorpolicy.MaxCancellationWait))
			resetDeadline(time.Until(cancelUntil))
			if options.afterCancellationDeadline != nil {
				options.afterCancellationDeadline(retired, cancelAt, cancelUntil)
			}
		} else if options.afterRepeatedCancellationControl != nil {
			options.afterRepeatedCancellationControl(input.at, time.Now(), cancelUntil)
		}
		if busy && !cancelled {
			activeCancellation = true
			cancelled = true
			if e := protocol.notify("session/cancel", map[string]any{"sessionId": session}); e != nil {
				return e
			}
			fmt.Fprint(writer, "Cancellation requested\r\n")
		}
		return nil
	}
	// A wake that await consumes never reaches the loop's select, so the loop
	// takes another pass before it blocks; an intentional end exits at once.
	awaitConsumedWake := false
	// Slow persistence and hook completion run serially, but controls and the
	// original cancellation deadline remain supervised while they finish.
	await := func(operation func() error) error {
		if !cancelAt.IsZero() && !time.Now().Before(cancelUntil) {
			return fmt.Errorf("Cursor cancellation timed out")
		}
		result := make(chan error, 1)
		go func() { result <- operation() }()
		for {
			childDone := p.done
			if runtimeEnded {
				childDone = nil
			}
			select {
			case e := <-result:
				return e
			case <-inputs.controlWake:
				if v := inputs.takeControl(); v != nil {
					if e := handleControl(*v); e != nil {
						return e
					}
					awaitConsumedWake = true
				}
			case <-signals:
				if e := handleControl(terminalInput{text: "/exit", at: time.Now()}); e != nil {
					return e
				}
				awaitConsumedWake = true
				if options.afterAwaitConsumedWake != nil {
					options.afterAwaitConsumedWake("signal")
				}
			case e := <-promptFailures:
				if errors.Is(e, errPromptRetired) {
					activeRetiredBeforeWrite = true
					awaitConsumedWake = true
					if options.afterAwaitConsumedWake != nil {
						options.afterAwaitConsumedWake("prompt retired")
					}
				} else if !intentional && !runtimeEnded {
					return e
				}
			case <-deadline.C:
				return errACPOperationTimeout
			case <-childDone:
				runtimeEnded = true
				if intentional {
					continue
				}
				return fmt.Errorf("Cursor runtime exited during persistence or reporting")
			}
		}
	}
	// Only controller-held, actually observed inputs can call these operations.
	// No store/transcript reader reconstructs a dispatch queue.
	inputUntil := func() time.Time {
		if !cancelAt.IsZero() {
			// These terminal dispositions can wait behind the retired inputs'
			// serial records. They share the first control's absolute budget.
			return cancelUntil
		}
		return time.Now().Add(transportWriteWait)
	}
	var inputDispositions []inputDisposition
	deferInput := func(v *terminalInput, next store.CursorInput) {
		if v.obligation == nil {
			v.obligation = &inputObligation{}
		}
		o := v.obligation
		if o.final {
			return
		}
		o.retired.Store(true)
		o.final = true
		inputDispositions = append(inputDispositions, inputDisposition{obligation: o, finalization: v.finalization, old: o.snapshot(), next: next, until: inputUntil()})
	}
	flushInputDispositions := func() error {
		batch := inputDispositions
		inputDispositions = nil // each captured observation gets one attempt, even if unconfirmed
		if len(batch) == 0 {
			return nil
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		if e := await(func() error {
			for _, d := range batch {
				if options.beforeInputDispositionWrite != nil {
					options.beforeInputDispositionWrite(d.next)
				}
				if e := d.write(ctx, s); e != nil {
					return e
				}
				inputs.finalized(d.finalization)
			}
			return nil
		}); e != nil {
			return fmt.Errorf("Cursor input disposition unconfirmed; no replay: %w", e)
		}
		for _, d := range batch {
			d.obligation.record = d.next
		}
		return nil
	}
	saveInput := func(v *terminalInput, next store.CursorInput) error {
		until := inputUntil()
		if next.State == store.CursorInputStarted && next.Deadline.Before(until) {
			until = next.Deadline
		}
		ctx, cancel := context.WithDeadline(context.Background(), until)
		defer cancel()
		bound := *rep
		bound.binding = next.Owner.Runtime
		if next.TargetSession != "" {
			bound.binding.SessionID = next.TargetSession
		}
		check := func(row store.Spawn) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if !inputs.current(next.Epoch) {
				return errPromptRetired
			}
			if e := VerifyRuntime(bound.binding, false); e != nil {
				return e
			}
			if e := VerifyPane(bound.store, row, bound.cfg); e != nil {
				return e
			}
			if !inputs.current(next.Epoch) {
				return errPromptRetired
			}
			return ctx.Err()
		}
		var operation func() error
		if v.obligation == nil {
			operation = func() error { return s.CaptureCursorInput(ctx, next, until, check) }
		} else {
			old := v.obligation.snapshot()
			operation = func() error { return s.AdvanceCursorInput(ctx, old, next, until, check) }
		}
		if observe := options.beforeInputSave; observe != nil {
			write := operation
			operation = func() error {
				observe(next)
				return write()
			}
		}
		if e := await(operation); e != nil {
			return fmt.Errorf("Cursor input persistence unconfirmed; no replay: %w", e)
		}
		if v.obligation == nil {
			v.obligation = &inputObligation{}
		}
		v.obligation.record = next
		return nil
	}
	captureInput := func(v *terminalInput, state, detail string) error {
		// Coalesced overflow is a refusal count, not an admitted submission.
		if v.submission == "" && v.dropped > 0 {
			return nil
		}
		next := inputEvidence(rep, *v, requests.generation.Load(), state, detail)
		if state != store.CursorInputAdmitted && state != store.CursorInputHeld {
			deferInput(v, next)
			return nil
		}
		return saveInput(v, next)
	}
	finishInput := func(v *terminalInput, state, detail string) error {
		if v.obligation == nil {
			return captureInput(v, state, detail)
		}
		v.obligation.retired.Store(true)
		next := v.obligation.snapshot()
		next.State, next.Detail = state, detail
		deferInput(v, next)
		return nil
	}
	record := func(kind string, data any) error {
		if persistenceFailed {
			return fmt.Errorf("Cursor transcript unavailable; no further admission")
		}
		e := await(func() error { return tr.record(kind, data) })
		if e != nil {
			persistenceFailed = true
			admission.disable()
		}
		return e
	}
	report := func(event string) error {
		bound := *rep
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		bound.rotationContext = ctx
		e := await(func() error { return bound.report(event) })
		if errors.Is(e, errACPOperationTimeout) {
			return fmt.Errorf("%w (phase=%s, report=%s)", e, phase, event)
		}
		return e
	}
	reportWaiting := func(event string, check func(waitingProbe), reason string) error {
		// Persist exact outgoing proofs before waiting can recover admission.
		flush := requests.flushProofs(proofFlushEvent{kind: proofWaiting, epoch: inputs.epochValue()})
		defer flush.abandon()
		bound := *rep
		bound.failureReason = reason
		bound.rotationContext = flush.ctx
		var waiting func(waitingProbe)
		if check != nil {
			waiting = func(probe waitingProbe) { flush.registerWaiting(check, probe) }
		}
		until := time.Time{}
		if !cancelAt.IsZero() {
			until = cancelUntil
		}
		if e := await(func() error { return flush.write(until) }); e != nil {
			return e
		}
		flush.settle()
		if e := flushInputDispositions(); e != nil {
			return e
		}
		return await(func() error {
			if e := flush.ctx.Err(); e != nil {
				return e
			}
			return bound.reportWaiting(event, waiting)
		})
	}
	confirmGuidance := func(target string, epoch uint64, until time.Time) error {
		if guidance == nil {
			return nil
		}
		if err := record("guidance_configured", map[string]any{"configured_session_id": target, "operation": phase}); err != nil {
			return err
		}
		if err := await(guidance.Wait); err != nil {
			return err
		}
		if intentional || !inputs.current(epoch) || !time.Now().Before(until) {
			return fmt.Errorf("Cursor guidance initialization authority retired; no prompt admitted")
		}
		binding := rep.binding
		verifyCtx, cancelVerify := context.WithCancel(context.Background())
		var verificationCompleted atomic.Bool
		var verifierAbandoned atomic.Bool
		verifyErr := await(func() error {
			err := VerifyGuidanceOwnership(verifyCtx, until, func() error {
				guidanceVerificationStoreUse.Lock()
				defer guidanceVerificationStoreUse.Unlock()
				// A worker scheduled after cleanup acquired the store lock must
				// observe retirement before touching the closed private handle.
				if err := verifyCtx.Err(); err != nil {
					return err
				}
				check := func() (store.Spawn, error) {
					current, err := s.GetSpawn(row.InstanceID)
					bound, bindErr := s.ReadCursorRuntime(row.InstanceID)
					if err != nil || bindErr != nil || bound != binding || current.Agent != store.AgentCursor || current.State == store.StateEnded || current.State == store.StateMissing || current.LifeNumber != binding.Life || current.Identity.Token != binding.Token || current.Identity.PanePID != binding.GatewayPID || current.Identity.PaneStarttime != binding.GatewayStart || current.Identity.Socket != row.Identity.Socket {
						return store.Spawn{}, fmt.Errorf("Cursor guidance binding retired")
					}
					return current, VerifyRuntime(bound, false)
				}
				current, err := check()
				if err != nil {
					return err
				}
				if err = VerifyPane(s, current, cfg); err != nil {
					return err
				}
				_, err = check()
				return err
			})
			verifierAbandoned.Store(errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded))
			verificationCompleted.Store(true)
			return err
		})
		cancelVerify()
		if verifyErr != nil {
			// await may select another failure after the verifier abandons an
			// inner read. Publish that outcome before completion so completed
			// hard ownership failures alone keep synchronous cleanup.
			guidanceVerificationAbandoned = !verificationCompleted.Load() || verifierAbandoned.Load() || errors.Is(verifyErr, context.Canceled) || errors.Is(verifyErr, context.DeadlineExceeded)
			return verifyErr
		}
		if intentional || !inputs.current(epoch) || !time.Now().Before(until) {
			return fmt.Errorf("Cursor guidance initialization authority retired; no prompt admitted")
		}
		// The standard MCP client acknowledgement proves the transport exchange.
		// Session publication, admission and native model receipt are distinct.
		if err := record("guidance_initialized", map[string]any{"configured_session_id": target, "operation": phase, "evidence": "mcp_client_initialized", "model_consumption": "unverified"}); err != nil {
			return err
		}
		if intentional || !inputs.current(epoch) || !time.Now().Before(until) {
			return fmt.Errorf("Cursor guidance initialization authority retired; no prompt admitted")
		}
		return nil
	}
	cancelSubmission := func(v terminalInput, reason string) error {
		if e := finishInput(&v, store.CursorInputCancelled, reason); e != nil {
			return e
		}
		inputs.release(v)
		fmt.Fprintf(writer, "Cursor submission %s cancelled before dispatch: %s\r\n", v.submission, reason)
		return record("submission_cancelled", map[string]any{"submission_id": v.submission, "submission_session_id": v.sessionID, "reason": reason, "started": false, "control_epoch": inputs.epochValue()})
	}
	defer func() {
		admission.disable()
		inputs.stop()
		requests.cancel()
		if rotating {
			fmt.Fprint(writer, "Cursor rotation failed or stopped; held input refused to both conversations; no automatic replay\r\n")
		}
		for _, v := range queue {
			fmt.Fprintf(writer, "Cursor submission %s cancelled before dispatch: gateway stopped\r\n", v.submission)
		}
		for _, v := range held {
			fmt.Fprintf(writer, "Cursor held submission %s refused; nothing sent to either conversation\r\n", v.submission)
		}
		var pending []terminalInput
		if consumingInput != nil {
			pending = append(pending, *consumingInput)
		}
		for {
			v, ok := inputs.take()
			if !ok {
				break
			}
			pending = append(pending, v)
			if v.accepted && v.held {
				fmt.Fprintf(writer, "Cursor held submission %s refused; nothing sent to either conversation\r\n", v.submission)
			}
		}
		for _, group := range [][]terminalInput{queue, held, pending} {
			for _, v := range group {
				if v.accepted {
					inputs.release(v)
				}
			}
		}
		finalUntil := inputUntil()
		finalInput := func(v terminalInput, state, detail string) {
			if v.submission == "" {
				return
			}
			ctx, cancel := context.WithDeadline(context.Background(), finalUntil)
			defer cancel()
			var e error
			if v.obligation == nil {
				e = s.CaptureCursorInput(ctx, inputEvidence(rep, v, requests.generation.Load(), state, detail), finalUntil, nil)
			} else {
				if v.obligation.final {
					return // the captured terminal attempt is pending or already unconfirmed
				}
				v.obligation.retired.Store(true)
				old := v.obligation.snapshot()
				switch old.State {
				case store.CursorInputCompleted, store.CursorInputFailed, store.CursorInputCancelled, store.CursorInputRefused, store.CursorInputUnresolved, store.CursorInputControl:
					inputs.finalized(v.finalization)
					return
				}
				next := old
				next.State, next.Detail = state, detail
				e = s.AdvanceCursorInput(ctx, old, next, finalUntil, nil)
			}
			if e != nil {
				fmt.Fprint(writer, "Cursor input final disposition unconfirmed; retained evidence grants no replay\r\n")
			} else {
				inputs.finalized(v.finalization)
			}
		}
		if err != nil {
			// Best effort: a deferred proof loses its runtime authority at
			// termination. The cancellation deadline bounds it, so failure
			// cleanup isn't held for a busy window. The original failure still
			// decides cleanup.
			until := time.Now().Add(cancelWait)
			if !cancelAt.IsZero() {
				until = cancelUntil
			}
			kind := proofFatal
			if runtimeEnded {
				kind = proofRuntimeGone
			}
			flush := requests.flushProofs(proofFlushEvent{kind: kind, epoch: inputs.epochValue()})
			_ = flush.write(until)
			flush.abandon()
			protocol.close()
			_ = p.terminate()
		}
		for _, d := range inputDispositions {
			ctx, cancel := context.WithDeadline(context.Background(), finalUntil)
			if e := d.write(ctx, s); e != nil {
				fmt.Fprint(writer, "Cursor input final disposition unconfirmed; retained evidence grants no replay\r\n")
			} else {
				inputs.finalized(d.finalization)
			}
			cancel()
		}
		for _, v := range queue {
			finalInput(v, store.CursorInputCancelled, "gateway stopped before dispatch")
		}
		for _, v := range held {
			finalInput(v, store.CursorInputRefused, "rotation stopped; input not dispatched")
		}
		for _, v := range pending {
			if v.obligation != nil && v.obligation.snapshot().State == store.CursorInputAdmitted {
				finalInput(v, store.CursorInputCancelled, "gateway stopped before dispatch")
			} else {
				finalInput(v, store.CursorInputRefused, "gateway stopped before durable admission")
			}
		}
		if pendingControlInput != nil {
			finalInput(*pendingControlInput, store.CursorInputControl, "control during shutdown")
		}
		if cancelledInitial != nil {
			finalInput(*cancelledInitial, store.CursorInputCancelled, "control before session confirmation")
		}
		if options.InitialPrompt != "" {
			finalInput(initialInput, store.CursorInputRefused, "gateway stopped before initial prompt admission")
		}
		if active != nil {
			finalInput(*active, store.CursorInputUnresolved, "gateway stopped; delivery or completion unconfirmed")
		}
		select {
		case e := <-promptFailures:
			activeRetiredBeforeWrite = errors.Is(e, errPromptRetired)
		default:
		}

		// Failure cleanup records disposition where the protected recorder still
		// works; it never recovers or replays the in-memory queue.
		if persistenceFailed {
			return
		}
		finalDeadline := time.Now().Add(cancelWait)
		if !cancelAt.IsZero() {
			finalDeadline = cancelUntil
		}
		finalRecord := func(kind string, data any) bool {
			remaining := time.Until(finalDeadline)
			var e error
			if remaining <= 0 {
				e = fmt.Errorf("Cursor transcript finalization timed out")
			} else {
				result := make(chan error, 1)
				go func() { result <- tr.record(kind, data) }()
				timer := time.NewTimer(remaining)
				select {
				case e = <-result:
				case <-timer.C:
					e = fmt.Errorf("Cursor transcript finalization timed out")
				}
				timer.Stop()
			}
			if e != nil {
				err = errors.Join(err, fmt.Errorf("Cursor transcript finalization failed: %w", e))
				fmt.Fprint(writer, "Cursor transcript finalization failed; queued work will not be recovered\r\n")
				return false
			}
			return true
		}
		// A control consumed inside await may end the loop before its next
		// top-of-loop record pass. Preserve that same protected evidence on exit.
		if pendingControl != nil {
			if !finalRecord(cursortranscript.KindInputControl, pendingControl) {
				return
			}
			pendingControl = nil
		}
		for _, v := range queue {
			if !finalRecord("submission_cancelled", map[string]any{"submission_id": v.submission, "submission_session_id": v.sessionID, "reason": "gateway stopped", "started": false}) {
				return
			}
		}
		for _, v := range held {
			if !finalRecord(cursortranscript.KindHeldInputRefused, map[string]any{"submission_id": v.submission, "reason": "rotation stopped; neither conversation admitted this input"}) {
				return
			}
		}
		if rotating {
			if !finalRecord("rotation_failed", map[string]any{"previous_session_id": rotationOld, "last_observed_session_id": rep.binding.SessionID, "reason": "gateway stopped; publication may already have committed; no rollback or replay"}) {
				return
			}
		}
		for _, v := range pending {
			if v.accepted {
				if v.held {
					if !finalRecord(cursortranscript.KindHeldInputRefused, map[string]any{"submission_id": v.submission, "text": v.text, "reason": "gateway stopped", "text_sha256": cursortranscript.TextSHA256(v.text), "consumed_at": v.at}) {
						return
					}
					continue
				}
				if !finalRecord(cursortranscript.KindInputObserved, map[string]any{"submission_id": v.submission, "submission_session_id": v.sessionID, "text": v.text, "consumed_at": v.at, "input_epoch": v.epoch, "durable_admission": false}) {
					return
				}
				if !finalRecord("submission_cancelled", map[string]any{"submission_id": v.submission, "submission_session_id": v.sessionID, "reason": "gateway stopped", "started": false}) {
					return
				}
			}
		}
		if active != nil && activeRetiredBeforeWrite {
			finalRecord("submission_cancelled", map[string]any{"submission_id": active.submission, "request_id": activeRequest, "reason": "retired before write", "started": false, "bytes_written": 0})
		} else if active != nil {
			finalRecord("submission_unconfirmed", map[string]any{"submission_id": active.submission, "request_id": activeRequest, "reason": "gateway stopped; delivery or completion unconfirmed"})
		}
	}()
	submit := func(v terminalInput) error {
		if v.sessionID != session {
			return cancelSubmission(v, "conversation changed before dispatch")
		}
		if e := VerifyRuntime(rep.binding, false); e != nil {
			return e
		}
		if e := record("user_input", map[string]any{"text": v.text, "submission_id": v.submission, "origin": "main"}); e != nil {
			return e
		}
		if e := report("UserPromptSubmit"); e != nil {
			return e
		}
		turnFailureReason = ""
		if intentional || !inputs.current(v.epoch) || v.sessionID != session {
			return cancelSubmission(v, "control consumed before dispatch")
		}
		boundReporter := *rep
		recorded := make(chan struct{})
		writeDeadline := time.Now().Add(transportWriteWait)
		guard := func() error {
			if !inputs.current(v.epoch) {
				return errPromptRetired
			}
			// Allocate the actual RPC before recording its start, but grant no output
			// authority until that record is synchronized. A slow recorder cannot
			// extend this frame's existing transport bound.
			timer := time.NewTimer(time.Until(writeDeadline))
			defer timer.Stop()
			select {
			case <-recorded:
			case <-protocol.closed:
				return fmt.Errorf("Cursor prompt transport closed before start record")
			case <-timer.C:
				return fmt.Errorf("Cursor prompt start record timed out")
			}
			if !inputs.current(v.epoch) {
				return errPromptRetired
			}
			ok, e := boundReporter.promptEligible()
			if e != nil {
				return e
			}
			if !ok {
				return fmt.Errorf("Cursor prompt held by outstanding decision")
			}
			if !inputs.current(v.epoch) {
				return errPromptRetired
			}
			return nil
		}
		var started store.CursorInput
		issue := func() error {
			return v.obligation.issue(boundReporter, started, func() bool { return inputs.current(v.epoch) })
		}
		id, e := protocol.requestGuardedIssue("session/prompt", map[string]any{"sessionId": session, "prompt": []any{map[string]any{"type": "text", "text": v.text}}}, guard, func(e error) {
			if e != nil {
				select {
				case promptFailures <- e:
				case <-protocol.closed:
				}
			}
		}, issue)
		if e != nil {
			return e
		}
		inputs.release(v)
		active = &v
		activeRetiredBeforeWrite = false
		activeRequest = id
		busy = true
		phase = "prompt"
		resetDeadline(30 * time.Minute)
		started = v.obligation.snapshot()
		started.State, started.RequestID, started.Deadline = store.CursorInputStarted, id, writeDeadline
		if e = saveInput(&v, started); e != nil {
			if errors.Is(e, errPromptRetired) {
				// The start transaction refused before mutation. This epoch can
				// never become current again; wake its guard only to retire the
				// known-unwritten prompt and preserve control recovery.
				activeRetiredBeforeWrite = true
				close(recorded)
				return nil
			}
			return e
		}
		if e = record("submission_started", map[string]any{"submission_id": v.submission, "request_id": id, "delivery": "unconfirmed"}); e != nil {
			return e
		}
		close(recorded)
		return nil
	}

	// Register after all cleanup defers so the loop result is observed first.
	if options.beforeControllerCleanup != nil {
		defer func() { options.beforeControllerCleanup(err) }()
	}
	for {
		awaitConsumedWake = false
		if v := inputs.takeControl(); v != nil {
			if err = handleControl(*v); err != nil {
				return err
			}
		}
		if activeRetiredBeforeWrite && active != nil {
			if err = finishInput(active, store.CursorInputCancelled, "retired before write"); err != nil {
				return err
			}
			busy = false
			cancelled = false
			phase = "idle"
			protocol.retirePending()
			if err = record("submission_cancelled", map[string]any{"submission_id": active.submission, "request_id": activeRequest, "reason": "retired before write", "started": false, "bytes_written": 0}); err != nil {
				return err
			}
			active = nil
			activeRequest = ""
			activeRetiredBeforeWrite = false
			activeCancellation = false
			idleControl = !rotating
		}
		if pendingControl != nil {
			data := pendingControl
			control := pendingControlInput
			pendingControl, pendingControlInput = nil, nil
			if control != nil {
				if err = captureInput(control, store.CursorInputControl, fmt.Sprint(data["control"])); err != nil {
					return err
				}
			}
			if cancelledInitial != nil {
				if err = captureInput(cancelledInitial, store.CursorInputCancelled, "control before session confirmation"); err != nil {
					return err
				}
				cancelledInitial = nil
			}
			if err = record(cursortranscript.KindInputControl, data); err != nil {
				return err
			}
			if data["control"] == "rotation" {
				if err = record("rotation_requested", map[string]any{"previous_session_id": rotationOld, "input_epoch": rotationEpoch}); err != nil {
					return err
				}
			}
		}
		if activeCancellation && active != nil {
			if err = record("submission_cancel_requested", map[string]any{"submission_id": active.submission, "request_id": activeRequest, "delivery": "unconfirmed"}); err != nil {
				return err
			}
			activeCancellation = false
		}
		for n := 0; n < 4*maxQueuedSubmissions; n++ {
			consumingInput = nil // the preceding input transferred or finished
			input, ok := inputs.take()
			if !ok {
				break
			}
			if input.choiceToken != "" {
				requests.choose(input.choiceToken, input.choiceOption)
				continue
			}
			if input.text == "" && input.dropped == 0 && input.refusal == "" {
				continue
			}
			consumingInput = &input
			if input.admission != nil {
				receipt := input.admission
				result := make(chan admissionVerdict, 1)
				// Receipt cancellation is a value; await's error belongs to
				// supervision and must survive an epoch change as well.
				e := await(func() error {
					eligible, err := receipt.wait()
					result <- admissionVerdict{eligible: eligible, err: err}
					return nil
				})
				if !inputs.current(input.epoch) || intentional {
					// Cancellation can wake the receipt before await consumes the
					// control itself. An input-error control must still stay fatal.
					if v := inputs.takeControl(); v != nil {
						e = errors.Join(e, handleControl(*v))
						awaitConsumedWake = true
					}
					if err = finishInput(&input, store.CursorInputCancelled, "control retired admission check"); err != nil {
						return errors.Join(e, err)
					}
					if e != nil {
						return e
					}
					if err = record(cursortranscript.KindInputObserved, map[string]any{"submission_id": input.submission, "submission_session_id": input.sessionID, "text": input.text, "consumed_at": input.at, "input_epoch": input.epoch, "durable_admission": false}); err != nil {
						return err
					}
					if err = cancelSubmission(input, "control retired admission check"); err != nil {
						return err
					}
					consumingInput = nil
					continue
				}
				if e != nil {
					return fmt.Errorf("Cursor input authority check unconfirmed; no replay: %w", e)
				}
				verdict := <-result
				if verdict.err != nil {
					return fmt.Errorf("Cursor input authority check unconfirmed; no replay: %w", verdict.err)
				}
				input.admission = nil
				if !verdict.eligible {
					inputs.release(input)
					inputs.finalized(input.finalization)
					input.accepted = false
					input.refusal = "starting, held, stale or cancellation"
					input.refusedSHA256 = cursortranscript.TextSHA256(input.text)
					input.text = ""
				}
			}
			if !input.accepted || session == "" {
				reason := input.refusal
				if reason == "" {
					reason = "starting or cancellation"
				}
				if err = captureInput(&input, store.CursorInputRefused, reason); err != nil {
					return err
				}
				data := map[string]any{"submission_id": input.submission, "reason": reason, "count": input.dropped, "text_sha256": input.refusedSHA256}
				if !input.at.IsZero() {
					// The combined input capacity overflow has no single consumption time.
					data["consumed_at"] = input.at
				}
				if err = record(cursortranscript.KindSubmissionRefused, data); err != nil {
					return err
				}
				fmt.Fprintf(writer, "Cursor input refused while starting or busy (%s); nothing sent\r\n", reason)
				continue
			}
			if input.held {
				if err = captureInput(&input, store.CursorInputHeld, "provisional input"); err != nil {
					return err
				}
				inputPrerequisitesChanged = true
				if rotating && inputs.current(input.epoch) && input.epoch == rotationEpoch {
					held = append(held, input)
					consumingInput = nil
					if err = record(cursortranscript.KindInputHeld, map[string]any{"submission_id": input.submission, "text": input.text, "input_epoch": input.epoch, "consumed_at": input.at}); err != nil {
						return err
					}
					fmt.Fprintf(writer, "Cursor submission %s held provisionally\r\n", input.submission)
					continue
				}
				if !inputs.current(input.epoch) || intentional {
					if err = finishInput(&input, store.CursorInputRefused, "control retired provisional input"); err != nil {
						return err
					}
					inputs.release(input)
					fmt.Fprintf(writer, "Cursor held submission %s refused; nothing sent to either conversation\r\n", input.submission)
					if err = record(cursortranscript.KindHeldInputRefused, map[string]any{"submission_id": input.submission, "reason": "control retired provisional input", "text_sha256": cursortranscript.TextSHA256(input.text), "consumed_at": input.at}); err != nil {
						return err
					}
					continue
				}
				held = append(held, input)
				consumingInput = nil
				if err = record(cursortranscript.KindInputHeld, map[string]any{"submission_id": input.submission, "text": input.text, "input_epoch": input.epoch, "consumed_at": input.at}); err != nil {
					return err
				}
				continue
			}
			if !inputs.current(input.epoch) || intentional || input.sessionID != session {
				// Admission happened at terminal consumption, before this value
				// reached the mailbox. Keep that history even when a later control
				// prevents durable admission and dispatch.
				if err = record(cursortranscript.KindSubmissionAccepted, map[string]any{"submission_id": input.submission, "submission_session_id": input.sessionID, "text": input.text, "input_epoch": input.epoch, "consumed_at": input.at, "origin": "main", "durable_admission": false}); err != nil {
					return err
				}
				if err = cancelSubmission(input, "control or publication retired input"); err != nil {
					return err
				}
				continue
			}
			if err = captureInput(&input, store.CursorInputAdmitted, ""); err != nil {
				if errors.Is(err, errPromptRetired) {
					if err = record(cursortranscript.KindSubmissionAccepted, map[string]any{"submission_id": input.submission, "submission_session_id": input.sessionID, "text": input.text, "input_epoch": input.epoch, "consumed_at": input.at, "origin": "main", "durable_admission": false}); err != nil {
						return err
					}
					if err = cancelSubmission(input, "control retired input during admission"); err != nil {
						return err
					}
					continue
				}
				return err
			}
			inputPrerequisitesChanged = true
			if err = record(cursortranscript.KindSubmissionAccepted, map[string]any{"submission_id": input.submission, "submission_session_id": input.sessionID, "text": input.text, "input_epoch": input.epoch, "consumed_at": input.at, "origin": "main"}); err != nil {
				return err
			}
			fmt.Fprintf(writer, "Cursor submission %s accepted\r\n", input.submission)
			queue = append(queue, input)
			consumingInput = nil
		}
		consumingInput = nil
		for len(queue) > 0 && (intentional || !inputs.current(queue[0].epoch)) {
			v := queue[0]
			queue = queue[1:]
			if err = cancelSubmission(v, "interruption or shutdown"); err != nil {
				return err
			}
		}
		for len(held) > 0 && (intentional || !inputs.current(held[0].epoch)) {
			v := held[0]
			if err = finishInput(&v, store.CursorInputRefused, "control retired provisional input"); err != nil {
				return err
			}
			inputs.release(v)
			fmt.Fprintf(writer, "Cursor held submission %s refused; nothing sent to either conversation\r\n", v.submission)
			if err = record(cursortranscript.KindHeldInputRefused, map[string]any{"submission_id": v.submission, "reason": "control retired provisional input"}); err != nil {
				return err
			}
			held = held[1:]
		}
		if rotating && !busy && !intentional && phase != "rotate_new" && phase != "rotate_new_mode" {
			if !inputs.current(rotationEpoch) {
				return fmt.Errorf("Cursor rotation authority retired")
			}
			rotationUntil := cancelUntil
			if !time.Now().Before(rotationUntil) {
				return fmt.Errorf("Cursor rotation cancellation deadline passed")
			}
			requestEpoch := rotationEpoch
			servers, e := configureGuidance(rotationUntil)
			if e != nil {
				return e
			}
			if _, err = protocol.requestGuarded("session/new", map[string]any{"cwd": row.CWD, "mcpServers": servers}, func() error {
				if !inputs.current(requestEpoch) || !time.Now().Before(rotationUntil) {
					return errPromptRetired
				}
				return nil
			}); err != nil {
				return err
			}
			phase = "rotate_new"
			// The first control's existing fixed bound covers creation and publication.
		}
		if idleControl && !rotating && !busy && !intentional && session != "" {
			idleControl = false
			epoch := inputs.epochValue()
			if err = reportWaiting("Stop", func(check waitingProbe) { inputs.ifCurrent(epoch, func() { admission.waiting(check) }) }, turnFailureReason); err != nil {
				return err
			}
			if len(afterRecoveryReport) > 0 && afterRecoveryReport[0] != nil {
				afterRecoveryReport[0]()
			}
			recovered := false
			if pendingControl == nil {
				// Report completion can win await's select while a newer control
				// is already in the mailbox. Only this epoch may finish recovery;
				// otherwise that control retains the original cancellation bound.
				inputs.ifCurrent(epoch, func() {
					stopDeadline()
					cancelAt = time.Time{}
					cancelUntil = time.Time{}
					admission.enableQueue()
					inputPrerequisitesChanged = true
					recovered = true
				})
			}
			if !recovered {
				idleControl = true
				continue
			}
			fmt.Fprint(writer, "Cursor input cancelled; submit a new prompt to continue\r\n> ")
		}
		if inputPrerequisitesChanged && !rotating && !intentional && !busy && (len(queue) > 0 || len(held) > 0) && !requests.open() {
			inputPrerequisitesChanged = false
			eligible := false
			e := await(func() (e error) { eligible, e = rep.promptEligible(); return e })
			if e != nil {
				return e
			}
			if eligible {
				for len(held) > 0 && inputs.current(held[0].epoch) && !intentional {
					v := held[0]
					var promoted bool
					v, promoted = inputs.promote(v)
					if !promoted {
						break
					}
					v.sessionID = session
					next := v.obligation.snapshot()
					next.State, next.TargetSession = store.CursorInputAdmitted, session
					accepted := map[string]any{"submission_id": v.submission, "text": v.text, "input_epoch": v.epoch, "consumed_at": v.at, "released_from_hold": true}
					if err = saveInput(&v, next); err != nil {
						if !errors.Is(err, errPromptRetired) {
							return err
						}
						// The promotion transaction refused before mutation, so the
						// row stays held. submit cancels the input before dispatch,
						// and its retired epoch also ends this promotion.
						accepted["durable_admission"] = false
					}
					held = held[1:]
					queue = insertSubmission(queue, v)
					if err = record(cursortranscript.KindSubmissionAccepted, accepted); err != nil {
						return err
					}
					fmt.Fprintf(writer, "Cursor submission %s accepted after fresh publication\r\n", v.submission)
				}
				if len(queue) == 0 {
					continue
				}
				v := queue[0]
				if err = submit(v); err != nil {
					if active != nil && active.submission == v.submission {
						queue = queue[1:]
					}
					return err
				}
				queue = queue[1:]
			}
		}
		if !rotating && !intentional && cancelAt.IsZero() {
			if err = flushInputDispositions(); err != nil {
				return err
			}
		}
		if intentional {
			break
		}
		if awaitConsumedWake {
			// Nothing else wakes the select for it.
			continue
		}
		select {
		case childErr := <-p.done:
			runtimeEnded = true
			if childErr != nil {
				return childErr
			}
			return fmt.Errorf("Cursor runtime exited unexpectedly")
		case <-signals:
			if err = handleControl(terminalInput{text: "/exit", at: time.Now()}); err != nil {
				return err
			}
		case wake := <-requests.events:
			changed, e := requests.continueRequest(wake)
			if e != nil {
				return e
			}
			if changed {
				requestPrerequisiteCompleted()
			}
		case <-deadline.C:
			requests.cancel()
			return errACPOperationTimeout
		case <-inputs.controlWake:
			if v := inputs.takeControl(); v != nil {
				if err = handleControl(*v); err != nil {
					return err
				}
			}
		case <-inputs.wake:
			// The next loop drains observed complete submissions in terminal order.

		case e := <-promptFailures:
			if errors.Is(e, errPromptRetired) {
				activeRetiredBeforeWrite = true
			} else {
				return e
			}
		case writeErr := <-protocol.writes:
			if writeErr != nil {
				return fmt.Errorf("Cursor ACP %s transport write failed; delivery unconfirmed", acpOperation(protocol.pendingMethod))
			}
		case next := <-protocol.frames:
			if next.err != nil {
				if errors.Is(next.err, errMalformedACPFrame) {
					return fmt.Errorf("Cursor ACP %s received a malformed frame", acpOperation(protocol.pendingMethod))
				}
				return fmt.Errorf("Cursor ACP %s transport failed; child termination must be confirmed separately", acpOperation(protocol.pendingMethod))
			}
			f := next.frame
			if err = VerifyRuntime(rep.binding, false); err != nil {
				return err
			}
			if modeResponse != nil && f.Method != "" {
				var attribution struct {
					Session string `json:"sessionId"`
				}
				if json.Unmarshal(f.Params, &attribution) != nil {
					return fmt.Errorf("invalid Cursor mode event attribution")
				}
				if attribution.Session == modeSession {
					if f.Method == "session/update" {
						if err = modeUpdate(f.Params, modeSession, options.RequestedMode); err != nil {
							return err
						}
					}
					if len(f.ID) > 0 {
						cancel, e := protocol.deny(f)
						if e != nil {
							return e
						}
						if cancel {
							return fmt.Errorf("unsupported authorization during Cursor mode configuration")
						}
					}
					if err = record("session_configuration_update", map[string]any{"origin": "unknown", "params": json.RawMessage(f.Params)}); err != nil {
						return err
					}
					continue
				}
			}
			// session/load replays history before its response. Historical frames
			// never reach recording, request admission, execution proof or state.
			if phase == "load" && f.Method != "" {
				if len(f.ID) > 0 {
					cancel, e := protocol.deny(f)
					if e != nil {
						return e
					}
					if cancel {
						return fmt.Errorf("unsupported authorization during Cursor load")
					}
				}
				continue
			}
			if protocol.retiredResponse(f) {
				id, _ := strconv.ParseUint(strings.TrimSpace(string(f.ID)), 10, 64)
				origin := ""
				for i := len(responseOrigins) - 1; i >= 0; i-- {
					if id >= responseOrigins[i].first {
						origin = responseOrigins[i].session
						break
					}
				}
				if err = record("retired_response", map[string]any{"request_id": json.RawMessage(f.ID), "submission_session_id": origin}); err != nil {
					return err
				}
				continue
			}
			if f.Method != "" {
				retiring := ""
				if rotating {
					retiring = rotationOld
				}
				if origin := requests.retiredAuthorization(f, session, retiring); len(f.ID) > 0 && origin != "" {
					if err = record("retired_authorization", map[string]any{"authorization_id": json.RawMessage(f.ID), "method": f.Method, "submission_session_id": origin}); err != nil {
						return err
					}
					continue
				}
				// Session-attributed retired traffic is inspectable but grants no
				// current lifecycle, answer or hold-release authority.
				var attribution struct {
					Session string `json:"sessionId"`
				}
				if json.Unmarshal(f.Params, &attribution) != nil {
					return fmt.Errorf("invalid Cursor event attribution")
				}
				if retiredSessions[attribution.Session] || (rotating && attribution.Session == rotationOld) {
					if err = record("retired_event", map[string]any{"session_id": attribution.Session, "submission_session_id": attribution.Session, "method": f.Method, "params": json.RawMessage(f.Params)}); err != nil {
						return err
					}
					if !retiredSessions[attribution.Session] && f.Method == "session/update" {
						if err = observeExecution(f.Params); err != nil {
							return err
						}
					}
					continue
				}
				if attribution.Session != "" && attribution.Session != session {
					return fmt.Errorf("Cursor event session mismatch")
				}
				if f.Method == "session/update" && session != "" && attribution.Session == "" {
					return fmt.Errorf("Cursor update lacks session attribution")
				}
				if len(f.ID) > 0 {
					if cancelled {
						return fmt.Errorf("Cursor authorization after cancellation; no response sent")
					}
					if session != "" && !cancelled && busy {
						if e := requests.admit(f, session); e == nil {
							// Authorization has its own finite immutable bounds;
							// time waiting on it is not prompt generation time.
							stopDeadline()
							requestDeadlineHeld = true
							if e = record("authorization_admitted", map[string]any{"method": f.Method, "origin": "unknown", "submission_id": active.submission, "prompt_request_id": activeRequest, "authorization_id": json.RawMessage(f.ID), "params": json.RawMessage(f.Params)}); e != nil {
								return e
							}
							continue
						} else {
							var policy policyRejection
							if !errors.As(e, &policy) {
								return fmt.Errorf("Cursor authorization admission failed; no response sent: %w", e)
							}
							fmt.Fprintf(writer, "Cursor authorization unavailable: %s\r\n", safeText(e.Error()))
						}
					}
					// Policy/unsupported failures are not relay responses. Their
					// explicit reject/cancel is separate from admitted requests.
					cancel, e := protocol.deny(f)
					if e != nil {
						return e
					}
					if e = record("authorization_denied", map[string]any{"method": f.Method, "cancelled": cancel}); e != nil {
						return e
					}
					fmt.Fprint(writer, "Cursor authorization denied\r\n")
					if cancel {
						if session == "" {
							return fmt.Errorf("unsupported authorization during Cursor startup")
						}
						if !cancelled {
							inputs.put(terminalInput{interrupt: true})
							if v := inputs.takeControl(); v != nil {
								if err = handleControl(*v); err != nil {
									return err
								}
							}
						}
					}
					continue
				}
				if f.Method == "session/update" {
					if !busy || session == "" {
						// Session creation/config notifications carry no turn proof. They
						// are launch-attributed metadata, never reported as working/waiting.
						if err = record("startup_or_idle_update", map[string]any{"origin": "unknown", "update": json.RawMessage(f.Params)}); err != nil {
							return err
						}
						// Late exact tool proof may discharge its own hold after the prompt
						// response. Idle/main completion itself still proves nothing.
						if session != "" {
							if err = observeExecution(f.Params); err != nil {
								return err
							}
						}
						continue
					}
					var update struct {
						SessionID string `json:"sessionId"`
						Update    struct {
							Kind    string          `json:"sessionUpdate"`
							Content json.RawMessage `json:"content"`
							AgentID string          `json:"agentId"`
						} `json:"update"`
					}
					if e := json.Unmarshal(f.Params, &update); e != nil {
						return fmt.Errorf("invalid Cursor update schema: %w", e)
					}
					if update.SessionID != session {
						return fmt.Errorf("Cursor update session mismatch")
					}
					var text struct {
						Type string `json:"type"`
						Text string `json:"text"`
					}
					textChunk := update.Update.Kind == "agent_message_chunk" || update.Update.Kind == "agent_thought_chunk"
					if textChunk {
						if e := json.Unmarshal(update.Update.Content, &text); e != nil {
							return fmt.Errorf("invalid Cursor text update schema: %w", e)
						}
					}
					// Unknown/child provenance is preserved without supplying lifecycle
					// proof. Only correlated main text is rendered as main output.
					origin := "unknown"
					if update.Update.AgentID == "" && (update.Update.Kind == "agent_message_chunk" || update.Update.Kind == "agent_thought_chunk") {
						origin = "launch"
					}
					if err = record("update", map[string]any{"origin": origin, "update": json.RawMessage(f.Params), "submission_id": active.submission, "request_id": activeRequest}); err != nil {
						return err
					}
					if err = observeExecution(f.Params); err != nil {
						return err
					}
					if textChunk && update.Update.AgentID == "" && text.Type == "text" {
						fmt.Fprint(writer, safeText(text.Text))
					} else if update.Update.Kind == "tool_call" || update.Update.Kind == "tool_call_update" {
						fmt.Fprint(writer, "\r\nCursor tool activity\r\n")
					}
				}
				continue
			}
			raw, e := protocol.response(f)
			var promptFailure *acpReplyError
			if e != nil {
				if modeResponse != nil && errors.Is(e, errACPOperationUnsupported) {
					return fmt.Errorf("Cursor requested mode configuration failed; remove --plan, or --mode and its value, then retry: %w", e)
				}
				if !errors.As(e, &promptFailure) || promptFailure.operation != "session/prompt" || phase != "prompt" || active == nil {
					return e
				}
				select {
				case <-p.done:
					runtimeEnded = true
					return e
				default:
				}
				if VerifyRuntime(rep.binding, false) != nil {
					return e
				}
			}
			modeConfirmed := false
			if modeResponse != nil {
				if !inputs.current(modeEpoch) || intentional || !time.Now().Before(modeUntil) {
					return fmt.Errorf("Cursor mode configuration authority retired; no prompt admitted")
				}
				if err = confirmSessionMode(raw, modeSession, options.RequestedMode); err != nil {
					return err
				}
				if err = record("session_mode_configured", map[string]any{"configured_session_id": modeSession, "mode_id": options.RequestedMode, "request_id": json.RawMessage(f.ID)}); err != nil {
					return err
				}
				if !inputs.current(modeEpoch) || intentional || !time.Now().Before(modeUntil) {
					return fmt.Errorf("Cursor mode configuration authority retired; no prompt admitted")
				}
				raw, phase, modeResponse = modeResponse, modePhase, nil
				modeConfirmed = true
			}
			switch phase {
			case "initialize":
				if options.LoadSession != "" && (!cancelAt.IsZero() || !inputs.current(loadEpoch)) {
					return fmt.Errorf("Cursor initialization retired by control")
				}
				loadSupported, e := initializeCapabilities(raw)
				if e != nil {
					return e
				}
				method := "session/new"
				params := map[string]any{"cwd": row.CWD}
				phase = "new"
				sessionUntil = time.Now().Add(protocolWait)
				until := sessionUntil
				if options.LoadSession != "" {
					if !loadSupported {
						return fmt.Errorf("Cursor runtime does not support session/load")
					}
					method, phase = "session/load", "load"
					params["sessionId"] = options.LoadSession
					loadUntil = time.Now().Add(protocolWait)
					until = loadUntil
				}
				servers, e := configureGuidance(until)
				if e != nil {
					return e
				}
				params["mcpServers"] = servers
				if _, err = protocol.request(method, params); err != nil {
					return err
				}
				if phase == "load" {
					resetDeadline(time.Until(loadUntil))
				} else {
					resetDeadline(time.Until(sessionUntil))
				}
			case "rotate_new":
				var created struct {
					ID string `json:"sessionId"`
				}
				if json.Unmarshal(raw, &created) != nil || created.ID == "" || strings.TrimSpace(created.ID) != created.ID || len(created.ID) > 512 || strings.ContainsAny(created.ID, "\x00\r\n") || confirmedSessions[created.ID] || len(confirmedSessions) >= maxConnectionRequests {
					return fmt.Errorf("Cursor did not confirm a genuinely fresh session; held input refused")
				}
				if options.RequestedMode != "" && !modeConfirmed {
					if err = configureMode(raw, created.ID); err != nil {
						return err
					}
					continue
				}
				if err = confirmGuidance(created.ID, rotationEpoch, cancelUntil); err != nil {
					return err
				}
				if err = record("rotation_confirmed", map[string]any{"previous_session_id": rotationOld, "confirmed_session_id": created.ID}); err != nil {
					return err
				}
				// Deferred proofs hold the outgoing binding, which publication retires.
				flush := requests.flushProofs(proofFlushEvent{kind: proofRotation, epoch: rotationEpoch})
				flushUntil := cancelUntil
				err = await(func() error { return flush.write(flushUntil) })
				if err == nil {
					flush.settle()
				}
				flush.abandon()
				if err != nil {
					return fmt.Errorf("Cursor rotation refused; a deferred tool proof was not stored: %w", err)
				}
				if err = flushInputDispositions(); err != nil {
					return err
				}
				if intentional {
					continue
				}
				if !inputs.current(rotationEpoch) {
					return fmt.Errorf("Cursor rotation confirmation retired")
				}
				publication := *rep
				publicationUntil := cancelUntil
				publicationContext, cancelPublication := context.WithDeadline(context.Background(), publicationUntil)
				publication.rotationContext = publicationContext
				stopPublication = cancelPublication
				var reconciled atomic.Bool
				publication.rotationReconciled = func() { reconciled.Store(true) }
				publicationFinished := make(chan struct{})
				var committed atomic.Pointer[store.CursorRuntime]
				publication.rotationObserved = func(bound store.CursorRuntime) { committed.Store(&bound) }
				err = await(func() error {
					defer close(publicationFinished)
					return publication.reportIdentity("SessionStart", nil, created.ID, publicationUntil)
				})
				cancelPublication()
				stopPublication = nil
				// An interrupted await can finish before the canceled hook. Join
				// only within the original bound; its final snapshot follows exit.
				join := time.NewTimer(time.Until(publicationUntil))
				select {
				case <-publicationFinished:
				case <-join.C:
				}
				join.Stop()
				// Committed observations do not depend on hook completion. Neither
				// observation nor joining can extend the first cancellation deadline.
				expected := b
				expected.SessionID = created.ID
				var observed store.CursorRuntime
				if bound := committed.Load(); bound != nil {
					observed = *bound
				}
				if observed == expected {
					b, rep.binding, tr.binding, session = expected, expected, expected, created.ID
					turnFailureReason = ""
					retiredSessions[rotationOld] = true
					confirmedSessions[session] = true
					responseOrigins = append(responseOrigins, responseOrigin{protocol.next, session})
				}
				if intentional && reconciled.Load() {
					err = nil
					continue
				}
				if err != nil {
					return fmt.Errorf("Cursor rotation report failed; publication may already be committed; held input refused: %w", err)
				}
				if observed != expected {
					return fmt.Errorf("Cursor rotation publication was not committed")
				}
				if err = record("rotation_published", map[string]any{"previous_session_id": rotationOld, "session_id": session}); err != nil {
					return err
				}
				if intentional || !inputs.current(rotationEpoch) {
					continue
				}
				admission.mu.Lock()
				admissionReporter := *rep
				admission.validate = admissionReporter.promptEligibleWithin
				admission.mu.Unlock()
				if !inputs.publish(rotationEpoch, func() { admissionIdentity.Store(session); admission.enableQueue() }) {
					continue
				}
				rotating, cancelled, idleControl, requestDeadlineHeld = false, false, false, false
				phase = "idle"
				inputPrerequisitesChanged = true
				stopDeadline()
				cancelAt = time.Time{}
				cancelUntil = time.Time{}
				fmt.Fprint(writer, "Cursor fresh conversation published\r\n> ")
			case "new", "load":
				loaded := phase == "load"
				if loaded && (!cancelAt.IsZero() || !inputs.current(loadEpoch)) {
					return fmt.Errorf("Cursor load retired by control")
				}
				var created struct {
					ID string `json:"sessionId"`
				}
				if loaded {
					var result map[string]json.RawMessage
					if json.Unmarshal(raw, &result) != nil || result == nil {
						return fmt.Errorf("invalid Cursor load response")
					}
					if supplied, ok := result["sessionId"]; ok {
						if json.Unmarshal(supplied, &created.ID) != nil || created.ID != options.LoadSession {
							return fmt.Errorf("Cursor loaded session mismatch")
						}
					}
					created.ID = options.LoadSession
				}
				if (!loaded && json.Unmarshal(raw, &created) != nil) || created.ID == "" || len(created.ID) > 512 || strings.TrimSpace(created.ID) != created.ID || strings.ContainsAny(created.ID, "\x00\r\n") {
					return fmt.Errorf("Cursor did not confirm a fresh session")
				}
				if options.RequestedMode != "" && !modeConfirmed {
					if err = configureMode(raw, created.ID); err != nil {
						return err
					}
					continue
				}
				guidanceUntil := sessionUntil
				if loaded {
					guidanceUntil = loadUntil
				}
				if err = confirmGuidance(created.ID, loadEpoch, guidanceUntil); err != nil {
					return err
				}
				waitingEpoch := inputs.epochValue()
				expected := b
				expected.SessionID = created.ID
				var applied bool
				var e error
				if loaded {
					waitingEpoch = loadEpoch
					publicationContext, cancelPublication := context.WithDeadline(context.Background(), loadUntil)
					stopPublication = cancelPublication
					// await supervises controls/death; SQL, commit and cleanup use
					// the same cancelable context and original load deadline.
					e = await(func() error {
						if beforeLoadPublication != nil {
							beforeLoadPublication(publicationContext)
						}
						ok, bindErr := s.BindLoadedCursorSession(publicationContext, row, expected, tr.path, loadUntil, func() bool {
							return inputs.current(loadEpoch) && VerifyRuntime(expected, false) == nil
						})
						if bindErr == nil && !ok {
							return fmt.Errorf("Cursor session binding changed")
						}
						return bindErr
					})
					cancelPublication()
					stopPublication = nil
					if e != nil {
						return fmt.Errorf("Cursor load publication failed; commit may be unconfirmed; no prompt admitted: %w", e)
					}
					applied = true
				} else {
					applied, e = s.SetCursorRuntimeSession(expected, created.ID)
				}
				if e != nil || !applied {
					return fmt.Errorf("Cursor session binding changed")
				}
				b, rep.binding, tr.binding, session = expected, expected, expected, created.ID
				if loaded && (!cancelAt.IsZero() || intentional || !inputs.current(loadEpoch) || !time.Now().Before(loadUntil)) {
					return fmt.Errorf("Cursor load publication committed but authority retired; no prompt admitted")
				}
				admissionIdentity.Store(session)
				confirmedSessions[session] = true
				responseOrigins = append(responseOrigins, responseOrigin{protocol.next, session})
				rep.loaded = loaded
				admission.mu.Lock()
				admissionReporter := *rep
				admission.validate = admissionReporter.promptEligibleWithin
				admission.mu.Unlock()
				kind := "session_start"
				if loaded {
					kind = "session_loaded"
				}
				if err = record(kind, map[string]any{"origin": "main"}); err != nil {
					return err
				}
				if loaded && (!cancelAt.IsZero() || intentional || !inputs.current(loadEpoch) || !time.Now().Before(loadUntil)) {
					return fmt.Errorf("Cursor loaded binding retained but authority retired; no prompt admitted")
				}
				var waiting func(waitingProbe)
				if options.InitialPrompt == "" {
					waiting = func(check waitingProbe) { inputs.ifCurrent(waitingEpoch, func() { admission.waiting(check) }) }
				}
				if !loaded {
					if err = reportWaiting("SessionStart", waiting, ""); err != nil {
						return err
					}
				}
				if cancelAt.IsZero() {
					stopDeadline()
				}
				if loaded {
					fmt.Fprint(writer, "Cursor conversation loaded; awaiting a prompt\r\n> ")
				} else {
					fmt.Fprint(writer, "Cursor ready\r\n> ")
				}
				phase = "idle"
				if options.InitialPrompt == "" {
					if !intentional {
						inputs.ifCurrent(waitingEpoch, admission.enableQueue)
					}
				}
				if options.InitialPrompt != "" && !intentional && cancelAt.IsZero() && inputs.current(waitingEpoch) {
					text := options.InitialPrompt
					options.InitialPrompt = ""
					v := initialInput
					v.text, v.sessionID, v.accepted = text, session, true
					inputs.mu.Lock()
					v.epoch = waitingEpoch
					inputs.count++
					inputs.bytes += len(text)
					v.reservation = &inputReservation{bytes: len(v.text)}
					inputs.mu.Unlock()
					accepted := map[string]any{"submission_id": v.submission, "text": text, "origin": "main"}
					if err = captureInput(&v, store.CursorInputAdmitted, "configured initial prompt"); err != nil {
						if !errors.Is(err, errPromptRetired) {
							return err
						}
						// The admission transaction refused before mutation, so no
						// row exists. submit cancels a fresh session's prompt
						// before dispatch, and a loaded session's queue disposal
						// cancels it.
						accepted["durable_admission"] = false
					}
					inputPrerequisitesChanged = true
					if err = record(cursortranscript.KindSubmissionAccepted, accepted); err != nil {
						return err
					}
					queue = append(queue, v)
					if !loaded {
						if err = submit(v); err != nil {
							if active != nil && active.submission == v.submission {
								queue = queue[1:]
							}
							return err
						}
						queue = queue[1:]
					}
				}
				if !intentional {
					queueEnabled := false
					inputs.ifCurrent(waitingEpoch, func() {
						admission.enableQueue()
						queueEnabled = true
					})
					if queueEnabled && options.afterStartupQueueEnabled != nil {
						options.afterStartupQueueEnabled()
					}
				}
			case "prompt":
				reason := ""
				submissionID, requestID := active.submission, activeRequest
				if promptFailure != nil {
					reason = promptFailure.Error()
					consecutivePromptFailures++
					if err = finishInput(active, store.CursorInputFailed, reason); err != nil {
						return err
					}
					if err = record("turn_outcome", map[string]any{"outcome": "failed", "reason": reason, "cancellation_requested": cancelled, "origin": "main", "submission_id": submissionID, "request_id": requestID}); err != nil {
						return err
					}
					if consecutivePromptFailures >= 2 {
						failureReason = reason
						// The correlated reply establishes this outcome even though
						// the connection is being retired. Do not call it unconfirmed.
						active, activeRequest = nil, ""
						if err = flushInputDispositions(); err != nil {
							return err
						}
						return promptFailure
					}
				} else {
					var completed struct {
						Reason string `json:"stopReason"`
					}
					if json.Unmarshal(raw, &completed) != nil {
						return fmt.Errorf("invalid Cursor completion")
					}
					switch completed.Reason {
					case "end_turn", "max_tokens", "max_turn_requests", "refusal", "cancelled":
					default:
						return fmt.Errorf("Cursor completion reason unavailable")
					}
					consecutivePromptFailures = 0
					if err = finishInput(active, store.CursorInputCompleted, completed.Reason); err != nil {
						return err
					}
					if err = record("turn_outcome", map[string]any{"stop_reason": completed.Reason, "cancellation_requested": cancelled, "origin": "main", "submission_id": submissionID, "request_id": requestID}); err != nil {
						return err
					}
					if completed.Reason == "cancelled" {
						requests.cancel()
					}
				}
				turnFailureReason = reason
				inputPrerequisitesChanged = true
				active = nil
				activeRequest = ""
				activeCancellation = false
				busy = false
				requestDeadlineHeld = false
				cancelled = false
				phase = "idle"
				if !rotating {
					if cancelAt.IsZero() {
						stopDeadline()
					} else {
						idleControl = true
					}
				}
				// The turn's requests end with it, answered or not (b.7qb),
				// except one whose tool proof is still deferred, which the
				// Stop's flush writes. None then holds the next prompt, and
				// the unanswered ones no longer hold the Stop's move to
				// waiting, nor a rotation's state write: mid-rotation the
				// binding is still the outgoing conversation's, and cancelAt
				// bounds the write.
				ended := requests.endTurn()
				until := time.Time{}
				if !cancelAt.IsZero() {
					until = cancelUntil
				}
				err = await(func() error { return ended.write(until) })
				if err == nil {
					ended.settle()
				}
				ended.abandon()
				if err != nil {
					return err
				}
				if rotating {
					if reason != "" {
						_ = trail.Emit(context.Background(), "ad.cursor.turn_failed", map[string]any{"instance_id": ownedID, "reason": reason, "submission_id": submissionID, "request_id": requestID, "source": "ad_cursor_host"})
						fmt.Fprintf(writer, "\r\nCursor turn failed: %s\r\n", reason)
					}
					continue
				}
				waitingEpoch := inputs.epochValue()
				if err = reportWaiting("Stop", func(check waitingProbe) { inputs.ifCurrent(waitingEpoch, func() { admission.waiting(check) }) }, reason); err != nil {
					return err
				}
				if reason == "" {
					fmt.Fprint(writer, "\r\nCursor turn complete\r\n> ")
				} else {
					_ = trail.Emit(context.Background(), "ad.cursor.turn_failed", map[string]any{"instance_id": ownedID, "reason": reason, "submission_id": submissionID, "request_id": requestID, "source": "ad_cursor_host"})
					fmt.Fprintf(writer, "\r\nCursor turn failed: %s\r\n> ", reason)
				}
				if !intentional {
					inputs.ifCurrent(waitingEpoch, admission.enableQueue)
				}
			default:
				return fmt.Errorf("unexpected Cursor response")
			}
		}
	}

	if intentional {
		requests.cancel()
		admission.disable()
		if busy && !cancelled {
			_ = protocol.notify("session/cancel", map[string]any{"sessionId": session})
		}
		if options.afterIntentionalCancelDecision != nil {
			options.afterIntentionalCancelDecision()
		}
		// Termination retires the deferred proofs' runtime authority. Not
		// through await: its cancellation deadline would drop a proof that can
		// still land within its busy window. A flush running past
		// cancelUntil gives up the intentional end for the durable
		// proof: the later await-based steps time out and the row ends
		// missing. A runtime already gone has no authority left to wait for,
		// so it gets a single attempt.
		until := time.Time{}
		if runtimeEnded {
			until = time.Now()
		}
		kind := proofExit
		if runtimeEnded {
			kind = proofRuntimeGone
		}
		flush := requests.flushProofs(proofFlushEvent{kind: kind, epoch: inputs.epochValue()})
		err = flush.write(until)
		if err == nil {
			flush.settle()
		}
		flush.abandon()
		if err != nil {
			return fmt.Errorf("Cursor exit: a deferred tool proof was not stored: %w", err)
		}
		if err = p.terminate(); err != nil {
			return err
		}
		runtimeEnded = true
		if active != nil {
			if err = finishInput(active, store.CursorInputUnresolved, "runtime terminated; completion unconfirmed"); err != nil {
				return err
			}
			if err = record("submission_terminated", map[string]any{"submission_id": active.submission, "request_id": activeRequest, "runtime_gone": true, "completion": "unconfirmed"}); err != nil {
				return err
			}
			active = nil
		}
		if err = flushInputDispositions(); err != nil {
			return err
		}
		if err = VerifyRuntime(rep.binding, true); err != nil {
			return err
		}
		if err = record("session_end", map[string]any{"intentional": true, "runtime_gone": true}); err != nil {
			return err
		}
		if session != "" {
			rep.terminationUntil = cancelUntil
			if err = report("SessionEnd"); err != nil {
				return err
			}
		}
		fmt.Fprint(writer, "Cursor runtime terminated\r\n")
		return nil
	}
	return fmt.Errorf("Cursor gateway stopped without termination evidence")
}

// A completed Run has relinquished admission even though its hosting process
// may still be alive. Only independently proven runtime death permits this close.
func closeFailedLaunch(s *store.Store, b store.CursorRuntime, reason string) error {
	row, err := s.GetSpawn(b.InstanceID)
	if err != nil {
		return err
	}
	_, result, err := s.MarkFailedCursorRuntimeMissing(row, b, reason)
	if err != nil {
		return err
	}
	if result == store.CondChanged {
		current, e := s.GetSpawn(b.InstanceID)
		if e != nil {
			return e
		}
		if current.State != store.StateEnded && current.State != store.StateMissing && current.Identity.Token == b.Token && current.LifeNumber == b.Life {
			return fmt.Errorf("Cursor failed launch changed during close")
		}
		if current.State == store.StateMissing {
			_, _, err = s.MarkFailedCursorRuntimeMissing(current, b, reason)
			return err
		}
	}
	return nil
}

// Errors at this boundary already exclude raw ACP diagnostics. Keep the saved
// and audit reason bounded and on one line even if cleanup joined own errors.
func recordedFailureReason(err error) string {
	reason := strings.Map(func(r rune) rune {
		if r < ' ' || r == '\x7f' || (r >= 0x80 && r <= 0x9f) {
			return ' '
		}
		return r
	}, err.Error())
	reason = strings.Join(strings.Fields(reason), " ")
	if len(reason) > 4096 {
		return "Cursor gateway failed; diagnostic exceeds recording limit"
	}
	return reason
}
