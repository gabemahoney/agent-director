package codexreadiness

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/gabemahoney/agent-director/test/claude-live/runner"
)

var ErrMissing = errors.New("required evidence unavailable")

type Message struct {
	Text   string    `json:"text"`
	At     time.Time `json:"at"`
	Offset int       `json:"offset"`
}

type Transcript struct {
	Session         string    `json:"session"`
	Users           []Message `json:"users"`
	Assistant       []Message `json:"assistant"`
	TurnStarts      int       `json:"turn_starts"`
	CompletedTurns  int       `json:"completed_turns"`
	Completed       bool      `json:"completed"`
	CompletedOffset int       `json:"completed_offset"`
}

// ParseRollout attributes evidence to its recorded provider. It does not change
// the product's independent native-input version eligibility. event_msg and
// response_item are parallel representations of a logical user message; their
// projections must agree when both exist, and are never added together.
func ParseRollout(data []byte, baseline int, session, cwd string, provider ...string) (Transcript, error) {
	version := strings.TrimPrefix(CodexVersion, "codex-cli ")
	if len(provider) > 0 {
		version = provider[0]
	}
	out := Transcript{Session: session}
	if len(data) == 0 {
		return out, ErrMissing
	}
	if baseline < 0 || baseline > len(data) || (baseline > 0 && data[baseline-1] != '\n') {
		return out, errors.New("invalid rollout byte boundary")
	}
	var eventUsers, responseUsers []Message
	scan := bufio.NewScanner(bytes.NewReader(data))
	scan.Buffer(make([]byte, 4096), 4<<20)
	offset, line := 0, 0
	for scan.Scan() {
		raw := scan.Bytes()
		var r struct {
			Type      string    `json:"type"`
			Timestamp time.Time `json:"timestamp"`
			Payload   struct {
				ID          string `json:"id"`
				CWD         string `json:"cwd"`
				Version     string `json:"cli_version"`
				Type        string `json:"type"`
				Role        string `json:"role"`
				Message     string `json:"message"`
				LastMessage string `json:"last_agent_message"`
				Content     []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
				Metadata struct {
					Kinds []string `json:"content_item_kinds"`
				} `json:"internal_chat_message_metadata_passthrough"`
			} `json:"payload"`
		}
		if json.Unmarshal(raw, &r) != nil {
			return out, errors.New("malformed rollout record")
		}
		if line == 0 && (r.Type != "session_meta" || r.Payload.ID != session || r.Payload.CWD != cwd || r.Payload.Version != version) {
			return out, errors.New("rollout session/version/cwd mismatch")
		}
		if offset >= baseline && line > 0 {
			p := r.Payload
			if r.Type == "event_msg" {
				switch p.Type {
				case "task_started":
					out.TurnStarts++
				case "user_message":
					eventUsers = append(eventUsers, Message{p.Message, r.Timestamp, offset})
				case "agent_message":
					out.Assistant = append(out.Assistant, Message{p.Message, r.Timestamp, offset})
				case "task_complete":
					out.CompletedTurns++
					out.Completed = true
					out.CompletedOffset = offset
					if p.LastMessage != "" {
						out.Assistant = append(out.Assistant, Message{p.LastMessage, r.Timestamp, offset})
					}
				}
			}
			if r.Type == "response_item" && p.Type == "message" && p.Role == "user" {
				userText := false
				for _, k := range p.Metadata.Kinds {
					if k == "user.text" {
						userText = true
					}
				}
				if userText {
					var text strings.Builder
					for _, block := range p.Content {
						if block.Type != "input_text" {
							return out, errors.New("unsupported user content in rollout")
						}
						text.WriteString(block.Text)
					}
					responseUsers = append(responseUsers, Message{text.String(), r.Timestamp, offset})
				}
			}
		}
		offset += len(raw) + 1
		line++
	}
	if err := scan.Err(); err != nil {
		return out, err
	}
	if len(eventUsers) > 0 && len(responseUsers) > 0 {
		if len(eventUsers) != len(responseUsers) {
			return out, errors.New("rollout user representations disagree")
		}
		for i := range eventUsers {
			if eventUsers[i].Text != responseUsers[i].Text {
				return out, errors.New("rollout user representations differ")
			}
		}
	}
	out.Users = eventUsers
	if len(eventUsers) == 0 {
		out.Users = responseUsers
	}
	if data[len(data)-1] != '\n' {
		return out, ErrMissing
	}
	return out, nil
}

