package launchenv

import (
	"debug/elf"
	"debug/macho"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/internal/testsupport/clibuild"
)

// b.xdb/2b: round-trip the names-only protocol, retaining selected bytes and
// absences while dropping late globals, neutral controls and transport aliases.
func TestSelectedEnvironmentProtocol(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, path, first string }{
		{"ordinary", "/resolved/codex", "resume"},
		{"equals executable", "/resolved/warm=false/codex", "resume"},
		{"equals first argument", "/resolved/codex", "FIRST=value"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			selected := map[string]string{
				"OPENAI_API_KEY": "b-xdb-synthetic-secret-1", "EMPTY": "", "RAW": string([]byte{'x', 0xff}),
				"PATH": "/selected/bin", "SHELL": "/selected/shell", "PWD": "/selected/cwd",
				"GODEBUG": "cgocheck=0", "GOMEMLIMIT": "b-xdb-synthetic-secret-2", "GOGC": "42", "GOMAXPROCS": "3", "GOTRACEBACK": "single",
				"TMUX": "stale", "TMUX_PANE": "%stale", "TERM": "stale",
				AliasPrefix + "0_0": "selected-collision-control",
			}
			before := maps.Clone(selected)
			provider := []string{tc.path, tc.first, "", "two words", "a=b", "$literal; value"}
			argv, wire, err := Build("/resolved/agent-director", slices.Clone(provider), selected)
			marker := slices.Index(argv, Marker)
			if err != nil || marker < 1 || argv[marker-1] != "/resolved/agent-director" {
				t.Fatalf("protocol build failed (error type %T)", err)
			}
			prefix := []string{"/resolved/agent-director"}
			if runtime.GOOS == "darwin" {
				prefix = []string{"/bin/sh", "-p", "-c", `exec "$@"`, "sh", "/resolved/agent-director"}
			}
			if !slices.Equal(argv[:marker], prefix) {
				t.Fatal("Build omitted or changed the platform startup prefix")
			}
			for name, want := range map[string]string{"GODEBUG": "", "GOMEMLIMIT": "off", "GOGC": "100", "GOMAXPROCS": "1", "GOTRACEBACK": "none"} {
				if got, ok := wire[name]; !ok || got != want {
					t.Fatalf("bootstrap control %s differs", name)
				}
			}
			for _, secret := range []string{selected["OPENAI_API_KEY"], selected["GOMEMLIMIT"]} {
				if strings.Contains(strings.Join(argv, "\x00"), secret) {
					t.Fatal("selected value entered adapter argv")
				}
			}
			inherited := maps.Clone(wire)
			inherited["UNLISTED_LATE"] = "b-xdb-synthetic-secret-3"
			inherited["ABSENT"] = "b-xdb-synthetic-secret-4"
			inherited["TMUX"], inherited["TMUX_PANE"], inherited["TERM"] = "fresh", "%fresh", "screen"
			command, envp, err := decode(argv[marker+1:], func(name string) (string, bool) { value, ok := inherited[name]; return value, ok })
			if err != nil || !slices.Equal(command, provider) {
				t.Fatalf("provider path/argv changed (error type %T)", err)
			}
			got := protocolEnvironment(t, envp)
			want := maps.Clone(selected)
			want["TMUX"], want["TMUX_PANE"], want["TERM"] = "fresh", "%fresh", "screen"
			if !maps.Equal(got, want) || !maps.Equal(selected, before) {
				t.Fatalf("selected environment or source map changed (got %d names, want %d)", len(got), len(want))
			}
			for _, mapping := range argv[marker+1 : slices.Index(argv, "--")] {
				alias, target, ok := strings.Cut(mapping, "=")
				if !ok || !strings.HasPrefix(alias, AliasPrefix) || target == alias {
					t.Fatal("mapping is not collision-free alias-to-name data")
				}
				if _, collision := selected[alias]; collision {
					t.Fatal("transport alias collides with a selected name")
				}
				if _, leaked := got[alias]; leaked {
					t.Fatal("transport alias entered provider environment")
				}
			}
		})
	}
}

func protocolEnvironment(t *testing.T, entries []string) map[string]string {
	t.Helper()
	result := make(map[string]string)
	for _, entry := range entries {
		name, value, ok := strings.Cut(entry, "=")
		if _, exists := result[name]; !ok || exists {
			t.Fatal("invalid or duplicate provider environment name")
		}
		result[name] = value
	}
	return result
}

