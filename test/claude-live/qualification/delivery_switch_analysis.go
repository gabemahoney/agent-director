package qualification

import (
	"bytes"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/test/claude-live/runner"
	"github.com/gabemahoney/agent-director/test/claude-live/signals"
)

// Only this adapter reads files. The public judgments below accept an in-memory
// Capture and never consult HOME, a live database, the filesystem or commands.
func analyzeDeliverySwitch(c Capture) []runner.Result {
	out := deliveryTypedEvidence(&c)
	out = append(out, deliveryRefusalEvidence(&c)...)
	doc, docErr := c.read("raw/docs/caller-contract.md")
	var saved DeliverySwitchContract
	savedErr := c.json("raw/delivery-switch-contract.json", &saved)
	err := deliveryErrors(docErr, savedErr)
	var contract DeliverySwitchContract
	if docErr == nil && savedErr == nil {
		contract, err = ParseDeliverySwitchContract(saved.Profile, doc)
	}
	if err != nil {
		out = append(out, errorResult("delivery-switch-contract", err))
	} else {
		var installed runner.CandidateEvidence
		if er := c.json("raw/candidate-installed.json", &installed); er != nil {
			out = append(out, errorResult("delivery-switch-contract", er))
		} else if installed.Kit.Files["docs/caller-contract.md"].SHA256 != runner.Digest(doc) || !reflect.DeepEqual(contract, saved) {
			out = append(out, errorResult("delivery-switch-contract", corrupt("profile or document differs from the packaged candidate")))
		} else {
			out = append(out, result("delivery-switch-contract", "pass", "named interpretation and section digests derived from packaged contract", contract, saved, "raw/docs/caller-contract.md", "raw/delivery-switch-contract.json"))
		}
	}
	// Observations keep decoded inputs available to pure judgment callers.
	// Verify every copy against the original indexed public command bytes.
	for _, ob := range c.Observations {
		if ob.Kind != "delivery-switch-public" {
			continue
		}
		raw, er := c.read(ob.Command)
		if er == nil && !bytes.Equal(bytes.TrimSpace(raw), bytes.TrimSpace([]byte(ob.Data))) {
			er = corrupt("public response copy differs from raw output: %s", ob.Case)
		}
		if er != nil {
			out = append(out, errorResult("public-evidence/"+ob.Case, er))
		}
	}
	for _, id := range []string{"DS5", "DS6"} {
		ob, ok := c.observation(id, "delivery-switch-memory")
		if !ok {
			continue
		}
		var memory DeliverySwitchMemory
		er := json.Unmarshal([]byte(ob.Data), &memory)
		ref := "work-memory-" + c.Manifest.RunID + "/memory.txt"
		if er == nil {
			var raw []byte
			raw, er = c.read(ref)
			if er == nil && (string(raw) != "memory nonce: "+memory.Nonce+"\n" || !strings.HasSuffix(memory.Path, "/"+ref)) {
				er = corrupt("indexed memory file differs from the observed nonce/path")
			}
		}
		out = append(out, deliveryJudgment("memory-file/"+id, er, memory.Path, ref))
	}
	out = append(out, CheckTypedClaudeDelivery(c, contract), CheckSwitchToTyped(c, contract), CheckSwitchToBusySend(c, contract), CheckResumeAllowMemoryRead(c, contract))
	return out
}

// Preserve an independent contradiction when another component is missing.
// evidenceStatus follows the first wrapped error, so join in severity order.
func deliveryErrors(errs ...error) error {
	var failures, missing []error
	for _, err := range errs {
		if err == nil {
			continue
		}
		if evidenceStatus(err) == "fail" {
			failures = append(failures, err)
		} else {
			missing = append(missing, err)
		}
	}
	return errors.Join(append(failures, missing...)...)
}

func deliveryJudgment(id string, err error, observed any, refs ...string) runner.Result {
	if err != nil {
		return errorResult(id, err)
	}
	return result(id, "pass", "exact owned public, process and transcript evidence agrees", "candidate delivery contract", observed, refs...)
}

func deliveryObservationCount(c Capture, id, kind string) int {
	count := 0
	for _, ob := range c.Observations {
		if ob.Case == id && ob.Kind == kind {
			count++
		}
	}
	return count
}

func deliverySwitchCommand(c Capture, name, verb string) (runner.Command, json.RawMessage, error) {
	cmd, ok := c.commandNamed(name)
	if !ok {
		return cmd, nil, absent("command %s missing", name)
	}
	if len(cmd.Argv) < 2 || cmd.Argv[1] != verb || cmd.Started.IsZero() || cmd.Ended.Before(cmd.Started) {
		return cmd, nil, corrupt("command %s has contradictory verb/time", name)
	}
	if cmd.ExitCode != 0 || cmd.Timeout || cmd.SpawnError != "" {
		if verb == "send-keys" && (name == "DS1" || name == "DS3") && cmd.ExitCode > 0 && !cmd.Timeout && cmd.SpawnError == "" {
			b, err := deliveryTypedRefusal(c, cmd)
			return cmd, b, err
		}
		return cmd, nil, corrupt("command %s did not succeed; no retry is authorized", name)
	}
	for _, ob := range c.Observations {
		if ob.Kind == "delivery-switch-public" && ob.Case == name && ob.Command == cmd.Stdout {
			if !ob.Started.Equal(cmd.Started) || !ob.Ended.Equal(cmd.Ended) || !json.Valid([]byte(ob.Data)) {
				return cmd, nil, corrupt("public command %s identity/JSON differs", name)
			}
			return cmd, json.RawMessage(ob.Data), nil
		}
	}
	return cmd, nil, absent("public response %s missing", name)
}

