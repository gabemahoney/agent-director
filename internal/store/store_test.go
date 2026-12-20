package store

import (
	"context"
	"database/sql/driver"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/gabemahoney/agent-director/internal/testsupport/sandboxguard"
	"github.com/gabemahoney/agent-director/internal/trail"
)

// b.w84: filesystem names must remain literal through normal opens and the
// observation pool's replacement/restoration, including relative store paths.
func TestStorePathURICharacters(t *testing.T) {
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"absolute", "relative", "double-leading-slash"} {
		t.Run(name, func(t *testing.T) {
			for _, leaf := range []string{"ab", "a?b", "a#b", "a%b", "a%3Fb", "a?mode=ro"} {
				t.Run(leaf, func(t *testing.T) {
					root := t.TempDir()
					path := filepath.Join(root, leaf, "state.db")
					input := path
					switch name {
					case "relative":
						input, err = filepath.Rel(cwd, path)
						if err != nil {
							t.Fatal(err)
						}
					case "double-leading-slash":
						// Concatenate so filepath.Join cannot clean away the second /.
						input = "/" + path
					}
					s, openErr := OpenOrInit(input)
					if openErr != nil {
						t.Errorf("OpenOrInit(%q): %v", input, openErr)
					} else if err := s.Close(); err != nil {
						t.Fatal(err)
					}
					if fi, err := os.Stat(path); err != nil || !fi.Mode().IsRegular() {
						t.Errorf("database at exact path %q: %v (%v)", path, fi, err)
					}
					entries, err := os.ReadDir(root)
					if err != nil {
						t.Fatal(err)
					}
					if len(entries) != 1 || entries[0].Name() != leaf || !entries[0].IsDir() {
						t.Errorf("unexpected entries beside %q (possible truncated or decoded filename): %v", leaf, entries)
					}
					if openErr != nil {
						return
					}
					s, err = Open(input)
					if err != nil {
						t.Fatalf("Open(%q): %v", input, err)
					}
					defer s.Close()
					check := func(stage string) {
						t.Helper()
						var id string
						if err := s.db.QueryRow("SELECT value FROM store_meta WHERE key = 'store_id'").Scan(&id); err != nil {
							t.Fatalf("%s: read store identity: %v", stage, err)
						}
						if id != s.storeID {
							t.Fatalf("%s: store identity = %q, want %q", stage, id, s.storeID)
						}
					}
					check("normal")
					stop, err := ObserveSQLiteForTest(s, func(d driver.Driver) driver.Driver { return d })
					if err != nil {
						t.Fatal(err)
					}
					defer func() {
						if err := stop(context.Background()); err != nil {
							t.Error(err)
						}
					}()
					check("observed")
					if err := stop(context.Background()); err != nil {
						t.Fatal(err)
					}
					check("restored")
				})
			}
		})
	}
}

// envFreshInitHelper is the env var that flips this test binary into
// helper-process mode for TestConcurrentFreshInit_NoSqliteBusyRace. The
// helper does a single OpenOrInit against the path the parent passes via
// the same env var (value = DB path), then exits 0 on success / 1 with the
// error printed to stderr on failure. See go-style subprocess test pattern
// (Go stdlib uses the same trick in os/exec, syscall, etc.).
const envFreshInitHelper = "AD_STORE_TEST_FRESH_INIT_HELPER"

// TestMain dispatches to the helper-process code path before the testing
// framework starts when the helper env var is set. This keeps the helper
// invisible to `go test -list`/normal test runs while letting the
// concurrent-fresh-init test fork the same binary as N subprocesses.
//
// For non-helper runs, TestMain also redirects HOME to a temp dir so the
// trail singleton writes under <home>/.config/agent-director/ rather than the real
// user home. Because trail.Default() is a process-level once.Do singleton
// whose path is locked in on first use, HOME must be set here (via os.Setenv,
// before m.Run) — a per-test t.Setenv would apply too late to retarget it.
// The spawned fresh-init helper subprocess inherits this HOME. Trail tests
// (trail_emit_test.go) read storeTrailDir to locate the file.
func TestMain(m *testing.M) {
	// Guard first: the fresh-init helper dispatch below reaches OpenOrInit, so
	// the marker must be checked before any code path can open a store. The
	// spawned helper child inherits the marker from this process's env.
	sandboxguard.Require()
	if dbPath := os.Getenv(envFreshInitHelper); dbPath != "" {
		freshInitHelperMain(dbPath)
		return
	}
	home, err := os.MkdirTemp("", "ad-store-home-*")
	if err != nil {
		panic("TestMain: MkdirTemp: " + err.Error())
	}
	defer os.RemoveAll(home)
	if err := os.Setenv("HOME", home); err != nil {
		panic("TestMain: Setenv HOME: " + err.Error())
	}
	// Trail resolves its directory as <home>/.config/agent-director/; create
	// it up front so the singleton's first append succeeds and the trail
	// helpers read from the same place.
	storeTrailDir = filepath.Join(home, ".config", "agent-director")
	if err := os.MkdirAll(storeTrailDir, 0o755); err != nil {
		panic("TestMain: MkdirAll: " + err.Error())
	}
	if os.Getenv("AD_CURSOR_TRAIL_FAILURE_CHILD") == "" {
		// b.zgv: a cancelable emit starts the singleton worker outside every bubble.
		// The unwritable-trail child must instead resolve its own fault-injection HOME.
		ctx, cancel := context.WithCancel(context.Background())
		err := trail.Emit(ctx, "ad.test.synctest_warmup", nil)
		cancel()
		if err != nil {
			panic("TestMain: start trail worker: " + err.Error())
		}
	}
	os.Exit(m.Run())
}

