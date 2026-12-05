//go:build !linux

package runner_test

import (
	"context"
	"io"
)

func (d *deliveryReplay) terminal(_ context.Context, argv []string, _ io.Writer) (bool, int, error) {
	if len(argv) > 3 && argv[0] == "tmux" && argv[3] == "display-message" {
		d.s.t.Skip("real pseudo-terminal replay requires Linux ptyfix")
	}
	return false, 0, nil
}
