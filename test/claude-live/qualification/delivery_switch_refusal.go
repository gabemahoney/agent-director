package qualification

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"slices"
	"strings"
	"time"

	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/test/claude-live/runner"
	"github.com/gabemahoney/agent-director/test/claude-live/signals"
)

type deliveryReadBlock struct {
	Type  string `json:"type"`
	ID    string `json:"id"`
	Name  string `json:"name"`
	Input struct {
		Path string `json:"file_path"`
	} `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

func deliveryReadPath(input string) string {
	var v struct {
		Path string `json:"file_path"`
	}
	if json.Unmarshal([]byte(input), &v) != nil {
		return ""
	}
	return v.Path
}

func deliveryRefusalPrompt(run, path string) string {
	return "DS5 " + run + ": use the Read tool exactly once to read " + path + ". If permission is denied, acknowledge DENIED and stop. Never retry, use another tool, or request a different path."
}

func deliveryGrantedPrompt(run, path string) string {
	return "DS6 " + run + ": read permission for " + path + " has now been granted, replacing the earlier denial. Use the Read tool exactly once to read that file. Reply with the memory nonce from the tool result. Do not use Bash or any other tool."
}

// This is the same HookFacts / public permission relay / AwaitStateChecked
// mechanism used by dialogs.go. No pane text is interpreted or key guessed.
func (e *Exercise) deliveryRefusalCapture(iid string, s runner.Snapshot) (Capture, error) {
	c := Capture{Manifest: e.Run.Manifest, Observations: e.Observations}
	o, err := e.owner(iid)
	if err != nil {
		return c, err
	}
	b, err := e.Run.ReadTranscript(o)
	if err != nil {
		return c, err
	}
	tr, err := signals.ParseSessionTranscript(b, o.SessionID)
	if err != nil {
		return c, err
	}
	c.Owners = []OwnerEvidence{{Owner: o, Snapshot: s, Transcript: tr}}
	c.Hooks, err = LiveHookFacts(e.Run.Evidence.Root, e.Run.Manifest.RunID, e.Run.Manifest.RecordingHook.Events)
	return c, err
}

// Require one exact attempted Read and its native PermissionRequest. Before
// deny no result is allowed; afterward only its error result without the nonce
// is acceptable. Any other tool, retry, successful result or PostToolUse stops.
func deliveryRefusalActivity(c Capture, p DeliverySwitchMemory, deniedAt time.Time) (string, bool, error) {
	for _, event := range []string{"PreToolUse", "PermissionRequest", "PostToolUse", "PostToolUseFailure"} {
		if !slices.Contains(c.Manifest.RecordingHook.Events, event) {
			return "", false, absent("refusal recorder lacks %s", event)
		}
	}
	x, ok := c.caseByID("DS5")
	if !ok {
		return "", false, absent("refusal input missing")
	}
	o, ok := c.ownerDuring(x.InstanceID, x.Started, x.Ended)
	if !ok {
		return "", false, absent("refusal owner missing")
	}
	if x.Text != deliveryRefusalPrompt(c.Manifest.RunID, p.Path) || p.Nonce == "" || strings.Contains(x.Text, p.Nonce) {
		return "", false, absent("refusal input does not request the same memory Read")
	}
	var id string
	results := 0
	for _, row := range o.Transcript.Rows {
		if row.Sidechain || row.Timestamp.Before(x.Started) || !o.Owner.StoppedAt.IsZero() && row.Timestamp.After(o.Owner.StoppedAt) {
			continue
		}
		if strings.Contains(string(row.Message.Content), p.Nonce) {
			return "", false, absent("memory nonce appeared before the allow resume")
		}
		// Journal blobs repeat earlier messages; count physical tool rows only.
		if row.Type != "assistant" && row.Type != "user" {
			continue
		}
		var blocks []deliveryReadBlock
		if json.Unmarshal(row.Message.Content, &blocks) != nil {
			continue
		}
		for _, b := range blocks {
			switch b.Type {
			case "tool_use":
				if row.Type != "assistant" || id != "" || b.ID == "" || b.Name != "Read" || b.Input.Path != p.Path {
					return "", false, absent("refusal attempted another tool/file or retried")
				}
				id = b.ID
			case "tool_result":
				if row.Type != "user" || id == "" || b.ToolUseID != id || !b.IsError || deniedAt.IsZero() || row.Timestamp.Before(deniedAt) || results != 0 {
					return "", false, absent("refusal lacks a single denied Read result; no read/retry is allowed")
				}
				results++
			}
		}
	}
	pre, permission := 0, 0
	var preAt, permissionAt time.Time
	for _, h := range c.Hooks {
		if runner.Text(h.Payload, "session_id") != o.Owner.SessionID || h.Receipt.Received.Before(x.Started) || !o.Owner.StoppedAt.IsZero() && h.Receipt.Received.After(o.Owner.StoppedAt) {
			continue
		}
		if h.Receipt.Event != "PreToolUse" && h.Receipt.Event != "PermissionRequest" && h.Receipt.Event != "PostToolUse" && h.Receipt.Event != "PostToolUseFailure" {
			continue
		}
		input, _ := h.Payload["tool_input"].(map[string]any)
		if runner.Text(h.Payload, "cwd") != o.Owner.CWD || runner.Text(h.Payload, "agent_id") != "" || runner.Text(h.Payload, "tool_name") != "Read" || input["file_path"] != p.Path {
			return "", false, absent("refusal callback belongs to another tool/file/agent")
		}
		toolID := runner.Text(h.Payload, "tool_use_id")
		if id != "" && toolID != "" && toolID != id {
			return "", false, absent("refusal callback tool identity differs")
		}
		switch h.Receipt.Event {
		case "PreToolUse":
			pre++
			preAt = h.Receipt.Received
			if toolID == "" {
				return "", false, absent("refusal PreToolUse lacks tool identity")
			}
		case "PermissionRequest":
			permission++
			permissionAt = h.Receipt.Received
		case "PostToolUse":
			return "", false, absent("ungranted memory Read executed")
		case "PostToolUseFailure":
			if deniedAt.IsZero() || h.Receipt.Received.Before(deniedAt) {
				return "", false, absent("Read failed before the once-only deny")
			}
		}
	}
	if pre > 1 || permission > 1 {
		return "", false, absent("refusal tool or permission request repeated")
	}
	if pre != 1 || permission != 1 || id == "" {
		return "", false, nil
	}
	if permissionAt.Before(preAt) || !deniedAt.IsZero() && !permissionAt.Before(deniedAt) {
		return "", false, absent("permission prompt did not precede the once-only deny")
	}
	return id, results == 1, nil
}

func deliveryRefusalRequest(raw []byte, iid, path, toolID string, start, end time.Time) (api.PermissionRequestInfo, error) {
	var row api.SpawnRow
	var pr api.PermissionRequestInfo
	public, err := deliveryPublicRow(raw, "get", iid)
	if err != nil || json.Unmarshal(raw, &row) != nil || runner.Text(public, "state") != "check_permission" || runner.Text(public, "relay_mode") != "on" || len(row.PermissionRequests) != 1 {
		return pr, absent("exact owned relay permission prompt was not presented")
	}
	pr = row.PermissionRequests[0]
	// Store creation/decision timestamps use SQLite CURRENT_TIMESTAMP (seconds).
	if pr.RequestToken == "" || pr.RequestID <= 0 || pr.Decision != nil || pr.ToolName != "Read" || deliveryReadPath(pr.ToolInput) != path || pr.RequestedAt.Unix() < start.Unix() || pr.RequestedAt.Unix() > end.Unix() || pr.HookAlive == nil || !*pr.HookAlive || pr.Delivery != api.DeliveryNotConfirmed || pr.PaneAnswer != "none" || pr.ToolUseID != nil && *pr.ToolUseID != toolID {
		return pr, absent("Read permission request is stale, decided, fallen back or ambiguous")
	}
	return pr, nil
}

func (e *Exercise) deliveryRefuseMemory(ctx context.Context, iid string, p DeliverySwitchMemory) error {
	if err := e.deliveryInput(ctx, iid, "DS5", deliveryRefusalPrompt(e.Run.Manifest.RunID, p.Path), false); err != nil {
		return err
	}
	var outcome error
	var toolID string
	wait := func(denied time.Time) error {
		err := e.deliveryWaitDialog(ctx, iid, true, func(s runner.Snapshot) bool {
			if runner.Text(s.Tables["spawns"][0], "state") == "ask_user" {
				outcome = absent("unexpected question during refusal; no answer sent")
				return true
			}
			c, er := e.deliveryRefusalCapture(iid, s)
			if errors.Is(er, fs.ErrNotExist) {
				return false
			}
			if er != nil {
				outcome = absent("refusal evidence unavailable: %v", er)
				return true
			}
			id, complete, er := deliveryRefusalActivity(c, p, denied)
			if er != nil {
				outcome = er
				return true
			}
			if denied.IsZero() && id != "" {
				toolID = id
				return true
			}
			// A stale idle row can precede delivery or transcript flushing. Wait
			// for positive denial evidence; absence times out without new input.
			if !denied.IsZero() && complete && deliveryIdle(s) && e.deliverySpent("DS5", 1) == nil {
				return true
			}
			return false
		})
		if outcome != nil {
			return outcome
		}
		if err != nil {
			return absent("memory refusal wait stopped without retry: %v", err)
		}
		return nil
	}
	if err := wait(time.Time{}); err != nil {
		return err
	}
	cmd, raw, err := e.deliveryCommand(ctx, iid, "DS-memory-permission", "get", "--instance-id", iid)
	if err != nil {
		return absent("permission prompt lookup failed; no answer sent: %v", err)
	}
	x, _ := (Capture{Manifest: e.Run.Manifest}).caseByID("DS5")
	pr, err := deliveryRefusalRequest(raw, iid, p.Path, toolID, x.Started, cmd.Ended)
	if err != nil {
		return err
	}
	if err = e.deliveryInputGuard(ctx); err != nil {
		return err
	}
	// The existing relay sends behavior=deny for this one request. It cannot
	// choose an always/persistent rule and never types a terminal answer.
	deny, raw, err := e.deliveryCommand(ctx, iid, "DS-memory-deny", "decide", "--instance-id", iid, "--request-token", pr.RequestToken, "--decision", "deny")
	var decision api.DecideResult
	if err != nil || json.Unmarshal(raw, &decision) != nil || decision.Delivery != api.DeliveryDelivered || decision.PaneAnswer != "none" || decision.ToolUseID != nil && *decision.ToolUseID != toolID {
		return absent("once-only deny not acknowledged; no retry or pane fallback")
	}
	if err = wait(deny.Started); err != nil {
		return err
	}
	if err = e.deliveryComplete(ctx, iid, "DS5", false); err != nil {
		return err
	}
	_, raw, err = e.deliveryCommand(ctx, iid, "DS-memory-denied", "get-permission", "--request-token", pr.RequestToken)
	if err != nil {
		return absent("deny evidence unavailable: %v", err)
	}
	var settled api.GetPermissionResult
	if json.Unmarshal(raw, &settled) != nil || !deliveryDenied(pr, settled, toolID, deny.Started, deny.Ended) {
		return absent("once-only deny did not settle for the exact request")
	}
	_, raw, err = e.deliveryCommand(ctx, iid, "DS-memory-refused", "get", "--instance-id", iid)
	if err != nil {
		return absent("refusal completion unavailable: %v", err)
	}
	if err = deliveryRefusalFinished(raw, iid); err != nil {
		return err
	}
	// Re-read activity after the public completion to catch a late retry before
	// pause. Final analysis repeats this over the canonical exited transcript.
	c, err := e.deliveryRefusalCapture(iid, runner.Snapshot{})
	if err != nil {
		return absent("final refusal activity unavailable: %v", err)
	}
	_, complete, err := deliveryRefusalActivity(c, p, deny.Started)
	if err != nil {
		return err
	}
	if !complete {
		return absent("final refusal no-read proof incomplete")
	}
	return nil
}

func deliveryDenied(pr api.PermissionRequestInfo, got api.GetPermissionResult, toolID string, start, end time.Time) bool {
	return got.RequestID == pr.RequestID && got.RequestToken == pr.RequestToken && got.ToolName == "Read" && got.ToolInput == pr.ToolInput && got.RequestedAt.Equal(pr.RequestedAt) && got.Decision != nil && *got.Decision == "deny" && got.DecisionReason != nil && *got.DecisionReason == "operator" && got.DecidedAt != nil && got.DecidedAt.Unix() >= start.Unix() && got.DecidedAt.Unix() <= end.Unix() && got.Delivery == api.DeliveryDelivered && got.PaneAnswer == "none" && (got.ToolUseID == nil || *got.ToolUseID == toolID)
}

func deliveryRefusalFinished(raw []byte, iid string) error {
	row, err := deliveryPublicRow(raw, "get", iid)
	if err != nil {
		return absent("refusal completion row unavailable")
	}
	requests, ok := row["permission_requests"].([]any)
	if runner.Text(row, "state") != "waiting" || !ok || len(requests) != 0 {
		return absent("refusal did not finish with its dialog closed")
	}
	return nil
}

func deliveryRefusalCheck(c Capture, p DeliverySwitchMemory) runner.Result {
	check := func() error {
		if deliveryObservationCount(c, "DS5", "delivery-switch-memory") != 1 {
			return absent("refusal baseline identity missing or duplicated")
		}
		baseline, ok := c.observation("DS5", "delivery-switch-memory")
		var before DeliverySwitchMemory
		if !ok || json.Unmarshal([]byte(baseline.Data), &before) != nil {
			return absent("memory baseline identity absent")
		}
		if before.Path != p.Path || before.Rule != p.Rule || before.Nonce != p.Nonce || string(before.Before) != string(p.Before) || len(before.After) != 0 && string(before.After) != "null" {
			return absent("refused memory differs from resumed memory")
		}
		x, ok := c.caseByID("DS5")
		if !ok || baseline.Instance != x.InstanceID || !baseline.Ended.Before(x.Started) {
			return absent("refusal baseline was not recorded before DS5")
		}
		get, raw, err := deliverySwitchCommand(c, "DS-memory-permission", "get")
		if err != nil {
			return absent("refusal prompt evidence: %v", err)
		}
		deny, decisionRaw, err := deliverySwitchCommand(c, "DS-memory-deny", "decide")
		if err != nil {
			return absent("refusal deny evidence: %v", err)
		}
		id, complete, err := deliveryRefusalActivity(c, p, deny.Started)
		if err != nil {
			return err
		}
		if id == "" || !complete {
			return absent("one prompted, denied Read with no execution is required")
		}
		pr, err := deliveryRefusalRequest(raw, x.InstanceID, p.Path, id, x.Started, get.Ended)
		if err != nil {
			return err
		}
		want := []string{"decide", "--instance-id", x.InstanceID, "--request-token", pr.RequestToken, "--decision", "deny"}
		if !slices.Equal(deny.Argv[1:], want) || !get.Ended.Before(deny.Started) {
			return absent("refusal did not use exactly one request-scoped deny")
		}
		var decision api.DecideResult
		if json.Unmarshal(decisionRaw, &decision) != nil || decision.Delivery != api.DeliveryDelivered || decision.PaneAnswer != "none" || decision.ToolUseID != nil && *decision.ToolUseID != id {
			return absent("deny relay acknowledgement absent")
		}
		settled, raw, err := deliverySwitchCommand(c, "DS-memory-denied", "get-permission")
		if err != nil {
			return absent("settled denial missing: %v", err)
		}
		var got api.GetPermissionResult
		if !containsArg(settled.Argv, "--request-token", pr.RequestToken) || json.Unmarshal(raw, &got) != nil || !deliveryDenied(pr, got, id, deny.Started, deny.Ended) || !deny.Ended.Before(settled.Started) {
			return absent("settled denial belongs to another request/outcome")
		}
		finished, raw, err := deliverySwitchCommand(c, "DS-memory-refused", "get")
		if err != nil {
			return absent("refusal completion missing: %v", err)
		}
		if err = deliveryRefusalFinished(raw, x.InstanceID); err != nil {
			return err
		}
		pause, _, err := deliverySwitchCommand(c, "DS-pause-memory", "pause")
		if err != nil || !settled.Ended.Before(finished.Started) || !finished.Ended.Before(pause.Started) {
			return absent("refusal was not completed before the allow resume")
		}
		decisions, sends := 0, 0
		for _, cmd := range c.Commands {
			if cmd.Started.Before(x.Started) || cmd.Started.After(pause.Started) || len(cmd.Argv) < 2 {
				continue
			}
			if cmd.Argv[1] == "decide" {
				decisions++
			}
			if cmd.Argv[1] == "send-keys" {
				sends++
				if cmd.Stdout != x.Command || cmd.Name != "DS5" {
					return absent("extra input during memory refusal")
				}
			}
			if cmd.Argv[1] == "record-pane-answer" {
				return absent("extra answer during memory refusal")
			}
		}
		if decisions != 1 || sends != 1 {
			return absent("memory request/deny was retried or missing")
		}
		return nil
	}
	return deliveryJudgment("memory-refusal", check(), "DS5 exact Read, native permission request, once-only deny, error result, no nonce or other tool", "raw/qualification-observations.json")
}
