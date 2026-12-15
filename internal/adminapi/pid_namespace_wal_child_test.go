//go:build linux

package adminapi

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"testing"
	"time"
)

// holdPIDNamespaceWALWriter uses TestMain's child dispatch so the source
// connection's POSIX locks belong to another process during ReadSnapshot.
// The ready pipe proves the WAL commit completed; EOF releases the holder.
func holdPIDNamespaceWALWriter(t *testing.T, path string) func() {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	cmd := exec.CommandContext(ctx, os.Args[0], "--pid-namespace-wal-writer", path)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	input, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		_ = input.Close()
		cancel()
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		_ = input.Close()
		_ = output.Close()
		cancel()
		t.Fatal(err)
	}
	var once sync.Once
	stop := func() {
		t.Helper()
		once.Do(func() {
			if err := input.Close(); err != nil {
				t.Errorf("release WAL writer: %v", err)
			}
			err := cmd.Wait()
			cancel()
			if err != nil {
				t.Errorf("WAL writer: %v; stderr: %s", err, stderr.String())
			}
		})
	}
	t.Cleanup(stop)
	ready := make([]byte, len("ready\n"))
	if _, err := io.ReadFull(output, ready); err != nil || string(ready) != "ready\n" {
		stop()
		t.Fatalf("WAL writer readiness = %q (%v); stderr: %s", ready, err, stderr.String())
	}
	return stop
}

// pidNamespaceWALWriterChild first checkpoints a baseline with nine matches,
// then commits the tenth match without a checkpoint. Ignoring WAL must make
// the parent's matched_rows assertion fail, even if sidecars are copied.
func pidNamespaceWALWriterChild(path string) error {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	for _, statement := range []string{"PRAGMA journal_mode=WAL", "PRAGMA wal_autocheckpoint=0"} {
		if _, err := db.Exec(statement); err != nil {
			return err
		}
	}
	setNamespace := func(namespace string) error {
		result, err := db.Exec(`UPDATE busy_send_launch_processes SET pid_namespace=?
		    WHERE role='helper' AND launch_id IN
		    (SELECT launch_id FROM busy_send_launches WHERE instance_id='a-deleted')`, namespace)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if count != 1 {
			return fmt.Errorf("WAL fixture updated %d helper rows; want one", count)
		}
		return nil
	}
	if err := setNamespace("pid:[88]"); err != nil {
		return err
	}
	var busy, frames, checkpointed int
	if err := db.QueryRow("PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &frames, &checkpointed); err != nil {
		return err
	}
	if busy != 0 || frames != checkpointed {
		return fmt.Errorf("WAL fixture baseline checkpoint incomplete: busy=%d frames=%d checkpointed=%d", busy, frames, checkpointed)
	}
	if err := setNamespace(forgottenNamespace); err != nil {
		return err
	}
	if _, err := io.WriteString(os.Stdout, "ready\n"); err != nil {
		return err
	}
	if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
		return err
	}
	return db.Close()
}