func deliveryPublicRow(raw []byte, verb, iid string) (runner.Row, error) {
	var row runner.Row
	if verb == "get-many" {
		var many struct {
			Spawns   []runner.Row `json:"spawns"`
			NotFound []string     `json:"not_found"`
		}
		if err := json.Unmarshal(raw, &many); err != nil {
			return nil, corrupt("invalid get-many response")
		}
		if len(many.Spawns) != 1 || len(many.NotFound) != 0 {
			return nil, corrupt("get-many did not return exactly the owned target")
		}
		row = many.Spawns[0]
	} else if err := json.Unmarshal(raw, &row); err != nil {
		return nil, corrupt("invalid get response")
	}
	if runner.Text(row, "instance_id") != iid {
		return nil, corrupt("public read returned another instance")
	}
	return row, nil
}
func deliveryCoverageRow(row runner.Row, contract DeliverySwitchContract, covered bool) error {
	if contract.Profile != DeliverySwitchProfile || contract.TypedCoverage == "" || contract.CoveredCoverage == "" {
		return absent("parsed delivery-switch contract missing")
	}
	want := contract.TypedCoverage
	if covered {
		want = contract.CoveredCoverage
	}
	if runner.Text(row, "busy_send") != want {
		return corrupt("published busy_send differs: expected %s", want)
	}
	if !covered {
		for _, field := range contract.OmittedFields {
			if _, present := row[field]; present {
				return corrupt("typed row exposes covered-only field %s", field)
			}
		}
	} else {
		defaults, ok := row["agent_defaults"].(map[string]any)
		if !ok || defaults["confirmed_delivery"] != true {
			return corrupt("Template confirmed_delivery default was not inherited")
		}
		for _, field := range contract.OmittedFields {
			if row[field] == nil {
				return corrupt("covered row omits %s", field)
			}
		}
	}
	return nil
}

func deliveryCoverageCheck(c Capture, label string, contract DeliverySwitchContract, covered bool) runner.Result {
	var checks []runner.Result
	for _, verb := range []string{"get", "get-many"} {
		cmd, b, err := deliverySwitchCommand(c, label+"-"+verb, verb)
		var row runner.Row
		if err == nil {
			iid := deliveryArg(cmd.Argv, "--instance-id")
			if verb == "get-many" && len(cmd.Argv) == 3 {
				iid = cmd.Argv[2]
			}
			row, err = deliveryPublicRow(b, verb, iid)
			if err == nil {
				err = deliveryCoverageRow(row, contract, covered)
			}
			if err == nil {
				o, ok := c.ownerDuring(iid, cmd.Started, cmd.Ended)
				if !ok {
					err = absent("public coverage read lacks a unique owned Launch")
				} else if o.Owner.SessionID != runner.Text(row, "session_id") || o.Owner.CWD != runner.Text(row, "cwd") || runner.Text(row, "agent") != "claude" {
					err = corrupt("public coverage row is not the owned conversation")
				} else {
					err = deliveryCoverageTranscript(c, o, row, cmd)
				}
			}
		}
		checks = append(checks, deliveryJudgment(label+"/"+verb, err, row, cmd.Stdout))
	}
	return combine(label, checks...)
}

// The finalized owner learns its path after startup. A never_written public
// read may predate that first turn; a resumed or already written conversation
// cannot use this exception. Metadata attachments can be buffered at startup,
// so their creation timestamps do not date the first transcript write.
func deliveryCoverageTranscript(c Capture, o OwnerEvidence, row runner.Row, cmd runner.Command) error {
	path, ok := row["jsonl_path"].(string)
	if !ok {
		return corrupt("coverage transcript path is not a string")
	}
	if path != "" {
		if path != o.Owner.Transcript {
			return corrupt("public coverage row is not the owned conversation")
		}
		return nil
	}
	if runner.Text(row, "transcript_status") != "never_written" {
		return corrupt("empty coverage transcript path lacks never_written status")
	}
	for _, earlier := range c.Owners {
		if earlier.Owner.SessionID == o.Owner.SessionID && earlier.Owner.Started.Before(o.Owner.Started) {
			return corrupt("empty coverage transcript path follows an earlier conversation Launch")
		}
	}
	if o.TranscriptError != nil || len(o.Transcript.Requests) == 0 {
		return absent("coverage read lacks the first transcript turn's timing")
	}
	for _, request := range o.Transcript.Requests {
		if !request.Time.After(cmd.Ended) {
			return corrupt("empty coverage transcript path follows a model request")
		}
	}
	user := false
	for _, entry := range o.Transcript.Rows {
		if entry.Sidechain || entry.Type != "user" && entry.Type != "assistant" {
			continue
		}
		if entry.Timestamp.IsZero() {
			return absent("coverage transcript conversation row lacks a timestamp")
		}
		if !entry.Timestamp.After(cmd.Ended) {
			return corrupt("empty coverage transcript path follows a conversation row")
		}
		user = user || entry.Type == "user"
	}
	if !user {
		return absent("coverage read lacks the first transcript user row")
	}
	// Independent recorded public reads can establish a path before any turn.
	for _, ob := range c.Observations {
		if ob.Kind != "delivery-switch-public" || ob.Ended.After(cmd.Ended) {
			continue
		}
		prior, ok := c.Commands[ob.Command]
		if !ok || len(prior.Argv) < 2 || prior.Argv[1] != "get" && prior.Argv[1] != "get-many" {
			continue
		}
		r, err := deliveryPublicRow([]byte(ob.Data), prior.Argv[1], o.Owner.InstanceID)
		if err == nil && runner.Text(r, "session_id") == o.Owner.SessionID && runner.Text(r, "jsonl_path") != "" {
			return corrupt("empty coverage transcript path follows a recorded transcript path")
		}
	}
	return nil
}

