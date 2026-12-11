package qualification

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/gabemahoney/agent-director/internal/probe"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/test/claude-live/runner"
)

const StaticWakePhase = "static-wake"
const StaticWakeTurns = 2

type StaticWakeReceipt struct {
	Case, Instance, Session                  string
	PID                                      int
	ProcessStart                             string
	Started, SendStarted, SendEnded, Written time.Time
	DeliveryClass, Error                     string
}

type StaticWakeDelay struct {
	HookExitObserved, Target, SendStarted time.Time
}

func staticWakeText(id string) string {
	return "STATIC-WAKE-" + id + ": Acknowledge in at most five words. Use no tools."
}
func staticWakeRef(id string) string { return "raw/static-wake/" + id + ".json" }

// Called by the existing run-owned behavior hook, never by the passive recorder
// and never as a wrapper around AD. It emits NO watchPaths or context.
func staticWakeSessionStart(root, run, iid string, payload runner.Row) error {
	id := "SW2"
	if strings.HasSuffix(iid, "-SW1") {
		id = "SW1"
	}
	receipt := StaticWakeReceipt{Case: id, Instance: iid, Session: runner.Text(payload, "session_id"), PID: os.Getpid(), Started: time.Now().UTC()}
	start, alive, known := probe.NewProcChecker().StartTime(receipt.PID)
	if !alive || !known || start == "" || receipt.Session == "" || runner.Text(payload, "agent_id") != "" {
		return errors.New("static-wake hook identity unavailable")
	}
	receipt.ProcessStart = start
	var callErr error
	if id == "SW1" {
		client, err := api.New(api.Options{Logger: log.New(io.Discard, "", 0)})
		if err != nil {
			return err
		}
		mode, confirmed := "wait_turn", true
		receipt.SendStarted = time.Now().UTC()
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		res, err := client.SendKeysContext(ctx, api.SendKeysParams{InstanceID: iid, Text: staticWakeText(id), SendMode: &mode, ConfirmedDelivery: &confirmed, CallerUUID: &run, DeliveryRequestID: id, AllowPending: true})
		receipt.SendEnded = time.Now().UTC()
		callErr = errors.Join(err, client.Close())
		if res.Delivery != nil {
			receipt.DeliveryClass = res.Delivery.Class
		}
	}
	if callErr != nil {
		receipt.Error = callErr.Error()
	}
	path, err := runner.Confined(root, staticWakeRef(id))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	receipt.Written = time.Now().UTC()
	data, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path+".tmp", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(append(data, '\n'))
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return err
	}
	if err := os.Rename(path+".tmp", path); err != nil {
		return err
	}
	return callErr
}

func (e *Exercise) awaitStaticHook(ctx context.Context, id string) (StaticWakeReceipt, time.Time, error) {
	var receipt StaticWakeReceipt
	var exited time.Time
	err := e.Run.AwaitEvidenceEvery(ctx, 20*time.Second, 5*time.Millisecond, func(context.Context) (bool, error) {
		data, err := runner.Read(e.Run.Evidence.Root, staticWakeRef(id))
		if os.IsNotExist(err) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if err := json.Unmarshal(data, &receipt); err != nil {
			return false, err
		}
		if receipt.Case != id || !strings.HasPrefix(receipt.Instance, "live-"+e.Run.Manifest.RunID+"-") || receipt.PID <= 0 || receipt.ProcessStart == "" {
			return false, errors.New("foreign static-wake receipt")
		}
		if receipt.Error != "" {
			return false, errors.New(receipt.Error)
		}
		gone, err := runner.ProcessGone(receipt.PID, receipt.ProcessStart)
		if gone {
			exited = e.Run.Now().UTC()
		}
		return gone, err
	})
	return receipt, exited, err
}

