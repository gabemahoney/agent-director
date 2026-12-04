// Package cursorpolicy shares finite control limits between the Cursor gateway
// that selects a deadline and the hook that verifies its publication.
package cursorpolicy

import "time"

const (
	// CancellationBaseWait is the allowance when a control retires no input.
	CancellationBaseWait = 3 * time.Second
	// CancellationInputWait covers serial finalization of each retired input.
	CancellationInputWait = 300 * time.Millisecond
	// MaxQueuedSubmissions bounds observed queued input, excluding the active one.
	MaxQueuedSubmissions = 32
	// MaxCancellationWait bounds the first control's entire composed interval.
	MaxCancellationWait = CancellationBaseWait + (MaxQueuedSubmissions+1)*CancellationInputWait
)
