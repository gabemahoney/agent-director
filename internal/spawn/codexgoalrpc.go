package spawn

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"sync"
	"time"

	"github.com/gabemahoney/agent-director/internal/inputdelivery"
)

// codexGoalOutput hands bounded frames to the invocation's one dialogue worker.
// Provider output never becomes public diagnostics.
type codexGoalOutput struct {
	mu      sync.Mutex
	pending []byte
	total   int
	lines   chan []byte
	cancel  context.CancelFunc
}

func (w *codexGoalOutput) Write(data []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.total += len(data)
	if w.total > 1<<20 || len(w.pending)+len(data) > 1<<20 {
		w.cancel()
		return 0, errors.New("provider output limit")
	}
	w.pending = append(w.pending, data...)
	for {
		index := bytes.IndexByte(w.pending, '\n')
		if index < 0 {
			break
		}
		line := bytes.Clone(w.pending[:index])
		w.pending = w.pending[index+1:]
		select {
		case w.lines <- line:
		default:
			w.cancel()
			return 0, errors.New("provider message limit")
		}
	}
	return len(data), nil
}

// complete runs only after Wait has joined stdout copying and the dialogue has
// joined. A passing goal is provisional until every final frame is validated;
// another response or a truncated frame must never contradict it silently.
func (w *codexGoalOutput) complete() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.pending) != 0 {
		return false
	}
	for {
		select {
		case line := <-w.lines:
			envelope, err := codexGoalObject(line)
			if err != nil || !codexGoalNotification(envelope) {
				return false
			}
		default:
			return true
		}
	}
}

func codexGoalNotification(envelope map[string]json.RawMessage) bool {
	var method string
	if json.Unmarshal(envelope["method"], &method) != nil || method == "" {
		return false
	}
	for _, key := range []string{"id", "result", "error"} {
		if _, found := envelope[key]; found {
			return false
		}
	}
	if params, present := envelope["params"]; present {
		params = bytes.TrimSpace(params)
		if len(params) == 0 || (params[0] != '{' && params[0] != '[') {
			return false
		}
	}
	return true
}

// CodexGoalCleanupError refuses resume when the helper's process group may
// remain. It retains no provider output, environment values or paths.
type CodexGoalCleanupError struct{}

func (*CodexGoalCleanupError) Error() string {
	return "Codex goal helper cleanup could not be verified; nothing was launched"
}

func runCodexGoal(program string, args []string, cwd string, env map[string]string, thread string) CodexGoalResult {
	return runCodexGoalWithRunner(program, args, cwd, env, thread, inputdelivery.RunProbeAndReap)
}

// The per-call runner seam exercises cleanup refusals without leaving a helper
// behind or replacing the production runner process-wide.
// Cleanup-refusal tests must inject through runCodexGoalWithRunner per call without process-wide overrides.
func runCodexGoalWithRunner(program string, args []string, cwd string, env map[string]string, thread string, run func(*exec.Cmd) (error, error)) CodexGoalResult {
	ctx, cancel := context.WithTimeout(context.Background(), CodexGoalExchangeTimeout+CodexGoalExitTimeout)
	defer cancel()
	// Experimental: codex app-server hosts the documented thread/goal/get
	// method, replacing AD's Codex-database reads. Approved by horde_dev_pgm,
	// 2026-12-19 (#horde ts 1797670372.606079), under the User's delegation of
	// 2026-12-18 20:33 PT (b.xdb Q1). If Codex changes it, the goal check fails:
	// Codex resumes get resume_goal and stay pending for a person.
	// The helper alone enables Goals. A paused goal with Goals off in the
	// pane's config still needs a person, even when that pane has no dialog.
	// Managed requirements can force Goals off; lookup errors fail safe too.
	command := inputdelivery.ExactProbeCommand(ctx, program, args, env)
	command.Dir = cwd
	stdin, err := command.StdinPipe()
	if err != nil {
		return codexGoalExcluded("rpc_start")
	}
	defer stdin.Close()
	output := &codexGoalOutput{lines: make(chan []byte, 64), cancel: cancel}
	command.Stdout = output
	stderr := &inputdelivery.ProbeOutput{Limit: 64 << 10}
	command.Stderr = stderr
	done := make(chan struct{})
	joined := make(chan struct{})
	result := make(chan CodexGoalResult, 1)
	go func() {
		defer close(joined)
		exchangeCtx, stop := context.WithTimeout(ctx, CodexGoalExchangeTimeout)
		defer stop()
		goal := codexGoalDialogue(exchangeCtx, stdin, output.lines, thread)
		_ = stdin.Close()
		result <- goal
		// EOF requests normal shutdown; the exit allowance belongs to this call.
		timer := time.NewTimer(CodexGoalExitTimeout)
		defer timer.Stop()
		select {
		case <-done:
		case <-ctx.Done():
		case <-timer.C:
			cancel()
		}
	}()
	runErr, cleanupErr := run(command)
	close(done)
	cancel()
	_ = stdin.Close()
	<-joined
	goal := <-result
	if cleanupErr != nil {
		return CodexGoalResult{Fatal: &CodexGoalCleanupError{}}
	}
	if !output.complete() {
		return codexGoalExcluded("rpc_trailing")
	}
	if goal.Reason != "" {
		return goal
	}
	if runErr != nil || stderr.Err() != nil {
		return codexGoalExcluded("rpc_exit")
	}
	return goal
}

