package api

import (
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/layout"
	"github.com/gabemahoney/agent-director/internal/resumedelegate"
	"github.com/gabemahoney/agent-director/internal/spawn"
	"github.com/gabemahoney/agent-director/internal/store"
)

type homeNamedTestError struct{ error }

func (homeNamedTestError) ErrorName() string {
	return "ErrRemotePolicy"
}

func (e homeNamedTestError) Unwrap() error {
	return e.error
}

// b.maz: the boundary adds the public sentinel once without replacing facts
// or overriding an existing named policy refusal.
func TestBmazNormalizeHomeError(t *testing.T) {
	t.Parallel()
	home := fmt.Errorf("path: %w", layout.ErrNoHome)
	for _, cause := range []error{home, fmt.Errorf("context: %w", home), errors.Join(errors.New("cleanup"), home)} {
		got := normalizeHomeError(cause)
		if !errors.Is(got, store.ErrStoreOpen) || !errors.Is(got, cause) || !errors.Is(got, layout.ErrNoHome) {
			t.Errorf("normalization lost public sentinel or original cause: %v", got)
		}
		if normalizeHomeError(got) != got {
			t.Error("normalization wrapped twice")
		}
		if name := errorName(got); name != "ErrStoreOpen" {
			t.Errorf("audit error name = %s; want ErrStoreOpen", name)
		}
		want := struct {
			Reason string `json:"reason"`
		}{Reason: "no_home"}
		if !reflect.DeepEqual(ErrDetails(got), want) {
			t.Errorf("details = %#v; want %#v", ErrDetails(got), want)
		}
	}
	for _, details := range []any{nil, map[string]any{"original": "facts"}} {
		de := &DetailedError{Err: home, Details: details}
		got := normalizeHomeError(fmt.Errorf("context: %w", de))
		var retained *DetailedError
		if !errors.Is(got, store.ErrStoreOpen) || !errors.As(got, &retained) || retained != de || !reflect.DeepEqual(ErrDetails(got), details) {
			t.Errorf("detailed error changed: %v, %#v", got, ErrDetails(got))
		}
	}
	remote := &delegatedResumeError{remote: resumedelegate.Error{
		Name: "ErrFuturePolicy", Description: "remote refusal",
		Details: []byte(`{"future":null,"count":9007199254740993}`),
	}}
	delegated := errors.Join(&DetailedError{Err: home, Details: map[string]any{"local": "facts"}}, remote)
	if got := normalizeHomeError(delegated); got != delegated || !reflect.DeepEqual(ErrDetails(got), remote.remote.Details) {
		t.Errorf("remote name or raw details changed: %v, %#v", got, ErrDetails(got))
	}
	unchanged := []error{
		nil, errors.New("unrelated"), &config.ConfigError{Err: home},
		homeNamedTestError{home}, fmt.Errorf("context: %w", homeNamedTestError{home}),
	}
	for _, policy := range []error{store.ErrStoreOpen, store.ErrStoreBusy, spawn.ErrReservedEnvKey, spawn.ErrLaunchGuardRefused, ErrInvalidFlags, ErrInvalidNotes, ErrJsonlMissing, ErrSubmissionUnconfirmed, ErrSpawnNotResumable, ErrCantSend, ErrSendAcceptedForceFailed} {
		unchanged = append(unchanged, errors.Join(policy, home))
	}
	for _, cause := range unchanged {
		if got := normalizeHomeError(cause); got != cause {
			t.Errorf("changed existing outcome %v to %v", cause, got)
		}
	}
}
