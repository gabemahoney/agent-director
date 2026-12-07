//go:build linux || darwin

package qualification

import (
	"os"

	"golang.org/x/sys/unix"
)

func deliveryTerminalFlags(tty string) (canonical, echo, crToNL bool, err error) {
	// Mirror internal/tmux/terminal_unix.go: terminalRaw exactly. Open only
	// for the termios ioctl: no controlling terminal and no terminal I/O.
	f, err := os.OpenFile(tty, os.O_RDONLY|unix.O_NOCTTY|unix.O_NONBLOCK, 0)
	if err != nil {
		return false, false, false, err
	}
	defer f.Close()
	term, err := unix.IoctlGetTermios(int(f.Fd()), deliveryTermiosRead)
	if err != nil {
		return false, false, false, err
	}
	return term.Lflag&unix.ICANON != 0, term.Lflag&unix.ECHO != 0, term.Iflag&unix.ICRNL != 0, nil
}
