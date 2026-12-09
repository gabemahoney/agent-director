package codexreadiness

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// b.e37 CR-R2-1: only system presence/error is simulated. Never inspect the
// machine's system configuration or another user's home for these controls.
func TestCodexReadinessStartupConfigurationLayers(t *testing.T) {
	paths := []string{"/etc/codex/config.toml", "/etc/codex/managed_config.toml", "/etc/codex/requirements.toml"}
	for _, mode := range []string{"config", "managed", "requirements", "uncheckable"} {
		t.Run(mode, func(t *testing.T) {
			e := phaseFixture(t)
			e.r.Finalize = func(context.Context) error { return nil }
			e.o.Phase = "not-signed-in"
			putTestFile(t, filepath.Join(e.c.Home, ".config/agent-director/config.toml"), []byte("[launch]\ncodex_path = '/synthetic/pinned-codex'\n"))
			e.c.CWD = filepath.Join(e.c.Root, "cwd")
			if err := os.Mkdir(e.c.CWD, 0700); err != nil {
				t.Fatal(err)
			}
			putTestFile(t, filepath.Join(e.c.Root, ".codex/config.toml"), []byte("# unrelated ancestor\n"))
			present, err := os.Stat(e.c.CWD)
			if err != nil {
				t.Fatal(err)
			}
			target := map[string]int{"config": 0, "managed": 1, "requirements": 2, "uncheckable": 2}[mode]
			var probes []string
			probe := func(path string) (os.FileInfo, error) {
				probes = append(probes, path)
				if path == paths[target] {
					if mode == "uncheckable" {
						return nil, os.ErrPermission
					}
					return present, nil
				}
				for _, system := range paths {
					if path == system {
						return nil, os.ErrNotExist
					}
				}
				if path != filepath.Join(e.c.CWD, ".codex/config.toml") {
					t.Errorf("probe escaped bounded configuration layers: %q", path)
					return nil, os.ErrPermission
				}
				return os.Lstat(path)
			}
			commands := 0
			e.r.Commands.Execute = func(context.Context, []string, []string, io.Writer, io.Writer) (int, error) {
				commands++
				return 1, errors.New("no command authorized before configuration refusal")
			}
			err = e.startupWithConfigProbe(context.Background(), probe)
			want := "unsigned fixture has inherited system/project configuration; no launch"
			if mode == "uncheckable" {
				want = "unsigned fixture configuration presence cannot be checked\n" + want
			}
			if err == nil || err.Error() != want || !reflect.DeepEqual(probes, paths[:target+1]) {
				t.Fatalf("configuration refusal: err=%v probes=%q", err, probes)
			}
			if len(e.b.Cases) != 1 {
				t.Fatalf("refusal lost incomplete case: %+v", e.b.Cases)
			}
			c := e.b.Cases[0]
			if commands != 0 || c.Startup.Auth != nil || c.Start.Stdout != "" || c.Startup.ConfigClear || len(c.Sends) != 0 || c.Count != nil || c.Prompt != "" || len(e.r.Manifest.Owned) != 0 || !errors.Is(checkStartup(Loaded{}, c), ErrMissing) {
				t.Fatalf("refused layer reached login/Start/input or completed: %+v commands=%d", c, commands)
			}
			if !c.Startup.EmptyHome || !c.Startup.EnvironmentChecked {
				t.Fatal("layer refusal bypassed empty-home/environment guards")
			}
			// Run the installed finalizer even when no launch took ownership.
			if err := e.r.Finalize(context.Background()); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(c.Startup.CodexHome); !os.IsNotExist(err) {
				t.Fatalf("refused fixture retained private home: %v", err)
			}
		})
	}
}
