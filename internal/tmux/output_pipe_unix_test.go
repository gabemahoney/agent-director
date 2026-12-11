//go:build linux || darwin

package tmux

import (
	"os"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// b.gfx: guard coverage. Invalid or erroring descriptors never prove EOF,
// even though they cannot block a zero-time poll.
func TestPipeWriterEvidenceRefusesInvalidAndError(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"closed-reader", "poll-error"} {
		t.Run(kind, func(t *testing.T) {
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			defer w.Close()
			if err := r.Close(); err != nil {
				t.Fatal(err)
			}
			candidate := r
			if kind == "poll-error" {
				candidate = w
				conn, err := w.SyscallConn()
				if err != nil {
					t.Fatal(err)
				}
				var revents int16
				var pollErr error
				if err := conn.Control(func(fd uintptr) {
					// b.fda: a concurrent fork can hold the read end until exec.
					// Block until that inherited copy closes, bounded by 10 seconds.
					fds := []unix.PollFd{{Fd: int32(fd), Events: 0}}
					deadline := time.Now().Add(10 * time.Second)
					for {
						remaining := time.Until(deadline)
						if remaining <= 0 {
							break
						}
						timeout := int((remaining + time.Millisecond - 1) / time.Millisecond)
						_, pollErr = unix.Poll(fds, timeout)
						if pollErr != unix.EINTR {
							break
						}
					}
					revents = fds[0].Revents
				}); err != nil || pollErr != nil || revents&unix.POLLERR == 0 {
					t.Fatalf("POLLERR precondition: control=%v poll=%v revents=%x", err, pollErr, revents)
				}
			}
			if pipeWritersGone(candidate) {
				t.Fatal("invalid/error pipe descriptor supplied false EOF proof")
			}
		})
	}
}
