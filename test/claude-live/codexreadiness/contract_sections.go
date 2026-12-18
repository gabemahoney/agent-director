package codexreadiness

import (
	"bytes"
	"fmt"
	"strings"
	"unicode/utf8"
)

const callerContractPath = "docs/caller-contract.md"

// This classification belongs to the v37 oracle. Retaining a future scoped
// profile must retain its selector and classification if their semantics change.
// New readiness cases and prose moved into excluded sections require review of
// this table against phase.go, validate.go, startup.go and ResultMatches.
// Keep whole sections, including shared-agent rules, rather than Codex sentences.
var contractSectionsV37 = []struct {
	Heading string
	Include bool
	Reason  string
}{
	{"Guarding an action with a row version", true, "Omitted guards preserve ordinary send/kill behavior (phase.go, startup.go)."},
	{"CLI arguments", true, "Start and input arguments (phase.go)."},
	{"Bounded recovery on state reads", true, "Readiness and liveness observations (validate.go)."},
	{"Delivery Setting", true, "Claude seed templates (setup.go)."},
	{"Busy-send coverage", true, "Shared resume/reuse conversation rules (phase.go, validate.go)."},
	{"Busy-send options", true, "Includes shared Launch end, resume and reuse guarantees (validate.go)."},
	{"Notes", false, "The kit does not read or write Notes."},
	{"Reading many agents", true, "Selected state/provenance observations (startup.go)."},
	{"Sweep results", true, "Recovery and cleanup observations (startup.go)."},
	{"Failure reasons", true, "Observation provenance (validate.go)."},
	{"Confirmations", true, "Lifecycle and process proof (validate.go)."},
	{"Pending rows and startup screens", true, "Readiness, exclusions and input authority (startup.go)."},
	{"Experimental context fullness", false, "The kit does not measure context usage."},
	{"Family reporting limits", false, "The kit does not qualify family reporting."},
	{"A Codex turn that ends in an error", true, "Turn-error input guards (ResultMatches)."},
	{"State change time", true, "State observation timing (validate.go)."},
	{"Needs-intelligence and idle-screen rows", true, "Lifecycle evidence is independent of display state."},
	{"Ordinary text submission", true, "First-read path and send-result oracle (ResultMatches)."},
	{"Manual input ownership", true, "Separate Enter and inspected input (phase.go)."},
	{"Transcript recovery", true, "Saved/no-session lifecycle alternatives (validate.go)."},
	{"Cursor operation boundaries", false, "The kit launches no Cursor sessions."},
	{"When pause cannot confirm exit", true, "Pause and cleanup proof (validate.go)."},
	{"When a Codex agent exits", true, "Exit before resume or reuse (validate.go)."},
	{"Launch size and representation", true, "Start/template representation (phase.go)."},
	{"Spawn and template input refusals", true, "Start capability and argument boundaries (startup.go)."},
	{"Permission relay", true, "Input and pane-inspection guards (phase.go)."},
}

// callerContractSectionsV37 selects exact bytes, in document order. Classify
// every top-level section so a new section cannot silently escape review.
// The preamble is included because it owns shared retry/cleanup/input rules.
func callerContractSectionsV37(doc []byte) ([]byte, error) {
	if !utf8.Valid(doc) || !bytes.HasPrefix(doc, []byte("# Caller contract\n")) {
		return nil, fmt.Errorf("invalid caller contract title or encoding")
	}
	rules := make(map[string]bool, len(contractSectionsV37))
	for _, section := range contractSectionsV37 {
		rules[section.Heading] = section.Include
	}
	seen := make(map[string]bool, len(rules))
	selected := []byte("codex-readiness-caller-contract-sections-v37\n")
	include := true
	var fence byte
	fenceSize := 0
	previous := ""
	for i, line := range bytes.SplitAfter(doc, []byte("\n")) {
		text := strings.TrimSuffix(string(line), "\n")
		indent := len(text) - len(strings.TrimLeft(text, " "))
		trimmed := text[indent:]
		marker, size := byte(0), 0
		if indent <= 3 && len(trimmed) > 0 && (trimmed[0] == '`' || trimmed[0] == '~') {
			marker = trimmed[0]
			for size < len(trimmed) && trimmed[size] == marker {
				size++
			}
		}
		if fence != 0 {
			if marker == fence && size >= fenceSize && strings.TrimSpace(trimmed[size:]) == "" {
				fence = 0
			}
		} else if size >= 3 {
			if marker == '`' && strings.Contains(trimmed[size:], "`") {
				return nil, fmt.Errorf("ambiguous caller contract fence")
			}
			fence, fenceSize = marker, size
		} else if indent <= 3 {
			if strings.HasPrefix(trimmed, "## ") {
				heading := strings.TrimPrefix(trimmed, "## ")
				var known bool
				include, known = rules[heading]
				if !known || seen[heading] {
					return nil, fmt.Errorf("unclassified or duplicate caller contract section %q", heading)
				}
				seen[heading] = true
			} else if strings.HasPrefix(trimmed, "# ") && i != 0 || strings.HasPrefix(trimmed, "##\t") || strings.TrimSpace(trimmed) == "##" {
				return nil, fmt.Errorf("ambiguous caller contract heading %q", trimmed)
			} else if previous != "" && trimmed != "" && (strings.Trim(trimmed, "=") == "" || strings.Trim(trimmed, "-") == "") {
				return nil, fmt.Errorf("ambiguous caller contract setext heading")
			}
		}
		if include {
			selected = append(selected, line...)
		}
		previous = strings.TrimSpace(text)
	}
	if fence != 0 {
		return nil, fmt.Errorf("unterminated caller contract fence")
	}
	for _, section := range contractSectionsV37 {
		if !seen[section.Heading] {
			return nil, fmt.Errorf("missing caller contract section %q", section.Heading)
		}
	}
	return selected, nil
}
