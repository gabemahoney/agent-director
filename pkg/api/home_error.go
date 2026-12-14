package api

import (
	"errors"
	"fmt"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/layout"
	"github.com/gabemahoney/agent-director/internal/store"
)

// normalizeHomeError is the shared public boundary for required HOME paths.
// Constructors and HOME-dependent verbs must use it, retaining the original
// chain so ErrDetails and errors.As keep delegated and DetailedError facts.
// Policy refusals that already name their outcome keep that outcome instead.
func normalizeHomeError(err error) error {
	if !errors.Is(err, layout.ErrNoHome) || errors.Is(err, store.ErrStoreOpen) {
		return err
	}
	var malformed *config.ConfigError
	var named interface{ ErrorName() string }
	if errors.As(err, &malformed) || errors.As(err, &named) {
		return err
	}
	if errorName(err) != "ErrInternal" {
		return err
	}
	return fmt.Errorf("%w: %w", store.ErrStoreOpen, err)
}
