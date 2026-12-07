// Package helptext owns the pure serialization shared by CLI help and MCP
// instructions. It performs no configuration, store or process access.
package helptext

import (
	"encoding/json"
	"strings"

	api "github.com/gabemahoney/agent-director/pkg/api"
)

// Marshal returns the canonical JSON envelope without its stdout terminator.
// Codex's additionalContext retains this exact, unterminated representation.
func Marshal(verbs []api.VerbSummary) ([]byte, error) {
	return json.Marshal(struct {
		Verbs []api.VerbSummary `json:"verbs"`
	}{Verbs: verbs})
}

// MarshalVerb returns detailed CLI help as one JSON object without a newline.
// CLI adapters must reuse it to keep parameter spelling and positional syntax
// consistent while leaving top-level help and MCP instructions unchanged.
func MarshalVerb(verb api.VerbHelp) ([]byte, error) {
	type paramHelp struct {
		api.VerbHelpParam
		Flag   *string `json:"flag"`
		Syntax string  `json:"syntax,omitempty"`
	}
	params := make([]paramHelp, 0, len(verb.Params))
	for _, p := range verb.Params {
		flag := "--" + strings.ReplaceAll(p.Name, "_", "-")
		param := paramHelp{VerbHelpParam: p, Flag: &flag}
		// spawn takes this parameter after a separator; make-template's
		// parameter of the same name is a real --agent-args flag.
		if verb.Name == "spawn" && p.Name == "agent_args" {
			param.Flag = nil
			param.Syntax = "-- <agent_args...>"
		}
		params = append(params, param)
	}
	return json.Marshal(struct {
		Name        string      `json:"name"`
		Description string      `json:"description"`
		Params      []paramHelp `json:"params"`
	}{Name: verb.Name, Description: verb.Description, Params: params})
}

// Plain returns the complete plain CLI output, including its final newline.
func Plain() (string, error) {
	verbs, err := api.Help()
	if err != nil {
		return "", err
	}
	b, err := Marshal(verbs)
	if err != nil {
		return "", err
	}
	return string(b) + "\n", nil
}
