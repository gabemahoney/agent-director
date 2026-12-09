package spawn

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/inputdelivery"
	"golang.org/x/sys/unix"
)

// The shared stand-in's version controls exercise the production observation
// boundary. Fault wrappers and child cleanup remain in inputdelivery's fixture.
func TestResolveCodexReadinessVersion(t *testing.T) {
	program, err := filepath.Abs("../../test/driver/stand-in-codex/codex")
	if err != nil {
		t.Fatal(err)
	}
	qualified := "codex-cli 0.166.0"
	for _, tc := range []struct {
		name, output, status string
		watched              bool
	}{
		{"default", qualified, "0", true},
		{"trimmed", " \t" + qualified + "\r\n ", "0", true},
		{"at limit", qualified + strings.Repeat(" ", 4095-len(qualified)), "0", true},
		{"over limit", qualified + strings.Repeat(" ", 4096-len(qualified)), "0", false},
		{"native version", "codex-cli 0.159.2", "0", false},
		{"future version", "codex-cli 0.166.1", "0", false},
		{"extra output", qualified + "\nextra", "0", false},
		{"empty", "", "0", false},
		{"failure despite matching stdout", qualified, "1", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			env := map[string]string{"AD_CODEX_VERSION_EXIT": tc.status}
			if tc.name != "default" {
				env["AD_CODEX_VERSION"] = tc.output
			}
			cfg := codexConfig(false, false, 0)
			cfg.Launch.CodexPath = program
			r := codexResolved(codexIn{extraEnv: env})
			got := ResolveCodexReadiness(r, cfg)
			want := CodexReadinessRecord{Reason: "version_unqualified"}
			if tc.watched {
				want = CodexReadinessRecord{Watched: true}
			}
			if got.codexReadiness == nil || got.codexReadiness.record != want || got.codexReadiness.version.Program != program {
				t.Fatalf("readiness=%+v; want record=%+v, program=%s", got.codexReadiness, want, program)
			}
			if tc.status != "0" || tc.name == "over limit" {
				if got.codexReadiness.version.Output != "" {
					t.Fatal("failed observation retained qualifying output")
				}
			}
			if entries, err := os.ReadDir(home); err != nil || len(entries) != 0 {
				t.Fatalf("observation wrote launch resources: %v, %v", entries, err)
			}
		})
	}
}

func TestCodexReadinessFailedObservationIsCarried(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	withStubExe(t, codexTestExe)
	r := codexResolved(codexIn{})
	r.LaunchStoreID, r.LaunchToken = "store", "token"
	// An attempted failure is still an observation, unlike no preparation.
	r.codexReadiness = &codexReadinessPreparation{record: CodexReadinessRecord{Reason: "version_unqualified"}}
	c, err := ComposeLaunch(r, codexConfig(false, false, 0))
	if err != nil {
		t.Fatal(err)
	}
	if c.Create.ProgramVersion == nil || *c.Create.ProgramVersion != (inputdelivery.ProgramVersion{}) {
		t.Fatalf("failed observation lost at create boundary: %+v", c.Create.ProgramVersion)
	}
	if len(c.Files) != 1 || string(c.Files[0].Content) != `{"watched":false,"reason":"version_unqualified"}` || len(c.Directories) != 0 {
		t.Fatalf("unwatched resources: %+v, %+v", c.Files, c.Directories)
	}
}

