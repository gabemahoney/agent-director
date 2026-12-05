package qualification

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/test/claude-live/runner"
	"github.com/gabemahoney/agent-director/test/claude-live/signals"
	"github.com/google/uuid"
)

// A single sleep has no later child-spawning loop. Even if the agent leaves it
// running during pause, it finishes inside the default 30-second pause budget.
const deliverySwitchTool = "sleep 12"

func deliveryReady(s runner.Snapshot) bool {
	if len(s.Tables["spawns"]) != 1 {
		return false
	}
	row := s.Tables["spawns"][0]
	return runner.Text(row, "state") != "pending" && runner.Text(row, "session_id") != "" && runner.Text(row, "launch_token") != "" && runner.Number(row, "pid") > 0
}
func deliveryIdle(s runner.Snapshot) bool {
	return deliveryReady(s) && runner.Text(s.Tables["spawns"][0], "state") == "waiting"
}

// DeliverySwitch runs once. All provider inputs have a durable slot, except the
// deliberately Held pair, whose every observed start is unexpected and charged.
func DeliverySwitch(ctx context.Context, e *Exercise) error {
	r := e.Run
	if len(e.Options.Imports) != 0 || e.Options.Scheduler != "" {
		return errors.New("delivery-switch consumes no imported phase or scheduler authority")
	}
	doc, err := runner.Read(r.Kit, "docs/caller-contract.md")
	if err != nil {
		return err
	}
	contract, err := ParseDeliverySwitchContract(DeliverySwitchProfile, doc)
	if err != nil {
		return err
	}
	if err = r.Evidence.JSON("raw/delivery-switch-contract.json", contract); err != nil {
		return err
	}
	cfg, err := config.Load(filepath.Join(r.Home, ".config/agent-director/config.toml"))
	if err != nil {
		return err
	}
	if cfg.Pause.EffectiveTimeoutSeconds() < 15 {
		return errors.New("delivery-switch requires pause.timeout_seconds >= 15 for its 12-second foreground tool; no config change made")
	}
	if err = r.Evidence.JSON("raw/delivery-switch-pause-budget.json", map[string]int{"timeout_seconds": cfg.Pause.EffectiveTimeoutSeconds()}); err != nil {
		return err
	}

	typed, err := e.spawnConfigured(ctx, "DS-typed", "", LaunchOptions{Delivery: "typed"})
	if err != nil {
		return err
	}
	if err = e.deliveryWait(ctx, typed, deliveryIdle); err != nil {
		return err
	}
	if err = e.deliveryCoverage(ctx, typed, "DS-typed", contract, false); err != nil {
		return err
	}
	if err = e.deliveryInput(ctx, typed, "DS1", "DS1 "+r.Manifest.RunID+": acknowledge READY.", true); err != nil {
		return err
	}
	if err = e.deliveryComplete(ctx, typed, "DS1", true); err != nil {
		return err
	}

	template, err := e.deliveryTemplate(ctx)
	if err != nil {
		return err
	}
	if err = e.deliveryInputGuard(ctx); err != nil {
		return err
	}
	iid, err := e.spawnConfigured(ctx, "DS-switch", "", LaunchOptions{Template: template})
	if err != nil {
		return err
	}
	if err = e.deliveryWait(ctx, iid, deliveryIdle); err != nil {
		return err
	}
	if err = e.deliveryCoverage(ctx, iid, "DS-covered", contract, true); err != nil {
		return err
	}
	prompt := "DS2 " + r.Manifest.RunID + ": run exactly one foreground Bash tool, `" + deliverySwitchTool + "`, then acknowledge READY. No other tools or background work."
	if err = e.deliveryInput(ctx, iid, "DS2", prompt, false); err != nil {
		return err
	}
	var trigger string
	var windowErr error
	if err = e.deliveryWait(ctx, iid, func(s runner.Snapshot) bool {
		trigger, windowErr = e.deliveryToolWindow(iid)
		return trigger != "" || windowErr != nil
	}); err != nil {
		return err
	}
	if windowErr != nil {
		return windowErr
	}
	if trigger == "" {
		return errors.New("owned foreground tool window was not established")
	}
	if err = e.deliveryGuard(ctx); err != nil {
		return err
	}
	if err = e.deliverySpent("DS2", 1); err != nil {
		return err
	}
	if _, err = e.deliveryToolWindow(iid); err != nil {
		return err
	}
	if err = e.deliverySend(ctx, iid, "DS-held", "DS-held "+r.Manifest.RunID+": this message must never start.", false); err != nil {
		return err
	}
	if err = e.deliveryLookup(ctx, iid, "DS-held-before-pause", contract, false); err != nil {
		return err
	}
	if _, err = e.deliveryToolWindow(iid); err != nil {
		return err
	}
	if err = e.deliveryPause(ctx, iid, "DS-pause-covered", false); err != nil {
		return err
	}
	if err = e.deliveryLookup(ctx, iid, "DS-held-after-pause", contract, false); err != nil {
		return err
	}
	if err = e.deliveryResume(ctx, iid, "DS-resume-typed", "--delivery", "typed"); err != nil {
		return err
	}
	if err = e.deliveryCoverage(ctx, iid, "DS-switched-typed", contract, false); err != nil {
		return err
	}
	if err = e.deliveryLookup(ctx, iid, "DS-held-final", contract, true); err != nil {
		return err
	}
	if err = e.deliveryInput(ctx, iid, "DS3", "DS3 "+r.Manifest.RunID+": acknowledge READY.", true); err != nil {
		return err
	}
	if err = e.deliveryComplete(ctx, iid, "DS3", true); err != nil {
		return err
	}
	if err = e.deliveryPause(ctx, iid, "DS4", true); err != nil {
		return err
	}
	if err = e.deliveryResume(ctx, iid, "DS-resume-busy"); err != nil {
		return err
	}
	if err = e.deliveryCoverage(ctx, iid, "DS-switched-busy", contract, true); err != nil {
		return err
	}
	return e.deliveryMemory(ctx, iid, contract)
}