// freshInitHelperMain runs a single OpenOrInit against dbPath and exits
// 0 on success / 1 with the error on stderr. The parent test interprets a
// non-zero exit (especially one mentioning SQLITE_BUSY) as a repro of b.ng9.
func freshInitHelperMain(dbPath string) {
	s, err := OpenOrInit(dbPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err.Error())
		os.Exit(1)
	}
	if err := s.Close(); err != nil {
		fmt.Fprintln(os.Stderr, err.Error())
		os.Exit(1)
	}
	os.Exit(0)
}

// TestConcurrentOpenOrInitWithWrites is the regression gate for b.x2m
// (burst-spawned hooks fail with SQLITE_BUSY because every new connection
// re-ran PRAGMA journal_mode=WAL and the DSN had no busy_timeout).
//
// N goroutines simultaneously OpenOrInit the same DB file, then each
// performs an insert + state transition (the exact pattern a SessionStart
// hook executes). All must succeed; any SQLITE_BUSY surfacing here means
// the fix has regressed.
func TestConcurrentOpenOrInitWithWrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	const workers = 20

	var start sync.WaitGroup
	var done sync.WaitGroup
	start.Add(1)
	done.Add(workers)
	errs := make(chan error, workers)

	for i := 0; i < workers; i++ {
		i := i
		go func() {
			defer done.Done()
			start.Wait()

			s, err := OpenOrInit(path)
			if err != nil {
				errs <- fmt.Errorf("worker %d: OpenOrInit: %w", i, err)
				return
			}
			defer s.Close()

			sp := Spawn{
				InstanceID:      fmt.Sprintf("burst-worker-%02d", i),
				State:           StatePending,
				CWD:             "/tmp",
				TmuxSessionName: fmt.Sprintf("cd-burst-%02d", i),
				RelayMode:       "off",
			}
			// The create's pane identity write lands before the agent's hook
			// (SR-22.9: a hook applies only from the recorded pane process).
			if err := insertAgentRow(s, sp); err != nil {
				errs <- fmt.Errorf("worker %d: insertAgentRow: %w", i, err)
				return
			}
			if err := agentHook(s, sp.InstanceID, StateWaiting, false, "test_seed"); err != nil {
				errs <- fmt.Errorf("worker %d: ApplyHookTransition: %w", i, err)
				return
			}
		}()
	}

	start.Done()
	done.Wait()
	close(errs)

	var failed int
	for err := range errs {
		t.Error(err)
		failed++
	}
	if failed > 0 {
		t.Fatalf("%d/%d concurrent OpenOrInit+write attempts failed", failed, workers)
	}

	// Sanity check: every worker's row landed in the waiting state.
	s, err := OpenOrInit(path)
	if err != nil {
		t.Fatalf("post-burst OpenOrInit: %v", err)
	}
	defer s.Close()
	for i := 0; i < workers; i++ {
		id := fmt.Sprintf("burst-worker-%02d", i)
		state, err := s.GetSpawnState(id)
		if err != nil {
			t.Errorf("GetSpawnState(%s): %v", id, err)
			continue
		}
		if state != StateWaiting {
			t.Errorf("%s: state = %q, want %q", id, state, StateWaiting)
		}
	}
}

// TestConcurrentFreshInit_NoSqliteBusyRace is the regression gate for b.ng9
// (cross-process SQLITE_BUSY race on PRAGMA journal_mode=WAL during fresh-DB
// init). N subprocesses simultaneously OpenOrInit the same nonexistent path;
// without the flock serialization in ensureJournalModeWAL one or more losers
// crash with "store: set journal_mode=wal: ... SQLITE_BUSY" because SQLite's
// busy_timeout does not retry the EXCLUSIVE-lock acquisition that the
// WAL-mode transition performs.
//
// In-process goroutine concurrency (see TestConcurrentOpenOrInitWithWrites)
// is insufficient: every goroutine shares the same *sql.DB pool and lock,
// so the journal-mode write only happens once. The race only manifests when
// each caller has its own pool — i.e. across processes.
func TestConcurrentFreshInit_NoSqliteBusyRace(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess fan-out is slow under -short")
	}
	dbPath := filepath.Join(t.TempDir(), "state.db")
	const procs = 8

	var start sync.WaitGroup
	var done sync.WaitGroup
	start.Add(1)
	done.Add(procs)

	type result struct {
		i      int
		err    error
		stderr string
	}
	results := make(chan result, procs)

	for i := 0; i < procs; i++ {
		i := i
		go func() {
			defer done.Done()
			start.Wait()

			cmd := exec.Command(os.Args[0], "-test.run=^$") //nolint:gosec // path is the test binary itself
			cmd.Env = append(os.Environ(), envFreshInitHelper+"="+dbPath)
			out, err := cmd.CombinedOutput()
			results <- result{i: i, err: err, stderr: string(out)}
		}()
	}

	start.Done()
	done.Wait()
	close(results)

	var failed int
	for r := range results {
		if r.err != nil {
			failed++
			t.Errorf("helper proc %d: %v\noutput:\n%s", r.i, r.err, r.stderr)
			if strings.Contains(r.stderr, "SQLITE_BUSY") {
				t.Logf("helper proc %d hit SQLITE_BUSY (b.ng9 repro)", r.i)
			}
		}
	}
	if failed > 0 {
		t.Fatalf("%d/%d concurrent fresh-init subprocesses failed", failed, procs)
	}

	// Final state: DB file exists and reports journal_mode=wal.
	s, err := Open(dbPath)
	if err != nil {
		t.Fatalf("post-race Open: %v", err)
	}
	defer s.Close()
	var mode string
	if err := s.db.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil {
		t.Fatalf("read journal_mode: %v", err)
	}
	if mode != "wal" {
		t.Fatalf("post-race journal_mode = %q, want wal", mode)
	}
}
