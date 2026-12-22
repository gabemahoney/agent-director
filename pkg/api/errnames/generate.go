//go:build ignore

// generate.go produces pkg/api/errnames/catalog.json from the canonical
// pkg/api/errnames.Catalog slice.
//
// Run via:
//
//	go generate ./pkg/api/errnames/...
//	make errnames-json
//
// The output schema is locked for downstream consumption (TS/Bun bindings):
//
//	[
//	  {"name": "ErrCwdMissing", "package": "spawn", "description": ""},
//	  ...
//	]
//
// - name        — the err_name string (matches Catalog[i].Name exactly).
// - package     — short package suffix of the error's origin package
//                 (e.g. "spawn", "store", "tmux", "config", "probe", "api",
//                 "clisetup", "adminapi", "errnames").
// - description — optional agent-neutral text from the catalog entry.
//                 Key is locked in schema.
//
// 2-space indent, trailing newline, deterministic across runs (Catalog
// slice order, not alphabetical).

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/gabemahoney/agent-director/pkg/api/errnames"
)

// entryOutput is the per-entry JSON shape.
type entryOutput struct {
	Name        string `json:"name"`
	Package     string `json:"package"`
	Description string `json:"description"`
}

// packageOf maps each err_name to the short package suffix of the package
// that declares its sentinel. A hand-maintained map is used because
// errors.New returns *errorString from the standard library — the type
// carries no package attribution that reflection can recover.
var packageOf = map[string]string{
	// internal/spawn
	"ErrCwdMissing":                 "spawn",
	"ErrCwdNotAPath":                "spawn",
	"ErrCwdNotFound":                "spawn",
	"ErrCwdNotADirectory":           "spawn",
	"ErrRelayModeInvalid":           "spawn",
	"ErrSpawnDeniedFlag":            "spawn",
	"ErrReservedEnvKey":             "spawn",
	"ErrExperimentalAgentDisabled":  "spawn",
	"ErrAgentCapabilityUnsupported": "spawn",
	"ErrModelMissing":               "spawn",
	"ErrAgentSettingRefused":        "spawn",
	"ErrHostCredentialMissing":      "spawn",
	"ErrPermissionRulesRefused":     "spawn",
	"ErrLaunchGuardRefused":         "spawn",
	"ErrAgentMissing":               "spawn",
	"ErrAgentInvalid":               "spawn",
	"ErrAgentArgsMismatch":          "spawn",
	"ErrPermissionsUnsupported":     "spawn",
	"ErrInstanceIdCollision":        "spawn",
	"ErrTmuxSessionNameEmpty":       "spawn",
	"ErrTmuxSessionNameInvalid":     "spawn",
	"ErrTmuxSessionNameTooLong":     "spawn",

	// internal/store
	"ErrSpawnNotFound":             "store",
	"ErrNoOpenPermissionRequest":   "store",
	"ErrAlreadyDecided":            "store",
	"ErrPermissionRequestNotFound": "store",
	"ErrAmbiguousRequest":          "store",
	"ErrStoreBusy":                 "store",

	// internal/tmux
	// ErrTmuxListPanesFailed is intentionally absent: the pane listing is
	// called (SR-3.7), but its failures are always converted to a lookup
	// outcome and never reach callers, so it has no Catalog entry (SR-1.1).
	"ErrTmuxNotAvailable":    "tmux",
	"ErrTmuxSessionCreate":   "tmux",
	"ErrTmuxSendKeys":        "tmux",
	"ErrTmuxCaptureFailed":   "tmux",
	"ErrTmuxUnresponsive":    "tmux",
	"ErrTmuxSessionConflict": "tmux",
	"ErrTmuxKillFailed":      "tmux",

	// internal/config
	"ErrTemplateNameUnsafe":   "config",
	"ErrTemplateNotFound":     "config",
	"ErrTemplateUnreadable":   "config",
	"ErrTemplateMalformed":    "config",
	"ErrTemplateExists":       "config",
	"ErrTemplateAgentMissing": "config",

	// internal/probe
	"ErrProbeUnsupported": "probe",

	// pkg/api
	"ErrSpawnNotInteractive":     "api",
	"ErrRowChanged":              "api",
	"ErrSendKeysWhileRelayed":    "api",
	"ErrSpawnNotPausable":        "api",
	"ErrPauseTimeout":            "api",
	"ErrSubmissionUnconfirmed":   "api",
	"ErrDeliveryUnsupported":     "api",
	"ErrDeliveryMissing":         "api",
	"ErrCantSend":                "api",
	"ErrSendAcceptedForceFailed": "api",
	"ErrListInvalidLabel":        "api",
	"ErrSpawnNotResumable":       "api",
	"ErrResumeFromMismatch":      "api",
	"ErrSessionInUse":            "api",
	"ErrNoSessionId":             "api",
	"ErrJsonlMissing":            "api",
	"ErrJsonlNeverWritten":       "api",
	"ErrRelayModeOff":            "api",
	"ErrRelayFallenBack":         "api",
	"ErrPaneChanged":             "api",
	"ErrPaneAnswerInProgress":    "api",
	"ErrClaimTooSoon":            "api",
	"ErrDialogMaybeOpen":         "api",
	"ErrCodexTurnErrored":        "api",
	"ErrInvalidDecision":         "api",
	"ErrInvalidFlags":            "api",
	"ErrInvalidNotes":            "api",
	"ErrTooManyIds":              "api",
	"ErrMissingRequestToken":     "api",

	// internal/clisetup (b.vma, b.cm7): named by clisetup.Open, before any verb
	// runs, and by clisetup.NewOpenError for serve's MCP Client (b.uii). The
	// Catalog pairs the schema names with clisetup's sentinels,
	// which re-export the store's (b.x8s).
	"ErrConfigMalformed":         "clisetup",
	"ErrStoreOpen":               "clisetup",
	"ErrSchemaMismatch":          "clisetup",
	"ErrSchemaMigrationRequired": "clisetup",
	"ErrOldLayout":               "clisetup",
	// The separate administrator tool's existing typed refusal.
	"ErrJournalMigrationRefused":   "adminapi",
	"ErrVersionInstallRefused":     "adminapi",
	"ErrPIDNamespaceForgetRefused": "adminapi",
	// internal/clisetup (b.cm7): written by the command binaries themselves,
	// outside any verb handler.
	"ErrUnknownVerb": "clisetup",
	"ErrJSONMarshal": "clisetup",
	"ErrTrailWrite":  "clisetup",

	// pkg/api/errnames (b.cm7): Classify's name for an error that matches no
	// other Catalog entry.
	"ErrInternal": "errnames",

	// ErrUnknownTool is intentionally absent: it was moved from pkg/api/errnames
	// to internal/mcp in Task 7 (dispatch-level error, not a verb-surface error).
}

