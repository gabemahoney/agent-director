//go:build !linux && !darwin

package tmux

import "os"

// Other platforms retain conservative forced-close handling: unfinished
// output cannot be recovered without positive writer-closure evidence.
func retainPipeReader(*os.File) (*os.File, error) { return nil, nil }
func pipeWritersGone(*os.File) bool               { return false }
