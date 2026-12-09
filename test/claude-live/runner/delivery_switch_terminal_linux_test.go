//go:build linux

package runner_test

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/gabemahoney/agent-director/internal/testsupport/ptyfix"
	"golang.org/x/sys/unix"
)

// t2.xci.bi.u3: real termios behind the existing external-command replay seam.
func (d *deliveryReplay) terminal(ctx context.Context, argv []string, out io.Writer) (bool, int, error) {
	if len(argv) > 3 && argv[0] == "tmux" && argv[3] == "send-keys" {
		d.s.t.Fatal("unexpected raw keys or extra Enter", argv)
	}
	if len(argv) != 8 || argv[0] != "tmux" || argv[3] != "display-message" {
		return false, 0, nil
	}
	if argv[1] != "-S" || argv[2] != d.s.r.Socket {
		d.s.t.Fatal("raw-mode query used a foreign socket", argv)
	}
	id, ok := strings.CutPrefix(argv[6], "=session-")
	if !ok || !strings.HasSuffix(id, ":") {
		d.s.t.Fatal("query did not address the row session", argv)
	}
	p := d.current(strings.TrimSuffix(id, ":"))
	panePID := d.procs[p.child].toolPID
	if argv[7] == "#{pane_id}\t#{pane_pid}\t#{@ad_pane}\t#{pane_tty}" {
		fmt.Fprintf(out, "%%1\t%d\t%s %%1\t%s\n", panePID, p.token, d.tty.Name())
		return true, 0, nil
	}
	if argv[7] != "#{pane_id}\t#{pane_pid}\t#{@ad_pane}" {
		d.s.t.Fatal("unexpected pane query", argv)
	}
	if d.fault == "run-d" {
		var fixture struct {
			LookupOutput string `json:"lookup_output"`
		}
		replayDecode(d.s.t, "testdata/delivery-switch-run-d.json", &fixture)
		fmt.Fprint(out, fixture.LookupOutput)
		return true, 0, nil
	}
	if d.tty == nil {
		_, d.tty = ptyfix.Open(d.s.t)
	}
	mode, err := unix.IoctlGetTermios(int(d.tty.Fd()), unix.TCGETS)
	if err != nil {
		d.s.t.Fatal(err)
	}
	mode.Lflag &^= unix.ICANON | unix.ECHO
	mode.Iflag &^= unix.ICRNL
	// First query of every typed action sees cooked mode, followed by raw.
	// The next query becomes raw only after the actual production poll.
	if d.delayNext {
		mode.Lflag |= unix.ICANON
		d.waitingRaw = true
		d.delayNext = false
	}
	switch d.fault {
	case "raw-canonical":
		mode.Lflag |= unix.ICANON
	case "raw-echo":
		mode.Lflag |= unix.ECHO
	case "raw-crnl":
		mode.Iflag |= unix.ICRNL
	}
	if err := unix.IoctlSetTermios(int(d.tty.Fd()), unix.TCSETS, mode); err != nil {
		d.s.t.Fatal(err)
	}
	d.rawReady = mode.Lflag&(unix.ICANON|unix.ECHO) == 0 && mode.Iflag&unix.ICRNL == 0
	if strings.HasPrefix(d.fault, "raw-") {
		// Pair clocks before the first bounded wait (as the transcript faults do).
		if _, ok := ctx.Deadline(); !ok {
			d.s.t.Fatal("raw probe has no deadline")
		}
		d.missingSince, d.missingWall = d.w.clock.Now(), time.Now()
	}
	fmt.Fprintf(out, "%%1\t%d\t%s %%1\n", panePID, p.token)
	return true, 0, nil
}
