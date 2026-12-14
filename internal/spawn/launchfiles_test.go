package spawn

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/internal/layout"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/cwdfix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"golang.org/x/sys/unix"
)

// b.maz: a required HOME path is a local refusal, not a tmux create failure.
func TestBmazLaunchFilesNoHome(t *testing.T) {
	// Serial: this table changes process HOME and cwd.
	for _, home := range []string{"unset", "", "home-rel"} {
		t.Run(home, func(t *testing.T) {
			goodHome := t.TempDir()
			t.Setenv("HOME", goodHome)
			c := laneFiles(t, "token")
			cwd := cwdfix.Temp(t)
			if err := os.Mkdir(filepath.Join(cwd, "home-rel"), 0700); err != nil {
				t.Fatal(err)
			}
			before := runtimeHomeTree(t, cwd)
			t.Setenv("HOME", home)
			if home == "unset" {
				if err := os.Unsetenv("HOME"); err != nil {
					t.Fatal(err)
				}
			}
			err := PrepareLaunchFiles(c, "store", "token", nil)
			if !errors.Is(err, layout.ErrNoHome) || errors.Is(err, tmux.ErrTmuxSessionCreate) {
				t.Errorf("PrepareLaunchFiles = %v; want layout.ErrNoHome without ErrTmuxSessionCreate", err)
			}
			if err == nil || !strings.HasSuffix(err.Error(), "; nothing was launched or written to the store") {
				t.Errorf("preparation lost its no-write consequence: %v", err)
			}
			if err != nil && strings.Contains(err.Error(), "home-rel") {
				t.Errorf("preparation exposed the resolver's private HOME value: %v", err)
			}
			if after := runtimeHomeTree(t, cwd); !reflect.DeepEqual(after, before) {
				t.Errorf("preparation changed cwd/bait: before=%v after=%v", before, after)
			}
			if entries, err := os.ReadDir(goodHome); err != nil || len(entries) != 0 {
				t.Errorf("preparation wrote precomposed home: %v, %v", entries, err)
			}
		})
	}
}

func laneFiles(t *testing.T, token string) ComposedLaunch {
	t.Helper()
	dir, err := LaunchDirectory("store", token)
	if err != nil {
		t.Fatal(err)
	}
	return ComposedLaunch{Files: []LaunchFile{{Path: filepath.Join(dir, "droid-settings.json"), Content: []byte(`{"model":"model"}`)}}}
}

