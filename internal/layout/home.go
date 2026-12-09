package layout

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// ErrNoHome means a HOME-dependent path cannot be resolved safely.
// It is an internal cause, not a caller-visible error name.
var ErrNoHome = errors.New("no home directory")

// HomeDir is the sole process HOME resolver. All production default-home
// paths must use it: HOME must be nonempty and absolute, with no passwd or
// working-directory fallback. The original spelling is preserved.
func HomeDir() (string, error) {
	home := os.Getenv("HOME")
	if err := ValidateHome(home); err != nil {
		return "", err
	}
	return home, nil
}

// HomeDirFrom resolves a composed environment with the same rule as HomeDir.
// inherit allows process HOME only when the key is absent, never when an
// explicit value is unusable. A complete launch environment uses false.
func HomeDirFrom(env map[string]string, inherit bool) (string, error) {
	home, present := env["HOME"]
	if !present && inherit {
		return HomeDir()
	}
	if err := ValidateHome(home); err != nil {
		return "", err
	}
	return home, nil
}

// ValidateHome checks a candidate before a flag publishes it as HOME.
// Additional component, encoding and filesystem checks belong to callers.
func ValidateHome(home string) error {
	if home == "" {
		return fmt.Errorf("%w: HOME is unset or empty", ErrNoHome)
	}
	if !filepath.IsAbs(home) {
		return fmt.Errorf("%w: HOME %q is not absolute", ErrNoHome, home)
	}
	return nil
}