func rolloutDelta(root string, c Campaign, capture Capture, baseline *Capture) (Transcript, error) {
	if capture.RolloutAbsent || capture.RolloutRef == "" {
		return Transcript{}, ErrMissing
	}
	b, err := runner.Read(root, capture.RolloutRef)
	if err != nil {
		return Transcript{}, err
	}
	boundary := 0
	if baseline != nil {
		if baseline.Identity.Session == "" || baseline.Identity.Session != capture.Identity.Session || baseline.RolloutRef == "" {
			return Transcript{}, errors.New("resume lacks matching retained rollout baseline")
		}
		prefix, err := runner.Read(root, baseline.RolloutRef)
		if err != nil {
			return Transcript{}, err
		}
		if !bytes.HasPrefix(b, prefix) {
			return Transcript{}, errors.New("resumed rollout prefix changed")
		}
		boundary = len(prefix)
	}
	return ParseRollout(b, boundary, capture.Identity.Session, c.CWD, codexRelease(c))
}

func VerifyWholeInput(root string, campaign Campaign, c Case) error {
	t, err := rolloutDelta(root, campaign, c.After, c.Baseline)
	if err != nil && !isMissing(err) {
		return err
	}
	return errors.Join(err, verifyTranscriptInput(t, c))
}

func verifyTranscriptInput(t Transcript, c Case) error {
	if t.TurnStarts > 1 || t.CompletedTurns > 1 {
		return errors.New("unexpected additional model turn in a one-prompt fixture")
	}
	if len(t.Users) == 0 {
		return ErrMissing
	}
	if len(t.Users) != 1 || t.Users[0].Text != c.Prompt {
		return errors.New("first input was duplicated, split, truncated or joined")
	}
	if !t.Completed {
		return ErrMissing
	}
	if t.CompletedOffset <= t.Users[0].Offset {
		return errors.New("turn completion precedes its First Input")
	}
	if c.Kind == "resume" {
		if len(t.Assistant) == 0 {
			return ErrMissing
		}
		reply := t.Assistant[len(t.Assistant)-1]
		if reply.Offset <= t.Users[0].Offset || reply.Offset > t.CompletedOffset || c.Nonce == "" || strings.TrimSpace(reply.Text) != c.Nonce {
			return errors.New("completed resumed reply did not remember the seed word")
		}
	}
	return nil
}

// checkWholeInputThroughExit closes a one-prompt fixture at its final retained
// boundary. Ended must extend After byte-for-byte and still contain exactly the
// expected completed input/turn; later controls may not adopt extra activity as
// baseline history. This validates evidence only and never changes send counts.
// Future one-prompt cases and tests must reuse this rather than adding another
// through-exit transcript check.
func checkWholeInputThroughExit(l Loaded, c Case) error {
	bindingErr := errors.Join(checkCaptureBinding(l, c.After), checkCaptureBinding(l, c.Ended))
	problems := []error{bindingErr, checkWholeInput(l, c), checkCaptureEvidence(l, c.Ended)}
	after, afterErr := l.read(c.After.RolloutRef)
	ended, endedErr := l.read(c.Ended.RolloutRef)
	problems = append(problems, afterErr, endedErr)
	if bindingErr == nil && afterErr == nil && endedErr == nil && !bytes.HasPrefix(ended, after) {
		problems = append(problems, errors.New("ended fixture rollout no longer preserves its completed-input prefix"))
	}
	a, b := c.After.Identity, c.Ended.Identity
	if bindingErr == nil && (!a.SameStart(b) || a.Session != b.Session || a.Transcript != b.Transcript) {
		problems = append(problems, errors.New("ended fixture changed its Start/session/transcript"))
	}
	if a.Session == "" || b.Session == "" || a.Transcript == "" || b.Transcript == "" {
		problems = append(problems, ErrMissing)
	}
	t, err := checkedRollout(l, c, c.Ended)
	problems = append(problems, err, verifyTranscriptInput(t, c))
	return errors.Join(problems...)
}
