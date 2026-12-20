//go:build linux

package store

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/testsupport/procstarttimefix"
	"golang.org/x/sys/unix"
)

// leaseChildConfig and startLeaseChild hold real leases and bound child/exec lifetimes.
// See docs/architecture-test-harness.md, "Busy-send helper lease fixtures (reusable real-process fixture)".
type leaseChildConfig struct {
	Directory string
	DBPath    string
	StoreID   string
	LaunchID  string
	Issuer    BusySendIssuer
	ExecChild bool
}

const leaseChildEnv = "AD_TEST_BTDZ_LEASE_CHILD"

func leaseWaitDeadline(t *testing.T, limit time.Duration) time.Time {
	t.Helper()
	deadline := time.Now().Add(limit)
	// Leave time for pipe closure and process cleanup before the suite timeout.
	if end, ok := t.Deadline(); ok && end.Add(-2*time.Second).Before(deadline) {
		deadline = end.Add(-2 * time.Second)
	}
	return deadline
}

// TestBtdzBusySendLeaseChild is dispatched only by startLeaseChild. Ordinary
// runs perform no work; the marker is private to the subprocess invocation.
func TestBtdzBusySendLeaseChild(t *testing.T) {
	// Serial: replaces the child process's lease-directory function.
	raw := os.Getenv(leaseChildEnv)
	if raw == "" {
		return
	}
	if raw == "exec" {
		// A second exec image must not inherit a lease descriptor. The pipe
		// handshake lets the parent prove this image lives after taker death.
		if _, err := io.WriteString(os.Stdout, "ready\n"); err != nil {
			t.Fatal(err)
		}
		scanner := bufio.NewScanner(os.Stdin)
		for scanner.Scan() {
			if _, err := io.WriteString(os.Stdout, "alive\n"); err != nil {
				t.Fatal(err)
			}
		}
		if err := scanner.Err(); err != nil {
			t.Fatal(err)
		}
		// Bypass testing's PASS output: EOF is the parent's exit barrier.
		os.Exit(0)
	}
	var cfg leaseChildConfig
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Directory != "" {
		t.Cleanup(SetBusySendLeaseDirectoryForTest(cfg.Directory))
	}
	if err := HoldBusySendHelperLeaseForTest(cfg.DBPath, cfg.StoreID, cfg.LaunchID, cfg.Issuer); err != nil {
		t.Fatal(err)
	}
	// Finalization must not close the process-lifetime lease.
	runtime.GC()
	runtime.GC()
	if cfg.ExecChild {
		child := exec.Command(os.Args[0], "-test.run=^TestBtdzBusySendLeaseChild$", "-test.timeout=10s")
		child.Env = append(os.Environ(), leaseChildEnv+"=exec")
		child.Stdin = os.NewFile(3, "exec-child-input")
		child.Stdout = os.NewFile(4, "exec-child-output")
		child.Stderr = os.Stderr
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		// The test parent owns both pipes and closes them before returning.
	}
	if _, err := io.WriteString(os.Stdout, "ready\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
		t.Fatal(err)
	}
}

func startLeaseChild(t *testing.T, cfg leaseChildConfig, extra ...*os.File) func() {
	t.Helper()
	encoded, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithDeadline(context.Background(), leaseWaitDeadline(t, 5*time.Second))
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestBtdzBusySendLeaseChild$", "-test.timeout=10s")
	// Wait also drains stderr into the buffer below. The exec child inherits
	// that pipe and must remain alive after stop, so process exit alone cannot
	// finish the drain. Bound it independently of that child's eventual EOF.
	cmd.WaitDelay = time.Second
	cmd.Env = append(os.Environ(), leaseChildEnv+"="+string(encoded))
	cmd.ExtraFiles = extra
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	input, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	output, childOutput, err := os.Pipe()
	if err != nil {
		_ = input.Close()
		cancel()
		t.Fatal(err)
	}
	cmd.Stdout = childOutput
	if err := output.SetReadDeadline(leaseWaitDeadline(t, 5*time.Second)); err != nil {
		_ = input.Close()
		_ = output.Close()
		_ = childOutput.Close()
		cancel()
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		_ = input.Close()
		_ = output.Close()
		_ = childOutput.Close()
		cancel()
		t.Fatal(err)
	}
	_ = childOutput.Close()
	var once sync.Once
	stop := func() {
		t.Helper()
		once.Do(func() {
			// Abrupt process death, not an explicit lease unlock, is the proof.
			if err := cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
				t.Error(err)
			}
			err := cmd.Wait()
			_ = input.Close()
			_ = output.Close()
			cancel()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ProcessState.Success() {
				t.Errorf("lease taker was not killed and reaped: %v; stderr: %s", err, stderr.String())
			}
		})
	}
	t.Cleanup(stop)
	ready := make([]byte, len("ready\n"))
	if _, err := io.ReadFull(output, ready); err != nil || string(ready) != "ready\n" {
		stop()
		t.Fatalf("lease taker readiness = %q (%v); stderr: %s", ready, err, stderr.String())
	}
	return stop
}