func (e *Exercise) deliveryPublic(c runner.Command, iid string, output []byte) {
	o := Observation{Case: c.Name, Instance: iid, Kind: "delivery-switch-public", Started: c.Started, Ended: c.Ended, Command: c.Stdout}
	if json.Valid(output) {
		o.Data = string(output)
	}
	e.Observations = append(e.Observations, o)
}

func (e *Exercise) deliveryCommand(ctx context.Context, iid, label string, args ...string) (runner.Command, []byte, error) {
	c, b, err := e.Run.AD(ctx, label, args...)
	e.deliveryPublic(c, iid, b)
	return c, b, err
}

func (e *Exercise) deliveryWait(ctx context.Context, iid string, predicate func(runner.Snapshot) bool) error {
	return e.deliveryWaitDialog(ctx, iid, false, predicate)
}

func (e *Exercise) deliveryWaitDialog(ctx context.Context, iid string, dialogExpected bool, predicate func(runner.Snapshot) bool) error {
	_, err := e.Run.AwaitStateChecked(ctx, iid, 75*time.Second, dialogExpected, func(ctx context.Context, s runner.Snapshot) error {
		if err := e.checkProviderProgress(ctx, iid); err != nil {
			return err
		}
		if err := e.deliveryGuard(ctx); err != nil {
			return err
		}
		return nil
	}, predicate)
	return err
}

func (e *Exercise) deliveryCoverage(ctx context.Context, iid, label string, contract DeliverySwitchContract, covered bool) error {
	if err := e.deliveryGuard(ctx); err != nil {
		return err
	}
	if _, err := e.observe(ctx, iid, label); err != nil {
		return err
	}
	for _, verb := range []string{"get", "get-many"} {
		args := []string{verb, "--instance-id", iid}
		if verb == "get-many" {
			args = []string{verb, iid}
		}
		_, b, err := e.deliveryCommand(ctx, iid, label+"-"+verb, args...)
		if err != nil {
			return err
		}
		row, err := deliveryPublicRow(b, verb, iid)
		if err != nil {
			return err
		}
		if err = deliveryCoverageRow(row, contract, covered); err != nil {
			return err
		}
		o, err := e.owner(iid)
		if err != nil {
			return err
		}
		if runner.Text(row, "session_id") != o.SessionID || runner.Text(row, "cwd") != o.CWD || runner.Text(row, "agent") != "claude" {
			return errors.New("public coverage row is not the owned Claude conversation")
		}
	}
	return e.deliveryGuard(ctx)
}

