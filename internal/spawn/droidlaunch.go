package spawn

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/layout"
)

// DroidForbiddenEnvKeys is the single list of credential, home and settings selectors
// refused in Droid requests and excluded from its ambient launch environment.
var DroidForbiddenEnvKeys = []string{
	"FACTORY_API_KEY", "AWS_BEARER_TOKEN_BEDROCK", "FACTORY_HOME_OVERRIDE",
	"FACTORY_RUNTIME_SETTINGS_PATH", "FACTORY_RUNTIME_SETTINGS_SOURCE",
	"FACTORY_RUNTIME_SETTINGS_SHA256", "FACTORY_RUNTIME_SETTINGS_ORIGIN",
	"FACTORY_ORG_MANAGED_SETTINGS_LOCAL_PATH", "FACTORY_ORG_MANAGED_SETTINGS_URL",
}

// DroidCustomModelPrefix selects Factory BYOK models rather than subscription use.
// Pinned-version acceptance must confirm this documented selector.
const DroidCustomModelPrefix = "custom:"

const droidSettingsFile = "droid-settings.json"

// LaunchFile describes an AD-generated file. Composition describes it without I/O;
// preparation creates it exclusively before the launch's first row write.
type LaunchFile struct {
	Path    string
	Content []byte
}

// LaunchDirectory derives the private token directory and refuses path traversal.
func LaunchDirectory(storeID, token string) (string, error) {
	if err := validateLaunchIdentity(storeID, token); err != nil {
		return "", err
	}
	home, err := layout.HomeDir()
	if err != nil {
		return "", err
	}
	return layout.Join(home, "launch", storeID, token), nil
}

func validateLaunchIdentity(storeID, token string) error {
	for _, component := range []string{storeID, token} {
		if component == "" || component == "." || component == ".." || strings.ContainsAny(component, "/\\\x00") || filepath.Base(component) != component {
			return fmt.Errorf("invalid launch file identity")
		}
	}
	return nil
}

// readDroidArgs reads one source at a time. Both take a split --model ID,
// but only a Template can set the Effort or Autonomy Level. Check form here
// and defer values until the launch model is known or the Template is saved.
// Never include an unrecognized argument or a supplied value in diagnostics.
func readDroidArgs(args []string, template bool) (droidSettings, error) {
	var settings droidSettings
	for i := 0; i < len(args); i += 2 {
		option := args[i]
		var target *string
		switch {
		case option == "--model":
			target = &settings.model
		case template && option == "--reasoning-effort":
			target = &settings.effort
		case template && option == "--autonomy-level":
			target = &settings.autonomyLevel
		case strings.HasPrefix(option, "--model="):
			return droidSettings{}, fmt.Errorf("%w: droid requires the split --model ID form; supply --model and its ID as separate arguments", ErrSpawnDeniedFlag)
		default:
			if template {
				return droidSettings{}, fmt.Errorf("%w: droid refuses template agent_args[%d]; use only split --model ID and the Template settings in docs/experimental.md", ErrSpawnDeniedFlag, i)
			}
			return droidSettings{}, fmt.Errorf("%w: droid refuses agent_args[%d]; remove this argument and any following value; supply only --model ID", ErrSpawnDeniedFlag, i)
		}
		if *target != "" {
			if option == "--model" {
				return droidSettings{}, fmt.Errorf("%w: droid refuses duplicate --model; supply exactly one --model ID", ErrSpawnDeniedFlag)
			}
			return droidSettings{}, fmt.Errorf("%w: duplicate Template setting at agent_args[%d]; supply each setting only once", ErrSpawnDeniedFlag, i)
		}
		if i+1 == len(args) || args[i+1] == "" || strings.HasPrefix(args[i+1], "-") || strings.IndexByte(args[i+1], 0) >= 0 || !utf8.ValidString(args[i+1]) {
			if option == "--model" {
				return droidSettings{}, fmt.Errorf("%w: droid --model requires a nonempty ID that is not an option; supply --model ID", ErrSpawnDeniedFlag)
			}
			return droidSettings{}, fmt.Errorf("%w: Template setting at agent_args[%d] requires a separate nonempty value that is not an option", ErrSpawnDeniedFlag, i)
		}
		*target = args[i+1]
		if option == "--model" && strings.HasPrefix(settings.model, DroidCustomModelPrefix) {
			return droidSettings{}, fmt.Errorf("%w: droid --model refuses the custom-model selector; supply a subscription model ID", ErrSpawnDeniedFlag)
		}
	}
	return settings, nil
}