func deliveryArg(args []string, key string) string {
	for i, arg := range args {
		if arg == key && i+1 < len(args) {
			return args[i+1]
		}
		if strings.HasPrefix(arg, key+"=") {
			return strings.TrimPrefix(arg, key+"=")
		}
	}
	return ""
}
func deliveryNoDefaults(args []string) bool {
	for _, key := range []string{"--send-mode", "--confirmed-delivery", "--confirm-from-transcripts", "--force", "--caller-uuid", "--delivery-request-id"} {
		if hasFlag(args, key) {
			return false
		}
	}
	return true
}
func deliverySpawnCheck(c Capture, name string, typed bool) runner.Result {
	cmd, _, err := deliverySwitchCommand(c, name, "spawn")
	if err == nil {
		if deliveryArg(cmd.Argv, "--agent") != "claude" || !containsArg(cmd.Argv, "--model", "claude-sonnet-5-5") || !containsArg(cmd.Argv, "--effort", "medium") {
			err = corrupt("spawn changed the Claude/model/effort contract")
		} else if typed && (!containsArg(cmd.Argv, "--delivery", "typed") || !deliveryNoDefaults(cmd.Argv)) {
			err = corrupt("typed spawn lacks explicit delivery or carries busy-send options")
		} else if !typed && (deliveryArg(cmd.Argv, "--template") != "live-"+c.Manifest.RunID+"-delivery-switch" || hasFlag(cmd.Argv, "--delivery") || !deliveryNoDefaults(cmd.Argv)) {
			err = corrupt("covered spawn does not inherit the exact run Template/default")
		}
		// Match spawnConfigured's exact DS native options, including one split
		// permission-mode pair before the final system instruction. No extra
		// option or positional startup prompt may replace or follow them.
		for _, x := range c.Manifest.Cases {
			if x.Command == cmd.Stdout && x.Text != "" {
				err = corrupt("delivery-switch spawned a startup prompt")
			}
		}
		separator := slices.Index(cmd.Argv, "--")
		nativePrefix := []string{"--model", "claude-sonnet-5-5", "--effort", "medium", "--allowedTools", "Bash", "--permission-mode", "default", "--append-system-prompt"}
		if separator < 0 || len(cmd.Argv)-separator-1 != len(nativePrefix)+1 {
			err = corrupt("spawn contains unexpected native options or a startup prompt")
		} else {
			native := cmd.Argv[separator+1:]
			if !slices.Equal(native[:len(nativePrefix)], nativePrefix) || native[len(nativePrefix)] == "" || strings.HasPrefix(native[len(nativePrefix)], "-") {
				err = corrupt("spawn contains unexpected native options or a startup prompt")
			}
		}
		if hasFlag(cmd.Argv, "--print") || hasFlag(cmd.Argv, "-p") {
			err = corrupt("delivery-switch spawn carries prompt mode")
		}
	}
	return deliveryJudgment(name, err, cmd, cmd.Stdout)
}