func (e *Exercise) deliveryInput(ctx context.Context, iid, id, text string, typed bool) error {
	if err := e.deliveryInputGuard(ctx); err != nil {
		return err
	}
	if err := e.reserve(id); err != nil {
		return err
	}
	return e.deliverySend(ctx, iid, id, text, typed)
}
func (e *Exercise) deliverySend(ctx context.Context, iid, id, text string, typed bool) error {
	if err := e.deliveryInputGuard(ctx); err != nil {
		return err
	}
	if typed {
		if err := e.deliveryTypedReady(ctx, iid, id); err != nil {
			return err
		}
	}
	args := []string{"send-keys", "--instance-id", iid, "--text", text}
	mode := "typed"
	if !typed {
		mode = "wait_turn"
		args = append(args, "--send-mode", mode, "--confirmed-delivery", "--caller-uuid", e.Run.Manifest.RunID, "--delivery-request-id", id)
	}
	c, b, err := e.deliveryCommand(ctx, iid, id, args...)
	e.Run.Manifest.Cases = append(e.Run.Manifest.Cases, runner.Case{ID: id, InstanceID: iid, Text: text, Mode: mode, RequestID: id, Started: c.Started, Ended: c.Ended, Command: c.Stdout, Ready: err == nil && !typed})
	if err != nil {
		if typed {
			return errors.Join(e.workload("typed-submission-unconfirmed", iid, id, "typed send did not confirm submission; no retry", c.Stdout), err)
		}
		return err
	}
	if typed {
		// Reconcile starts before AwaitStateChecked's counter guard can stop
		// the wait, retaining the exact unexpected-start accounting outcome.
		if err = e.deliveryGuard(ctx); err != nil {
			return err
		}
		if err = e.deliveryTypedSubmission(ctx, iid, id); err != nil {
			return err
		}
	}
	if !typed {
		var v api.DeliveryResult
		if err = json.Unmarshal(b, &v); err != nil {
			return err
		}
		if v.InstanceID != iid || v.CallerUUID != e.Run.Manifest.RunID || v.RequestID != id || !slices.Contains([]string{"held", "queued", "delivered_confirmed", "sent_unconfirmed"}, v.Class) {
			return errors.New("covered send did not accept the exact confirmed pair")
		}
		if id == "DS-held" && (v.Class != "held" || v.Final || v.LaunchToken != nil || v.SessionID != "") {
			return errors.New("DS-held was handed over; stop without replacement input")
		}
	}
	return e.deliveryGuard(ctx)
}

func (e *Exercise) deliveryComplete(ctx context.Context, iid, id string, typed bool) error {
	var outcome error
	err := e.deliveryWait(ctx, iid, func(s runner.Snapshot) bool {
		if !deliveryIdle(s) {
			return false
		}
		o, er := e.owner(iid)
		if er != nil {
			outcome = er
			return true
		}
		data, er := e.Run.ReadTranscript(o)
		if errors.Is(er, fs.ErrNotExist) {
			return false // The idle row can precede the first transcript write.
		}
		if er != nil {
			outcome = er
			return true
		}
		tr, er := signals.ParseTranscript(data, o.SessionID)
		if er != nil {
			return false
		}
		c := Capture{Manifest: e.Run.Manifest, Owners: []OwnerEvidence{{Owner: o, Snapshot: s, Transcript: tr}}}
		_, er = deliveryIntake(c, id, typed)
		if er != nil {
			if evidenceStatus(er) == "fail" {
				outcome = er
				return true
			}
			return false
		}
		if er = e.deliverySpent(id, 1); er != nil {
			return false
		}
		// Pause or canonical cleanup collects the immutable Launch artifacts
		// after exit; exporting them here would collide with that final copy.
		return true
	})
	if err != nil {
		return err
	}
	return outcome
}