// b.19k: restored owner-only directories may carry setgid at any private level.
func TestLaunchDirectoriesSetgid(t *testing.T) {
	for _, component := range []string{"launch", "launch/store", "launch/store/token"} {
		for _, operation := range []string{"prepare", "wake", "reclaim"} {
			// Preparation deliberately refuses an existing token directory.
			if component == "launch/store/token" && operation == "prepare" {
				continue
			}
			t.Run(component+"/"+operation, func(t *testing.T) {
				home := t.TempDir()
				t.Setenv("HOME", home)
				c := laneFiles(t, "token")
				dir := filepath.Dir(c.Files[0].Path)
				path := filepath.Join(home, ".config/agent-director", component)
				if operation == "reclaim" {
					if err := PrepareLaunchFiles(c, "store", "token", nil); err != nil {
						t.Fatal(err)
					}
				} else if err := os.MkdirAll(path, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(path, os.ModeSetgid|0700); err != nil {
					t.Fatal(err)
				}
				switch operation {
				case "prepare":
					if err := PrepareLaunchFiles(c, "store", "token", nil); err != nil {
						t.Fatalf("prepare through 2700 %s: %v", component, err)
					}
					if got, err := os.ReadFile(c.Files[0].Path); err != nil || !bytes.Equal(got, c.Files[0].Content) {
						t.Fatalf("settings = %q, %v; want %q", got, err, c.Files[0].Content)
					}
				case "wake":
					got, err := PrepareBusySendWake("store", "token")
					if want := filepath.Join(dir, store.BusySendWakeFile); err != nil || got != want {
						t.Fatalf("wake through 2700 %s = %q, %v; want %q", component, got, err, want)
					}
					if info, err := os.Lstat(got); err != nil || info.Mode() != 0600 || info.Size() != 0 {
						t.Fatalf("wake file = %v, %v; want empty regular 0600 file", info, err)
					}
				case "reclaim":
					var logs bytes.Buffer
					ReclaimLaunchFiles("store", "token", log.New(&logs, "", 0))
					if logs.Len() != 0 {
						t.Errorf("reclaim through 2700 %s: %s", component, &logs)
					}
					if _, err := os.Lstat(dir); !os.IsNotExist(err) {
						t.Fatalf("token directory after reclaim: %v; want removed", err)
					}
				}
			})
		}
	}
}

// readinessFiles describes the two on-disk alternatives without probing an agent.
func readinessFiles(t *testing.T, token string, watched bool) ComposedLaunch {
	t.Helper()
	c := laneFiles(t, token)
	dir := filepath.Dir(c.Files[0].Path)
	c.Files[0] = LaunchFile{Path: filepath.Join(dir, "codex-readiness.json"), Content: []byte(`{"watched":false,"reason":"version_unqualified"}`)}
	if watched {
		c.Files[0].Content = []byte(`{"watched":true,"reason":""}`)
		c.Directories = []string{filepath.Join(dir, "codex-log")}
	}
	return c
}

// b.19k: the readiness reader and selective reclaim share the launch traversal.
func TestCodexReadinessSetgidLaunch(t *testing.T) {
	for _, operation := range []string{"read", "reclaim"} {
		t.Run(operation, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			c := readinessFiles(t, "token", true)
			c.Files = append(c.Files, laneFiles(t, "token").Files...)
			if err := PrepareLaunchFiles(c, "store", "token", nil); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(filepath.Join(home, ".config/agent-director/launch"), os.ModeSetgid|0700); err != nil {
				t.Fatal(err)
			}
			if operation == "read" {
				got, found, err := ReadCodexReadinessRecord("store", "token")
				if err != nil || !found || got != (CodexReadinessRecord{Watched: true}) {
					t.Fatalf("read through 2700 launch: %+v, %v, %v", got, found, err)
				}
			} else {
				var logs bytes.Buffer
				ReclaimCodexReadinessFiles("store", "token", log.New(&logs, "", 0))
				if logs.Len() != 0 {
					t.Errorf("readiness reclaim through 2700 launch: %s", &logs)
				}
				for _, path := range []string{c.Files[0].Path, c.Directories[0]} {
					if _, err := os.Lstat(path); !os.IsNotExist(err) {
						t.Errorf("readiness resource retained: %s: %v", path, err)
					}
				}
			}
			if got, err := os.ReadFile(c.Files[1].Path); err != nil || !bytes.Equal(got, c.Files[1].Content) {
				t.Fatalf("settings changed: %q, %v", got, err)
			}
		})
	}
}

// b.19k: only setgid is safe on a restored Codex log directory.
func TestCodexLogDirectoryModes(t *testing.T) {
	for _, tc := range []struct {
		mode os.FileMode
		text string
	}{
		{os.ModeSetgid | 0700, "2700"},
		{os.ModeSetuid | 0700, "4700"},
		{os.ModeSticky | 0700, "1700"},
		{os.ModeSetgid | 0710, "2710"},
		{0701, "0701"},
	} {
		t.Run(tc.text, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			c := readinessFiles(t, "token", true)
			if err := PrepareLaunchFiles(c, "store", "token", nil); err != nil {
				t.Fatal(err)
			}
			path := c.Directories[0]
			file := filepath.Join(path, "codex-tui.log")
			if err := os.WriteFile(file, []byte("owned log"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, tc.mode); err != nil {
				t.Fatal(err)
			}
			var logs bytes.Buffer
			ReclaimLaunchFiles("store", "token", log.New(&logs, "", 0))
			if tc.text == "2700" {
				if logs.Len() != 0 {
					t.Errorf("reclaim 2700 codex-log: %s", &logs)
				}
				if _, err := os.Lstat(filepath.Dir(path)); !os.IsNotExist(err) {
					t.Fatalf("token directory after log reclaim: %v; want removed", err)
				}
				return
			}
			detail := fmt.Sprintf("launch directory %q has mode %s; run chmod 00700 '%s'", path, tc.text, path)
			if !strings.Contains(logs.String(), detail) {
				t.Errorf("reclaim warning = %s; want %q", &logs, detail)
			}
			if got, err := os.ReadFile(file); err != nil || string(got) != "owned log" {
				t.Fatalf("refused log changed: %q, %v", got, err)
			}
		})
	}
}