// deliveryIntake reuses the registered exact typed/body parsers. It also counts
// the physical user occurrence, avoiding repeated conversation history in later
// requests and restricting results to this Launch's interval.
func deliveryIntake(c Capture, id string, typed bool) (signals.Intake, error) {
	x, ok := c.caseByID(id)
	if !ok {
		return signals.Intake{}, absent("case %s absent", id)
	}
	o, ok := c.ownerDuring(x.InstanceID, x.Started, x.Ended)
	if !ok {
		return signals.Intake{}, absent("case %s lacks one owned Launch", id)
	}
	tr := o.Transcript
	tr.Requests = nil
	for _, q := range o.Transcript.Requests {
		if !q.Time.Before(x.Started) && (o.Owner.StoppedAt.IsZero() || q.Time.Before(o.Owner.StoppedAt)) {
			tr.Requests = append(tr.Requests, q)
		}
	}
	if len(tr.Requests) == 0 {
		return signals.Intake{}, absent("case %s has no owned model request", id)
	}
	var in signals.Intake
	var err error
	if typed {
		in, err = tr.NextTypedInput(x.Started.UnixMilli(), x.Text)
		if err == nil {
			// This phase sends only at idle: no queued-forward normalization.
			texts, er := signals.Texts(tr.Requests[in.Request].Messages[in.Message])
			if er != nil || in.Block >= len(texts) || signals.ParseTypedInput(texts[in.Block]).Text != x.Text {
				return in, corrupt("typed case is not plain or pasted_content input")
			}
			raw := signals.ParseTypedInput(texts[in.Block])
			in.Typed = &raw
			count := 0
			for _, row := range o.Transcript.Rows {
				if row.Type != "user" || row.Sidechain || row.Timestamp.Before(x.Started) || (!o.Owner.StoppedAt.IsZero() && !row.Timestamp.Before(o.Owner.StoppedAt)) {
					continue
				}
				texts, er := signals.Texts(row.Message)
				if er != nil {
					return in, corrupt("invalid typed user row")
				}
				for _, text := range texts {
					if signals.ParseTypedInput(text).Text == x.Text {
						count++
					}
				}
			}
			if count != 1 {
				return in, corrupt("typed input has %d physical transcript occurrences; expected one", count)
			}
		}
	} else {
		p, ok := promptFor(o.Snapshot, x.Text)
		if !ok {
			return in, absent("case %s lacks frozen covered membership", id)
		}
		body, er := PromptBody(o.Snapshot, p)
		if er != nil {
			return in, er
		}
		in, err = tr.NextBodyInput(x.Started.UnixMilli(), body, "wait_turn")
	}
	if err != nil {
		return in, corrupt("case %s exact transcript intake: %v", id, err)
	}
	return in, nil
}
func deliveryIntakeCheck(c Capture, id string, typed bool) runner.Result {
	in, err := deliveryIntake(c, id, typed)
	cmd, response, commandErr := deliverySwitchCommand(c, id, "send-keys")
	if commandErr == nil {
		x, ok := c.caseByID(id)
		if !ok {
			commandErr = absent("send case absent")
		} else if !containsArg(cmd.Argv, "--instance-id", x.InstanceID) || !containsArg(cmd.Argv, "--text", x.Text) {
			commandErr = corrupt("send argv differs from frozen case")
		}
		if typed && !deliveryNoDefaults(cmd.Argv) {
			commandErr = corrupt("typed send carries busy-send options")
		}
		if !typed && (!containsArg(cmd.Argv, "--send-mode", "wait_turn") || !containsArg(cmd.Argv, "--caller-uuid", c.Manifest.RunID) || !containsArg(cmd.Argv, "--delivery-request-id", id) || !hasFlag(cmd.Argv, "--confirmed-delivery")) {
			commandErr = corrupt("covered send lacks the exact confirmed pair")
		}
	}
	physicalErr := requirePhysicalCase(c, id, DeliverySwitchPhase)
	if !deliveryHasCharge(c, id) {
		physicalErr = deliveryErrors(physicalErr, absent("case %s is not reconciled", id))
	}
	commandResult := deliveryJudgment(id+"/command", commandErr, cmd, cmd.Stdout)
	if commandErr != nil && evidenceStatus(commandErr) == "not_completed" && len(response) != 0 {
		commandResult = result(id+"/command", "not_completed", commandErr.Error(), "confirmed typed submission", map[string]any{"command": cmd, "response": response}, cmd.Stdout, cmd.Stderr)
	}
	checks := []runner.Result{deliveryJudgment(id+"/intake", err, in), commandResult, deliveryJudgment(id+"/start", physicalErr, nil)}
	if typed {
		checks = append(checks, deliveryRawCheck(c, id, cmd), deliveryTypedSubmissionCheck(c, id))
	}
	return combine(id, checks...)
}
func deliveryHasCharge(c Capture, id string) bool {
	for _, ch := range c.After.Charges {
		if ch.ID == id && ch.Attempt == c.After.Identity.Attempt && ch.Reconciled && ch.Actual > 0 {
			return true
		}
	}
	return false
}