func leaseProcess() BusySendLaunchProcess {
	return BusySendLaunchProcess{Role: BusySendProcessHelper, PID: 900001,
		StartTime: procstarttimefix.LinuxProcStarttime, PIDNamespace: "pid:[4026535767]"}
}

func leaseConfig(s *Store, directory, launch string, p BusySendLaunchProcess) leaseChildConfig {
	return leaseChildConfig{Directory: directory, DBPath: s.Path(), StoreID: s.StoreID(), LaunchID: launch,
		Issuer: BusySendIssuer{Role: p.Role, PID: p.PID, StartTime: p.StartTime, PIDNamespace: p.PIDNamespace}}
}

func wantLeaseState(t *testing.T, s *Store, launch string, p BusySendLaunchProcess, want BusySendLeaseState) {
	t.Helper()
	if got := s.ProbeBusySendHelperLease(launch, p); got != want {
		t.Errorf("lease %s = %q; want %q", launch, got, want)
	}
}

// b.tdz: a kernel lock survives GC in the taker and disappears on process
// death. A tombstone must never replace the inode of an already-held lease.
func TestBtdzBusySendLeaseLifetimeAndTombstone(t *testing.T) {
	// Serial: replaces the process-global lease directory.
	s, _ := openTempStore(t)
	dir := filepath.Join(t.TempDir(), "leases")
	t.Cleanup(SetBusySendLeaseDirectoryForTest(dir))
	p := leaseProcess()
	wantLeaseState(t, s, "held", p, BusySendLeaseAbsent)
	if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("absent probe created a lease directory or failed to inspect it: %v", err)
	}
	stop := startLeaseChild(t, leaseConfig(s, dir, "held", p))
	wantLeaseState(t, s, "held", p, BusySendLeaseHeld)
	path := BusySendHelperLeasePathForTest(s.Path(), s.StoreID(), "held", p)
	before, err := os.Stat(path)
	if err != nil {
		t.Fatalf("take did not publish a lease: %v", err)
	}
	s.TombstoneBusySendHelperLease(context.Background(), "held", p)
	after, err := os.Stat(path)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("tombstone replaced the held lease: %v", err)
	}
	wantLeaseState(t, s, "held", p, BusySendLeaseHeld)
	stop()
	wantLeaseState(t, s, "held", p, BusySendLeaseReleased)
	s.TombstoneBusySendHelperLease(context.Background(), "gone", p)
	wantLeaseState(t, s, "gone", p, BusySendLeaseReleased)
	for _, tc := range []struct {
		path string
		mode os.FileMode
	}{
		{dir, 0o700},
		{BusySendHelperLeasePathForTest(s.Path(), s.StoreID(), "held", p), 0o600},
		{BusySendHelperLeasePathForTest(s.Path(), s.StoreID(), "gone", p), 0o600},
	} {
		info, err := os.Stat(tc.path)
		if err != nil {
			t.Error(err)
		} else if info.Mode().Perm() != tc.mode {
			t.Errorf("mode(%s) = %o; want %o", tc.path, info.Mode().Perm(), tc.mode)
		}
	}
}

