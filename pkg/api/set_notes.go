package api

import (
	"fmt"

	"github.com/gabemahoney/agent-director/internal/store"
)

// SetNotesParams is the parameter shape for set-notes. Both fields are
// required; Notes distinguishes a missing value from an explicit clear.
type SetNotesParams struct {
	// InstanceID names the existing row whose Notes will change. Required.
	InstanceID string `json:"instance_id"`
	// Notes replaces the entire text. nil is missing and refused; a non-nil
	// pointer to an empty string clears. Valid text is stored byte for byte.
	// Plain text any caller and the agent can read: never store secrets.
	// See https://github.com/gabemahoney/agent-director/blob/main/docs/caller-contract.md#notes.
	Notes *string `json:"notes"`
}

// SetNotesResult identifies the row whose Notes write committed.
type SetNotesResult struct {
	// InstanceID identifies the row whose Notes write committed.
	InstanceID string `json:"instance_id"`
}

// SetNotesStore is the narrow store surface SetNotes needs.
type SetNotesStore interface {
	// SetNotes replaces or clears the Current Conversation's Notes in one
	// transaction. An unknown instanceID returns ErrSpawnNotFound.
	SetNotes(instanceID, notes string) error
}

var _ SetNotesStore = (*store.Store)(nil)

// SetNotes checks required parameters and the Notes Rules before accessing
// the store. Any failure returns a zero result and preserves the error.
// It performs no agent interaction and emits no trail event or log line.
// Plain text any caller and the agent can read: never store secrets.
// See https://github.com/gabemahoney/agent-director/blob/main/docs/caller-contract.md#notes.
func SetNotes(s SetNotesStore, params SetNotesParams) (SetNotesResult, error) {
	if params.InstanceID == "" {
		return SetNotesResult{}, fmt.Errorf("%w: set-notes: instance_id is required", ErrInvalidFlags)
	}
	if params.Notes == nil {
		return SetNotesResult{}, fmt.Errorf("%w: set-notes: notes is required", ErrInvalidFlags)
	}
	notes := *params.Notes
	if err := validateNotes(notes); err != nil {
		return SetNotesResult{}, err
	}
	if err := s.SetNotes(params.InstanceID, notes); err != nil {
		return SetNotesResult{}, err
	}
	return SetNotesResult{InstanceID: params.InstanceID}, nil
}

// SetNotes replaces or clears an existing row's Notes in any state.
// Plain text any caller and the agent can read: never store secrets.
// See https://github.com/gabemahoney/agent-director/blob/main/docs/caller-contract.md#notes.
//
// CLI: agent-director set-notes
//
// Errors:
//   - [ErrInvalidFlags]: InstanceID is empty or Notes is nil; nothing is written.
//   - [ErrInvalidNotes]: Notes fails a rule in [InvalidNotesDetails]; nothing
//     is written.
//   - [ErrSpawnNotFound]: no row exists for InstanceID; nothing is created.
//   - [ErrStoreBusy]: the store's write lock was not taken within its busy
//     timeout; nothing is written.
func (c *Client) SetNotes(params SetNotesParams) (SetNotesResult, error) {
	if err := c.checkClosed(); err != nil {
		return SetNotesResult{}, err
	}
	return SetNotes(c.st, params)
}
