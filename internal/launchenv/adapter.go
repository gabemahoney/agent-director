// Package launchenv owns the private, value-free pane exec protocol. Launchers
// must reuse Build and Dispatch rather than putting selected values in argv.
package launchenv

import (
	"debug/elf"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"github.com/gabemahoney/agent-director/internal/installversion"
)

const (
	// Marker is a raw argv protocol marker, never a public verb or flag.
	Marker = "__ad_private_launch_env_v1"
	// AliasPrefix reserves only transport names, never provider configuration.
	AliasPrefix   = "AD_PRIVATE_LAUNCH_ENV_"
	maxMappings   = 16384
	maxEntryBytes = 131071
)

// UnavailableError refuses a launcher without an adapter-capable image. Paths
// and the underlying filesystem error deliberately do not enter diagnostics.
type UnavailableError struct{}

func (*UnavailableError) Error() string { return "private launch environment adapter unavailable" }

// ProtocolError refuses an invalid or incomplete private payload without
// retaining any selected value, path or provider argument.
type ProtocolError struct{}

func (*ProtocolError) Error() string { return "private launch environment refused" }

var capability struct {
	sync.RWMutex
	cli      bool
	override string
}

// RegisterCLI declares that this process's image implements Dispatch. Only the
// actual AD CLI main calls it; test binaries and library embedders must not.
func RegisterCLI() {
	capability.Lock()
	defer capability.Unlock()
	capability.cli = true
}

// SetAdapterExecutableForTest supplies an explicitly adapter-capable built AD
// CLI for in-process tests. Restore it after use; process-wide changes must not
// overlap tests. There is intentionally no PATH or installed-binary fallback.
func SetAdapterExecutableForTest(path string) func() {
	capability.Lock()
	previous := capability.override
	capability.override = path
	capability.Unlock()
	return func() {
		capability.Lock()
		capability.override = previous
		capability.Unlock()
	}
}

// CaptureExecutable captures the registered running generation once during
// launch preparation. Its result is invocation-owned and must not be persisted.
func CaptureExecutable() (string, error) {
	capability.RLock()
	path, cli := capability.override, capability.cli
	capability.RUnlock()
	if path == "" {
		if !cli {
			return "", &UnavailableError{}
		}
		var err error
		path, err = installversion.CaptureExecutable()
		if err != nil {
			return "", &UnavailableError{}
		}
	}
	if !filepath.IsAbs(path) || strings.ContainsRune(path, 0) {
		return "", &UnavailableError{}
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return "", &UnavailableError{}
	}
	if runtime.GOOS == "linux" {
		if err := checkLinuxStartupExecutable(path); err != nil {
			return "", err
		}
	}
	return path, nil
}

// A Linux interpreter would consume ambient LD_* before Dispatch can replace
// envp. Refuse uninspectable images too, without executing or diagnosing them.
func checkLinuxStartupExecutable(path string) (err error) {
	image, err := elf.Open(path)
	if err != nil {
		return &UnavailableError{}
	}
	defer func() {
		if image.Close() != nil {
			err = &UnavailableError{}
		}
	}()
	for _, program := range image.Progs {
		if program.Type == elf.PT_INTERP {
			return &UnavailableError{}
		}
	}
	return nil
}

