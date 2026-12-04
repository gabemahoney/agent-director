package api

import (
	"bytes"
	"encoding/json"
	"os"

	"github.com/gabemahoney/agent-director/internal/store"
)

// claudeTranscriptEndsTurn recognizes only the qualified 2.1.335 terminal
// producers. A synthetic error alone is not a query-end protocol. Prompt ID,
// main-chain links, complete bounded records and the final structural shape
// must all agree. No error prose or terminal screen content is interpreted.
func claudeTranscriptEndsTurn(t store.ClaudeTurnSample) bool {
	f, before := openTurnTranscript(t.SessionID, t.JSONLPath)
	if f == nil {
		return false
	}
	defer f.Close()
	if before.Mode().Perm()&0444 == 0 {
		return false
	}
	start := max(before.Size()-maxTurnEndTail, 0)
	data := make([]byte, before.Size()-start)
	if n, err := f.ReadAt(data, start); err != nil || n != len(data) {
		return false
	}
	after, err := f.Stat()
	pathNow, pathErr := os.Lstat(t.JSONLPath)
	if err != nil || pathErr != nil || !os.SameFile(before, pathNow) || after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		return false
	}
	if start > 0 {
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			return false
		}
		data = data[i+1:]
	}
	if len(data) == 0 || data[len(data)-1] != '\n' {
		return false
	}
	lines := bytes.Split(data[:len(data)-1], []byte{'\n'})
	promptIndex := -1
	for i, line := range lines {
		// History outside this prompt's ancestry is irrelevant, including
		// old versions, compaction and unrelated branches. Decode only the
		// identity here; fully qualify the selected turn below.
		var identity struct {
			Type     string
			PromptID string `json:"promptId"`
		}
		if json.Unmarshal(line, &identity) == nil && identity.Type == "user" && identity.PromptID == t.PromptID {
			if promptIndex != -1 {
				return false // duplicate correlated prompts leave the branch ambiguous
			}
			promptIndex = i
		}
	}
	if promptIndex == -1 {
		return false
	}
	var last *claudeTurnLine
	var checkpoint string
	seen := map[string]bool{}
	for i, line := range lines[promptIndex:] {
		var r claudeTurnLine
		if len(line) == 0 || json.Unmarshal(line, &r) != nil {
			return false
		}
		if r.Session != "" && r.Session != t.SessionID || r.SessionSnake != "" && r.SessionSnake != t.SessionID {
			return false
		}
		switch r.Type {
		case "last-prompt":
			checkpoint = r.Leaf
			continue
		case "mode", "permission-mode", "atis-latch", "queue-operation", "file-history-snapshot", "ai-title", "cost-state", "progress":
			continue
		case "user", "assistant", "attachment", "system":
		default:
			return false
		}
		if r.Sidechain == nil || *r.Sidechain || r.AgentID != "" {
			return false
		}
		if r.Version != "2.1.335" || r.Session != t.SessionID || r.UUID == "" || seen[r.UUID] {
			return false
		}
		seen[r.UUID] = true
		if i == 0 {
			// The prompt's parent may lie before our bounded window. Its
			// own identity, not a timestamp or a count of user rows, binds it.
			if r.toolResult() {
				return false
			}
			last = &r
			continue
		}
		if r.Parent != last.UUID || r.Type == "user" && r.PromptID != "" && !r.toolResult() {
			return false
		}
		if r.Type == "system" {
			return false
		} // compaction/rewind is unqualified
		last = &r
	}
	return last != nil && (checkpoint == "" || checkpoint == last.UUID) && last.terminal()
}

type claudeTurnLine struct {
	Type, UUID, Version string
	Parent              string          `json:"parentUuid"`
	Session             string          `json:"sessionId"`
	SessionSnake        string          `json:"session_id"`
	Sidechain           *bool           `json:"isSidechain"`
	AgentID             string          `json:"agentId"`
	PromptID            string          `json:"promptId"`
	Leaf                string          `json:"leafUuid"`
	APIError            bool            `json:"isApiErrorMessage"`
	ErrorCode           string          `json:"apiError"`
	Status              json.RawMessage `json:"apiErrorStatus"`
	NoTool              bool            `json:"failedResponseHadNoToolCall"`
	Message             struct {
		Role, Model string
		Stop        string `json:"stop_reason"`
		Usage       map[string]json.RawMessage
		Content     json.RawMessage
	}
}

func (r claudeTurnLine) toolResult() bool {
	var blocks []struct{ Type string }
	if json.Unmarshal(r.Message.Content, &blocks) != nil {
		return false
	}
	for _, c := range blocks {
		if c.Type == "tool_result" {
			return true
		}
	}
	return false
}

func (r claudeTurnLine) terminal() bool {
	if r.Type != "assistant" || !r.APIError || !r.NoTool || len(r.Status) != 0 ||
		(r.ErrorCode != "prompt_too_long" && r.ErrorCode != "autocompact_thrashing") ||
		r.Message.Role != "assistant" || r.Message.Model != "<synthetic>" || r.Message.Stop != "stop_sequence" || len(r.Message.Content) == 0 {
		return false
	}
	var blocks []struct{ Type string }
	if json.Unmarshal(r.Message.Content, &blocks) != nil || len(blocks) == 0 {
		return false
	}
	for _, c := range blocks {
		if c.Type != "text" {
			return false
		}
	}
	for _, key := range []string{"input_tokens", "output_tokens", "cache_creation_input_tokens", "cache_read_input_tokens"} {
		var n int64
		raw, ok := r.Message.Usage[key]
		if !ok || bytes.Equal(raw, []byte("null")) || json.Unmarshal(raw, &n) != nil || n != 0 {
			return false
		}
	}
	for _, raw := range r.Message.Usage {
		var v any
		if json.Unmarshal(raw, &v) != nil || !claudeZeroUsage(v) {
			return false
		}
	}
	return true
}

func claudeZeroUsage(v any) bool {
	switch v := v.(type) {
	case nil:
		return true
	case float64:
		return v == 0
	case map[string]any:
		for _, child := range v {
			if !claudeZeroUsage(child) {
				return false
			}
		}
		return true
	}
	return false
}