// StaticWake is an isolated two-start run. A missed timing window is retained
// as a failure; it never authorizes a second touch, send, turn or replacement.
func StaticWake(ctx context.Context, e *Exercise) error {
	r := e.Run
	if r.Settings == nil {
		return errors.New("static-wake lacks owned settings")
	}
	hook := map[string]any{"type": "command", "command": filepath.Join(r.Kit, "bin/claude-live"), "args": []string{"qualification-user-hook", "--evidence", r.Evidence.Root, "--run-id", r.Manifest.RunID}, "timeout": 10}
	if err := r.Settings.AddOwnedHook("SessionStart", hook); err != nil {
		return err
	}
	for _, id := range []string{"SW1", "SW2"} {
		if err := e.reserve(id); err != nil {
			return err
		}
		iid, err := e.spawn(ctx, id, "")
		if err != nil {
			return err
		}
		receipt, exited, err := e.awaitStaticHook(ctx, id)
		if err != nil {
			return err
		}
		if receipt.Instance != iid {
			return errors.New("static-wake receipt instance differs")
		}
		if id == "SW1" {
			if err := validateStaticWakeReceipt(receipt); err != nil {
				return err
			}
			for i := range r.Manifest.Cases {
				if r.Manifest.Cases[i].ID == id {
					r.Manifest.Cases[i] = runner.Case{ID: id, Text: staticWakeText(id), Mode: "wait_turn", InstanceID: iid, RequestID: id, Command: staticWakeRef(id), Started: receipt.SendStarted, Ended: receipt.SendEnded, Ready: true}
				}
			}
			e.Observations = append(e.Observations, Observation{Case: id, Instance: iid, Kind: "send", Text: staticWakeText(id), Mode: "wait_turn", Started: receipt.SendStarted, Ended: receipt.SendEnded, Command: staticWakeRef(id)})
		} else {
			target := exited.Add(100 * time.Millisecond)
			if exited.Sub(receipt.Written) > 25*time.Millisecond {
				return errors.New("static-wake missed the 100ms post-SessionStart window; no send or retry")
			}
			if err := r.Sleep(ctx, max(0, target.Sub(r.Now()))); err != nil {
				return err
			}
			if err := e.send(ctx, iid, id, staticWakeText(id), "wait_turn", true, false); err != nil {
				return err
			}
			command := r.Manifest.Cases[len(r.Manifest.Cases)-1]
			if err := r.Evidence.JSON("raw/static-wake/SW2-delay.json", StaticWakeDelay{exited, target, command.Started}); err != nil {
				return err
			}
			if delay := command.Started.Sub(exited); delay < 100*time.Millisecond || delay > 200*time.Millisecond {
				return fmt.Errorf("static-wake 100ms timing missed: actual %v; no retry", delay)
			}
		}
		if err := e.capability(ctx, iid); err != nil {
			return err
		}
		if err := e.waitSighting(ctx, iid, staticWakeText(id)); err != nil {
			return err
		}
		if _, err := e.wait(ctx, iid, idle); err != nil {
			return err
		}
		if _, err := e.observe(ctx, iid, id+"-delivered"); err != nil {
			return err
		}
		if err := e.stop(ctx, iid, id+"-stop", false); err != nil {
			return err
		}
	}
	return nil
}

func validateStaticWakeReceipt(r StaticWakeReceipt) error {
	if r.Case != "SW1" || r.Instance == "" || r.Session == "" || r.PID <= 0 || r.ProcessStart == "" || r.Error != "" || r.DeliveryClass != "held" || r.Started.IsZero() || r.SendStarted.Before(r.Started) || r.SendEnded.Before(r.SendStarted) || r.Written.Before(r.SendEnded) || r.Written.IsZero() {
		return errors.New("static-wake send did not complete inside the owned SessionStart")
	}
	return nil
}

