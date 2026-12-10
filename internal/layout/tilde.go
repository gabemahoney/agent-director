package layout

import (
	"fmt"
	"strings"
)

// ExpandTilde resolves bare "~" and leading "~/" through HomeDir, requiring
// nonempty absolute HOME.
// Other paths, including "~user", pass through unchanged. Callers must use
// this rule for CLI home/tmux overrides and explicit store paths; config
// fields retain their own relative-path rules.
func ExpandTilde(path string) (string, error) {
	if path != "~" && !strings.HasPrefix(path, "~/") {
		return path, nil
	}
	home, err := HomeDir()
	if err != nil {
		return "", err
	}
	return home + path[1:], nil
}

// ValidateStorePath refuses user lookup syntax before any store or verb work.
// Explicit store-path callers must use this alongside ExpandTilde.
func ValidateStorePath(path string) error {
	if strings.HasPrefix(path, "~") && path != "~" && !strings.HasPrefix(path, "~/") {
		return fmt.Errorf("store path %q: ~user paths are not supported", path)
	}
	return nil
}