func codexGoalDialogue(ctx context.Context, stdin io.Writer, lines <-chan []byte, thread string) CodexGoalResult {
	write := func(id int, method string, params any) error {
		request := map[string]any{"method": method, "params": params}
		if id != 0 {
			request["id"] = id
		}
		return json.NewEncoder(stdin).Encode(request)
	}
	read := func(id int) (json.RawMessage, error) {
		for count := 0; count < 64; count++ {
			var raw []byte
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case raw = <-lines:
			}
			envelope, err := codexGoalObject(raw)
			if err != nil {
				return nil, errors.New("invalid provider response")
			}
			if _, found := envelope["method"]; found {
				if !codexGoalNotification(envelope) {
					return nil, errors.New("invalid provider notification")
				}
				continue
			}
			var got int
			if json.Unmarshal(envelope["id"], &got) != nil || got != id {
				return nil, errors.New("provider response identity")
			}
			if _, found := envelope["error"]; found {
				return nil, errors.New("provider RPC error")
			}
			result, found := envelope["result"]
			if !found || bytes.Equal(bytes.TrimSpace(result), []byte("null")) {
				return nil, errors.New("missing provider result")
			}
			return result, nil
		}
		return nil, errors.New("provider message limit")
	}
	if write(1, "initialize", map[string]any{"clientInfo": map[string]string{"name": "agent_director", "version": "1"}}) != nil {
		return codexGoalExcluded("rpc_write")
	}
	initial, err := read(1)
	if err != nil {
		return codexGoalExcluded("rpc_initialize")
	}
	initialization, err := codexGoalObject(initial)
	var userAgent string
	if err != nil || json.Unmarshal(initialization["userAgent"], &userAgent) != nil || userAgent == "" {
		return codexGoalExcluded("rpc_initialize")
	}
	if write(0, "initialized", map[string]any{}) != nil || write(2, "thread/goal/get", map[string]string{"threadId": thread}) != nil {
		return codexGoalExcluded("rpc_write")
	}
	raw, err := read(2)
	if err != nil {
		return codexGoalExcluded("rpc_get")
	}
	result, err := codexGoalObject(raw)
	if err != nil {
		return codexGoalExcluded("rpc_result")
	}
	goal, found := result["goal"]
	if !found {
		return codexGoalExcluded("rpc_result")
	}
	if bytes.Equal(bytes.TrimSpace(goal), []byte("null")) {
		return CodexGoalResult{Cause: "no_goal"}
	}
	value, err := codexGoalObject(goal)
	var goalThread, status string
	if err != nil || json.Unmarshal(value["threadId"], &goalThread) != nil || goalThread != thread ||
		json.Unmarshal(value["status"], &status) != nil {
		return codexGoalExcluded("rpc_result")
	}
	switch status {
	case "active", "budgetLimited", "complete":
		return CodexGoalResult{Cause: "goal_" + status}
	case "paused", "blocked", "usageLimited":
		return codexGoalExcluded("goal_" + status)
	default:
		return codexGoalExcluded("goal_unknown")
	}
}

// Reject duplicate authority-bearing members, scalars and trailing input;
// additive fields remain compatible with newer stable provider responses.
func codexGoalObject(raw []byte) (map[string]json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return nil, errors.New("invalid provider object")
	}
	result := make(map[string]json.RawMessage)
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, errors.New("invalid provider member")
		}
		key, ok := token.(string)
		if !ok {
			return nil, errors.New("invalid provider member")
		}
		if _, duplicate := result[key]; duplicate {
			return nil, errors.New("duplicate provider member")
		}
		var value json.RawMessage
		if decoder.Decode(&value) != nil {
			return nil, errors.New("invalid provider value")
		}
		result[key] = value
	}
	if token, err = decoder.Token(); err != nil || token != json.Delim('}') {
		return nil, errors.New("invalid provider object")
	}
	if _, err = decoder.Token(); err != io.EOF {
		return nil, errors.New("trailing provider data")
	}
	return result, nil
}
