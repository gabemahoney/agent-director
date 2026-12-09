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