func droidProgram(cfg config.Config) string {
	if cfg.Launch.DroidPath != "" {
		return cfg.Launch.DroidPath
	}
	return "droid"
}

// droidOverlay owns the keys in order: model, reasoningEffort,
// sessionDefaultSettings, permissionRules, hooks (b.bhh SR-3.2).
//
// Droid receives an AD-owned JSON overlay through native `--settings`. It
// contains the explicit primary `model`, the Template's `reasoningEffort` and
// `sessionDefaultSettings.autonomyLevel` when the Template sets them (b.bhh SRD
// SR-3), a `hooks` object holding exactly agent-director's Guard and, when the
// operator configures a Rule Set, a `permissionRules` object holding exactly
// the checked Rule Set. It contains no credentials, caller-controlled settings
// or other keys: no sandbox, other hooks, permission bypass, or autonomy or
// reasoning setting other than the Template's.
type droidOverlay struct {
	Model                  string                `json:"model"`
	ReasoningEffort        string                `json:"reasoningEffort,omitempty"`
	SessionDefaultSettings *droidSessionDefaults `json:"sessionDefaultSettings,omitempty"`
	// PermissionRules is Resolved.DroidRules as checked; encoding a compact
	// json.Marshal output again leaves its bytes unchanged.
	PermissionRules json.RawMessage `json:"permissionRules,omitempty"`
	Hooks           droidGuardHooks `json:"hooks"`
}

// Without an override, Droid uses its own session default for autonomy.
type droidSessionDefaults struct {
	AutonomyLevel string `json:"autonomyLevel"`
}

type droidGuardHooks struct {
	HooksDisabled bool                `json:"hooksDisabled"`
	PreToolUse    []droidGuardMatcher `json:"PreToolUse"`
}

type droidGuardMatcher struct {
	Matcher string           `json:"matcher"`
	Hooks   []droidGuardHook `json:"hooks"`
}

type droidGuardHook struct {
	Type    string `json:"type"`
	Command string `json:"command"`
	Timeout int    `json:"timeout"`
}

// composeDroid describes the overlay and argv without I/O; the launch's
// ResolveDroidGuard step supplied the checked command, and ResolveDroidRules
// supplied any checked rules and the program that checked them.
func composeDroid(r Resolved, program string) ([]string, []LaunchFile, error) {
	if r.droidGuard == nil || len(r.droidGuard.entries) == 0 || r.droidGuard.command == "" {
		return nil, nil, droidGuardRefusal(0, guardUnchecked)
	}
	settings := r.droidSettings
	if settings.model == "" {
		return nil, nil, fmt.Errorf("%w: validate the launch model before composition", ErrModelMissing)
	}
	var defaults *droidSessionDefaults
	if settings.autonomyLevel != "" {
		defaults = &droidSessionDefaults{AutonomyLevel: settings.autonomyLevel}
	}
	dir, err := LaunchDirectory(r.LaunchStoreID, r.LaunchToken)
	if err != nil {
		return nil, nil, err
	}
	content, err := json.Marshal(droidOverlay{
		Model:                  settings.model,
		ReasoningEffort:        settings.effort,
		SessionDefaultSettings: defaults,
		PermissionRules:        r.DroidRules,
		Hooks: droidGuardHooks{
			HooksDisabled: false,
			PreToolUse: []droidGuardMatcher{{
				Matcher: "*",
				Hooks: []droidGuardHook{{
					Type: "command", Command: r.droidGuard.command,
					Timeout: 60, // Droid's documented default; the Guard bounds its own work below it.
				}},
			}},
		},
	})
	if err != nil {
		return nil, nil, err
	}
	if r.DroidProgram != "" {
		// The launch runs exactly the executable that checked its rules.
		program = r.DroidProgram
	}
	path := filepath.Join(dir, droidSettingsFile)
	return []string{program, "--settings", path}, []LaunchFile{{Path: path, Content: content}}, nil
}
