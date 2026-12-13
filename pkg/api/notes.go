package api

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

const notesLimitBytes = 1024

// validateNotes checks the original bytes without altering them. Every Notes
// entry point, including set-notes, must reuse it before any side effect.
func validateNotes(notes string) error {
	var rule string
	switch {
	case !utf8.ValidString(notes):
		rule = "invalid_utf8"
	case strings.IndexByte(notes, 0) >= 0:
		rule = "nul_byte"
	case len(notes) > notesLimitBytes:
		rule = "too_long"
	default:
		return nil
	}
	return &DetailedError{
		Err:     fmt.Errorf("%w: rule %s (limit %d bytes)", ErrInvalidNotes, rule, notesLimitBytes),
		Details: InvalidNotesDetails{Rule: rule, LimitBytes: notesLimitBytes},
	}
}
