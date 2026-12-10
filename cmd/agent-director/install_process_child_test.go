package main

import (
	"fmt"
	"io"
	"os"
	"syscall"
)

// The resume delegate's installation-lock stand-in shares the test executable.
func init() {
	if path := os.Getenv("AD_IP_LOCK_FILE"); path != "" {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			panic(err)
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
			panic(err)
		}
		fmt.Fprintln(os.Stdout, "held")
		_, _ = io.Copy(io.Discard, os.Stdin)
		_ = f.Close()
		os.Exit(0)
	}
}