func TestCodexReadinessPreparation(t *testing.T) {
	for _, watched := range []bool{false, true} {
		t.Run(fmt.Sprintf("watched=%v", watched), func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			mask := unix.Umask(0)
			t.Cleanup(func() { unix.Umask(mask) })
			c := readinessFiles(t, "token", watched)
			if err := PrepareLaunchFiles(c, "store", "token", nil); err != nil {
				t.Fatal(err)
			}
			dir := filepath.Dir(c.Files[0].Path)
			for path, mode := range map[string]os.FileMode{dir: 0700 | os.ModeDir, c.Files[0].Path: 0600} {
				if info, err := os.Lstat(path); err != nil || info.Mode() != mode {
					t.Fatalf("%s: %v, %v; want %v", path, info, err, mode)
				}
			}
			info, err := os.Lstat(filepath.Join(dir, "codex-log"))
			if watched && (err != nil || info.Mode() != 0700|os.ModeDir) || !watched && !os.IsNotExist(err) {
				t.Fatalf("log directory: %v, %v; watched=%v", info, err, watched)
			}
			if err := PrepareLaunchFiles(c, "store", "token", nil); !errors.Is(err, unix.EEXIST) {
				t.Fatalf("exclusive preparation: %v", err)
			}
			if got, err := os.ReadFile(c.Files[0].Path); err != nil || !bytes.Equal(got, c.Files[0].Content) {
				t.Fatalf("record changed after refused second preparation: %q, %v", got, err)
			}
		})
	}
}

func TestCodexReadinessPreparationRollback(t *testing.T) {
	for _, step := range []string{"duplicate child", "invalid child", "child close", "record write", "record sync", "record close", "incomplete rollback"} {
		t.Run(step, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			// Existing ancestors and a different launch must survive rollback.
			other := laneFiles(t, "other-token")
			if err := PrepareLaunchFiles(other, "store", "other-token", nil); err != nil {
				t.Fatal(err)
			}
			c := readinessFiles(t, "token", true)
			dir := filepath.Dir(c.Files[0].Path)
			cause := errors.New("private injected detail")
			ops := defaultLaunchFileOps()
			switch step {
			case "duplicate child":
				c.Directories = append(c.Directories, c.Directories[0])
			case "invalid child":
				c.Directories = []string{filepath.Join(dir, "not-owned")}
			case "child close":
				ops.closeDir = func(fd int) error { return errors.Join(unix.Close(fd), cause) }
			case "record write", "incomplete rollback":
				ops.write = func(*os.File, []byte) (int, error) { return 0, cause }
			case "record sync":
				ops.sync = func(*os.File) error { return cause }
			case "record close":
				ops.close = func(f *os.File) error { return errors.Join(f.Close(), cause) }
			}
			if step == "incomplete rollback" {
				ops.unlinkat = func(fd int, name string, flags int) error {
					if name == "codex-readiness.json" {
						return cause
					}
					return unix.Unlinkat(fd, name, flags)
				}
			}
			var logs bytes.Buffer
			err := prepareLaunchFiles(c, "store", "token", log.New(&logs, "", 0), ops)
			if !errors.Is(err, tmux.ErrTmuxSessionCreate) || (step != "duplicate child" && step != "invalid child" && !errors.Is(err, cause)) {
				t.Fatalf("preparation error: %v", err)
			}
			if strings.Contains(err.Error()+logs.String(), cause.Error()) {
				t.Fatalf("private cause printed: %v %s", err, &logs)
			}
			if step == "incomplete rollback" {
				if _, err := os.Lstat(c.Files[0].Path); err != nil {
					t.Fatalf("failed unlink did not retain record: %v", err)
				}
				if _, err := os.Lstat(c.Directories[0]); !os.IsNotExist(err) {
					t.Fatalf("rollback stopped before removing log directory: %v", err)
				}
				if strings.Count(logs.String(), "WARN:") != 1 || !strings.Contains(logs.String(), `store_id="store" launch_token="token" step="rollback preparation"`) {
					t.Fatalf("missing safe rollback handoff: %s", &logs)
				}
			} else if _, err := os.Lstat(dir); !os.IsNotExist(err) {
				t.Fatalf("rollback retained this attempt's directory: %v", err)
			}
			if got, err := os.ReadFile(other.Files[0].Path); err != nil || !bytes.Equal(got, other.Files[0].Content) {
				t.Fatalf("rollback changed existing launch: %q, %v", got, err)
			}
		})
	}
}