// b.xdb/2b: malformed or incomplete names-only payloads never acquire a
// selected value from inherited variables or return value-bearing errors.
func TestSelectedEnvironmentProtocolRefusals(t *testing.T) {
	t.Parallel()
	a, b := AliasPrefix+"0_0", AliasPrefix+"0_1"
	for _, tc := range []struct {
		name string
		args []string
		wire map[string]string
	}{
		{"missing separator", []string{a + "=KEY"}, nil},
		{"missing command", []string{"--"}, nil},
		{"relative executable", []string{"--", "relative"}, nil},
		{"NUL argv", []string{"--", "/provider", "x\x00y"}, nil},
		{"missing alias", []string{a + "=KEY", "--", "/provider"}, map[string]string{"KEY": "b-xdb-synthetic-secret-5"}},
		{"invalid alias", []string{"BAD=KEY", "--", "/provider"}, map[string]string{"BAD": "b-xdb-synthetic-secret-6"}},
		{"invalid alias spelling", []string{a + "-=KEY", "--", "/provider"}, map[string]string{a + "-": "b-xdb-synthetic-secret-6"}},
		{"invalid target", []string{a + "=BAD-NAME", "--", "/provider"}, map[string]string{a: "b-xdb-synthetic-secret-6"}},
		{"empty target", []string{a + "=", "--", "/provider"}, map[string]string{a: "b-xdb-synthetic-secret-6"}},
		{"duplicate alias", []string{a + "=ONE", a + "=TWO", "--", "/provider"}, map[string]string{a: "b-xdb-synthetic-secret-6"}},
		{"duplicate target", []string{a + "=ONE", b + "=ONE", "--", "/provider"}, map[string]string{a: "one", b: "two"}},
		{"alias target collision", []string{a + "=" + a, "--", "/provider"}, map[string]string{a: "b-xdb-synthetic-secret-7"}},
		{"fresh identity remap", []string{a + "=TMUX", "--", "/provider"}, map[string]string{a: "stale"}},
		{"NUL value", []string{a + "=KEY", "--", "/provider"}, map[string]string{a: "b-xdb-synthetic-secret-8\x00"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			command, envp, err := decode(tc.args, func(name string) (string, bool) { value, ok := tc.wire[name]; return value, ok })
			var refused *ProtocolError
			if !errors.As(err, &refused) || command != nil || envp != nil || err.Error() != "private launch environment refused" {
				t.Fatalf("invalid protocol did not give a redacted typed refusal (error type %T)", err)
			}
		})
	}
}

// b.xdb/2b: invalid logical requests are refused before transport construction.
func TestSelectedEnvironmentBuildRefusals(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, adapter string
		command       []string
		selected      map[string]string
		unavailable   bool
	}{
		{"missing adapter", "", []string{"/provider"}, nil, true},
		{"relative adapter", "relative", []string{"/provider"}, nil, true},
		{"invalid target", "/adapter", []string{"/provider"}, map[string]string{"BAD-NAME": "b-xdb-synthetic-secret-9"}, false},
		{"empty target", "/adapter", []string{"/provider"}, map[string]string{"": "b-xdb-synthetic-secret-9"}, false},
		{"NUL value", "/adapter", []string{"/provider"}, map[string]string{"KEY": "b-xdb-synthetic-secret-9\x00"}, false},
		{"relative provider", "/adapter", []string{"relative"}, nil, false},
		{"NUL argument", "/adapter", []string{"/provider", "b-xdb-synthetic-secret-9\x00"}, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			argv, wire, err := Build(tc.adapter, tc.command, tc.selected)
			var protocol *ProtocolError
			var unavailable *UnavailableError
			if argv != nil || wire != nil || (tc.unavailable && !errors.As(err, &unavailable)) || (!tc.unavailable && !errors.As(err, &protocol)) {
				t.Fatalf("invalid request lacked its typed refusal (%T)", err)
			}
			if strings.Contains(err.Error(), "b-xdb-synthetic-secret") {
				t.Fatal("request refusal disclosed a value")
			}
		})
	}
}