// b.e37: exercise the shared reader through real files, including partial
// decodes that must not leak either watched evidence or an unwatched reason.
func TestCodexReadinessRecordContents(t *testing.T) {
	valid := `{"watched":true,"reason":""}`
	for _, tc := range []struct {
		name, data string
		want       CodexReadinessRecord
		valid      bool
	}{
		{"watched", valid, CodexReadinessRecord{Watched: true}, true},
		{"unqualified", `{"reason":"version_unqualified","watched":false}`, CodexReadinessRecord{Reason: "version_unqualified"}, true},
		{"future reason", `{"watched":false,"reason":"resume_goal"}`, CodexReadinessRecord{Reason: "resume_goal"}, true},
		{"at limit", valid + strings.Repeat(" ", 4096-len(valid)), CodexReadinessRecord{Watched: true}, true},
		{"over limit", valid + strings.Repeat(" ", 4097-len(valid)), CodexReadinessRecord{}, false},
		{"empty", "", CodexReadinessRecord{}, false},
		{"missing watched", `{"reason":"resume_goal"}`, CodexReadinessRecord{}, false},
		{"missing reason", `{"watched":true}`, CodexReadinessRecord{}, false},
		{"null watched", `{"watched":null,"reason":"resume_goal"}`, CodexReadinessRecord{}, false},
		{"null reason", `{"watched":true,"reason":null}`, CodexReadinessRecord{}, false},
		{"wrong watched type", `{"watched":"true","reason":""}`, CodexReadinessRecord{}, false},
		{"wrong reason type", `{"watched":false,"reason":123}`, CodexReadinessRecord{}, false},
		{"contradictory watched", `{"watched":true,"reason":"resume_goal"}`, CodexReadinessRecord{}, false},
		{"contradictory unwatched", `{"watched":false,"reason":""}`, CodexReadinessRecord{}, false},
		{"partial watched", `{"watched":true,"reason":`, CodexReadinessRecord{}, false},
		{"partial reason", `{"reason":"resume_goal","watched":`, CodexReadinessRecord{}, false},
		{"trailing object", valid + `{}`, CodexReadinessRecord{}, false},
		{"trailing junk", valid + `x`, CodexReadinessRecord{}, false},
		{"duplicate", `{"watched":true,"reason":"","watched":false}`, CodexReadinessRecord{}, false},
		{"unknown field", `{"watched":true,"reason":"","other":0}`, CodexReadinessRecord{}, false},
		{"array", `[` + valid + `]`, CodexReadinessRecord{}, false},
		{"invalid UTF8", "{\"watched\":false,\"reason\":\"\xff\"}", CodexReadinessRecord{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			c := readinessFiles(t, "token", true)
			c.Files[0].Content = []byte(tc.data)
			if err := PrepareLaunchFiles(c, "store", "token", nil); err != nil {
				t.Fatal(err)
			}
			got, found, err := ReadCodexReadinessRecord("store", "token")
			if got != tc.want || found != tc.valid || (err == nil) != tc.valid {
				t.Fatalf("record=%+v found=%v err=%v; want %+v valid=%v", got, found, err, tc.want, tc.valid)
			}
			if data, err := os.ReadFile(c.Files[0].Path); err != nil || string(data) != tc.data {
				t.Fatalf("reader changed record: %q, %v", data, err)
			}
		})
	}
}

func TestCodexReadinessRecordAbsent(t *testing.T) {
	for _, missing := range []string{"directory", "record", "other token"} {
		t.Run(missing, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			if missing != "directory" {
				c := readinessFiles(t, "other", true)
				token := "other"
				if missing == "record" {
					c, token = readinessFiles(t, "token", true), "token"
					c.Files = nil
				}
				if err := PrepareLaunchFiles(c, "store", token, nil); err != nil {
					t.Fatal(err)
				}
			}
			got, found, err := ReadCodexReadinessRecord("store", "token")
			if err != nil || found || got != (CodexReadinessRecord{}) {
				t.Fatalf("absent read: %+v, %v, %v", got, found, err)
			}
			if missing == "directory" {
				entries, err := os.ReadDir(home)
				if err != nil || len(entries) != 0 {
					t.Fatalf("read created paths: %v, %v", entries, err)
				}
			}
		})
	}
}

func TestCodexReadinessRecordUnsafePaths(t *testing.T) {
	for _, kind := range []string{"file mode", "unreadable", "file symlink", "file directory", "fifo", "directory mode", "directory symlink", "ancestor mode", "foreign file", "foreign directory"} {
		t.Run(kind, func(t *testing.T) {
			if strings.HasPrefix(kind, "foreign") && os.Geteuid() != 0 {
				t.Skip("requires the separate root-only ownership check in the test container")
			}
			t.Setenv("HOME", t.TempDir())
			c := readinessFiles(t, "token", true)
			if err := PrepareLaunchFiles(c, "store", "token", nil); err != nil {
				t.Fatal(err)
			}
			path := c.Files[0].Path
			dir := filepath.Dir(path)
			var err error
			switch kind {
			case "file mode":
				err = os.Chmod(path, 0640)
			case "unreadable":
				err = os.Chmod(path, 0000)
			case "directory mode":
				err = os.Chmod(dir, 0750)
			case "ancestor mode":
				err = os.Chmod(filepath.Dir(dir), 0770)
			case "foreign file":
				err = os.Chown(path, 65534, -1)
			case "foreign directory":
				err = os.Chown(dir, 65534, -1)
			case "directory symlink", "file symlink":
				if kind == "directory symlink" {
					path = dir
				}
				moved := path + "-original"
				if err = os.Rename(path, moved); err == nil {
					err = os.Symlink(moved, path)
				}
			case "file directory", "fifo":
				if err = os.Remove(path); err == nil {
					if kind == "fifo" {
						err = unix.Mkfifo(path, 0600)
					} else {
						err = os.Mkdir(path, 0700)
					}
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			// A FIFO regression must fail promptly instead of hanging the suite.
			done := make(chan bool, 1)
			go func() {
				got, found, err := ReadCodexReadinessRecord("store", "token")
				done <- err != nil && !found && got == (CodexReadinessRecord{})
			}()
			select {
			case safe := <-done:
				if !safe {
					t.Fatal("unsafe path did not return an error and zero evidence")
				}
			case <-time.After(2 * time.Second):
				t.Fatal("reader blocked on unsafe path")
			}
		})
	}
}