func TestCodexReadinessReclaimPreservesUnsafeEntries(t *testing.T) {
	for _, kind := range []string{"record symlink", "log symlink", "nested directory", "fifo", "foreign file", "foreign directory", "log directory symlink", "log directory mode", "launch directory symlink"} {
		t.Run(kind, func(t *testing.T) {
			if strings.HasPrefix(kind, "foreign") && os.Geteuid() != 0 {
				t.Skip("requires the separate root-only ownership check in the test container")
			}
			t.Setenv("HOME", t.TempDir())
			c := readinessFiles(t, "token", true)
			if err := PrepareLaunchFiles(c, "store", "token", nil); err != nil {
				t.Fatal(err)
			}
			outside := filepath.Join(t.TempDir(), "untouched")
			if err := os.WriteFile(outside, []byte("untouched"), 0600); err != nil {
				t.Fatal(err)
			}
			preserved := filepath.Join(c.Directories[0], "private-name")
			var err error
			switch kind {
			case "record symlink":
				preserved = c.Files[0].Path
				if err = os.Remove(preserved); err == nil {
					err = os.Symlink(outside, preserved)
				}
			case "log symlink":
				err = os.Symlink(outside, preserved)
			case "nested directory":
				if err = os.Mkdir(preserved, 0700); err == nil {
					err = os.WriteFile(filepath.Join(preserved, "child"), []byte("untouched"), 0600)
				}
			case "fifo":
				err = unix.Mkfifo(preserved, 0600)
			case "foreign file", "foreign directory", "log directory mode":
				if err = os.WriteFile(preserved, []byte("untouched"), 0600); err == nil {
					switch kind {
					case "foreign file":
						err = os.Chown(preserved, 65534, -1)
					case "foreign directory":
						err = os.Chown(c.Directories[0], 65534, -1)
					case "log directory mode":
						err = os.Chmod(c.Directories[0], 0750)
					}
				}
			case "log directory symlink", "launch directory symlink":
				preserved = c.Directories[0]
				if kind == "launch directory symlink" {
					preserved = filepath.Dir(c.Files[0].Path)
				}
				moved := preserved + "-original"
				if err = os.Rename(preserved, moved); err == nil {
					err = os.Symlink(moved, preserved)
				}
				if err == nil {
					err = os.WriteFile(filepath.Join(moved, "private-name"), []byte("untouched"), 0600)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			var logs bytes.Buffer
			for range 2 {
				ReclaimLaunchFiles("store", "token", log.New(&logs, "", 0))
			}
			if _, err := os.Lstat(preserved); err != nil {
				t.Fatalf("unowned entry removed: %v", err)
			}
			content := preserved
			switch kind {
			case "nested directory":
				content = filepath.Join(preserved, "child")
			case "log directory symlink", "launch directory symlink":
				content = filepath.Join(preserved+"-original", "private-name")
			case "fifo":
				content = outside
			}
			for _, path := range []string{content, outside} {
				if got, err := os.ReadFile(path); err != nil || string(got) != "untouched" {
					t.Fatalf("unowned content changed: %q, %v", got, err)
				}
			}
			if strings.Contains(logs.String(), "private-name") {
				t.Fatalf("reclaim exposed a private entry name: %s", &logs)
			}
		})
	}
}

// b.e37: replacing a pathname after its parent was opened cannot redirect
// rollback or log reclamation into the replacement directory.
func TestCodexReadinessCleanupUsesOpenedDirectory(t *testing.T) {
	for _, operation := range []string{"rollback", "reclaim"} {
		t.Run(operation, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			c := readinessFiles(t, "token", true)
			dir := filepath.Dir(c.Files[0].Path)
			moved := dir + "-moved"
			outside := t.TempDir()
			outsideLog := filepath.Join(outside, "codex-log")
			if err := os.Mkdir(outsideLog, 0700); err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{filepath.Join(outside, "codex-readiness.json"), filepath.Join(outsideLog, "codex-tui.log")} {
				if err := os.WriteFile(path, []byte("untouched"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			replace := func() {
				t.Helper()
				if err := os.Rename(dir, moved); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(outside, dir); err != nil {
					t.Fatal(err)
				}
			}
			if operation == "rollback" {
				cause := errors.New("write failure")
				ops := defaultLaunchFileOps()
				ops.write = func(*os.File, []byte) (int, error) { replace(); return 0, cause }
				if err := prepareLaunchFiles(c, "store", "token", nil, ops); !errors.Is(err, cause) {
					t.Fatalf("lost write failure: %v", err)
				}
				if entries, err := os.ReadDir(moved); err != nil || len(entries) != 0 {
					t.Fatalf("rollback missed opened directory: %v, %v", entries, err)
				}
			} else {
				if err := PrepareLaunchFiles(c, "store", "token", nil); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(c.Directories[0], "codex-tui.log"), []byte("owned"), 0600); err != nil {
					t.Fatal(err)
				}
				d, err := openLaunchDirectories("store", "token", false)
				if err != nil {
					t.Fatal(err)
				}
				defer d.close(false, defaultLaunchFileOps())
				replace()
				if err := reclaimCodexLogs(d.fds[len(d.fds)-1], c.Directories[0]); err != nil {
					t.Fatal(err)
				}
				if _, err := os.Lstat(filepath.Join(moved, "codex-log")); !os.IsNotExist(err) {
					t.Fatalf("opened log directory retained: %v", err)
				}
			}
			for _, path := range []string{filepath.Join(outside, "codex-readiness.json"), filepath.Join(outsideLog, "codex-tui.log")} {
				if got, err := os.ReadFile(path); err != nil || string(got) != "untouched" {
					t.Fatalf("cleanup followed replacement: %q, %v", got, err)
				}
			}
		})
	}
}

// b.e37: reclaim the record and one level of Codex logs, including SQLite
// sidecars; a different launch and native evidence are never cleanup targets.
func TestCodexReadinessReclaimOwnedResources(t *testing.T) {
	for _, keepOuter := range []bool{false, true} {
		t.Run(fmt.Sprintf("keep_outer=%v", keepOuter), func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			c, other := laneFiles(t, "token"), laneFiles(t, "other-token")
			for token, files := range map[string]ComposedLaunch{"token": c, "other-token": other} {
				if err := PrepareLaunchFiles(files, "store", token, nil); err != nil {
					t.Fatal(err)
				}
			}
			dir := filepath.Dir(c.Files[0].Path)
			logs := filepath.Join(dir, "codex-log")
			if err := os.Mkdir(logs, 0700); err != nil {
				t.Fatal(err)
			}
			removed := []string{c.Files[0].Path, filepath.Join(dir, "codex-readiness.json")}
			for _, name := range []string{"codex-tui.log", "logs.sqlite", "logs.sqlite-wal", "logs.sqlite-shm"} {
				removed = append(removed, filepath.Join(logs, name))
			}
			for _, path := range removed[1:] {
				if err := os.WriteFile(path, []byte("owned"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			var preserved []string
			if keepOuter {
				for _, name := range []string{"unknown.txt", "native-session.jsonl"} {
					path := filepath.Join(dir, name)
					if err := os.WriteFile(path, []byte("untouched"), 0600); err != nil {
						t.Fatal(err)
					}
					preserved = append(preserved, path)
				}
			}
			for range 2 {
				if err := reclaimLaunchFiles("store", "token"); err != nil {
					t.Fatal(err)
				}
				for _, path := range append(removed, logs) {
					if _, err := os.Lstat(path); !os.IsNotExist(err) {
						t.Errorf("owned resource retained: %s: %v", path, err)
					}
				}
				if _, err := os.Stat(dir); keepOuter && err != nil || !keepOuter && !os.IsNotExist(err) {
					t.Errorf("launch directory: %v; keep=%v", err, keepOuter)
				}
				for _, path := range preserved {
					if got, err := os.ReadFile(path); err != nil || string(got) != "untouched" {
						t.Errorf("unrelated file changed: %s: %q, %v", path, got, err)
					}
				}
				if got, err := os.ReadFile(other.Files[0].Path); err != nil || !bytes.Equal(got, other.Files[0].Content) {
					t.Fatalf("other launch changed: %q, %v", got, err)
				}
			}
		})
	}
}

// b.ma7: ownership advice identifies the observed and required owners.
func TestLaunchDirectoryOwnerDiagnostic(t *testing.T) {
	owner := uint32(os.Geteuid()) + 1
	cause := &unsafeLaunchDirectoryError{path: "/scratch/.config", owner: owner, mode: 0755}
	err := launchPreparationError("create private directory", cause)
	want := fmt.Sprintf("launch directory %q has owner UID %d; directory must be owned by the user running agent-director (UID %d)", cause.path, owner, os.Geteuid())
	if !errors.Is(err, cause) || !errors.Is(err, tmux.ErrTmuxSessionCreate) || !strings.Contains(err.Error(), want) {
		t.Fatalf("ownership refusal: %v; want %s", err, want)
	}
}

// b.ma7: unrelated syscall failures retain their cause without exposing it.
func TestLaunchPreparationRedactsPathError(t *testing.T) {
	cause := &os.PathError{Op: "open", Path: "/private/settings", Err: errors.New("private value")}
	err := launchPreparationError("create private directory", cause)
	if !errors.Is(err, cause) || strings.Contains(err.Error(), "private/settings") || strings.Contains(err.Error(), "private value") {
		t.Fatalf("lost cause or printed sensitive cause: %v", err)
	}
}

func TestPaneOnlyLaunchFiles(t *testing.T) {
	for _, agent := range []string{"droid"} {
		t.Run(agent, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			mask := unix.Umask(0)
			t.Cleanup(func() { unix.Umask(mask) })
			c := laneFiles(t, "token")
			if err := PrepareLaunchFiles(c, "store", "token", nil); err != nil {
				t.Fatal(err)
			}
			for path, mode := range map[string]os.FileMode{c.Files[0].Path: 0600, filepath.Dir(c.Files[0].Path): 0700} {
				info, err := os.Stat(path)
				if err != nil || info.Mode().Perm() != mode {
					t.Fatalf("%s: info=%v, err=%v; want %o", path, info, err, mode)
				}
			}
			got, err := os.ReadFile(c.Files[0].Path)
			if err != nil || !bytes.Equal(got, c.Files[0].Content) {
				t.Fatalf("settings=%q, %v", got, err)
			}
			if err := PrepareLaunchFiles(c, "store", "token", nil); !errors.Is(err, unix.EEXIST) {
				t.Fatalf("existing directory: %v", err)
			}
			if err := reclaimLaunchFiles("store", "token"); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Dir(c.Files[0].Path)); !os.IsNotExist(err) {
				t.Fatalf("empty directory retained: %v", err)
			}
			if err := reclaimLaunchFiles("store", "token"); err != nil {
				t.Fatalf("absent directory: %v", err)
			}
		})
	}
}

// TestBusySendWakeEndpoint (SR-3.4, SR-7.2): a covered Claude Launch's wake
// endpoint is an empty private file at store.BusySendWakePath in its private
// launch directory; preparing it again keeps it, a symbolic link in its place
// is refused with its target untouched, and reclaim removes it with the
// then-empty directory.
func TestBusySendWakeEndpoint(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	mask := unix.Umask(0)
	t.Cleanup(func() { unix.Umask(mask) })
	want, err := store.BusySendWakePath("store", "token")
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		path, err := PrepareBusySendWake("store", "token")
		if err != nil || path != want {
			t.Fatalf("PrepareBusySendWake = %q, %v; want %q", path, err, want)
		}
		for p, mode := range map[string]os.FileMode{path: 0600, filepath.Dir(path): 0700 | os.ModeDir} {
			if info, err := os.Lstat(p); err != nil || info.Mode() != mode || (p == path && info.Size() != 0) {
				t.Fatalf("%s: %v, %v; want mode %v, and an empty file", p, info, err, mode)
			}
		}
	}
	if err := reclaimLaunchFiles("store", "token"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Dir(want)); !os.IsNotExist(err) {
		t.Fatalf("launch directory after reclaim: %v; want removed", err)
	}

	outside := filepath.Join(t.TempDir(), "untouched")
	if err := os.WriteFile(outside, []byte("untouched"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(want), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, want); err != nil {
		t.Fatal(err)
	}
	if path, err := PrepareBusySendWake("store", "token"); err == nil {
		t.Fatalf("PrepareBusySendWake over a symbolic link = %q; want refused", path)
	}
	if got, err := os.ReadFile(outside); err != nil || string(got) != "untouched" {
		t.Fatalf("link target = %q, %v; want untouched", got, err)
	}
}

func TestPaneOnlyPreparationRefusesExistingAndUnsafePaths(t *testing.T) {
	for _, kind := range []string{"directory", "directory symlink", "file", "file symlink", "unwritable", "duplicate file"} {
		t.Run(kind, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			c := laneFiles(t, "token")
			dir := filepath.Dir(c.Files[0].Path)
			outside := filepath.Join(t.TempDir(), "untouched")
			if err := os.WriteFile(outside, []byte("untouched"), 0600); err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "directory symlink":
				if err := os.MkdirAll(filepath.Dir(dir), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Dir(outside), dir); err != nil {
					t.Fatal(err)
				}
			case "directory", "file", "file symlink":
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
				if kind == "file" {
					if err := os.WriteFile(c.Files[0].Path, []byte("existing"), 0600); err != nil {
						t.Fatal(err)
					}
				}
				if kind == "file symlink" {
					if err := os.Symlink(outside, c.Files[0].Path); err != nil {
						t.Fatal(err)
					}
				}
			case "unwritable":
				if err := os.Chmod(home, 0500); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(home, 0700) })
			case "duplicate file":
				c.Files = append(c.Files, c.Files[0])
			}
			err := PrepareLaunchFiles(c, "store", "token", nil)
			if !errors.Is(err, tmux.ErrTmuxSessionCreate) {
				t.Fatalf("preparation error: %v", err)
			}
			if kind == "duplicate file" || kind == "unwritable" {
				entries, err := os.ReadDir(home)
				if err != nil || len(entries) != 0 {
					t.Fatalf("failed preparation left %v: %v", entries, err)
				}
			} else if _, err := os.Lstat(dir); err != nil {
				t.Fatalf("existing directory removed: %v", err)
			}
			got, err := os.ReadFile(outside)
			if err != nil || string(got) != "untouched" {
				t.Fatalf("outside file changed: %q, %v", got, err)
			}
		})
	}
}