// Build returns the adapter argv and private session environment. Per MI
// decision 2b (2026-12-19), values travel only in stdin new-session -e entries:
// neither the bootstrap argv nor tmux's retained pane_start_command holds them.
// Selected originals, including runtime controls, are restored only at exec.
func Build(adapter string, command []string, selected map[string]string) ([]string, map[string]string, error) {
	if !filepath.IsAbs(adapter) || strings.ContainsRune(adapter, 0) {
		return nil, nil, &UnavailableError{}
	}
	if !validCommand(command) || len(selected) > maxMappings {
		return nil, nil, &ProtocolError{}
	}
	names := make([]string, 0, len(selected))
	for name, value := range selected {
		if !validName(name) || strings.ContainsRune(value, 0) {
			return nil, nil, &ProtocolError{}
		}
		if !freshName(name) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	prefix := aliasNamespace(names)
	wire := map[string]string{
		"GODEBUG": "", "GOMEMLIMIT": "off", "GOGC": "100",
		"GOMAXPROCS": "1", "GOTRACEBACK": "none",
	}
	argv := []string{adapter, Marker}
	for i, name := range names {
		alias := prefix + strconv.Itoa(i)
		argv = append(argv, alias+"="+name)
		wire[alias] = selected[name]
	}
	argv = append(argv, "--")
	return startupCommand(runtime.GOOS, append(argv, command...)), wire, nil
}

func startupCommand(goos string, argv []string) []string {
	if goos == "darwin" {
		// SIP strips DYLD_* at the protected shell; -p suppresses startup
		// files. Native macOS proof and SIP-off protection remain limitations.
		return append([]string{"/bin/sh", "-p", "-c", `exec "$@"`, "sh"}, argv...)
	}
	return argv
}

func aliasNamespace(names []string) string {
	used := make(map[string]bool)
	for _, name := range names {
		if rest, ok := strings.CutPrefix(name, AliasPrefix); ok {
			if index, _, found := strings.Cut(rest, "_"); found {
				used[index] = true
			}
		}
	}
	for i := 0; ; i++ {
		index := strconv.Itoa(i)
		if !used[index] {
			return AliasPrefix + index + "_"
		}
	}
}

// Dispatch handles only the private first argument. A handled invocation never
// returns to ordinary CLI setup, even on malformed input or failed exec. Go's
// runtime and linked package initialization necessarily precede this branch;
// the five neutral runtime controls are supplied before the image starts.
func Dispatch(args []string) (handled bool, code int) {
	if len(args) == 0 || args[0] != Marker {
		return false, 0
	}
	command, environ, err := decode(args[1:], os.LookupEnv)
	if err == nil {
		_ = syscall.Exec(command[0], command, environ)
	}
	// Never print err: exec errors and environment values can contain secrets.
	_, _ = os.Stderr.WriteString("agent-director: private launch environment refused\n")
	return true, 126
}

func decode(args []string, lookup func(string) (string, bool)) ([]string, []string, error) {
	end := slices.Index(args, "--")
	if end < 0 || end > maxMappings || !validCommand(args[end+1:]) {
		return nil, nil, &ProtocolError{}
	}
	seenNames, seenAliases := make(map[string]bool), make(map[string]bool)
	environ := make([]string, 0, end+3)
	for _, mapping := range args[:end] {
		alias, name, ok := strings.Cut(mapping, "=")
		if !ok || !validName(alias) || !strings.HasPrefix(alias, AliasPrefix) || !validName(name) || freshName(name) || seenNames[name] || seenAliases[alias] {
			return nil, nil, &ProtocolError{}
		}
		seenNames[name], seenAliases[alias] = true, true
		value, present := lookup(alias)
		if !present || strings.ContainsRune(value, 0) || len(name)+len(value)+1 > maxEntryBytes {
			return nil, nil, &ProtocolError{}
		}
		environ = append(environ, name+"="+value)
	}
	for alias := range seenAliases {
		if seenNames[alias] {
			return nil, nil, &ProtocolError{}
		}
	}
	for _, name := range []string{"TMUX", "TMUX_PANE", "TERM"} {
		if value, present := lookup(name); present {
			if strings.ContainsRune(value, 0) || len(name)+len(value)+1 > maxEntryBytes {
				return nil, nil, &ProtocolError{}
			}
			environ = append(environ, name+"="+value)
		}
	}
	return args[end+1:], environ, nil
}

func validCommand(command []string) bool {
	if len(command) == 0 || !filepath.IsAbs(command[0]) {
		return false
	}
	for _, arg := range command {
		if len(arg) > maxEntryBytes || strings.ContainsRune(arg, 0) {
			return false
		}
	}
	return true
}

func validName(name string) bool {
	if name == "" || len(name) > maxEntryBytes {
		return false
	}
	for i := range len(name) {
		c := name[i]
		if c != '_' && !(c >= 'a' && c <= 'z') && !(c >= 'A' && c <= 'Z') && !(i > 0 && c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

func freshName(name string) bool { return name == "TMUX" || name == "TMUX_PANE" || name == "TERM" }
