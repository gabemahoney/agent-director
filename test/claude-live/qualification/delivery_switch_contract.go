package qualification

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/gabemahoney/agent-director/test/claude-live/runner"
)

// DeliverySwitchContract is a named interpretation of the candidate's packaged
// contract. Digests describe the evidence read in this run, never a source pin.
type DeliverySwitchContract struct {
	Profile         string            `json:"profile"`
	Sections        map[string]string `json:"sections"`
	TypedCoverage   string            `json:"typed_coverage"`
	CoveredCoverage string            `json:"covered_coverage"`
	OmittedFields   []string          `json:"omitted_fields"`
	HeldClass       string            `json:"held_class"`
	FinalClass      string            `json:"final_class"`
	SwitchReason    string            `json:"switch_reason"`
	ResendSafe      bool              `json:"resend_safe"`
	RetryWith       string            `json:"retry_with"`
}

const DeliverySwitchProfile = "delivery-switch-v1"

// ParseDeliverySwitchContract reads only the sections interpreted by this
// profile. Wording and whitespace changes need no repin. A semantic change
// requires another named interpretation; v1 remains available for old captures.
func ParseDeliverySwitchContract(profile string, doc []byte) (DeliverySwitchContract, error) {
	c := DeliverySwitchContract{Profile: profile, Sections: map[string]string{}}
	if profile != DeliverySwitchProfile {
		return c, errors.New("unknown delivery-switch contract profile")
	}
	sections := map[string]string{}
	for _, heading := range []string{"## Delivery Setting", "### Typed Claude", "## Busy-send coverage", "### Launch end, resume and reuse", "### Message Results"} {
		section, err := deliveryContractSection(string(doc), heading)
		if err != nil {
			return c, err
		}
		sections[heading] = strings.Join(strings.Fields(section), " ")
		if heading != "### Message Results" {
			c.Sections[heading] = runner.Digest([]byte(section))
		} else {
			for _, line := range strings.Split(section, "\n") {
				if strings.HasPrefix(strings.TrimSpace(line), "| `not_started` |") || strings.HasPrefix(strings.TrimSpace(line), "| `held` |") {
					c.Sections[heading+"/"+strings.Trim(strings.TrimSpace(strings.Split(line, "|")[1]), "`")] = runner.Digest([]byte(line))
				}
			}
		}
	}
	coverage := sections["## Busy-send coverage"]
	match := regexp.MustCompile("choosing `busy_send` is `([^`]+)`; choosing `typed` is `([^`]+)`").FindStringSubmatch(coverage)
	if len(match) != 3 {
		return c, errors.New("candidate typed/covered mapping cannot be parsed")
	}
	c.CoveredCoverage, c.TypedCoverage = match[1], match[2]
	omits := regexp.MustCompile("An uncovered row omits (.*?)\\.").FindStringSubmatch(coverage)
	if len(omits) != 2 {
		return c, errors.New("candidate uncovered omission rule missing")
	}
	for _, token := range regexp.MustCompile("`([^`]+)`").FindAllStringSubmatch(omits[1], -1) {
		c.OmittedFields = append(c.OmittedFields, token[1])
	}
	launch := sections["### Launch end, resume and reuse"]
	switchRow := regexp.MustCompile("To `typed`, every never-handed-over Held Message ends Final `([^`]+)`, reason `([^`]+)`, `resend_safe: (true|false)`, `retry_with: ([^`]+)`").FindStringSubmatch(launch)
	if len(switchRow) != 5 {
		return c, errors.New("candidate switching-resume disposition cannot be parsed")
	}
	c.FinalClass, c.SwitchReason, c.ResendSafe, c.RetryWith = switchRow[1], switchRow[2], switchRow[3] == "true", switchRow[4]
	results := sections["### Message Results"]
	if !strings.Contains(results, "| `held` | `false` |") || !strings.Contains(results, "| `"+c.FinalClass+"` | `true` |") {
		return c, errors.New("candidate Held/Final Results rows absent")
	}
	c.HeldClass = "held"
	// These are semantic gates for v1, not document hashes. Never silently
	// reinterpret a changed rule using an older profile.
	if c.CoveredCoverage != "covered" || c.TypedCoverage != "not_covered" || c.FinalClass != "not_started" || c.SwitchReason != "delivery_switched" || !c.ResendSafe || c.RetryWith != "new_id" || strings.Join(c.OmittedFields, ",") != "agent_defaults,delivery,delivery_capabilities" {
		return c, errors.New("candidate semantics require a new delivery-switch profile")
	}
	for section, fragments := range map[string][]string{
		"## Delivery Setting":              {"overrides the Template", "never saved", "Template named by the latest spawn or reuse"},
		"### Typed Claude":                 {"Plain waiting `pause` types `/exit` and Enter"},
		"### Launch end, resume and reuse": {"same instance ID, cwd, session and transcript", "Saved Agent Defaults are dropped", "Agent Defaults resolve from the call over the recorded Template", "stays Held"},
	} {
		for _, fragment := range fragments {
			if !strings.Contains(sections[section], fragment) {
				return c, fmt.Errorf("candidate %s rule unavailable: %s", section, fragment)
			}
		}
	}
	return c, nil
}

func deliveryContractSection(doc, heading string) (string, error) {
	lines := strings.Split(doc, "\n")
	start := -1
	level := len(strings.SplitN(heading, " ", 2)[0])
	for i, line := range lines {
		if strings.TrimSpace(line) == heading {
			if start != -1 {
				return "", fmt.Errorf("duplicate contract section %s", heading)
			}
			start = i
		}
	}
	if start < 0 {
		return "", fmt.Errorf("missing contract section %s", heading)
	}
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		line := lines[i]
		n := len(line) - len(strings.TrimLeft(line, "#"))
		if n > 0 && n <= level && strings.HasPrefix(line[n:], " ") {
			end = i
			break
		}
	}
	return strings.Join(lines[start:end], "\n"), nil
}