func TestPaneOnlyPreparationFailureRollback(t *testing.T) {
	for _, step := range []string{"write", "short write", "sync", "close", "rollback"} {
		t.Run(step, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			c := laneFiles(t, "token")
			cause := errors.New("private injected detail")
			ops := defaultLaunchFileOps()
			want := cause
			var unlinks int
			switch step {
			case "write", "rollback":
				ops.write = func(*os.File, []byte) (int, error) { return 0, cause }
			case "short write":
				ops.write = func(*os.File, []byte) (int, error) { return 0, nil }
				want = io.ErrShortWrite
			case "sync":
				ops.sync = func(*os.File) error { return cause }
			case "close":
				ops.close = func(f *os.File) error { return errors.Join(f.Close(), cause) }
			}
			if step == "rollback" {
				ops.unlinkat = func(fd int, name string, flags int) error {
					unlinks++
					if unlinks == 1 {
						return cause
					}
					return unix.Unlinkat(fd, name, flags)
				}
				ops.closeDir = func(fd int) error { return errors.Join(unix.Close(fd), cause) }
			}
			var logs bytes.Buffer
			err := prepareLaunchFiles(c, "store", "token", log.New(&logs, "", 0), ops)
			if !errors.Is(err, tmux.ErrTmuxSessionCreate) || !errors.Is(err, want) {
				t.Fatalf("lost failure classification/cause: %v", err)
			}
			if strings.Contains(err.Error()+logs.String(), cause.Error()) {
				t.Fatalf("failure printed private cause: %v %s", err, &logs)
			}
			if step == "rollback" {
				if unlinks != 6 || strings.Count(logs.String(), "WARN:") != 1 || !strings.Contains(logs.String(), `store_id="store" launch_token="token" step="rollback preparation"`) {
					t.Fatalf("rollback stopped or lost diagnostic: unlinks=%d, %s", unlinks, &logs)
				}
			} else {
				entries, readErr := os.ReadDir(home)
				if readErr != nil || len(entries) != 0 || logs.Len() != 0 {
					t.Fatalf("rollback left entries=%v, err=%v, logs=%s", entries, readErr, &logs)
				}
			}
		})
	}
}