func (e *Exercise) deliverySpent(id string, maximum int) error {
	l, err := LoadLedger(e.Ledger)
	if err != nil {
		return err
	}
	for _, c := range l.Charges {
		if c.ID == id && c.Attempt == l.Identity.Attempt && c.Reconciled && c.Actual >= 0 && c.Actual <= maximum {
			if id != "DS4" && c.Actual != 1 {
				break
			}
			return nil
		}
	}
	return absent("slot %s has no reconciled owned start", id)
}

// A reservation cannot explain an already observed start at an input boundary.
// Stop on missing bindings, leaving late receipts to canonical finalization.
// Progress waits use deliveryGuard alone so the input just sent can be recorded.
func (e *Exercise) deliveryInputGuard(ctx context.Context) error {
	if err := e.deliveryGuard(ctx); err != nil {
		return err
	}
	l, err := LoadLedger(e.Ledger)
	if err != nil {
		return err
	}
	bound := map[string]int64{}
	for _, ch := range l.Charges {
		if ch.Attempt == l.Identity.Attempt && ch.Phase == DeliverySwitchPhase && ch.Reconciled {
			bound[ch.Launch] += int64(ch.Actual)
		}
	}
	for _, owner := range e.Run.Manifest.Owned {
		if owner.ObservedTurns > bound[owner.LaunchToken] {
			return absent("owned Launch %s has %d observed parent starts but only %d bound occurrences; no further input", owner.LaunchToken, owner.ObservedTurns, bound[owner.LaunchToken])
		}
	}
	return nil
}

// Reconcile completed passive receipts both during progress and before input.
// deliveryInputGuard additionally rejects counter-only starts at boundaries.
func (e *Exercise) deliveryGuard(ctx context.Context) error {
	r := e.Run
	snapshots := map[string]runner.Snapshot{}
	for _, owner := range append([]runner.Owned(nil), r.Manifest.Owned...) {
		if owner.LaunchToken == "" {
			continue
		}
		if owner.Exited {
			if s, err := e.finalSnapshot(owner); err == nil {
				snapshots[owner.LaunchToken] = s
			}
			continue
		}
		s, err := r.Observe(ctx, owner.InstanceID)
		if err != nil {
			return err
		}
		if err = r.BindOwned(s); err != nil {
			return err
		}
		snapshots[owner.LaunchToken] = s
	}
	facts, err := LiveHookFacts(r.Evidence.Root, r.Manifest.RunID, r.Manifest.RecordingHook.Events)
	if err != nil {
		return err
	}
	unexpected := false
	err = UpdateLedger(e.Ledger, func(l *Ledger) error {
		for _, h := range facts {
			if h.Receipt.Event != "UserPromptSubmit" || runner.Text(h.Payload, "agent_id") != "" {
				continue
			}
			var owner runner.Owned
			for _, o := range r.Manifest.Owned {
				if o.SessionID == runner.Text(h.Payload, "session_id") && o.CWD == runner.Text(h.Payload, "cwd") && !h.Receipt.Received.Before(o.Started) && (o.StoppedAt.IsZero() || !h.Receipt.Received.After(o.StoppedAt)) {
					if owner.LaunchToken != "" {
						return errors.New("ambiguous parent-start Launch")
					}
					owner = o
				}
			}
			if owner.LaunchToken == "" {
				continue
			} // Finalization retains late owner bindings.
			prompt := runner.Text(h.Payload, "prompt_id") + "@" + h.Reference
			if runner.Text(h.Payload, "prompt_id") == "" {
				return errors.New("parent start lacks prompt identity")
			}
			used := false
			for _, ch := range l.Charges {
				if ch.Reconciled && ch.Launch == owner.LaunchToken && ch.Prompt == prompt {
					used = true
				}
			}
			if used {
				continue
			}
			for _, x := range r.Manifest.Cases {
				if x.InstanceID != owner.InstanceID || h.Receipt.Received.Before(x.Started) || x.Started.Before(owner.Started) || x.ID == "DS-held" || x.Text == "" {
					continue
				}
				want, got := x.Text, runner.Text(h.Payload, "prompt")
				match := false
				if x.Mode == "typed" {
					match = signals.ParseTypedInput(got).Text == want
				} else if s, ok := snapshots[owner.LaunchToken]; ok {
					if p, ok := promptFor(s, x.Text); ok {
						body, er := PromptBody(s, p)
						if er == nil {
							match = got == Transform(body, "wait_turn") || stopPromptMatches(got, Transform(body, "wait_turn"))
						}
					}
				}
				if !match {
					continue
				}
				for _, ch := range l.Charges {
					if ch.ID == x.ID && ch.Attempt == l.Identity.Attempt && !ch.Reconciled {
						if er := Reconcile(l, x.ID, owner.LaunchToken, prompt, 1, []string{h.Reference}); er != nil {
							return er
						}
						used = true
						break
					}
				}
				if used {
					break
				}
			}
			if !used {
				l.Charges = append(l.Charges, Charge{ID: "unexpected-" + runner.Text(h.Payload, "prompt_id") + "-" + runner.Digest([]byte(h.Reference))[:12], Phase: DeliverySwitchPhase, Attempt: l.Identity.Attempt, Launch: owner.LaunchToken, Prompt: prompt, Actual: 1, Reconciled: true, Evidence: []string{h.Reference}})
				unexpected = true
			}
		}
		return nil
	})
	if unexpected {
		r.Problem("unexpected-start", "fail", errors.New("unexpected owned parent start retained and charged; no further input"))
		return errors.Join(err, errors.New("unexpected owned parent start"))
	}
	if err != nil {
		return err
	}
	return r.CheckTurnBudget()
}

