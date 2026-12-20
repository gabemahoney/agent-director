// Package execfix provides reusable executable fixture setup.
package execfix

import (
	"os"
	"syscall"
)

// WriteFile writes an executable fixture while excluding concurrent forks.
// New fixtures must reuse this helper for executables they later exec; codexfix and droidfix keep documented leaf copies.
// A sibling fork inheriting the open writer can otherwise cause ETXTBSY on exec.
// The lock covers open through close; callers handle errors after it is released.
func WriteFile(path string, data []byte, perm os.FileMode) error {
	syscall.ForkLock.RLock()
	err := os.WriteFile(path, data, perm)
	syscall.ForkLock.RUnlock()
	return err
}