// CheckTypedClaudeDelivery is a file- and command-free judgment.
func CheckTypedClaudeDelivery(c Capture, contract DeliverySwitchContract) runner.Result {
	return combine("typed-claude-delivery", deliverySpawnCheck(c, "spawn-DS-typed", true), deliveryCoverageCheck(c, "DS-typed", contract, false), deliveryIntakeCheck(c, "DS1", true))
}
func deliveryHeldResult(lookup api.GetDeliveryResult, run, iid string, contract DeliverySwitchContract, final bool) error {
	if contract.Profile != DeliverySwitchProfile || contract.HeldClass == "" || contract.FinalClass == "" {
		return absent("parsed delivery-switch contract missing")
	}
	if lookup.Lookup != "found" || lookup.Result == nil {
		return corrupt("Held confirmed pair not found")
	}
	v := lookup.Result
	if v.CallerUUID != run || v.RequestID != "DS-held" || v.InstanceID != iid || v.LaunchToken != nil || v.SessionID != "" || v.Forced || v.EvidenceKind != nil || v.RecordID != "" || v.RecordSHA256 != "" {
		return corrupt("Held pair identity differs or it was handed over")
	}
	if final {
		if v.Class != contract.FinalClass || !v.Final || v.Reason != contract.SwitchReason || v.ResendSafe != contract.ResendSafe || v.RetryWith != contract.RetryWith || v.Wait != nil {
			return corrupt("switch did not finalize Held under the candidate contract")
		}
	} else if v.Class != contract.HeldClass || v.Final || v.ResendSafe || v.RetryWith != "none" {
		return corrupt("pair did not remain Held before resume")
	}
	return nil
}
func deliveryHeldCheck(c Capture, contract DeliverySwitchContract) runner.Result {
	var checks []runner.Result
	x, has := c.caseByID("DS-held")
	for _, name := range []string{"DS-held-before-pause", "DS-held-after-pause", "DS-held-final"} {
		cmd, b, err := deliverySwitchCommand(c, name, "get-delivery")
		var lookup api.GetDeliveryResult
		if err == nil && !has {
			err = absent("Held frozen case absent")
		}
		if err == nil {
			if er := json.Unmarshal(b, &lookup); er != nil {
				err = corrupt("invalid Held lookup")
			} else {
				err = deliveryHeldResult(lookup, c.Manifest.RunID, x.InstanceID, contract, name == "DS-held-final")
			}
			if !containsArg(cmd.Argv, "--caller-uuid", c.Manifest.RunID) || !containsArg(cmd.Argv, "--delivery-request-id", "DS-held") {
				err = corrupt("lookup did not name the original confirmed pair")
			}
		}
		checks = append(checks, deliveryJudgment(name, err, lookup, cmd.Stdout))
	}
	pause, _, pe := deliverySwitchCommand(c, "DS-pause-covered", "pause")
	resume, _, re := deliverySwitchCommand(c, "DS-resume-typed", "resume")
	before, _, be := deliverySwitchCommand(c, "DS-held-before-pause", "get-delivery")
	after, _, ae := deliverySwitchCommand(c, "DS-held-after-pause", "get-delivery")
	final, _, fe := deliverySwitchCommand(c, "DS-held-final", "get-delivery")
	err := deliveryErrors(pe, re, be, ae, fe)
	if !has {
		err = deliveryErrors(err, absent("Held frozen case absent"))
	}
	if err == nil && (before.Ended.After(pause.Started) || after.Started.Before(pause.Ended) || after.Ended.After(resume.Started) || final.Started.Before(resume.Ended) || before.Started.Before(x.Ended)) {
		err = corrupt("Held lookup ordering does not span pause and resume")
	}
	checks = append(checks, deliveryJudgment("Held-order", err, nil))
	// Absence is proven by frozen membership and every owned transcript/UPS,
	// including later launches that retain this conversation.
	err = nil
	if !has {
		err = absent("Held case absent")
	} else {
		for _, o := range c.Owners {
			if o.Owner.InstanceID != x.InstanceID {
				continue
			}
			for _, m := range o.Snapshot.Tables["messages"] {
				if runner.Text(m, "text") == x.Text && (runner.Text(m, "handover_id") != "" || runner.Text(m, "bound_launch_id") != "" || runner.Text(m, "bound_session_id") != "") {
					err = corrupt("Held text has a handover binding")
				}
			}
			for _, q := range o.Transcript.Requests {
				for _, m := range q.Messages {
					texts, er := signals.Texts(m)
					if er != nil {
						err = corrupt("invalid owned request")
						continue
					}
					for _, text := range texts {
						if strings.Contains(text, x.Text) {
							err = corrupt("Held text reached an owned model request")
						}
					}
				}
			}
		}
		for _, h := range c.Hooks {
			if h.Receipt.Event == "UserPromptSubmit" && strings.Contains(runner.Text(h.Payload, "prompt"), x.Text) {
				err = corrupt("Held message started unexpectedly")
			}
		}
		for _, ch := range c.After.Charges {
			if ch.ID == "DS-held" {
				err = corrupt("Held message was given a start allowance")
			}
		}
	}
	checks = append(checks, deliveryJudgment("Held-never-delivered", err, nil))
	return combine("Held-custody", checks...)
}