// b.tdz, b.u3s: copies stay unknown and original inodes retain their locks
// and evidence, including when a restart renumbers the filesystem device.
func TestBtdzBusySendLeaseCopiesRenameAndMalformed(t *testing.T) {
	// Serial: replaces the process-global lease directory.
	for _, device := range []string{"matching-device", "TestBu3sRenumberedDevice"} {
		t.Run(device, func(t *testing.T) {
			checkLeaseCopiesRenameAndMalformed(t, device == "TestBu3sRenumberedDevice")
		})
	}
}

func checkLeaseCopiesRenameAndMalformed(t *testing.T, renumbered bool) {
	t.Helper()
	s, _ := openTempStore(t)
	dir := filepath.Join(t.TempDir(), "leases")
	t.Cleanup(SetBusySendLeaseDirectoryForTest(dir))
	p := leaseProcess()
	stop := startLeaseChild(t, leaseConfig(s, dir, "copy", p))
	path := BusySendHelperLeasePathForTest(s.Path(), s.StoreID(), "copy", p)
	if renumbered {
		rewriteLeaseRecordDevice(t, path)
	}
	original, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("take did not publish a lease: %v", err)
	}
	saved := path + ".original"
	if err := os.Rename(path, saved); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		data []byte
	}{
		{"same-directory-byte-copy", data},
		{"empty", nil},
		{"garbage", []byte("not a lease record\n")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(path, tc.data, 0o600); err != nil {
				t.Fatal(err)
			}
			copyInfo, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if os.SameFile(original, copyInfo) || original.Sys().(*syscall.Stat_t).Dev != copyInfo.Sys().(*syscall.Stat_t).Dev {
				t.Fatal("copy must have a different inode on the same filesystem")
			}
			wantLeaseState(t, s, "copy", p, BusySendLeaseUnknown)
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		})
	}
	if err := os.Rename(saved, path); err != nil {
		t.Fatal(err)
	}
	wantLeaseState(t, s, "copy", p, BusySendLeaseHeld)
	// A cp-style copy to a different directory preserves the basename and
	// bytes but has another inode. The original lock is still held.
	// A private 0700 directory, so only the record's inode mismatch can yield unknown.
	copyDir := filepath.Join(t.TempDir(), "copy")
	if err := os.Mkdir(copyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(copyDir, filepath.Base(path)), data, 0o600); err != nil {
		t.Fatal(err)
	}
	func() {
		restore := SetBusySendLeaseDirectoryForTest(copyDir)
		defer restore()
		wantLeaseState(t, s, "copy", p, BusySendLeaseUnknown)
	}()
	if renumbered {
		moved := dir + "-held-renamed"
		if err := os.Rename(dir, moved); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(SetBusySendLeaseDirectoryForTest(moved))
		wantLeaseState(t, s, "copy", p, BusySendLeaseHeld)
		dir = moved
	}
	stop()
	wantLeaseState(t, s, "copy", p, BusySendLeaseReleased)
	// Moving the directory on the same filesystem retains the record's inode.
	moved := dir + "-renamed"
	if err := os.Rename(dir, moved); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(SetBusySendLeaseDirectoryForTest(moved))
	wantLeaseState(t, s, "copy", p, BusySendLeaseReleased)
}

