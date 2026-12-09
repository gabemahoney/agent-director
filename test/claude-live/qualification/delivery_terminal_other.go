//go:build !linux && !darwin

package qualification

import "errors"

func deliveryTerminalFlags(string) (bool, bool, bool, error) {
	return false, false, false, errors.New("reading a terminal's mode is unsupported on this platform")
}
