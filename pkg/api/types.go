package api

import "github.com/gabemahoney/agent-director/internal/spawn"

// VerbSummary is the per-verb shape returned by Help. It is the public
// projection of manifest.VerbDef restricted to the two fields the help
// output exposes. JSON tags are lowercase to match SRD §12.3 conventions.
type VerbSummary struct {
	// Name is the canonical CLI/MCP verb name (e.g. "spawn", "send-keys").
	Name string `json:"name"`
	// Description is the one-line verb description from the manifest.
	Description string `json:"description"`
}

// VerbHelp is the static manifest metadata returned by HelpVerb.
// Params is a fresh slice in manifest order, empty rather than nil.
type VerbHelp struct {
	// Name is the canonical verb name from the manifest.
	Name string `json:"name"`
	// Description is the verb description from the manifest.
	Description string `json:"description"`
	// Params is a fresh parameter slice in manifest order; empty rather than
	// nil.
	Params []VerbHelpParam `json:"params"`
}

// VerbHelpParam describes a verb parameter without imposing CLI syntax.
type VerbHelpParam struct {
	// Name is the parameter name from the manifest.
	Name string `json:"name"`
	// Type is the parameter's manifest type.
	Type string `json:"type"`
	// Required reports whether the manifest marks the parameter required.
	Required bool `json:"required"`
	// Description is the parameter description from the manifest.
	Description string `json:"description"`
}

// SpawnParams is the typed input for the spawn verb.
// Re-exported from internal/spawn so callers do not import internal/*.
type SpawnParams = spawn.SpawnParams

// Permissions holds the allow/deny/ask permission arrays for spawn.
// Re-exported from internal/spawn.
type Permissions = spawn.Permissions