// b.tdz: GC retains every referenced proof, including a superseded Launch's
// released helper, and retains a live unreferenced holder until its death.
func TestBtdzBusySendLeaseGCReferencesAndLocks(t *testing.T) {
	// Serial: replaces the process-global lease directory.
	s, records := seedBusySendRecordsRow(t)
	dir := filepath.Join(t.TempDir(), "leases")
	t.Cleanup(SetBusySendLeaseDirectoryForTest(dir))
	p := leaseProcess()
	mustExec(t, s.db, `INSERT INTO busy_send_launch_processes
	    (launch_id,role,store_id,pid,start_time,pid_namespace,recorded_at_ms) VALUES (?,?,?,?,?,?,12345)`,
		records.oldLaunch, p.Role, s.StoreID(), p.PID, p.StartTime, p.PIDNamespace)
	s.TombstoneBusySendHelperLease(context.Background(), records.oldLaunch, p)
	s.TombstoneBusySendHelperLease(context.Background(), "orphan", p)
	stop := startLeaseChild(t, leaseConfig(s, dir, "live-orphan", p))
	// b.svg: execution time is incidental; keep zero-wait admission.
	if err := s.WithImmediateWorkBudgetForTest(30 * time.Second).GCBusySendHelperLeases(context.Background()); err != nil {
		t.Fatal(err)
	}
	wantLeaseState(t, s, records.oldLaunch, p, BusySendLeaseReleased)
	wantLeaseState(t, s, "orphan", p, BusySendLeaseAbsent)
	wantLeaseState(t, s, "live-orphan", p, BusySendLeaseHeld)
	stop()
	// b.svg: execution time is incidental; keep zero-wait admission.
	if err := s.WithImmediateWorkBudgetForTest(30 * time.Second).GCBusySendHelperLeases(context.Background()); err != nil {
		t.Fatal(err)
	}
	wantLeaseState(t, s, "live-orphan", p, BusySendLeaseAbsent)
	wantLeaseState(t, s, records.oldLaunch, p, BusySendLeaseReleased)
}