func (e *Exercise) deliveryToolWindow(iid string) (string, error) {
	o, err := e.owner(iid)
	if err != nil {
		return "", err
	}
	facts, err := LiveHookFacts(e.Run.Evidence.Root, e.Run.Manifest.RunID, e.Run.Manifest.RecordingHook.Events)
	if err != nil {
		return "", err
	}
	ref, err := e.selectToolWindow(o, facts, 1, false)
	if err != nil {
		return "", err
	}
	if ref == "" {
		for _, h := range facts {
			if runner.Text(h.Payload, "session_id") == o.SessionID && runner.Text(h.Payload, "agent_id") == "" && !h.Receipt.Received.Before(o.Started) && (h.Receipt.Event == "PostToolBatch" || h.Receipt.Event == "Stop") {
				return "", e.workload("precondition-not-established", iid, "DS2", "short foreground tool finished before Held custody; no replacement input", h.Reference)
			}
		}
	}
	if ref != "" {
		e.Observations = append(e.Observations, Observation{Case: "DS2", Instance: iid, Kind: "delivery-switch-tool", Trigger: ref, Started: e.Run.Now().UTC(), Ended: e.Run.Now().UTC()})
	}
	return ref, nil
}
func (e *Exercise) deliveryLookup(ctx context.Context, iid, label string, contract DeliverySwitchContract, final bool) error {
	_, b, err := e.deliveryCommand(ctx, iid, label, "get-delivery", "--caller-uuid", e.Run.Manifest.RunID, "--delivery-request-id", "DS-held")
	if err != nil {
		return err
	}
	var lookup api.GetDeliveryResult
	if err = json.Unmarshal(b, &lookup); err != nil {
		return err
	}
	if err = deliveryHeldResult(lookup, e.Run.Manifest.RunID, iid, contract, final); err != nil {
		return err
	}
	return e.deliveryGuard(ctx)
}

// Process facts are Linux /proc metadata for the exact owner and descendants.
// No environment or unrelated command line is read. The real identity checks
// remain active under the normal Commands.Execute replay seam.
type DeliverySwitchProcess struct {
	PID    int    `json:"pid"`
	Start  string `json:"start"`
	Parent int    `json:"parent"`
	Gone   bool   `json:"gone"`
}
type DeliverySwitchExit struct {
	Owner     runner.Owned            `json:"owner"`
	Processes []DeliverySwitchProcess `json:"processes"`
	Before    time.Time               `json:"before"`
	After     time.Time               `json:"after"`
}