// b.xdb/2b: embedding processes cannot silently use themselves or PATH as AD.
func TestCaptureAdapterUnavailable(t *testing.T) {
	// Serial: owns the process-wide adapter override; never registers this test image.
	dir := t.TempDir()
	file := filepath.Join(dir, "capture-only")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal("prepare nonexecutable capture fixture")
	}
	for _, tc := range []struct{ name, path string }{
		{"unregistered", ""}, {"relative", "relative"}, {"NUL", "/invalid\x00"},
		{"missing", filepath.Join(dir, "missing")}, {"directory", dir}, {"nonexecutable", file},
	} {
		t.Run(tc.name, func(t *testing.T) {
			restore := SetAdapterExecutableForTest(tc.path)
			defer restore()
			path, err := CaptureExecutable()
			var unavailable *UnavailableError
			if path != "" || !errors.As(err, &unavailable) || err.Error() != "private launch environment adapter unavailable" {
				t.Fatalf("missing capability did not refuse privately (error type %T)", err)
			}
		})
	}
}

// b.xdb/2b: only the first raw argument owns the private dispatch boundary.
func TestPrivateDispatchUnrecognized(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{nil, {"help"}, {"version"}, {"--home", Marker}} {
		if handled, code := Dispatch(args); handled || code != 0 {
			t.Fatal("ordinary arguments were consumed by private dispatch")
		}
	}
}

// b.xdb/R3-2: inspect actual built-image metadata, never execute the hostile
// image. Darwin controls check capture gating only, not native loader safety.
func TestCaptureAdapterStartupImages(t *testing.T) {
	// Serial: owns the process-wide adapter override.
	variants := clibuild.StartupImages(t)
	if runtime.GOOS == "linux" {
		for _, image := range variants {
			if image.Kind != "built adapter" && image.Kind != "PT_INTERP" {
				continue
			}
			parsed, err := elf.Open(image.Path)
			if err != nil {
				t.Fatal("metadata variant is not a real parsed ELF image")
			}
			found := false
			for _, program := range parsed.Progs {
				found = found || program.Type == elf.PT_INTERP
			}
			if parsed.Close() != nil || found != (image.Kind == "PT_INTERP") {
				t.Fatal("adapter metadata control differs")
			}
		}
	}
	if runtime.GOOS == "darwin" {
		image, err := macho.Open(variants[0].Path)
		if err != nil {
			t.Fatal("Darwin adapter control is not a Mach-O image")
		}
		if image.Close() != nil {
			t.Fatal("close Darwin adapter control")
		}
	}
	for _, tc := range variants {
		t.Run(tc.Kind, func(t *testing.T) {
			if tc.Kind == "unreadable" && os.Geteuid() == 0 {
				t.Skip("root bypasses the fixture's file read permission")
			}
			restore := SetAdapterExecutableForTest(tc.Path)
			defer restore()
			path, err := CaptureExecutable()
			if runtime.GOOS == "linux" && tc.Kind != "built adapter" {
				var unavailable *UnavailableError
				if path != "" || !errors.As(err, &unavailable) || err.Error() != "private launch environment adapter unavailable" {
					t.Fatalf("adapter metadata lacked its fixed typed refusal (%T)", err)
				}
			} else if err != nil || path != tc.Path {
				t.Fatalf("platform adapter control refused (%T)", err)
			}
		})
	}
}

// b.xdb/R3-2: this is an argv-construction test, not native Darwin/SIP proof.
func TestStartupCommand(t *testing.T) {
	t.Parallel()
	argv := []string{"/adapter/warm=false/two words/agent-director", Marker, AliasPrefix + "0_0=KEY", "--", "/provider/a=b tool", "FIRST=value", "", "two words", `$(literal);*'"\`}
	before := slices.Clone(argv)
	for _, tc := range []struct {
		goos   string
		prefix []string
	}{
		{"linux", nil},
		{"darwin", []string{"/bin/sh", "-p", "-c", `exec "$@"`, "sh"}},
		{"freebsd", nil},
	} {
		t.Run(tc.goos, func(t *testing.T) {
			want := append(slices.Clone(tc.prefix), before...)
			input := slices.Clone(argv)
			got := startupCommand(tc.goos, input)
			if !slices.Equal(got, want) || !slices.Equal(input, before) {
				t.Fatal("platform startup argv changed boundaries or original input (values withheld)")
			}
		})
	}
}
