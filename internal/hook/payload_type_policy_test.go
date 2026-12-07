package hook

import (
	"reflect"
	"strings"
	"testing"
)

// These two lists also drive the external behavioral tables (b.3mx) for fields
// decoded by the shared wire type; Claude-only fields have separate coverage below.
// SR-5.1 closes the strict classifier list; other Claude fields are absent
// when non-string. Keep additions coupled to their behavioral coverage.
var StrictPayloadFieldsForTest = []string{
	"hook_event_name", "event_name", "tool_name", "reason", "matcher",
	"endReason", "transcript_path", "agent_id", "notification_type", "tool_use_id",
}

var ClaudeLenientPayloadFieldsForTest = []string{
	"session_id", "source", "origin", "turn_id", "prompt", "file_path",
}

// ClaudeOnlyPayloadFieldsForTest maps Go names ignored by the shared wire type
// to Claude's wire names. TestClaudePromptID covers tolerant Claude decoding and
// Codex/Cursor treating prompt_id as unknown, outside the b.3mx shared-field tables.
var ClaudeOnlyPayloadFieldsForTest = map[string]string{
	"PromptID": "prompt_id",
}

// TestPayloadFieldsHaveTypePolicy guards new shared decode fields against
// silently extending Claude's fail-on-wrong-type list again (b.3mx).
func TestPayloadFieldsHaveTypePolicy(t *testing.T) {
	policies := map[string]string{}
	for policy, fields := range map[string][]string{
		"strict classifier": StrictPayloadFieldsForTest,
		"Claude lenient":    ClaudeLenientPayloadFieldsForTest,
	} {
		for _, name := range fields {
			if previous, ok := policies[name]; ok {
				t.Errorf("field %q has duplicate policies: %s and %s", name, previous, policy)
			}
			policies[name] = policy
		}
	}
	var walk func(reflect.Type)
	walk = func(typ reflect.Type) {
		for i := 0; i < typ.NumField(); i++ {
			field := typ.Field(i)
			if field.Anonymous {
				embedded := field.Type
				if embedded.Kind() == reflect.Pointer {
					embedded = embedded.Elem()
				}
				if embedded.Kind() == reflect.Struct {
					walk(embedded)
					continue
				}
			}
			name := strings.Split(field.Tag.Get("json"), ",")[0]
			if wire, ok := ClaudeOnlyPayloadFieldsForTest[field.Name]; ok {
				if name != "-" || wire == "" || wire == "-" {
					t.Errorf("Claude-only payload field %s needs json:\"-\" and an explicit Claude wire name", field.Name)
				}
				if policy, shared := policies[wire]; shared {
					t.Errorf("Claude-only payload field %s wire %q also has shared policy %s", field.Name, wire, policy)
				}
				continue
			}
			if _, ok := policies[name]; name == "-" || !ok {
				t.Errorf("payload field %s (json %q) needs an SR-5.1 strict, Claude lenient or explicit Claude-only policy and behavioral coverage", field.Name, name)
			}
		}
	}
	walk(reflect.TypeOf(payload{}))
}