// CheckStaticWake reuses the exact owned covered-input parser. File events,
// retained unforced custody and actual model intake must all agree. SW1 binds
// admission to its receipt; SW2 binds timing to its indexed ordinary send.
// A response cannot rescue a missing whole-input observation.
// Future static-watch judgments MUST reuse this checker.
func CheckStaticWake(c Capture) []runner.Result {
	var out []runner.Result
	for _, id := range []string{"SW1", "SW2"} {
		name := map[string]string{"SW1": "static-session-start", "SW2": "static-send-100ms"}[id]
		var rec StaticWakeReceipt
		err := c.json(staticWakeRef(id), &rec)
		x, ok := c.caseByID(id)
		if !ok {
			err = errors.Join(err, absent("static-wake case %s missing", id))
		}
		if rec.Instance != x.InstanceID || rec.Case != id || x.Text != staticWakeText(id) || rec.Session == "" {
			err = errors.Join(err, corrupt("static-wake receipt binding differs"))
		}
		owner, owned := c.ownerDuring(x.InstanceID, x.Started, x.Ended)
		if !owned || owner.Owner.SessionID != rec.Session || rec.PID <= 0 || rec.ProcessStart == "" || rec.Error != "" || rec.Started.IsZero() || rec.Started.Before(owner.Owner.Started) || rec.Written.Before(rec.Started) {
			err = errors.Join(err, corrupt("static-wake receipt owner/session differs"))
		}
		if id == "SW1" {
			err = errors.Join(err, validateStaticWakeReceipt(rec))
			if x.Command != staticWakeRef(id) || !x.Started.Equal(rec.SendStarted) || !x.Ended.Equal(rec.SendEnded) {
				err = errors.Join(err, corrupt("static-wake case differs from hook send interval"))
			}
		}
		if id == "SW2" {
			cmd, found := c.Commands[x.Command]
			args := []string{"send-keys", "--instance-id", x.InstanceID, "--text", x.Text, "--send-mode", "wait_turn", "--confirmed-delivery=true", "--caller-uuid", c.Manifest.RunID, "--delivery-request-id", id}
			var sent api.SendKeysResult
			err = errors.Join(err, c.commandJSON(x.Command, &sent))
			if !found || cmd.Stdout != x.Command || cmd.Name != id || len(cmd.Argv) < 2 || !slices.Equal(cmd.Argv[1:], args) || cmd.ExitCode != 0 || cmd.Timeout || cmd.SpawnError != "" || cmd.Started.IsZero() || cmd.Ended.Before(cmd.Started) || !cmd.Started.Equal(x.Started) || !cmd.Ended.Equal(x.Ended) || sent.Delivery == nil || sent.Force != nil || sent.Delivery.Forced || sent.Delivery.InstanceID != x.InstanceID || sent.Delivery.CallerUUID != c.Manifest.RunID || sent.Delivery.RequestID != id || sent.Class == "not_started" {
				err = errors.Join(err, corrupt("static-wake lacks the bound successful ordinary send"))
			}
			var delay StaticWakeDelay
			if er := c.json("raw/static-wake/SW2-delay.json", &delay); er != nil {
				err = errors.Join(err, er)
			}
			if !delay.SendStarted.Equal(cmd.Started) || delay.HookExitObserved.IsZero() || delay.HookExitObserved.Before(rec.Written) || !delay.HookExitObserved.Before(delay.Target) || delay.HookExitObserved.Sub(rec.Written) > 25*time.Millisecond || !delay.Target.Equal(delay.HookExitObserved.Add(100*time.Millisecond)) || cmd.Started.Sub(delay.HookExitObserved) < 100*time.Millisecond || cmd.Started.Sub(delay.HookExitObserved) > 200*time.Millisecond {
				err = errors.Join(err, corrupt("static-wake post-SessionStart timing differs"))
			}
		}
		wake := ""
		for _, launch := range owner.Snapshot.Tables["launches"] {
			if runner.Text(launch, "launch_token") == owner.Owner.LaunchToken {
				wake = runner.Text(launch, "wake_path")
			}
		}
		if wake == "" {
			err = errors.Join(err, absent("static-wake recorded endpoint missing"))
		}
		in, intakeErr := deliveryIntake(c, id, false)
		err = errors.Join(err, intakeErr)
		prompt, hasPrompt := promptFor(owner.Snapshot, x.Text)
		ordinary := false
		if hasPrompt {
			for _, h := range owner.Snapshot.Tables["handovers"] {
				if runner.Text(h, "handover_id") == runner.Text(prompt, "handover_id") {
					ordinary = runner.Text(h, "instance_id") == x.InstanceID && runner.Text(h, "session_id") == rec.Session && runner.Text(h, "launch_token") == owner.Owner.LaunchToken && runner.Text(h, "boundary") == "turn_end" && runner.Text(h, "force_id") == "" && runner.Number(h, "forced") == 0
				}
			}
			for _, force := range owner.Snapshot.Tables["forces"] {
				if runner.Text(force, "handover_id") == runner.Text(prompt, "handover_id") {
					ordinary = false
				}
			}
		}
		if !ordinary {
			err = errors.Join(err, corrupt("static-wake selected prompt lacks an ordinary unforced handover"))
		}
		fileChanged := false
		for _, h := range c.Hooks {
			if runner.Text(h.Payload, "session_id") != rec.Session || runner.Text(h.Payload, "agent_id") != "" || h.Receipt.Received.Before(x.Started) || h.Receipt.Received.After(in.Time) {
				continue
			}
			if h.Receipt.Event == "FileChanged" {
				if wake != "" && runner.Text(h.Payload, "file_path") == wake {
					fileChanged = true
				} else {
					err = errors.Join(err, corrupt("another watched file rescued static-wake"))
				}
			}
			if h.Receipt.Event == "Stop" || h.Receipt.Event == "PostToolBatch" || h.Receipt.Event == "Notification" {
				err = errors.Join(err, corrupt("another eligible event rescued static-wake"))
			}
		}
		if !fileChanged {
			err = errors.Join(err, absent("static-wake has no owned FileChanged before intake"))
		}
		if err != nil {
			out = append(out, errorResult(name, err))
		} else {
			out = append(out, result(name, "pass", "one owned Message reached exact model input through FileChanged, with no rescue event", "whole owned input", in, staticWakeRef(id), x.Command))
		}
	}
	return out
}
