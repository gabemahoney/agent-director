package inputdelivery

import (
	"bytes"
	"os"
)

// CodexReady reads the startup marker from the supplied launch-bound TUI log.
// Native delivery's Ready and the active-check Readiness Move must reuse this
// definition and bounded reader. It supplies evidence only: no version or
// launch classification, process probe, store write or input is performed.
// Missing logs are not ready; unsafe, unreadable or oversized logs return an
// error and never supply positive evidence. The bound matches native delivery.
func CodexReady(logPath string) (bool, error) {
	// Experimental, under docs/engineering-guide.md:12's exception: the User's
	// 2026-12-18 decision on b.xdb. Research b.e8p, Report t1.e8p.2c, found no
	// documented ready-for-input signal for the interactive Codex TUI from
	// 0.166 to 0.179. This marker fails safe: the row stays pending for a person.
	// If Codex drops the line, no-input Codex rows never leave pending through
	// readiness, so callers hand them to a person. A resume still needs its goal check.
	const marker = "tui startup initial frame scheduled"
	data, err := readBounded(logPath, 8<<20)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return bytes.Contains(data, []byte(marker)), nil
}