// b.tdz: unpublished temp files have no row references. GC removes only
// unlocked reserved names, and revisits a locked temp once its lock clears.
func TestBtdzBusySendLeaseGCTemporaryFiles(t *testing.T) {
	// Serial: replaces the process-global lease directory.
	s, _ := openTempStore(t)
	// t.TempDir directories are 0755; production accepts only a 0700 lease directory.
	dir := filepath.Join(t.TempDir(), "leases")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(SetBusySendLeaseDirectoryForTest(dir))
	unlocked := BusySendHelperLeaseTempPathForTest(s.Path(), "unlocked")
	held := BusySendHelperLeaseTempPathForTest(s.Path(), "held")
	unrelated := filepath.Join(dir, "operator-note")
	nearPrefix := filepath.Join(dir, ".busy-send-lease-tmp")
	for _, path := range []string{unlocked, held, unrelated, nearPrefix} {
		if err := os.WriteFile(path, []byte("unfinished acquisition\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	file, err := os.OpenFile(held, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	heldInfo, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	check := func(path string, exists bool) {
		t.Helper()
		data, err := os.ReadFile(path)
		if !exists {
			if !errors.Is(err, os.ErrNotExist) {
				t.Errorf("GC left collectable temp %s: %v", path, err)
			}
		} else if err != nil || string(data) != "unfinished acquisition\n" {
			t.Errorf("GC changed protected entry %s: %q (%v)", path, data, err)
		}
	}
	// b.svg: execution time is incidental; keep zero-wait admission.
	if err := s.WithImmediateWorkBudgetForTest(30 * time.Second).GCBusySendHelperLeases(context.Background()); err != nil {
		t.Fatal(err)
	}
	check(unlocked, false)
	check(held, true)
	check(unrelated, true)
	check(nearPrefix, true)
	if after, err := os.Stat(held); err != nil || !os.SameFile(heldInfo, after) {
		t.Errorf("GC replaced the locked temp inode: %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	// b.svg: execution time is incidental; keep zero-wait admission.
	if err := s.WithImmediateWorkBudgetForTest(30 * time.Second).GCBusySendHelperLeases(context.Background()); err != nil {
		t.Fatal(err)
	}
	check(held, false)
	check(unrelated, true)
	check(nearPrefix, true)
}

// b.tdz: a candidate can be renamed away after GC locks its fd. Both final
// and temporary cleanup must preserve the different inode now at that path.
func TestBtdzBusySendLeaseGCInodeSwap(t *testing.T) {
	// Serial: replaces the process-global directory and GC boundary callback.
	for _, kind := range []string{"final", "temp"} {
		t.Run(kind, func(t *testing.T) {
			s, _ := openTempStore(t)
			root := t.TempDir()
			dir := filepath.Join(root, "leases")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(SetBusySendLeaseDirectoryForTest(dir))
			candidate := BusySendHelperLeasePathForTest(s.Path(), s.StoreID(), "orphan", leaseProcess())
			if kind == "temp" {
				candidate = BusySendHelperLeaseTempPathForTest(s.Path(), "orphan")
			}
			// No row references either specimen. Content is deliberately not
			// exit evidence: orphan cleanup must also collect incomplete files.
			if err := os.WriteFile(candidate, []byte("old candidate\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			originalInfo, err := os.Stat(candidate)
			if err != nil {
				t.Fatal(err)
			}
			// Keep staging/renamed paths outside GC's directory so this case
			// doesn't depend on directory iteration order or a second scan.
			replacement := filepath.Join(root, "replacement")
			saved := filepath.Join(root, "saved-original")
			if err := os.WriteFile(replacement, []byte("held replacement\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			file, err := os.OpenFile(replacement, os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = file.Close() })
			if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
				t.Fatal(err)
			}
			replacementInfo, err := file.Stat()
			if err != nil {
				t.Fatal(err)
			}
			swapped := false
			t.Cleanup(SetBusySendLeaseGCBeforeIdentityCheckForTest(func(path string) {
				if path != candidate || swapped {
					return
				}
				// A distinct fd must fail a shared lock: this pins the causal
				// barrier after GC's exclusive lock, without a timing race.
				probe, err := os.Open(path)
				if err != nil {
					t.Fatal(err)
				}
				lockErr := unix.Flock(int(probe.Fd()), unix.LOCK_SH|unix.LOCK_NB)
				closeErr := probe.Close()
				if !errors.Is(lockErr, unix.EWOULDBLOCK) {
					t.Fatalf("GC candidate not exclusively locked at swap boundary: %v", lockErr)
				}
				if closeErr != nil {
					t.Fatal(closeErr)
				}
				if err := os.Rename(path, saved); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(replacement, path); err != nil {
					t.Fatal(err)
				}
				swapped = true
			}))
			// b.svg: execution time is incidental; keep zero-wait admission.
			if err := s.WithImmediateWorkBudgetForTest(30 * time.Second).GCBusySendHelperLeases(context.Background()); err != nil {
				t.Fatal(err)
			}
			if !swapped {
				t.Fatal("GC never reached the locked candidate's identity check")
			}
			for _, tc := range []struct {
				path string
				info os.FileInfo
				data string
			}{
				{candidate, replacementInfo, "held replacement\n"},
				{saved, originalInfo, "old candidate\n"},
			} {
				if after, err := os.Stat(tc.path); err != nil || !os.SameFile(tc.info, after) {
					t.Errorf("GC unlinked or replaced %s: %v", tc.path, err)
				}
				if data, err := os.ReadFile(tc.path); err != nil || string(data) != tc.data {
					t.Errorf("GC changed %s: %q (%v)", tc.path, data, err)
				}
			}
		})
	}
}

// b.tdz: default routing must canonicalize both a DB symlink and a parent
// alias. A constant test-directory override would hide this regression.
func TestBtdzBusySendLeasePhysicalDBAliases(t *testing.T) {
	// Serial: exercises default routing, isolated entirely under t.TempDir.
	s, _ := openTempStore(t)
	p := leaseProcess()
	path := BusySendHelperLeasePathForTest(s.Path(), s.StoreID(), "alias", p)
	wantDir := filepath.Join(filepath.Dir(s.Path()), ".busy-send-leases", filepath.Base(s.Path()))
	if filepath.Dir(path) != wantDir {
		t.Errorf("physical lease directory = %s; want %s", filepath.Dir(path), wantDir)
	}
	aliasDir := t.TempDir()
	fileAlias := filepath.Join(aliasDir, "db-alias")
	parentAlias := filepath.Join(aliasDir, "parent-alias")
	if err := os.Symlink(s.Path(), fileAlias); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(s.Path()), parentAlias); err != nil {
		t.Fatal(err)
	}
	stop := startLeaseChild(t, leaseConfig(s, "", "alias", p))
	for _, dbPath := range []string{fileAlias, filepath.Join(parentAlias, filepath.Base(s.Path()))} {
		if got := BusySendHelperLeasePathForTest(dbPath, s.StoreID(), "alias", p); got != path {
			t.Errorf("alias path = %s; want %s", got, path)
		}
		alias, err := Open(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		wantLeaseState(t, alias, "alias", p, BusySendLeaseHeld)
		alias.TombstoneBusySendHelperLease(context.Background(), "alias", p)
		wantLeaseState(t, s, "alias", p, BusySendLeaseHeld)
		if err := alias.Close(); err != nil {
			t.Fatal(err)
		}
	}
	stop()
	wantLeaseState(t, s, "alias", p, BusySendLeaseReleased)
	for _, directory := range []string{wantDir, filepath.Dir(wantDir)} {
		info, err := os.Stat(directory)
		if err != nil {
			t.Error(err)
		} else if info.Mode().Perm() != 0o700 {
			t.Errorf("mode(%s) = %o; want 700", directory, info.Mode().Perm())
		}
	}
}

// b.tdz: an exec child stays alive after its lease taker dies, yet the
// parent's probe must see released, proving the lease was close-on-exec.
func TestBtdzBusySendLeaseCloseOnExec(t *testing.T) {
	// Serial: replaces the process-global lease directory.
	s, _ := openTempStore(t)
	dir := filepath.Join(t.TempDir(), "leases")
	t.Cleanup(SetBusySendLeaseDirectoryForTest(dir))
	p := leaseProcess()
	input, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = input.Close(); _ = writer.Close() })
	reader, output, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reader.Close(); _ = output.Close() })
	deadline := leaseWaitDeadline(t, 5*time.Second)
	if err := reader.SetReadDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	if err := writer.SetWriteDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	cfg := leaseConfig(s, dir, "exec", p)
	cfg.ExecChild = true
	stop := startLeaseChild(t, cfg, input, output)
	_ = input.Close()
	_ = output.Close()
	readLine := func(want string) {
		t.Helper()
		got := make([]byte, len(want))
		if _, err := io.ReadFull(reader, got); err != nil || string(got) != want {
			t.Fatalf("exec child = %q (%v); want %q", got, err, want)
		}
	}
	// Also drain to EOF on early assertion failure, releasing the exec child.
	t.Cleanup(func() {
		// The taker also inherited output, so it must exit before EOF is
		// possible, including when readLine fails before the explicit stop.
		stop()
		_ = writer.Close()
		if err := reader.SetReadDeadline(leaseWaitDeadline(t, time.Second)); err != nil {
			t.Error(err)
			return
		}
		if _, err := io.Copy(io.Discard, reader); err != nil {
			t.Errorf("exec child cleanup did not reach EOF: %v", err)
		}
	})
	readLine("ready\n")
	wantLeaseState(t, s, "exec", p, BusySendLeaseHeld)
	stop()
	if _, err := io.WriteString(writer, "ping\n"); err != nil {
		t.Fatal(err)
	}
	readLine("alive\n")
	wantLeaseState(t, s, "exec", p, BusySendLeaseReleased)
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if remaining, err := io.ReadAll(reader); err != nil || len(remaining) != 0 {
		t.Fatalf("exec child's exit barrier = %q (%v); want EOF", remaining, err)
	}
}

// rewriteLeaseRecordDevice models a restart that reattaches the same
// filesystem under another st_dev, preserving everything but bytes 8:16.
func rewriteLeaseRecordDevice(t *testing.T, path string) (oldDev, currentDev uint64) {
	t.Helper()
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || len(data) < 16 {
		t.Fatalf("read lease record: %v (size %d)", err, len(data))
	}
	stat := before.Sys().(*syscall.Stat_t)
	currentDev = uint64(stat.Dev)
	oldDev = currentDev ^ 0x0f
	file, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	var field [8]byte
	binary.LittleEndian.PutUint64(field[:], oldDev)
	_, writeErr := file.WriteAt(field[:], 8)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil || !os.SameFile(before, after) || after.Mode() != before.Mode() || after.Size() != before.Size() {
		t.Fatalf("device substitution changed the lease inode, mode or size: %v", err)
	}
	if after.Sys().(*syscall.Stat_t).Uid != stat.Uid {
		t.Fatal("device substitution changed the lease owner")
	}
	binary.LittleEndian.PutUint64(data[8:16], oldDev)
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("device substitution changed bytes outside the device field: %v", err)
	}
	return oldDev, currentDev
}

// b.u3s: the released lease from before a restart remains exit evidence
// when the original filesystem and inode acquire a new device number.
func TestBu3sLeaseReleasedAfterDeviceRenumbering(t *testing.T) {
	// Serial: replaces the process-global lease directory.
	s, _ := openTempStore(t)
	dir := filepath.Join(t.TempDir(), "leases")
	t.Cleanup(SetBusySendLeaseDirectoryForTest(dir))
	p := leaseProcess()
	stop := startLeaseChild(t, leaseConfig(s, dir, "restart", p))
	wantLeaseState(t, s, "restart", p, BusySendLeaseHeld)
	stop()
	wantLeaseState(t, s, "restart", p, BusySendLeaseReleased)
	oldDev, currentDev := rewriteLeaseRecordDevice(t, BusySendHelperLeasePathForTest(s.Path(), s.StoreID(), "restart", p))
	t.Logf("record device %d; current device %d; inode unchanged", oldDev, currentDev)
	wantLeaseState(t, s, "restart", p, BusySendLeaseReleased)
}

// b.u3s: device renumbering cannot hide a live holder, and abrupt death
// releases its kernel lock without any clean-release or tombstone call.
func TestBu3sLeaseHeldAndKilledAfterDeviceRenumbering(t *testing.T) {
	// Serial: replaces the process-global lease directory.
	s, _ := openTempStore(t)
	dir := filepath.Join(t.TempDir(), "leases")
	t.Cleanup(SetBusySendLeaseDirectoryForTest(dir))
	p := leaseProcess()
	stop := startLeaseChild(t, leaseConfig(s, dir, "live", p))
	wantLeaseState(t, s, "live", p, BusySendLeaseHeld)
	rewriteLeaseRecordDevice(t, BusySendHelperLeasePathForTest(s.Path(), s.StoreID(), "live", p))
	wantLeaseState(t, s, "live", p, BusySendLeaseHeld)
	stop() // startLeaseChild kills and reaps the holder.
	wantLeaseState(t, s, "live", p, BusySendLeaseReleased)
}

// b.u3s: a separately published tombstone also survives device renumbering.
func TestBu3sLeaseTombstoneAfterDeviceRenumbering(t *testing.T) {
	// Serial: replaces the process-global lease directory.
	s, _ := openTempStore(t)
	t.Cleanup(SetBusySendLeaseDirectoryForTest(filepath.Join(t.TempDir(), "leases")))
	p := leaseProcess()
	s.TombstoneBusySendHelperLease(context.Background(), "tombstone", p)
	wantLeaseState(t, s, "tombstone", p, BusySendLeaseReleased)
	rewriteLeaseRecordDevice(t, BusySendHelperLeasePathForTest(s.Path(), s.StoreID(), "tombstone", p))
	wantLeaseState(t, s, "tombstone", p, BusySendLeaseReleased)
}

// b.u3s: pinned 0.21.1 hooks keep writing these literal v1 bytes even if a
// future publisher changes. Both matching and renumbered records must work.
func TestBu3sLeaseLiteralVersionOne(t *testing.T) {
	// Serial: replaces the process-global lease directory.
	s, _ := openTempStore(t)
	dir := filepath.Join(t.TempDir(), "leases")
	t.Cleanup(SetBusySendLeaseDirectoryForTest(dir))
	p := leaseProcess()
	stop := startLeaseChild(t, leaseConfig(s, dir, "legacy", p))
	path := BusySendHelperLeasePathForTest(s.Path(), s.StoreID(), "legacy", p)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	stat := info.Sys().(*syscall.Stat_t)
	var record [24]byte
	copy(record[:8], "ADBSL001")
	binary.LittleEndian.PutUint64(record[8:16], uint64(stat.Dev))
	binary.LittleEndian.PutUint64(record[16:24], stat.Ino)
	if err := os.WriteFile(path, record[:], 0o600); err != nil {
		t.Fatal(err)
	}
	wantLeaseState(t, s, "legacy", p, BusySendLeaseHeld)
	rewriteLeaseRecordDevice(t, path)
	wantLeaseState(t, s, "legacy", p, BusySendLeaseHeld)
	stop()
	wantLeaseState(t, s, "legacy", p, BusySendLeaseReleased)
}

// b.u3s: accepting a renumbered device must retain every other record guard.
func TestBu3sLeaseDeviceMalformed(t *testing.T) {
	// Serial: replaces the process-global lease directory.
	for _, kind := range []string{"mode", "owner", "short", "long", "magic", "inode"} {
		t.Run(kind, func(t *testing.T) {
			s, _ := openTempStore(t)
			t.Cleanup(SetBusySendLeaseDirectoryForTest(filepath.Join(t.TempDir(), "leases")))
			p := leaseProcess()
			s.TombstoneBusySendHelperLease(context.Background(), "malformed", p)
			wantLeaseState(t, s, "malformed", p, BusySendLeaseReleased)
			path := BusySendHelperLeasePathForTest(s.Path(), s.StoreID(), "malformed", p)
			rewriteLeaseRecordDevice(t, path)
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "mode":
				if err := os.Chmod(path, 0o640); err != nil {
					t.Fatal(err)
				}
			case "owner":
				if err := os.Chown(path, os.Geteuid()+1, -1); err != nil {
					if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
						t.Skip("changing the record owner requires chown capability")
					}
					t.Fatal(err)
				}
			default:
				switch kind {
				case "short":
					data = data[:len(data)-1]
				case "long":
					data = append(data, 0)
				case "magic":
					data[0] ^= 0xff
				case "inode":
					binary.LittleEndian.PutUint64(data[16:24], binary.LittleEndian.Uint64(data[16:24])^1)
				}
				if err := os.WriteFile(path, data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			wantLeaseState(t, s, "malformed", p, BusySendLeaseUnknown)
		})
	}
}

// b.u3s: the store guards used by real and check-only namespace repair must
// reject an invisible sibling's held lease even after device renumbering.
func TestBu3sLeaseDeviceBlocksNamespaceRepair(t *testing.T) {
	// Serial: real child holders use the default physical lease routing.
	for _, mode := range []string{"real", "check-only"} {
		t.Run(mode, func(t *testing.T) {
			s, records := seedBusySendRecordsRow(t)
			p := leaseProcess() // Synthetic sibling identity, outside local /proc evidence.
			mustExec(t, s.db, `INSERT INTO busy_send_launch_processes
			    (launch_id,role,store_id,pid,start_time,pid_namespace,recorded_at_ms) VALUES (?,?,?,?,?,?,12345)`,
				records.oldLaunch, p.Role, s.StoreID(), p.PID, p.StartTime, p.PIDNamespace)
			stop := startLeaseChild(t, leaseConfig(s, "", records.oldLaunch, p))
			wantLeaseState(t, s, records.oldLaunch, p, BusySendLeaseHeld)
			rewriteLeaseRecordDevice(t, BusySendHelperLeasePathForTest(s.Path(), s.StoreID(), records.oldLaunch, p))
			path := s.Path()
			before := dbDump(t, path)
			var got BusySendPIDNamespaceCounts
			var err error
			if mode == "check-only" {
				// ReadSnapshot requires no source descriptor in this process;
				// the lease child holds only its lease, never the source DB.
				if err := s.Close(); err != nil {
					t.Fatal(err)
				}
				got, err = CountBusySendPIDNamespaceSnapshot(context.Background(), path, p.PIDNamespace, 1000)
			} else {
				got, err = s.ForgetBusySendPIDNamespace(context.Background(), p.PIDNamespace)
			}
			if !errors.Is(err, ErrBusySendPIDNamespaceLeaseHeld) {
				t.Errorf("namespace repair = %+v, %v; want held-lease refusal", got, err)
			}
			if !reflect.DeepEqual(got, emptyPIDNamespaceCounts()) {
				t.Errorf("refused repair counts = %+v; want empty counts", got)
			}
			if after := dbDump(t, path); !reflect.DeepEqual(after, before) {
				t.Error("held-lease refusal changed store rows")
			}
			stop()
		})
	}
}
