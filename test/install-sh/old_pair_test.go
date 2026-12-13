package installsh_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// b.jko: an accepted pair must support the installer's own scheduling re-run.
// Refuse pairs without snapshot-store before creating an install; follow both
// remedies, including the oldest accepted legacy pair's printed re-run.
func TestOldPairSnapshotCapability(t *testing.T) {
	if testing.Short() {
		t.Skip("builds genuine release pairs")
	}
	for _, tag := range []string{"v0.12.0", "v0.17.8", "v0.18.0"} {
		t.Run(tag, func(t *testing.T) {
			b, err := releaseBuildOf(tag)
			if err != nil {
				t.Fatal(err)
			}
			h := newMoveHome(t)
			h.Pair = b.Pair
			stub := schedStub{h}
			stub.Cron("")
			script := schedScript(t, h, true)
			before := h.PhysicalSnapshot()
			first := schedRun(t, h, script, false)
			if tag != "v0.18.0" {
				if first.Code != 3 {
					t.Fatalf("first install: exit %d, want 3 before installation\n%s", first.Code, first.Stderr)
				}
				wantLines(t, "refusal", first.Stderr,
					"install.sh: candidate agent-director-admin lacks snapshot-store support; refusing to install.",
					"  Use a v0.18.0-or-later pair, or that release's own install.sh (which must support this host).",
					"install.sh: err_name=ErrSnapshotStoreUnsupported")
				if diff := moveDiff(before, h.PhysicalSnapshot()); diff != "" {
					t.Fatalf("refusal changed the home: %s", diff)
				}
				for _, rel := range []string{"state.db", "bin/agent-director", "admin/agent-director-admin"} {
					if _, err := os.Lstat(filepath.Join(h.New, rel)); !os.IsNotExist(err) {
						t.Errorf("refused install created %s: %v", rel, err)
					}
				}
				if cron, _ := stub.Crontab(); cron != "" || stub.CronWrites() != 0 {
					t.Fatalf("refusal changed crontab: %q, writes %d", cron, stub.CronWrites())
				}
				// Follow the advice to use this pair's own installer.
				if runtime.GOOS == "linux" && runtime.GOARCH == "arm64" {
					// b.ort: the unshimmed way back must leave the case intact.
					state := *h
					state.Home = h.Root
					unchanged := state.PhysicalSnapshot()
					res := installOld(t, h, b)
					if res.Code != 2 || !strings.Contains(res.Stderr, "install.sh: unsupported host: Linux/aarch64") {
						t.Fatalf("unshimmed way back: %+v", res)
					}
					if diff := moveDiff(unchanged, state.PhysicalSnapshot()); diff != "" {
						t.Fatalf("refused way back changed the case: %s", diff)
					}
					// Shim setup so the existing-store checks still run.
					setup, old := *h, *h.S
					old.Install = b.Install
					setup.S, setup.Pair, setup.Flags = &old, b.Pair, opsOriginalFlags(h.Flags)
					if res := moveRunReleaseSetup(t, h, setup.command(), movePair{}); res.Code != 0 {
						t.Fatalf("old install setup: %+v", res)
					}
				} else if res := installOld(t, h, b); res.Code != 0 {
					t.Fatalf("release's own installer: %+v", res)
				}
				// The current installer must also refuse before reading a store
				// already created by that release's own installer.
				before = h.PhysicalSnapshot()
				res := schedRun(t, h, script, false)
				if res.Code != 3 {
					t.Fatalf("old pair over its existing store: %+v", res)
				}
				if diff := moveDiff(before, h.PhysicalSnapshot()); diff != "" {
					t.Fatalf("existing-store refusal changed the home: %s", diff)
				}
				// An established layout must keep its file-only recovery advice.
				later := newMoveHome(t)
				moveMustInstall(t, later)
				later.Pair = b.Pair
				before = later.PhysicalSnapshot()
				res = later.Install()
				if res.Code != 3 || strings.Contains(res.Stderr, "release's own install.sh") {
					t.Fatalf("old pair over a versioned layout: %+v", res)
				}
				wantLines(t, "layout recovery", res.Stderr,
					"  Use a matching pair from a layout-aware release. Roll back an established layout with rollback-version.",
					"install.sh: err_name=ErrSnapshotStoreUnsupported")
				if diff := moveDiff(before, later.PhysicalSnapshot()); diff != "" {
					t.Fatalf("layout refusal changed the home: %s", diff)
				}
				return
			}
			if first.Code != 0 {
				t.Fatalf("first install: %+v", first)
			}
			rerun := ""
			for _, line := range strings.Split(first.Stderr, "\n") {
				if strings.HasPrefix(line, "    cd ") {
					rerun = strings.TrimSpace(line)
				}
			}
			if rerun == "" {
				t.Fatal("missing printed --schedule re-run")
			}
			cmd := h.command()
			cmd.Args = []string{h.S.Bash, "-c", rerun}
			if res := schedExec(t, cmd); res.Code != 0 {
				t.Fatalf("printed --schedule re-run: %+v", res)
			}
			if stub.CronWrites() != 1 {
				t.Fatalf("printed re-run wrote crontab %d times, want 1", stub.CronWrites())
			}
			if res := schedRun(t, h, script, false); res.Code != 0 {
				t.Fatalf("plain re-run: %+v", res)
			}
		})
	}
}

// b.jko: help can advertise snapshot-store while the read itself returns
// ErrUnknownVerb. Retrying that pair cannot repair its missing command.
func TestSnapshotUnknownVerbAdvice(t *testing.T) {
	h := newMoveHome(t)
	h.BuildLegacyCurrent()
	f := newOutcomeFixture(t, h, "snapshot-store")
	f.Choose("canned")
	h.Write(f.Control+".response", "printf '%s\\n' '{\"err_name\":\"ErrUnknownVerb\",\"err_description\":\"unknown verb snapshot-store\"}' >&2\nexit 1\n", 0600)
	before := h.PhysicalSnapshot()
	res := h.Install()
	if res.Code != 5 {
		t.Fatalf("unreadable snapshot: %+v", res)
	}
	wantLines(t, "snapshot failure", res.Stderr,
		"  Reading state.db's user_version",
		"  Use a v0.18.0-or-later pair, or that release's own install.sh (which must support this host).",
		"install.sh: err_name=ErrVersionUnreadable")
	if strings.Contains(res.Stderr, "Re-running this install retries the read.") || strings.Contains(res.Stderr, "sqlite3 PRAGMA user_version") {
		t.Errorf("misleading snapshot advice: %s", res.Stderr)
	}
	if diff := moveDiff(before, h.PhysicalSnapshot()); diff != "" {
		t.Fatalf("failed preflight changed the home: %s", diff)
	}
}
