package spawn

import (
	"fmt"
	"slices"
)

// droidSettings holds the resolved model and only the Template's optional
// settings. The overlay uses this tuple after validation, never raw arguments.
type droidSettings struct {
	model         string
	effort        string
	autonomyLevel string
}

// validateDroidArgs checks both sources' forms before checking any values.
// Only a launch requires a model and checks its acceptance of the Effort.
// All Droid launches and Droid Template saves must use validateDroidArgs.
func validateDroidArgs(r *Resolved, launch bool) error {
	templateArgs := r.droidTemplateArgs
	if !launch {
		templateArgs = r.AgentArgs
	}
	settings, err := readDroidArgs(templateArgs, true)
	if err != nil {
		return err
	}
	if launch && r.InheritedArgsAgent == "" {
		// A supplied list replaces even the Template's model. In particular,
		// an explicit empty list leaves the launch without a model.
		call, err := readDroidArgs(r.AgentArgs, false)
		if err != nil {
			return err
		}
		settings.model = call.model
	}
	if launch && settings.model == "" {
		return fmt.Errorf("%w: agent droid requires --model ID; supply exactly one explicit subscription model", ErrModelMissing)
	}
	if err := settings.validate(launch); err != nil {
		return err
	}
	if launch {
		r.droidSettings = settings
		// Keep settings in the private overlay. The stored arguments stay
		// model-only, including when the entire list was inherited.
		if r.InheritedArgsAgent != "" {
			r.AgentArgs = []string{"--model", settings.model}
		}
	}
	return nil
}

// Droid launches and Template saves must use validate to check setting
// values, and launches must also use it to check model compatibility.
func (s droidSettings) validate(launch bool) error {
	switch s.effort {
	case "", "low", "medium", "high", "xhigh", "max":
	default:
		return &AgentSettingError{Setting: "effort", Reason: "unknown_value"}
	}
	switch s.autonomyLevel {
	case "", "off", "low", "medium", "high":
	default:
		return &AgentSettingError{Setting: "autonomy_level", Reason: "unknown_value"}
	}
	// Without an Effort the ID stays opaque. Never substitute a model.
	if !launch || s.effort == "" {
		return nil
	}
	accepted, listed := droidEfforts[s.model]
	if !listed {
		return &AgentSettingError{Setting: "effort", Reason: "acceptance_unknown"}
	}
	if !slices.Contains(accepted, s.effort) {
		return &AgentSettingError{Setting: "effort", Reason: "not_accepted_by_model"}
	}
	return nil
}

// droidEfforts is the supported subset of Droid 1.5.0's `droid exec --help`
// model details (t1.bhh.pg, artifacts/droid-1.5.0-effort-table.md). Refresh
// from that command when qualifying a new Droid version. Match canonical IDs
// exactly and keep listed models that accept none of these five Efforts.
// Model compatibility checks must use this table through droidSettings.validate.
var droidEfforts = map[string][]string{
	"auto":                       {},
	"claude-fable-5.1":           {"low", "medium", "high", "xhigh", "max"},
	"claude-fable-5":             {"low", "medium", "high", "xhigh", "max"},
	"claude-opus-5-5":            {"low", "medium", "high", "xhigh", "max"},
	"claude-opus-5-5-fast":       {"low", "medium", "high", "xhigh", "max"},
	"claude-opus-5":              {"low", "medium", "high", "xhigh", "max"},
	"claude-opus-5-fast":         {"low", "medium", "high", "xhigh", "max"},
	"claude-opus-4-8":            {"low", "medium", "high", "xhigh", "max"},
	"claude-opus-4-8-fast":       {"low", "medium", "high", "xhigh", "max"},
	"claude-opus-4-7":            {"low", "medium", "high", "xhigh", "max"},
	"claude-opus-4-6":            {"low", "medium", "high", "max"},
	"claude-opus-4-5-20251101":   {"low", "medium", "high"},
	"claude-sonnet-5":            {"low", "medium", "high", "xhigh", "max"},
	"claude-sonnet-4-6":          {"low", "medium", "high", "max"},
	"claude-sonnet-4-5-20250929": {"low", "medium", "high"},
	"claude-haiku-4-5-20251001":  {"low", "medium", "high"},
	"gpt-6-astra":                {"low", "medium", "high", "xhigh", "max"},
	"gpt-6.1-sol":                {"low", "medium", "high", "xhigh", "max"},
	"gpt-6.1-sol-ultrafast":      {"low", "medium", "high", "xhigh", "max"},
	"gpt-6-sol":                  {"low", "medium", "high", "xhigh", "max"},
	"gpt-6-sol-fast":             {"low", "medium", "high", "xhigh", "max"},
	"gpt-5.6-sol":                {"low", "medium", "high", "xhigh", "max"},
	"gpt-5.6-sol-fast":           {"low", "medium", "high", "xhigh", "max"},
	"gpt-6-luna":                 {"low", "medium", "high", "xhigh", "max"},
	"gpt-6-luna-fast":            {"low", "medium", "high", "xhigh", "max"},
	"gpt-5.6-luna":               {"low", "medium", "high", "xhigh", "max"},
	"gpt-5.6-terra":              {"low", "medium", "high", "xhigh", "max"},
	"gpt-5.5":                    {"low", "medium", "high", "xhigh"},
	"gpt-5.5-fast":               {"low", "medium", "high", "xhigh"},
	"gpt-5.5-pro":                {"medium", "high", "xhigh"},
	"gpt-5.4":                    {"low", "medium", "high", "xhigh"},
	"gpt-5.4-fast":               {"low", "medium", "high", "xhigh"},
	"gpt-5.4-mini":               {"low", "medium", "high", "xhigh"},
	"gpt-5.4-mini-fast":          {"low", "medium", "high", "xhigh"},
	"gpt-5.3-codex":              {"low", "medium", "high", "xhigh"},
	"gpt-5.3-codex-fast":         {"low", "medium", "high", "xhigh"},
	"gpt-5.2":                    {"low", "medium", "high", "xhigh"},
	"gemini-3.1-pro-preview":     {"low", "medium", "high"},
	"gemini-3.8-flash":           {"low", "medium", "high"},
	"gemini-3.7-flash":           {"low", "medium", "high"},
	"gemini-3.6-flash":           {"low", "medium", "high"},
	"gemini-3.5-flash":           {"low", "medium", "high"},
	"gemini-3-flash-preview":     {"low", "medium", "high"},
	"inkling":                    {"low", "medium", "high", "xhigh", "max"},
	"mistral-medium-3.5":         {"high"},
	"glm-5.3-flash":              {"low", "high", "max"},
	"glm-5.3":                    {"low", "high", "max"},
	"glm-5.2":                    {"high", "max"},
	"kimi-k3":                    {"low", "high", "max"},
	"qwen3.8-max":                {"low", "medium", "xhigh"},
	"nemotron-3-ultra":           {"high"},
	"deepseek-v4.1-flash":        {"low", "high", "max"},
	"deepseek-v4-flash-0731":     {"low", "high", "max"},
	"deepseek-v4-pro":            {"low", "high", "max"},
	"minimax-m3":                 {"high"},
	"muse-spark-1.2":             {"low", "medium", "high", "xhigh"},
	"grok-4.7":                   {"low", "medium", "high", "xhigh"},
	"grok-4.6":                   {"low", "medium", "high", "xhigh"},
	"grok-4.5":                   {"low", "medium", "high"},
	"minimax-m2.7":               {"high"},
}
