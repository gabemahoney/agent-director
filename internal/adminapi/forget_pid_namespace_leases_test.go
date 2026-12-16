//go:build linux

package adminapi

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/store"
)

type namespaceLeaseChildConfig struct {
	DBPath, Directory, StoreID, LaunchID string
	Issuer                               store.BusySendIssuer
}

// TestBtdzForgetPIDNamespaceLeaseChild is the isolated real-lock taker for
// the admin boundary. Unlike the WAL writer, it never opens the source DB.
func TestBtdzForgetPIDNamespaceLeaseChild(t *testing.T) {
	// Serial: replaces the child process's lease directory.
	raw := os.Getenv("AD_TEST_BTDZ_NAMESPACE_LEASE_CHILD")
	if raw == "" {
		return
	}
	var cfg namespaceLeaseChildConfig
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.SetBusySendLeaseDirectoryForTest(cfg.Directory))
	if err := store.HoldBusySendHelperLeaseForTest(cfg.DBPath, cfg.StoreID, cfg.LaunchID, cfg.Issuer); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(os.Stdout, "ready\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
		t.Fatal(err)
	}
}

// holdNamespaceLease reuses namespaceRepairRows' retained/deleted helper.
// Readiness precedes the admin call; stop kills and reaps the taker. See
// docs/architecture-test-harness.md, "Busy-send helper lease fixtures
// (reusable real-process fixture)".
func holdNamespaceLease(t *testing.T, cfg namespaceLeaseChildConfig) func() {
	t.Helper()
	encoded, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestBtdzForgetPIDNamespaceLeaseChild$")
	cmd.Env = append(os.Environ(), "AD_TEST_BTDZ_NAMESPACE_LEASE_CHILD="+string(encoded))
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
			if err := cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
				t.Error(err)
			}
			err := cmd.Wait()
			_ = input.Close()
			_ = output.Close()
			cancel()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ProcessState.Success() {
				t.Errorf("namespace lease taker was not killed and reaped: %v; stderr: %s", err, stderr.String())
			}
		})
	}
	t.Cleanup(stop)
	ready := make([]byte, len("ready\n"))
	if _, err := io.ReadFull(output, ready); err != nil || string(ready) != "ready\n" {
		stop()
		t.Fatalf("namespace lease readiness = %q (%v); stderr: %s", ready, err, stderr.String())
	}
	return stop
}

// b.tdz: a held lease on ANY matched helper, including a retained deleted
// spawn, blocks both modes even when /proc inventory sees no matching PID.
// Check-only must probe the SOURCE's evidence and leave its entire tree alone.
func TestBtdzForgetPIDNamespaceLeaseSafety(t *testing.T) {
	// Serial: replaces namespace readers, HOME and TMPDIR. Each store/lease
	// tree is temporary. Use real path routing here: a constant directory
	// override would mask accidentally probing beside the private snapshot.
	for _, state := range []string{"absent", "held", "released"} {
		for _, checkOnly := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/check=%t", state, checkOnly), func(t *testing.T) {
				root := t.TempDir()
				home := filepath.Join(root, "home")
				tmp := filepath.Join(root, "snapshots")
				for _, directory := range []string{home, tmp} {
					if err := os.Mkdir(directory, 0o700); err != nil {
						t.Fatal(err)
					}
				}
				t.Setenv("HOME", home)
				t.Setenv("TMPDIR", tmp)
				t.Cleanup(SetPIDNamespaceReadersForTest(func() (string, bool) { return "pid:[99]", true },
					func(context.Context, string) (PIDNamespaceScan, error) { return PIDNamespaceScan{}, nil }))
				path := filepath.Join(root, "state.db")
				namespaceRepairRows(t, path)
				// Reuse b.fcp's historical identity facts, observing through a
				// separate connection that is closed before ReadSnapshot runs.
				db, err := sql.Open("sqlite", path)
				if err != nil {
					t.Fatal(err)
				}
				cfg := namespaceLeaseChildConfig{DBPath: path}
				queryErr := db.QueryRow(`SELECT p.store_id,p.launch_id,p.role,p.pid,p.start_time,p.pid_namespace
				    FROM busy_send_launch_processes p JOIN busy_send_launches l ON l.launch_id=p.launch_id
				    WHERE l.instance_id='a-deleted' AND p.role='helper'`).Scan(
					&cfg.StoreID, &cfg.LaunchID, &cfg.Issuer.Role, &cfg.Issuer.PID, &cfg.Issuer.StartTime, &cfg.Issuer.PIDNamespace)
				if err := errors.Join(queryErr, db.Close()); err != nil {
					t.Fatal(err)
				}
				p := store.BusySendLaunchProcess{Role: cfg.Issuer.Role, PID: cfg.Issuer.PID,
					StartTime: cfg.Issuer.StartTime, PIDNamespace: cfg.Issuer.PIDNamespace}
				cfg.Directory = filepath.Dir(store.BusySendHelperLeasePathForTest(path, cfg.StoreID, cfg.LaunchID, p))
				if state != "absent" {
					stop := holdNamespaceLease(t, cfg)
					if state == "released" {
						stop()
					}
				}
				beforeRows := namespaceProcessRows(t, path)
				beforeFiles := treeState(t, root)
				got, err := ForgetPIDNamespace(context.Background(), path,
					ForgetPIDNamespaceOptions{PIDNamespace: forgottenNamespace, CheckOnly: checkOnly})
				if state == "held" {
					var refusal *PIDNamespaceForgetRefusal
					if !errors.As(err, &refusal) || refusal.Reason != "namespace_live" {
						t.Errorf("held lease = %+v (%v); want namespace_live", got, err)
					}
				} else {
					cleared := 10
					if checkOnly {
						cleared = 0
					}
					want := ForgetPIDNamespaceResult{PIDNamespace: forgottenNamespace, CheckOnly: checkOnly,
						MatchedRows: 10, ClearedRows: cleared,
						CountsByRole: map[string]int{"helper": 3, "app_server": 3, "tui": 2, "agent": 2},
						InstanceIDs:  []string{"a-deleted", "z-current"}}
					if err != nil || !reflect.DeepEqual(got, want) {
						t.Errorf("repair = %+v (%v); want %+v", got, err, want)
					}
				}
				// Observe files BEFORE opening SQLite for any further assertion;
				// even a read-only row observer could disturb source sidecars.
				if checkOnly {
					if after := treeState(t, root); !maps.Equal(beforeFiles, after) {
						t.Error("check-only changed source DB/sidecars/lease bytes or mode, HOME, or left a snapshot")
					}
				}
				if checkOnly || state == "held" {
					if after := namespaceProcessRows(t, path); !maps.Equal(beforeRows, after) {
						t.Error("refusal/check-only changed process rows")
					}
				}
			})
		}
	}
}