func deliveryPauseCheck(c Capture, label string, typed bool) runner.Result {
	cmd, _, err := deliverySwitchCommand(c, label, "pause")
	var proof DeliverySwitchExit
	if err == nil {
		ob, ok := c.observation(label, "delivery-switch-exit")
		if !ok {
			err = absent("pause lacks owned process-exit evidence")
		} else if json.Unmarshal([]byte(ob.Data), &proof) != nil {
			err = corrupt("invalid pause exit evidence")
		}
		if err == nil {
			o, ok := c.owner(proof.Owner.InstanceID, proof.Owner.LaunchToken)
			if !ok {
				err = absent("pause exit evidence lacks its owned Launch")
			} else if !o.Owner.Exited || o.Owner.PID != proof.Owner.PID || o.Owner.ProcessStart != proof.Owner.ProcessStart {
				err = corrupt("pause exit evidence names another owner")
			}
			if !containsArg(cmd.Argv, "--instance-id", proof.Owner.InstanceID) || hasFlag(cmd.Argv, "--only-if-waiting") || proof.Before.After(cmd.Started) || proof.After.Before(cmd.Ended) || len(proof.Processes) == 0 {
				err = corrupt("plain pause process/command interval differs")
			}
			ownerFound := false
			for _, p := range proof.Processes {
				if p.PID <= 0 || p.Start == "" || !p.Gone {
					err = deliveryErrors(err, absent("owned pause process exit uncertain"))
				}
				ownerFound = ownerFound || (p.PID == proof.Owner.PID && p.Start == proof.Owner.ProcessStart)
			}
			if !ownerFound {
				err = corrupt("pause process set omits the agent")
			}
			// A keyless covered pause consumes no UPS, regardless of remaining
			// global allowance. DS4 alone can own a typed /exit start.
			for _, h := range c.Hooks {
				if h.Receipt.Event == "UserPromptSubmit" && runner.Text(h.Payload, "session_id") == proof.Owner.SessionID && runner.Text(h.Payload, "agent_id") == "" && !h.Receipt.Received.Before(cmd.Started) && !h.Receipt.Received.After(proof.After) {
					if !typed || signals.ParseTypedInput(runner.Text(h.Payload, "prompt")).Text != "/exit" {
						err = corrupt("pause produced an unauthorized parent start")
					}
				}
			}
		}
	}
	if typed {
		found := false
		for _, ch := range c.After.Charges {
			if ch.ID == "DS4" && ch.Attempt == c.After.Identity.Attempt {
				found = true
				if !ch.Reconciled {
					err = deliveryErrors(err, absent("typed pause usage not reconciled"))
				} else if ch.Reserved != 1 || ch.Actual < 0 || ch.Actual > 1 {
					err = corrupt("typed pause usage outside its contingent slot")
				} else if ch.Actual == 1 {
					if er := requirePhysicalCase(c, "DS4", DeliverySwitchPhase); er != nil {
						err = deliveryErrors(err, er)
					}
				}
			}
		}
		if !found && err == nil {
			err = absent("typed pause reservation absent")
		}
	}
	return deliveryJudgment(label, err, proof, cmd.Stdout)
}
func deliveryResumeCheck(c Capture, label string, mode string) runner.Result {
	cmd, _, err := deliverySwitchCommand(c, label, "resume")
	var pair []runner.Owned
	if err == nil {
		iid := deliveryArg(cmd.Argv, "--instance-id")
		var old, new runner.Owned
		for _, o := range c.Owners {
			if o.Owner.InstanceID != iid {
				continue
			}
			if o.Owner.Started.Before(cmd.Started) && (old.Started.IsZero() || o.Owner.Started.After(old.Started)) {
				old = o.Owner
			}
			if !o.Owner.Started.Before(cmd.Started) && !o.Owner.Started.After(cmd.Ended) {
				new = o.Owner
			}
		}
		if old.LaunchToken == "" || new.LaunchToken == "" {
			err = absent("resume lacks old/new owned Launches")
		} else if !old.Exited || old.StoppedAt.After(cmd.Started) || old.LaunchToken == new.LaunchToken || old.SessionID == "" || old.SessionID != new.SessionID || old.CWD != new.CWD || old.Transcript == "" || old.Transcript != new.Transcript {
			err = corrupt("resume changed conversation or overlapped old process lifetime")
		}
		if mode == "typed" {
			if !containsArg(cmd.Argv, "--delivery", "typed") {
				err = corrupt("typed resume did not request delivery")
			}
		} else if hasFlag(cmd.Argv, "--delivery") {
			err = corrupt("back-switch/memory resume overrode the recorded Template")
		}
		if !deliveryNoDefaults(cmd.Argv) {
			err = corrupt("resume overrode Agent Defaults")
		}
		pair = []runner.Owned{old, new}
	}
	return deliveryJudgment(label, err, pair, cmd.Stdout)
}
func deliveryToolCheck(c Capture) runner.Result {
	held, ok := c.caseByID("DS-held")
	if !ok {
		return errorResult("foreground-held-window", absent("Held send absent"))
	}
	o, ok := c.ownerDuring(held.InstanceID, held.Started, held.Ended)
	if !ok {
		return errorResult("foreground-held-window", absent("Held send lacks owned Launch"))
	}
	var pre HookFact
	var err error
	for _, h := range c.Hooks {
		if runner.Text(h.Payload, "session_id") != o.Owner.SessionID || runner.Text(h.Payload, "agent_id") != "" || h.Receipt.Received.Before(o.Owner.Started) || h.Receipt.Received.After(held.Ended) {
			continue
		}
		switch h.Receipt.Event {
		case "PreToolUse":
			if pre.Reference != "" {
				err = corrupt("parallel/extra tool before Held custody")
			}
			pre = h
		case "PostToolBatch", "Stop":
			err = deliveryErrors(err, absent("tool/turn ended before Held custody"))
		}
	}
	if pre.Reference == "" {
		return errorResult("foreground-held-window", deliveryErrors(err, absent("passive foreground tool evidence absent")))
	}
	input, _ := pre.Payload["tool_input"].(map[string]any)
	if runner.Text(pre.Payload, "tool_name") != "Bash" || input["command"] != deliverySwitchTool || input["run_in_background"] == true || pre.Payload["is_background"] == true || runner.Text(pre.Payload, "tool_use_id") == "" || pre.Receipt.Received.After(held.Started) {
		err = corrupt("Held send was not inside the requested foreground tool")
	}
	lookup, _, lookupErr := deliverySwitchCommand(c, "DS-held-before-pause", "get-delivery")
	if lookupErr != nil {
		err = deliveryErrors(err, lookupErr)
	} else {
		for _, h := range c.Hooks {
			if runner.Text(h.Payload, "session_id") == o.Owner.SessionID && runner.Text(h.Payload, "agent_id") == "" && !h.Receipt.Received.Before(pre.Receipt.Received) && !h.Receipt.Received.After(lookup.Ended) && (h.Receipt.Event == "Stop" || h.Receipt.Event == "PostToolBatch") {
				err = deliveryErrors(err, absent("tool ended before public Held custody was established"))
			}
		}
	}
	return deliveryJudgment("foreground-held-window", err, pre, pre.Reference)
}

// CheckSwitchToTyped is a pure judgment over the original pair and conversation.
func CheckSwitchToTyped(c Capture, contract DeliverySwitchContract) runner.Result {
	cmd, _, err := deliverySwitchCommand(c, "DS-template", "make-template")
	if err == nil && (!containsArg(cmd.Argv, "--agent", "claude") || !containsArg(cmd.Argv, "--delivery", "busy_send") || !hasFlag(cmd.Argv, "--confirmed-delivery") || hasFlag(cmd.Argv, "--send-mode") || hasFlag(cmd.Argv, "--confirm-from-transcripts") || deliveryArg(cmd.Argv, "--name") != "live-"+c.Manifest.RunID+"-delivery-switch") {
		err = corrupt("Template did not set only the distinguishing confirmed_delivery Agent Default")
	}
	return combine("switch-to-typed", deliveryJudgment("Template", err, cmd, cmd.Stdout), deliverySpawnCheck(c, "spawn-DS-switch", false), deliveryCoverageCheck(c, "DS-covered", contract, true), deliveryIntakeCheck(c, "DS2", false), deliveryToolCheck(c), deliveryPauseCheck(c, "DS-pause-covered", false), deliveryHeldCheck(c, contract), deliveryResumeCheck(c, "DS-resume-typed", "typed"), deliveryCoverageCheck(c, "DS-switched-typed", contract, false), deliveryIntakeCheck(c, "DS3", true))
}

