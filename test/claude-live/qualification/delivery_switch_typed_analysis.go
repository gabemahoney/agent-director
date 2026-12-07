package qualification

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"

	"github.com/gabemahoney/agent-director/test/claude-live/runner"
)

// The adapter binds copied OS command output to sealed bytes. Pure judgments
// below also verify the command identities, owned Launch and temporal order.
func deliveryTypedEvidence(c *Capture) []runner.Result {
	var out []runner.Result
	for _, ob := range c.Observations {
		if ob.Kind != "delivery-switch-raw-mode" {
			continue
		}
		var p DeliverySwitchRawMode
		err := json.Unmarshal([]byte(ob.Data), &p)
		if err == nil {
			for _, pair := range []struct {
				cmd    runner.Command
				output string
			}{{p.Get, p.GetOutput}, {p.Lookup, p.LookupOutput}, {p.Terminal, p.TerminalOutput}} {
				if pair.cmd.Stdout == "" {
					continue
				} // An unsuccessful probe may stop at lookup.
				b, er := c.read(pair.cmd.Stdout)
				if er == nil && !bytes.Equal(b, []byte(pair.output)) {
					er = corrupt("raw-mode output differs from indexed command")
				}
				err = deliveryErrors(err, er)
			}
			if p.StoreRef != "" {
				var saved runner.Snapshot
				er := c.json(p.StoreRef, &saved)
				if er == nil && !reflect.DeepEqual(saved, p.Store) {
					er = corrupt("raw-mode store differs from indexed snapshot")
				}
				err = deliveryErrors(err, er)
			}
			// A failed owner lookup has no input command to reach deliveryRawCheck.
			// Retain its diagnostic, including older run-d captures with no Get.
			if !p.Raw && p.Error != "" {
				err = deliveryErrors(err, absent("typed-readiness-unavailable: %s: %s", ob.Case, p.Error))
			}
		}
		if err != nil {
			out = append(out, errorResult("typed-raw-evidence/"+ob.Case, err))
		}
	}
	// Older captures recorded cleanup-pane only in commands.jsonl. Decode those
	// indexed bytes too, so a run-c-shaped capture gets the same negative reason.
	for _, cmd := range c.Commands {
		if len(cmd.Argv) < 2 || cmd.Argv[1] != "read-pane" {
			continue
		}
		found := slices.ContainsFunc(c.Observations, func(ob Observation) bool { return ob.Kind == "delivery-switch-public" && ob.Command == cmd.Stdout })
		if found {
			continue
		}
		b, err := c.read(cmd.Stdout)
		if err != nil {
			out = append(out, errorResult("typed-pane-evidence/"+cmd.Name, err))
			continue
		}
		c.Observations = append(c.Observations, Observation{Case: cmd.Name, Instance: deliveryArg(cmd.Argv, "--instance-id"), Kind: "delivery-switch-public", Command: cmd.Stdout, Started: cmd.Started, Ended: cmd.Ended, Data: string(b)})
	}
	return out
}

