//go:build linux || darwin

package tmux

import (
	"os"

	"golang.org/x/sys/unix"
)

func retainPipeReader(reader *os.File) (*os.File, error) {
	conn, err := reader.SyscallConn()
	if err != nil {
		return nil, err
	}
	var fd int
	var dupErr error
	err = conn.Control(func(raw uintptr) {
		fd, dupErr = unix.FcntlInt(raw, unix.F_DUPFD_CLOEXEC, 0)
	})
	if err != nil {
		return nil, err
	}
	if dupErr != nil {
		return nil, dupErr
	}
	return os.NewFile(uintptr(fd), reader.Name()), nil
}

func pipeWritersGone(reader *os.File) bool {
	conn, err := reader.SyscallConn()
	if err != nil {
		return false
	}
	ready := false
	err = conn.Control(func(raw uintptr) {
		fds := []unix.PollFd{{Fd: int32(raw)}}
		n, pollErr := unix.Poll(fds, 0)
		ready = pollErr == nil && n == 1 && fds[0].Revents&unix.POLLHUP != 0 &&
			fds[0].Revents&(unix.POLLERR|unix.POLLNVAL) == 0
	})
	return err == nil && ready
}