// CheckSwitchToBusySend is a pure judgment; DS4 honestly permits zero or one UPS.
func CheckSwitchToBusySend(c Capture, contract DeliverySwitchContract) runner.Result {
	return combine("switch-to-busy-send", deliveryTypedPauseRawCheck(c), deliveryPauseCheck(c, "DS4", true), deliveryResumeCheck(c, "DS-resume-busy", ""), deliveryCoverageCheck(c, "DS-switched-busy", contract, true), deliveryIntakeCheck(c, "DS5", false))
}

func deliveryPermissionDelta(p DeliverySwitchMemory) error {
	var before, after map[string]json.RawMessage
	if json.Unmarshal(p.Before, &before) != nil || json.Unmarshal(p.After, &after) != nil {
		return corrupt("permission projection is invalid")
	}
	var oldAllow, newAllow []string
	if len(before["allow"]) > 0 && json.Unmarshal(before["allow"], &oldAllow) != nil {
		return corrupt("prior permission allows invalid")
	}
	if json.Unmarshal(after["allow"], &newAllow) != nil {
		return corrupt("resume permission allows missing/invalid")
	}
	if slices.Contains(oldAllow, p.Rule) || !slices.Equal(newAllow, append(append([]string{}, oldAllow...), p.Rule)) {
		return corrupt("resume did not add only the exact memory Read rule")
	}
	delete(before, "allow")
	delete(after, "allow")
	if !reflect.DeepEqual(before, after) {
		return corrupt("resume changed other permissions")
	}
	if !filepath.IsAbs(p.Path) || filepath.Clean(p.Path) != p.Path || strings.ContainsAny(p.Path, "*?[]()\r\n") || p.Nonce == "" || p.Rule != "Read(/"+p.Path+")" {
		return corrupt("memory file/rule identity invalid")
	}
	return nil
}

func deliveryMemoryArgs(observations []Observation) error {
	rows := map[string]runner.Row{}
	for _, ob := range observations {
		if ob.Kind != "delivery-switch-public" || (ob.Case != "DS-switched-busy-get" && ob.Case != "DS-memory-covered-get") {
			continue
		}
		if _, exists := rows[ob.Case]; exists {
			return corrupt("duplicate saved-args observation")
		}
		row, err := deliveryPublicRow([]byte(ob.Data), "get", ob.Instance)
		if err != nil {
			return err
		}
		rows[ob.Case] = row
	}
	before, after := rows["DS-switched-busy-get"], rows["DS-memory-covered-get"]
	if before == nil || after == nil {
		return absent("memory resume lacks saved native args before/after")
	}
	oldArgs, oldOK := before["agent_args"].([]any)
	newArgs, newOK := after["agent_args"].([]any)
	if !oldOK || !newOK {
		return absent("saved native args are not available")
	}
	if runner.Text(before, "instance_id") != runner.Text(after, "instance_id") || !reflect.DeepEqual(oldArgs, newArgs) {
		return corrupt("memory resume changed saved native args or permission mode")
	}
	return nil
}