func deliveryRawCheck(c Capture, id string, input runner.Command) runner.Result {
	var selected *DeliverySwitchRawMode
	var selectedOb Observation
	var err error
	for _, ob := range c.Observations {
		if ob.Case != id || ob.Kind != "delivery-switch-raw-mode" {
			continue
		}
		var p DeliverySwitchRawMode
		if json.Unmarshal([]byte(ob.Data), &p) != nil {
			err = corrupt("invalid raw-mode evidence")
			continue
		}
		if !p.Raw {
			continue
		}
		if selected != nil {
			err = corrupt("multiple successful raw-mode observations for one input")
		}
		selected, selectedOb = &p, ob
	}
	if selected == nil {
		return deliveryJudgment(id+"/raw-mode", deliveryErrors(err, absent("typed-readiness-unconfirmed: %s lacks a raw-mode observation", id)), nil)
	}
	p, ob := *selected, selectedOb
	// The input guard can stop after a successful raw probe but before send.
	// An absent or malformed input is evidence to judge, never an argv to index.
	if reflect.DeepEqual(input, runner.Command{}) {
		return deliveryJudgment(id+"/raw-mode", deliveryErrors(err, absent("typed-readiness-unconfirmed: %s lacks an input command", id)), p)
	}
	iid := deliveryArg(input.Argv, "--instance-id")
	if len(input.Argv) < 2 || input.Argv[0] == "" || (input.Argv[1] != "send-keys" && input.Argv[1] != "pause") || iid == "" {
		return deliveryJudgment(id+"/raw-mode", deliveryErrors(err, corrupt("raw-mode input command has invalid argv")), p)
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal([]byte(ob.Data), &fields)
	for _, name := range []string{"canonical", "echo", "cr_to_nl", "raw"} {
		if string(fields[name]) != "true" && string(fields[name]) != "false" {
			err = corrupt("raw-mode evidence omits terminal flag %s", name)
		}
	}
	o, ok := c.ownerDuring(iid, input.Started, input.Ended)
	if !ok {
		err = deliveryErrors(err, absent("raw-mode input lacks its owned Launch"))
	} else if p.Owner.InstanceID != iid || p.Owner.LaunchToken != o.Owner.LaunchToken || p.Owner.SessionID != o.Owner.SessionID || p.Owner.PID != o.Owner.PID || p.Owner.ProcessStart != o.Owner.ProcessStart || p.Owner.Socket != o.Owner.Socket || p.Owner.CWD != o.Owner.CWD || p.Owner.Exited || ob.Instance != iid || p.Owner.Started != o.Owner.Started {
		err = corrupt("raw-mode evidence belongs to another Launch")
	}
	target, addressErr := deliveryPaneTarget([]byte(p.GetOutput), p.Store, p.Owner)
	if addressErr != nil {
		err = deliveryErrors(err, corrupt("raw-mode address is not the owned public/store identity: %v", addressErr))
	}
	if p.StoreRef == "" || p.Store.Observed.IsZero() || p.Store.ReadCompleted.Before(p.Store.Observed) || p.Lookup.Started.Before(p.Get.Ended) || p.Error != "" || p.Canonical || p.Echo || p.CRToNL || p.At.IsZero() || !p.At.Equal(ob.Ended) || !p.Get.Started.Equal(ob.Started) || p.At.Before(p.Terminal.Ended) || p.Terminal.Started.Before(p.Lookup.Ended) || p.Get.Started.Before(p.Owner.Started) || input.Started.Before(p.At) {
		err = corrupt("raw-mode fact is false or outside its pre-input interval")
	}
	for _, pair := range []struct {
		cmd  runner.Command
		argv []string
	}{
		{p.Get, []string{input.Argv[0], "get", "--instance-id", iid}},
		{p.Lookup, []string{"tmux", "-S", p.Owner.Socket, "display-message", "-p", "-t", target, deliveryPaneIdentity}},
		{p.Terminal, []string{"tmux", "-S", p.Owner.Socket, "display-message", "-p", "-t", target, deliveryPaneTerminal}},
	} {
		original, ok := c.Commands[pair.cmd.Stdout]
		if !ok || !reflect.DeepEqual(original, pair.cmd) || !slices.Equal(pair.cmd.Argv, pair.argv) || pair.cmd.ExitCode != 0 || pair.cmd.Timeout || pair.cmd.SpawnError != "" || pair.cmd.Started.IsZero() || pair.cmd.Ended.Before(pair.cmd.Started) {
			err = corrupt("raw-mode evidence lacks its exact successful kit-socket command")
		}
	}
	var spawn runner.Row
	if len(p.Store.Tables["spawns"]) == 1 {
		spawn = p.Store.Tables["spawns"][0]
	}
	pane, paneErr := deliveryOwnedPane(p.LookupOutput, p.Owner, spawn)
	tty, ttyErr := deliveryOwnedTTY(p.TerminalOutput, p.Owner, spawn, p.Pane)
	if paneErr != nil || ttyErr != nil || pane != p.Pane || tty != p.TTY || ob.Command != p.Terminal.Stdout {
		err = corrupt("raw-mode pane/tty differs from its command output")
	}
	return deliveryJudgment(id+"/raw-mode", err, p, p.Get.Stdout, p.StoreRef, p.Lookup.Stdout, p.Terminal.Stdout, "raw/qualification-observations.json")
}

func deliveryTypedPaneCheck(c Capture, x runner.Case) error {
	o, ok := c.ownerDuring(x.InstanceID, x.Started, x.Ended)
	if !ok {
		return absent("typed-submission-unconfirmed: input has no owned Launch")
	}
	seen := false
	var paneErr error
	for _, ob := range c.Observations {
		if ob.Kind != "delivery-switch-public" || ob.Started.Before(x.Ended) {
			continue
		}
		cmd, ok := c.Commands[ob.Command]
		if !ok || len(cmd.Argv) < 2 || cmd.Argv[1] != "read-pane" || deliveryArg(cmd.Argv, "--instance-id") != x.InstanceID || (!o.Owner.StoppedAt.IsZero() && cmd.Started.After(o.Owner.StoppedAt)) {
			continue
		}
		// Cleanup uses the same name for several owners. Bind this observation
		// by its unique stdout reference, never commandNamed's map iteration.
		if cmd.ExitCode != 0 || cmd.Timeout || cmd.SpawnError != "" || cmd.Started.IsZero() || cmd.Ended.Before(cmd.Started) || !ob.Started.Equal(cmd.Started) || !ob.Ended.Equal(cmd.Ended) {
			paneErr = deliveryErrors(paneErr, absent("typed-submission-unconfirmed: post-input pane unavailable"))
			continue
		}
		var pane struct {
			Pane *string `json:"pane"`
		}
		if json.Unmarshal([]byte(ob.Data), &pane) != nil || pane.Pane == nil {
			paneErr = deliveryErrors(paneErr, absent("typed-submission-unconfirmed: invalid post-input pane"))
			continue
		}
		seen = true
		if deliveryPendingInput(*pane.Pane, x.Text) {
			paneErr = deliveryErrors(paneErr, absent("typed-input-pending: %s remains in the input box; no retry or extra Enter", x.ID))
		}
	}
	if !seen {
		return deliveryErrors(paneErr, absent("typed-submission-unconfirmed: %s has no post-input pane observation", x.ID))
	}
	return paneErr
}

func deliveryTypedSubmissionCheck(c Capture, id string) runner.Result {
	x, ok := c.caseByID(id)
	if !ok {
		return errorResult(id+"/submission", absent("typed input %s was not attempted", id))
	}
	err := deliveryTypedPaneCheck(c, x)
	ob, ok := c.observation(id, "delivery-switch-submission")
	if !ok || deliveryObservationCount(c, id, "delivery-switch-submission") != 1 {
		err = deliveryErrors(err, absent("typed-submission-unconfirmed: %s lacks a bounded submission observation", id))
	} else {
		refs, proofErr := deliverySubmission(c, x, ob.Ended)
		var saved []string
		if json.Unmarshal([]byte(ob.Data), &saved) != nil || len(saved) == 0 || ob.Instance != x.InstanceID || !ob.Started.Equal(ob.Ended) || ob.Ended.Before(x.Ended) {
			proofErr = deliveryErrors(proofErr, corrupt("typed submission observation differs from its exact evidence"))
		}
		for _, ref := range saved {
			if !slices.Contains(refs, ref) {
				proofErr = deliveryErrors(proofErr, corrupt("typed submission reference is not exact owned evidence"))
			}
		}
		// A later input cannot rely on proof obtained after that input began.
		for _, cmd := range c.Commands {
			if cmd.Started.Before(x.Ended) || !cmd.Started.Before(ob.Ended) || cmd.Stdout == x.Command || len(cmd.Argv) < 2 {
				continue
			}
			if slices.Contains([]string{"send-keys", "pause", "resume", "spawn"}, cmd.Argv[1]) {
				proofErr = deliveryErrors(proofErr, corrupt("input continued before typed submission was observed"))
			}
		}
		err = deliveryErrors(err, proofErr)
	}
	return deliveryJudgment(id+"/submission", err, ob, "raw/qualification-observations.json")
}

// A successful local /exit has no required model turn. Its submission proof is
// the existing exact process-exit check; DS4 still requires pre-input raw mode.
func deliveryTypedPauseRawCheck(c Capture) runner.Result {
	cmd, _, err := deliverySwitchCommand(c, "DS4", "pause")
	if err != nil {
		return errorResult("DS4/raw-mode", err)
	}
	return deliveryRawCheck(c, "DS4", cmd)
}