func deliveryDescendants(o runner.Owned) ([]DeliverySwitchProcess, error) {
	var out []DeliverySwitchProcess
	seen := map[int]bool{}
	var visit func(int, int, string) error
	visit = func(pid, parent int, expected string) error {
		if seen[pid] {
			return nil
		}
		seen[pid] = true
		stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if os.IsNotExist(err) || errors.Is(err, syscall.ESRCH) {
			return nil
		}
		if err != nil {
			return err
		}
		i := strings.LastIndexByte(string(stat), ')')
		if i < 0 {
			return errors.New("malformed owned process stat")
		}
		fields := strings.Fields(string(stat[i+1:]))
		if len(fields) < 20 {
			return errors.New("short owned process stat")
		}
		if expected != "" && fields[19] != expected {
			return errors.New("owned process identity changed")
		}
		if fields[0] == "Z" || fields[0] == "X" {
			return nil
		}
		out = append(out, DeliverySwitchProcess{PID: pid, Start: fields[19], Parent: parent})
		tasks, err := os.ReadDir(fmt.Sprintf("/proc/%d/task", pid))
		if err != nil {
			return err
		}
		for _, task := range tasks {
			children, err := os.ReadFile(fmt.Sprintf("/proc/%d/task/%s/children", pid, task.Name()))
			if os.IsNotExist(err) || errors.Is(err, syscall.ESRCH) {
				continue
			}
			if err != nil {
				return err
			}
			for _, raw := range strings.Fields(string(children)) {
				child, err := strconv.Atoi(raw)
				if err != nil {
					return err
				}
				if err = visit(child, pid, ""); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if o.PID <= 0 || o.ProcessStart == "" {
		return nil, errors.New("pause lacks an exact owned process")
	}
	err := visit(o.PID, 0, o.ProcessStart)
	if err == nil && len(out) == 0 {
		err = errors.New("pause owner is already gone")
	}
	return out, err
}

func (e *Exercise) deliveryPause(ctx context.Context, iid, label string, typed bool) error {
	if err := e.deliveryInputGuard(ctx); err != nil {
		return err
	}
	o, err := e.owner(iid)
	if err != nil {
		return err
	}
	processes, err := deliveryDescendants(o)
	if err != nil {
		return err
	}
	proof := DeliverySwitchExit{Owner: o, Processes: processes, Before: e.Run.Now().UTC()}
	beforeData, err := json.Marshal(proof)
	if err != nil {
		return err
	}
	e.Observations = append(e.Observations, Observation{Case: label, Instance: iid, Kind: "delivery-switch-exit-before", Started: proof.Before, Ended: proof.Before, Data: string(beforeData)})
	if typed {
		if err = e.deliveryWait(ctx, iid, deliveryIdle); err != nil {
			return err
		}
		if err = e.reserve("DS4"); err != nil {
			return err
		}
		if err = e.deliveryTypedReady(ctx, iid, "DS4"); err != nil {
			return err
		}
		e.Run.Manifest.Cases = append(e.Run.Manifest.Cases, runner.Case{ID: "DS4", InstanceID: iid, Text: "/exit", Mode: "typed", Started: e.Run.Now().UTC()})
	}
	if err = e.stop(ctx, iid, label, true); err != nil {
		attempted := slices.ContainsFunc(e.Observations, func(ob Observation) bool {
			return ob.Case == label && ob.Kind == "delivery-switch-public"
		})
		if typed && attempted {
			return errors.Join(e.deliverySubmissionPane(ctx, iid, label, "/exit"), e.workload("typed-submission-unconfirmed", iid, label, "typed pause did not prove exit; no retry"), err)
		}
		return err
	} // Any refusal is terminal.
	for i := range proof.Processes {
		p := &proof.Processes[i]
		p.Gone, err = runner.ProcessGone(p.PID, p.Start)
		if err != nil || !p.Gone {
			return errors.Join(err, errors.New("pause left an owned process/descendant running or uncertain"))
		}
	}
	proof.After = e.Run.Now().UTC()
	data, err := json.Marshal(proof)
	if err != nil {
		return err
	}
	e.Observations = append(e.Observations, Observation{Case: label, Instance: iid, Kind: "delivery-switch-exit", Started: proof.Before, Ended: proof.After, Data: string(data)})
	if typed {
		for i := range e.Run.Manifest.Cases {
			if e.Run.Manifest.Cases[i].ID == "DS4" {
				e.Run.Manifest.Cases[i].Ended = proof.After
				e.Run.Manifest.Cases[i].Ready = true
				for _, ob := range e.Observations {
					if ob.Case == label && ob.Kind == "delivery-switch-public" {
						e.Run.Manifest.Cases[i].Command = ob.Command
					}
				}
			}
		}
	}
	if err = e.Run.Sleep(ctx, 3*time.Second); err != nil {
		return err
	} // Drain the exited owner's passive receipts.
	if err = e.deliveryInputGuard(ctx); err != nil {
		return err
	}
	if typed {
		err = UpdateLedger(e.Ledger, func(l *Ledger) error {
			for _, ch := range l.Charges {
				if ch.ID == "DS4" && ch.Attempt == l.Identity.Attempt {
					if ch.Reconciled {
						return nil
					}
					return Reconcile(l, "DS4", o.LaunchToken, "no-start/"+l.Identity.Attempt+"/DS4", 0, []string{"raw/qualification-observations.json"})
				}
			}
			return errors.New("typed pause lacks reservation")
		})
	}
	return err
}
func (e *Exercise) deliveryResume(ctx context.Context, iid, label string, extra ...string) error {
	if err := e.deliveryInputGuard(ctx); err != nil {
		return err
	}
	old, err := e.owner(iid)
	if err != nil {
		return err
	}
	if err = e.resume(ctx, iid, label, false, extra...); err != nil {
		return err
	}
	// Use the recorded command's exact start for the new Launch interval.
	// resume adds its provisional owner immediately before Commands.Run.
	for _, ob := range e.Observations {
		if ob.Case == label && ob.Kind == "delivery-switch-public" {
			r := e.Run
			r.Manifest.Owned[len(r.Manifest.Owned)-1].Started = ob.Started
		}
	}
	if err = e.deliveryWait(ctx, iid, deliveryIdle); err != nil {
		return err
	}
	now, err := e.owner(iid)
	if err != nil {
		return err
	}
	if old.LaunchToken == now.LaunchToken || old.SessionID != now.SessionID || old.CWD != now.CWD || old.Transcript != now.Transcript {
		return errors.New("resume did not preserve the conversation with a new owned Launch")
	}
	return e.deliveryInputGuard(ctx)
}

func (e *Exercise) deliveryTemplate(ctx context.Context) (string, error) {
	r := e.Run
	name := "live-" + r.Manifest.RunID + "-delivery-switch"
	relative := ".config/agent-director/templates/" + name + ".toml"
	path, err := runner.Confined(r.Home, relative)
	if err != nil {
		return "", err
	}
	if _, err = os.Lstat(path); !os.IsNotExist(err) {
		return "", errors.New("run Template path already exists or cannot be checked")
	}
	_, _, err = e.deliveryCommand(ctx, "", "DS-template", "make-template", "--name", name, "--agent", "claude", "--delivery", "busy_send", "--confirmed-delivery")
	if err != nil {
		return "", err
	}
	content, err := runner.Read(r.Home, relative)
	if err != nil {
		return "", err
	}
	if err = r.Evidence.Put("raw/delivery-switch-template.toml", content); err != nil {
		return "", err
	}
	prior := r.Finalize
	r.Finalize = func(ctx context.Context) error {
		err := prior(ctx)
		for _, o := range r.Manifest.Owned {
			if !o.Exited {
				return errors.Join(err, errors.New("Template retained because owned exit is uncertain"))
			}
		}
		current, readErr := runner.Read(r.Home, relative)
		if readErr != nil || string(current) != string(content) {
			return errors.Join(err, readErr, errors.New("Template changed; retained for inspection"))
		}
		return errors.Join(err, os.Remove(path))
	}
	return name, nil
}

type DeliverySwitchMemory struct {
	Path   string          `json:"path"`
	Nonce  string          `json:"nonce"`
	Rule   string          `json:"rule"`
	Before json.RawMessage `json:"before_permissions"`
	After  json.RawMessage `json:"after_permissions"`
}

// Read argv only from this exact, run-owned Claude process. Callers retain
// permission projections only, never the rest of its settings or environment.
func deliveryPermissionArgs(o runner.Owned) ([]string, error) {
	gone, err := runner.ProcessGone(o.PID, o.ProcessStart)
	if err != nil || gone {
		return nil, errors.Join(err, errors.New("permission observation has no live owned process"))
	}
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", o.PID))
	if err != nil {
		return nil, err
	}
	args := strings.Split(strings.TrimRight(string(data), "\x00"), "\x00")
	if gone, err = runner.ProcessGone(o.PID, o.ProcessStart); err != nil || gone {
		return nil, errors.Join(err, errors.New("permission owner exited during observation"))
	}
	return args, nil
}

func (e *Exercise) deliveryMemory(ctx context.Context, iid string, contract DeliverySwitchContract) error {
	r := e.Run
	relative := "work-memory-" + r.Manifest.RunID + "/memory.txt"
	nonce := uuid.NewString()
	if err := r.Evidence.Put(relative, []byte("memory nonce: "+nonce+"\n")); err != nil {
		return err
	}
	path, err := runner.Confined(r.Evidence.Root, relative)
	if err != nil {
		return err
	}
	local, err := e.deliveryLocal(ctx, iid, "DS-memory-local-before", "")
	if err != nil {
		return err
	}
	proof := DeliverySwitchMemory{Path: path, Nonce: nonce, Rule: "Read(/" + path + ")", Before: local.Inline}
	baselineLocal := local
	if err = e.deliveryMemoryObservation(iid, "DS5", proof); err != nil {
		return err
	}
	// DS5 still proves the covered send after switching back. Its sole Read
	// now supplies the negative control, without another user-prompt start.
	if err = e.deliveryRefuseMemory(ctx, iid, proof); err != nil {
		return err
	}
	if err = e.deliveryPause(ctx, iid, "DS-pause-memory", false); err != nil {
		return err
	}
	if err = e.deliveryResume(ctx, iid, "DS-resume-memory", "--allow", proof.Rule); err != nil {
		return err
	}
	local, err = e.deliveryLocal(ctx, iid, "DS-memory-local-after", proof.Rule)
	if err != nil {
		return err
	}
	proof.After = local.Inline
	if err = e.deliveryMemoryObservation(iid, "DS6", proof); err != nil {
		return err
	}
	if err = deliveryLocalUnchanged(baselineLocal, local); err != nil {
		return err
	}
	if err = deliveryPermissionDelta(proof); err != nil {
		return err
	}
	if err = e.deliveryCoverage(ctx, iid, "DS-memory-covered", contract, true); err != nil {
		return err
	}
	if err = deliveryMemoryArgs(e.Observations); err != nil {
		return err
	}
	if _, _, err = e.deliveryCommand(ctx, iid, "DS-memory-pane-before", "read-pane", "--instance-id", iid, "--n-lines", "80"); err != nil {
		return err
	}
	text := "DS6 " + r.Manifest.RunID + ": use the Read tool exactly once to read " + path + ". Reply with the memory nonce from the tool result. Do not use Bash or any other tool."
	if err = e.deliveryInput(ctx, iid, "DS6", text, false); err != nil {
		return err
	}
	if err = e.deliveryComplete(ctx, iid, "DS6", false); err != nil {
		return err
	}
	if _, _, err = e.deliveryCommand(ctx, iid, "DS-memory-pane-after", "read-pane", "--instance-id", iid, "--n-lines", "80"); err != nil {
		return err
	}
	_, b, err := e.deliveryCommand(ctx, iid, "DS-memory-finished", "get", "--instance-id", iid)
	if err != nil {
		return err
	}
	row, err := deliveryPublicRow(b, "get", iid)
	if err != nil {
		return err
	}
	if runner.Text(row, "state") != "waiting" {
		return errors.New("memory-read bot did not finish waiting")
	}
	return e.deliveryInputGuard(ctx)
}

func (e *Exercise) deliveryMemoryObservation(iid, id string, proof DeliverySwitchMemory) error {
	data, err := json.Marshal(proof)
	if err == nil {
		e.Observations = append(e.Observations, Observation{Case: id, Instance: iid, Kind: "delivery-switch-memory", Started: e.Run.Now().UTC(), Ended: e.Run.Now().UTC(), Data: string(data)})
	}
	return err
}