func TestPaneOnlyReclaimPreservesUnownedEntries(t *testing.T) {
	for _, kind := range []string{"native file", "symlink", "directory", "fifo", "other user"} {
		t.Run(kind, func(t *testing.T) {
			if kind == "other user" && os.Geteuid() != 0 {
				t.Skip("requires the separate root-only ownership check in the test container")
			}
			t.Setenv("HOME", t.TempDir())
			c, other := laneFiles(t, "token"), laneFiles(t, "other-token")
			for token, files := range map[string]ComposedLaunch{"token": c, "other-token": other} {
				if err := PrepareLaunchFiles(files, "store", token, nil); err != nil {
					t.Fatal(err)
				}
			}
			path := c.Files[0].Path
			preserved := path
			if kind == "native file" {
				preserved = filepath.Join(filepath.Dir(path), "native-session.jsonl")
				if err := os.WriteFile(preserved, []byte("native"), 0600); err != nil {
					t.Fatal(err)
				}
			} else if kind == "other user" {
				if err := os.Chown(path, 65534, -1); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				var err error
				switch kind {
				case "symlink":
					err = os.Symlink(other.Files[0].Path, path)
				case "directory":
					err = os.Mkdir(path, 0700)
				case "fifo":
					err = unix.Mkfifo(path, 0600)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			ReclaimLaunchFiles("store", "token", nil)
			if _, err := os.Lstat(preserved); err != nil {
				t.Fatalf("unowned entry removed: %v", err)
			}
			if got, err := os.ReadFile(other.Files[0].Path); err != nil || !bytes.Equal(got, other.Files[0].Content) {
				t.Fatalf("other launch changed: %q, %v", got, err)
			}
			if kind == "native file" {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatalf("generated file retained: %v", err)
				}
			}
		})
	}
}