func main() {
	out := make([]entryOutput, 0, len(errnames.Catalog))
	for _, entry := range errnames.Catalog {
		pkg, ok := packageOf[entry.Name]
		if !ok {
			fmt.Fprintf(os.Stderr, "generate: unknown package for entry %q — add it to packageOf map\n", entry.Name)
			os.Exit(1)
		}
		out = append(out, entryOutput{
			Name:        entry.Name,
			Package:     pkg,
			Description: entry.Description,
		})
	}

	data, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "generate: marshal: %v\n", err)
		os.Exit(1)
	}
	// Append trailing newline.
	data = append(data, '\n')

	// Write to pkg/api/errnames/catalog.json, relative to the module root.
	// __FILE__ resolution: this generator lives in pkg/api/errnames/; go up
	// two levels to reach the module root, then back down to the target.
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		fmt.Fprintln(os.Stderr, "generate: cannot determine source file path")
		os.Exit(1)
	}
	// thisFile = .../pkg/api/errnames/generate.go
	// dir      = .../pkg/api/errnames/
	dir := filepath.Dir(thisFile)
	outPath := filepath.Join(dir, "catalog.json")

	if err := os.WriteFile(outPath, data, 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "generate: write %s: %v\n", outPath, err)
		os.Exit(1)
	}
	fmt.Printf("wrote %s (%d bytes)\n", outPath, len(data))
}