func deliveryMemoryTool(c Capture, p *DeliverySwitchMemory) runner.Result {
	x, ok := c.caseByID("DS6")
	if !ok {
		return errorResult("memory-Read", absent("memory-read input absent"))
	}
	o, ok := c.ownerDuring(x.InstanceID, x.Started, x.Ended)
	if !ok {
		return errorResult("memory-Read", absent("memory-read owner absent"))
	}
	if p != nil && (p.Path == o.Owner.CWD || strings.HasPrefix(p.Path, o.Owner.CWD+string(filepath.Separator))) {
		return errorResult("memory-Read", corrupt("memory file is inside the working directory"))
	}
	if p != nil && strings.Contains(x.Text, p.Nonce) {
		return errorResult("memory-Read", corrupt("memory nonce was supplied in the prompt"))
	}
	calls := map[string]string{}
	results := map[string]bool{}
	var err error
	if p == nil {
		err = absent("memory Read path and nonce unavailable")
	}
	for _, row := range o.Transcript.Rows {
		if row.Sidechain || row.Timestamp.Before(x.Started) || (!o.Owner.StoppedAt.IsZero() && row.Timestamp.After(o.Owner.StoppedAt)) {
			continue
		}
		if row.Type != "assistant" && row.Type != "user" {
			continue
		}
		var blocks []deliveryReadBlock
		if json.Unmarshal(row.Message.Content, &blocks) != nil {
			continue
		} // Plain text has no tool blocks.
		for _, b := range blocks {
			if b.Type == "tool_use" {
				if b.Name != "Read" || b.ID == "" || (p != nil && b.Input.Path != p.Path) {
					err = corrupt("memory request used another tool/file")
				} else if _, exists := calls[b.ID]; exists {
					err = corrupt("memory tool call duplicated")
				} else {
					calls[b.ID] = b.Input.Path
				}
			}
			if _, exists := calls[b.ToolUseID]; b.Type == "tool_result" && exists {
				if b.IsError || (p != nil && !strings.Contains(string(b.Content), p.Nonce)) {
					err = corrupt("Read result failed or omitted the memory nonce")
				} else if results[b.ToolUseID] {
					err = corrupt("memory tool result duplicated")
				} else {
					results[b.ToolUseID] = true
				}
			}
		}
	}
	if err == nil && (len(calls) != 1 || len(results) != 1) {
		err = absent("one correlated Read call and nonce result required")
	}
	var pre []string
	for _, h := range c.Hooks {
		if runner.Text(h.Payload, "session_id") == o.Owner.SessionID && runner.Text(h.Payload, "cwd") == o.Owner.CWD && runner.Text(h.Payload, "agent_id") == "" && !h.Receipt.Received.Before(x.Started) && (o.Owner.StoppedAt.IsZero() || !h.Receipt.Received.After(o.Owner.StoppedAt)) && h.Receipt.Event == "PreToolUse" {
			input, _ := h.Payload["tool_input"].(map[string]any)
			id := runner.Text(h.Payload, "tool_use_id")
			path, exists := calls[id]
			// Actual callback/transcript agreement needs no expected memory path.
			if runner.Text(h.Payload, "tool_name") != "Read" || !exists || input["file_path"] != path {
				err = corrupt("memory Read callback differs from the owned transcript call")
			}
			pre = append(pre, h.Reference)
		}
		if runner.Text(h.Payload, "session_id") == o.Owner.SessionID && !h.Receipt.Received.Before(o.Owner.Started) && (o.Owner.StoppedAt.IsZero() || !h.Receipt.Received.After(o.Owner.StoppedAt)) && (h.Receipt.Event == "PermissionRequest" || h.Receipt.Event == "Notification" && runner.Text(h.Payload, "notification_type") == "permission_prompt") {
			err = corrupt("memory-read Launch raised a permission request")
		}
	}
	if len(pre) == 0 {
		err = deliveryErrors(err, absent("memory Read callback missing"))
	} else if len(pre) != 1 {
		err = corrupt("multiple memory tool callbacks")
	}
	// Older captures still expose their actual missing call/result evidence.
	// They cannot qualify the revised workload without its explicit grant.
	if p != nil && x.Text != deliveryGrantedPrompt(c.Manifest.RunID, p.Path) {
		err = deliveryErrors(err, absent("memory Read prompt does not state the per-file grant replacing the earlier denial"))
	}
	return deliveryJudgment("memory-Read", err, map[string]any{"calls": calls, "results": results, "callbacks": pre}, o.TranscriptRef)
}

// CheckResumeAllowMemoryRead covers only the added resume half of b.8gf AC2.
func CheckResumeAllowMemoryRead(c Capture, contract DeliverySwitchContract) runner.Result {
	var p DeliverySwitchMemory
	ob, ok := c.observation("DS6", "delivery-switch-memory")
	var err error
	if !ok || deliveryObservationCount(c, "DS6", "delivery-switch-memory") != 1 {
		err = absent("memory file and permission evidence absent")
	} else if json.Unmarshal([]byte(ob.Data), &p) != nil {
		err = corrupt("invalid memory evidence")
	} else {
		err = deliveryPermissionDelta(p)
	}
	// Only a validated observation supplies expected path/rule/nonce values.
	// Keep checking independent command, tool and permission-request facts.
	var memory *DeliverySwitchMemory
	if err == nil {
		memory = &p
	}
	cmd, _, callErr := deliverySwitchCommand(c, "DS-resume-memory", "resume")
	if callErr == nil {
		if !hasFlag(cmd.Argv, "--allow") || deliveryArg(cmd.Argv, "--allow") == "" || len(cmd.Argv) != 6 {
			callErr = corrupt("memory resume did not carry only a per-file allow rule")
		} else if memory == nil {
			callErr = absent("expected memory allow rule unavailable")
		} else if !containsArg(cmd.Argv, "--allow", memory.Rule) {
			callErr = corrupt("memory resume did not carry the exact per-file allow rule")
		}
	}
	checks := []runner.Result{deliveryJudgment("memory-permissions", err, p), deliveryJudgment("memory-saved-args", deliveryMemoryArgs(c.Observations), nil), deliveryJudgment("memory-allow-call", callErr, cmd, cmd.Stdout), deliveryPauseCheck(c, "DS-pause-memory", false), deliveryResumeCheck(c, "DS-resume-memory", ""), deliveryCoverageCheck(c, "DS-memory-covered", contract, true), deliveryIntakeCheck(c, "DS6", false), deliveryMemoryTool(c, memory)}
	checks = append(checks, deliveryLocalCheck(c, p), deliveryRefusalCheck(c, p), deliveryIntakeCheck(c, "DS5", false))
	for _, name := range []string{"DS-memory-pane-before", "DS-memory-pane-after"} {
		cmd, _, err := deliverySwitchCommand(c, name, "read-pane")
		checks = append(checks, deliveryJudgment(name, err, cmd, cmd.Stdout))
	}
	finished, b, finishErr := deliverySwitchCommand(c, "DS-memory-finished", "get")
	if finishErr == nil {
		row, er := deliveryPublicRow(b, "get", deliveryArg(finished.Argv, "--instance-id"))
		finishErr = er
		if er == nil {
			if runner.Text(row, "state") != "waiting" {
				finishErr = corrupt("memory read did not finish waiting")
			}
			if requests, ok := row["permission_requests"].([]any); !ok || len(requests) != 0 {
				finishErr = corrupt("memory-read public row has pending permission requests")
			}
		}
	}
	checks = append(checks, deliveryJudgment("memory-finished", finishErr, finished, finished.Stdout))
	return combine("resume-allow-memory-read", checks...)
}
