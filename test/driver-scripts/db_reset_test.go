package driverscripts_test

import (
	"os"
	"path/filepath"
	"testing"
)

// fakeLogged stands in for tmux, pkill and agent-director: it logs
// "<tool> <args>" to $FAKE_TOOL_LOG and succeeds.
const fakeLogged = `#!/bin/sh
printf '%s %s\n' "$(basename "$0")" "$*" >> "$FAKE_TOOL_LOG"
`

// dbResetUnderTest is test/driver/db-reset.sh, or DB_RESET_UNDER_TEST=<path>
// to prove the fails-before direction against a pre-fix copy.
func dbResetUnderTest(t *testing.T) string {
	t.Helper()
	if p := os.Getenv("DB_RESET_UNDER_TEST"); p != "" {
		return p
	}
	return driverScript(t, "db-reset.sh")
}

// TestDBResetRefusesOutsideTheHarness (b.8yq): unless AGENT_DIRECTOR_TEST_HARNESS
// is exactly 1, db-reset.sh exits 2 with its refusal, runs no tmux, pkill or
// agent-director, and leaves the store as it was. Never set the marker to 1 here.
func TestDBResetRefusesOutsideTheHarness(t *testing.T) {
	script := dbResetUnderTest(t)
	const wantStderr = "db-reset: refusing to run outside the Docker test harness container (AGENT_DIRECTOR_TEST_HARNESS=1 unset; test/Dockerfile sets it).\n" +
		"db-reset: it ends every tmux server of its user and deletes ~/.config/agent-director/state.db, so it runs only there. Nothing was changed. Run the harness with: make test-docker EPIC=<slug>\n"
	for _, tc := range []struct {
		name   string
		marker []string // env(1) assignments after -u AGENT_DIRECTOR_TEST_HARNESS
	}{
		{"unset", nil},
		{"empty", []string{"AGENT_DIRECTOR_TEST_HARNESS="}},
		{"0", []string{"AGENT_DIRECTOR_TEST_HARNESS=0"}},
		{"true", []string{"AGENT_DIRECTOR_TEST_HARNESS=true"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, bin := t.TempDir(), t.TempDir()
			store := filepath.Join(home, ".config", "agent-director")
			if err := os.MkdirAll(store, 0o700); err != nil {
				t.Fatal(err)
			}
			seeded := map[string]string{}
			for _, name := range []string{"state.db", "state.db-wal", "state.db-shm", ".busy-send-leases/state.db/old.lease"} {
				seeded[name] = "seeded " + name
				if err := os.MkdirAll(filepath.Dir(filepath.Join(store, name)), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(store, name), []byte(seeded[name]), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			for _, name := range []string{"tmux", "pkill", "agent-director"} {
				if err := os.WriteFile(filepath.Join(bin, name), []byte(fakeLogged), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			logPath := filepath.Join(t.TempDir(), "calls.log")

			args := append(append([]string{"-u", "AGENT_DIRECTOR_TEST_HARNESS"}, tc.marker...), "bash", script)
			r := run(t, []string{
				"HOME=" + home, "TMUX_TMPDIR=" + t.TempDir(), "FAKE_TOOL_LOG=" + logPath,
				"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"),
			}, "", "env", args...)

			if r.code != 2 || r.stdout != "" || r.stderr != wantStderr {
				t.Errorf("want exit 2, no stdout and stderr %q: %s", wantStderr, r)
			}
			if calls, err := os.ReadFile(logPath); err == nil {
				t.Errorf("ran %q, want nothing run", calls)
			}
			for name, want := range seeded {
				if got, err := os.ReadFile(filepath.Join(store, name)); err != nil || string(got) != want {
					t.Errorf("%s = %q (%v) after the refusal, want it untouched: %q", name, got, err, want)
				}
			}
		})
	}
}

// b.tdz: reset removes this DB's leases after its owned processes are gone
// and before rebuilding SQLite. Every process/tool observation is isolated.
func TestDBResetRemovesLeasesAfterTeardown(t *testing.T) {
	home, bin := t.TempDir(), t.TempDir()
	store := filepath.Join(home, ".config", "agent-director")
	leaseDir := filepath.Join(store, ".busy-send-leases", "state.db")
	oldLease := filepath.Join(leaseDir, "old.lease")
	otherLease := filepath.Join(store, ".busy-send-leases", "other.db", "keep.lease")
	logPath := filepath.Join(home, "calls.log")
	for path, body := range map[string]string{
		filepath.Join(store, "state.db"):     "old database\n",
		filepath.Join(store, "state.db-wal"): "old wal\n",
		filepath.Join(store, "state.db-shm"): "old shm\n",
		oldLease:                             "old lifetime evidence\n",
		otherLease:                           "other store\n",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Fake find prevents discovery of any real tmux sockets. The fake process
	// is immediately gone, so no sleep, signal or real process check is needed.
	for name, body := range map[string]string{
		"find": `#!/bin/sh
printf '%s\n' "$DB_RESET_SOCKET"
`,
		"tmux": `#!/bin/sh
case " $* " in
  *' list-panes '*) printf '424242\n' ;;
  *' kill-server '*)
    if [ -f "$DB_RESET_OLD_LEASE" ]; then
      printf 'teardown-with-leases\n' >> "$FAKE_TOOL_LOG"
    else
      printf 'teardown-without-leases\n' >> "$FAKE_TOOL_LOG"
    fi ;;
  *) exit 99 ;;
esac
`,
		"pgrep": `#!/bin/sh
if [ -f "$DB_RESET_OLD_LEASE" ]; then
  printf 'exit-check-with-leases\n' >> "$FAKE_TOOL_LOG"
else
  printf 'exit-check-without-leases\n' >> "$FAKE_TOOL_LOG"
fi
exit 1
`,
		"pkill": "#!/bin/sh\nexit 99\n",
		"agent-director": `#!/bin/sh
[ "$*" = list ] || exit 99
if [ -e "$DB_RESET_LEASE_DIR" ] || [ -L "$DB_RESET_LEASE_DIR" ]; then
  printf 'list-with-leases\n' >> "$FAKE_TOOL_LOG"
else
  printf 'list-without-leases\n' >> "$FAKE_TOOL_LOG"
fi
printf 'rebuilt\n' > "$HOME/.config/agent-director/state.db"
`,
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	r := run(t, []string{
		"HOME=" + home, "TMUX=", "TMUX_TMPDIR=" + t.TempDir(),
		"AGENT_DIRECTOR_TEST_HARNESS=1", "FAKE_TOOL_LOG=" + logPath,
		"DB_RESET_SOCKET=" + filepath.Join(home, "fake-socket"),
		"DB_RESET_OLD_LEASE=" + oldLease, "DB_RESET_LEASE_DIR=" + leaseDir,
		"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"),
	}, "", "bash", dbResetUnderTest(t))
	if r.code != 0 || r.stdout != "" || r.stderr != "" {
		t.Fatalf("reset should finish without diagnostics: %s", r)
	}
	if got, err := os.ReadFile(logPath); err != nil || string(got) != "teardown-with-leases\nexit-check-with-leases\nlist-without-leases\n" {
		t.Errorf("reset order = %q, %v; want teardown, exit check, lease cleanup, then list", got, err)
	}
	for _, path := range []string{leaseDir, filepath.Join(store, "state.db-wal"), filepath.Join(store, "state.db-shm")} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Errorf("old store sidecar %s remains: %v", path, err)
		}
	}
	if got, err := os.ReadFile(otherLease); err != nil || string(got) != "other store\n" {
		t.Errorf("other store's lease = %q, %v; want preserved", got, err)
	}
	if got, err := os.ReadFile(filepath.Join(store, "state.db")); err != nil || string(got) != "rebuilt\n" {
		t.Errorf("rebuilt store = %q, %v; want list to recreate it", got, err)
	}
}
