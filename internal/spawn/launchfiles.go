package spawn

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"golang.org/x/sys/unix"

	"github.com/gabemahoney/agent-director/internal/layout"
)

// LaunchFileLogger is the existing verb logger's narrow warning surface.
type LaunchFileLogger interface{ Printf(string, ...any) }

func launchFileWarning(lg LaunchFileLogger, format string, args ...any) {
	if logger, ok := lg.(*log.Logger); ok && logger == nil {
		return
	}
	if lg != nil {
		lg.Printf(format, args...)
	}
}

// launchDirectories holds directory descriptors so neither creation nor removal
// follows a replaced path. Only directories this invocation created roll back.
type launchDirectories struct {
	fds     []int
	names   []string
	created []bool
}

// Per-call operations keep write/flush/close and rollback failures testable
// without replacing process-global filesystem functions.
type launchFileOps struct {
	write    func(*os.File, []byte) (int, error)
	sync     func(*os.File) error
	close    func(*os.File) error
	unlinkat func(int, string, int) error
	closeDir func(int) error
}

func defaultLaunchFileOps() launchFileOps {
	return launchFileOps{(*os.File).Write, (*os.File).Sync, (*os.File).Close, unix.Unlinkat, unix.Close}
}

// Keep causes available to errors.Is/As. Only our explicit directory-policy
// refusal is printable; syscall and injected failures can carry private values.
type launchFileStepError struct {
	step  string
	cause error
}

func (e *launchFileStepError) Error() string {
	if refusal, ok := e.cause.(*unsafeLaunchDirectoryError); ok {
		return e.step + " failed: " + refusal.Error()
	}
	return e.step + " failed"
}
func (e *launchFileStepError) Unwrap() error { return e.cause }

// unsafeLaunchDirectoryError deliberately identifies the component an operator
// must repair, using only metadata obtained from its open directory descriptor.
type unsafeLaunchDirectoryError struct {
	path    string
	owner   uint32
	mode    uint32
	private bool
}

func (e *unsafeLaunchDirectoryError) Error() string {
	if e.owner != uint32(os.Geteuid()) {
		return fmt.Sprintf("launch directory %q has owner UID %d; directory must be owned by the user running agent-director (UID %d)", e.path, e.owner, os.Geteuid())
	}
	fix := "g-w"
	if e.private {
		// GNU chmod preserves directory setuid/setgid with four digits.
		fix = "00700"
	} else if e.mode&0002 != 0 {
		fix = "go-w"
	}
	return fmt.Sprintf("launch directory %q has mode %04o; run chmod %s %s", e.path, e.mode, fix, statusShellQuote(e.path))
}

func launchFileFailure(step string, cause error) error {
	if cause == nil {
		return nil
	}
	return &launchFileStepError{step: step, cause: cause}
}

func (d *launchDirectories) close(rollback bool, ops launchFileOps) error {
	var failures []error
	for i := len(d.fds) - 1; i >= 0; i-- {
		if rollback && d.created[i] {
			failures = append(failures, launchFileFailure("remove created directory", ops.unlinkat(d.fds[i-1], d.names[i], unix.AT_REMOVEDIR)))
		}
		if d.fds[i] >= 0 {
			failures = append(failures, launchFileFailure("close directory", ops.closeDir(d.fds[i])))
		}
	}
	return errors.Join(failures...)
}

// Setgid only controls group inheritance; it grants no access to this directory.
func privateLaunchDirMode(mode uint32) bool {
	return mode&0777 == 0700 && mode&(04000|01000) == 0
}

func openLaunchDirectories(storeID, token string, create bool) (*launchDirectories, error) {
	d := &launchDirectories{}
	if err := validateLaunchIdentity(storeID, token); err != nil {
		return d, err
	}
	home, err := layout.HomeDir()
	if err != nil {
		return d, err
	}
	fd, err := unix.Open(home, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return d, err
	}
	d.fds, d.names, d.created = []int{fd}, []string{""}, []bool{false}
	parts := []string{".config", "agent-director", "launch", storeID, token}
	path := home
	for i, part := range parts {
		path = filepath.Join(path, part)
		parent := d.fds[len(d.fds)-1]
		created := false
		if create {
			err = unix.Mkdirat(parent, part, 0700)
			if err == nil {
				created = true
			} else if !errors.Is(err, unix.EEXIST) || i == len(parts)-1 {
				return d, err
			}
		}
		next, err := unix.Openat(parent, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			if created {
				// Keep even an unopened directory in the rollback ledger so
				// its unlink failure is reported along with every other one.
				d.fds = append(d.fds, -1)
				d.names = append(d.names, part)
				d.created = append(d.created, true)
			}
			return d, err
		}
		d.fds = append(d.fds, next)
		d.names = append(d.names, part)
		d.created = append(d.created, created)
		if created {
			if err = unix.Fchmod(next, 0700); err != nil {
				return d, err
			}
		}
		var st unix.Stat_t
		if err = unix.Fstat(next, &st); err != nil {
			return d, err
		}
		if st.Uid != uint32(os.Geteuid()) || st.Mode&0022 != 0 || (i >= 2 && !privateLaunchDirMode(uint32(st.Mode))) {
			return d, &unsafeLaunchDirectoryError{path: path, owner: st.Uid, mode: uint32(st.Mode & 07777), private: i >= 2}
		}
	}
	return d, nil
}

// claudeWakeFiles includes the covered Launch's endpoint in ordinary file
// preparation, so it exists before Claude installs its settings-declared watch.
func claudeWakeFiles(r Resolved) ([]LaunchFile, error) {
	if !r.BusySendCovered {
		return nil, nil
	}
	path, err := store.BusySendWakePath(r.LaunchStoreID, r.LaunchToken)
	if err != nil {
		return nil, err
	}
	return []LaunchFile{{Path: path}}, nil
}

// PrepareLaunchFiles creates only the adapter's nonsecret files, exclusively and
// privately. Call it after composition and before insert/reset, never after the
// row write. A failure rolls back this invocation's files and empty directories.
func PrepareLaunchFiles(c ComposedLaunch, storeID, token string, lg LaunchFileLogger) error {
	return prepareLaunchFiles(c, storeID, token, lg, defaultLaunchFileOps())
}

func prepareLaunchFiles(c ComposedLaunch, storeID, token string, lg LaunchFileLogger, ops launchFileOps) (err error) {
	if len(c.Files) == 0 && len(c.Directories) == 0 {
		return nil
	}
	dir, err := LaunchDirectory(storeID, token)
	if err != nil {
		return launchPreparationError("resolve directory", err)
	}
	allowed := generatedLaunchFileNames()
	for _, file := range c.Files {
		if filepath.Dir(file.Path) != dir || !slices.Contains(allowed, filepath.Base(file.Path)) {
			return launchPreparationError("validate generated path", errors.New("path is not an owned generated file"))
		}
	}
	for _, path := range c.Directories {
		if filepath.Dir(path) != dir || filepath.Base(path) != codexLogDirectory {
			return launchPreparationError("validate generated directory", errors.New("path is not an owned generated directory"))
		}
	}
	d, openErr := openLaunchDirectories(storeID, token, true)
	var created []string
	var createdDirs []string
	defer func() {
		var cleanup []error
		step := "close directories"
		if err != nil {
			step = "rollback preparation"
			for _, name := range created {
				fd := d.fds[len(d.fds)-1]
				cleanup = append(cleanup, launchFileFailure("remove created file", ops.unlinkat(fd, name, 0)))
			}
			for i := len(createdDirs) - 1; i >= 0; i-- {
				fd := d.fds[len(d.fds)-1]
				cleanup = append(cleanup, launchFileFailure("remove created child directory", ops.unlinkat(fd, createdDirs[i], unix.AT_REMOVEDIR)))
			}
		}
		cleanup = append(cleanup, d.close(err != nil, ops))
		if cleanupErr := errors.Join(cleanup...); cleanupErr != nil {
			launchFileWarning(lg, "WARN: launch file cleanup incomplete: store_id=%q launch_token=%q step=%q: %v", storeID, token, step, cleanupErr)
			if err != nil {
				err = errors.Join(err, cleanupErr)
			}
		}
	}()
	if openErr != nil {
		return launchPreparationError("create private directory", openErr)
	}
	fd := d.fds[len(d.fds)-1]
	for _, path := range c.Directories {
		name := filepath.Base(path)
		if err := unix.Mkdirat(fd, name, 0700); err != nil {
			return launchPreparationError("create private child directory", err)
		}
		createdDirs = append(createdDirs, name)
		child, err := unix.Openat(fd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			return launchPreparationError("open private child directory", err)
		}
		modeErr := unix.Fchmod(child, 0700)
		var st unix.Stat_t
		statErr := unix.Fstat(child, &st)
		closeErr := ops.closeDir(child)
		if err := errors.Join(modeErr, statErr, closeErr); err != nil {
			return launchPreparationError("prepare private child directory", err)
		}
		if st.Uid != uint32(os.Geteuid()) || !privateLaunchDirMode(uint32(st.Mode)) {
			return launchPreparationError("validate private child directory", &unsafeLaunchDirectoryError{path: path, owner: st.Uid, mode: uint32(st.Mode & 07777), private: true})
		}
	}
	for _, file := range c.Files {
		name := filepath.Base(file.Path)
		raw, openErr := unix.Openat(fd, name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
		if openErr != nil {
			return launchPreparationError("create settings file", openErr)
		}
		created = append(created, name)
		f := os.NewFile(uintptr(raw), name)
		step := "chmod settings file"
		writeErr := f.Chmod(0600)
		var st unix.Stat_t
		if writeErr == nil {
			step = "stat settings file"
			writeErr = unix.Fstat(raw, &st)
		}
		if writeErr == nil && (st.Mode&unix.S_IFMT != unix.S_IFREG || st.Mode&07777 != 0600 || st.Uid != uint32(os.Geteuid())) {
			step = "validate settings file"
			writeErr = fmt.Errorf("unsafe settings file")
		}
		if writeErr == nil {
			step = "write settings file"
			var n int
			n, writeErr = ops.write(f, file.Content)
			if writeErr == nil && n != len(file.Content) {
				writeErr = io.ErrShortWrite
			}
		}
		if writeErr == nil {
			step = "sync settings file"
			writeErr = ops.sync(f)
		}
		closeErr := ops.close(f)
		if writeErr != nil || closeErr != nil {
			if writeErr == nil {
				step = "close settings file"
			}
			return launchPreparationError(step, errors.Join(writeErr, closeErr))
		}
	}
	return nil
}

func launchPreparationError(step string, cause error) error {
	if errors.Is(cause, layout.ErrNoHome) {
		return fmt.Errorf("prepare launch files: %w; nothing was launched or written to the store", launchFileFailure(step, cause))
	}
	return fmt.Errorf("%w: prepare launch files: %w; nothing was launched or written to the store", tmux.ErrTmuxSessionCreate, launchFileFailure(step, cause))
}

func generatedLaunchFileNames() []string {
	names := []string{store.BusySendWakeFile, codexReadinessFile}
	for _, p := range paneOnlyAgents {
		names = append(names, p.files...)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// PrepareBusySendWake creates, when it does not exist yet, the content-free
// wake endpoint of the covered Claude Launch with launch token token in store
// storeID (SR-3.4, SR-7.2): an empty file at store.BusySendWakePath, in that
// Launch's private launch directory, reached through the same owner and mode
// checks as every generated launch file and never through a symbolic link.
// Launch preparation creates the endpoint before process creation. A legacy
// watchPaths SessionStart uses this idempotent fallback; an existing endpoint
// is kept as it is. ReclaimLaunchFiles removes it.
func PrepareBusySendWake(storeID, token string) (string, error) {
	path, err := store.BusySendWakePath(storeID, token)
	if err != nil {
		return "", err
	}
	d, err := openLaunchDirectories(storeID, token, false)
	if errors.Is(err, unix.ENOENT) {
		_ = d.close(false, defaultLaunchFileOps())
		d, err = openLaunchDirectories(storeID, token, true)
		if errors.Is(err, unix.EEXIST) {
			// Another hook of the same Launch created it meanwhile.
			_ = d.close(false, defaultLaunchFileOps())
			d, err = openLaunchDirectories(storeID, token, false)
		}
	}
	defer func() { _ = d.close(false, defaultLaunchFileOps()) }()
	if err != nil {
		return "", launchFileFailure("open wake directory", err)
	}
	fd, err := unix.Openat(d.fds[len(d.fds)-1], store.BusySendWakeFile, unix.O_WRONLY|unix.O_CREAT|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return "", launchFileFailure("open wake file", err)
	}
	defer func() { _ = unix.Close(fd) }()
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return "", launchFileFailure("stat wake file", err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Uid != uint32(os.Geteuid()) {
		return "", launchFileFailure("validate wake file", errors.New("not a regular file owned by the current user"))
	}
	return path, nil
}

// ReclaimLaunchFiles removes named, regular, current-user generated files and
// owned regular files immediately inside the private Codex log folder, then
// empty directories. Callers must first establish no-launch or satisfy their
// existing conditional finish and liveness guards. It never recurses: native
// input evidence and all unrelated launch files must survive.
func ReclaimLaunchFiles(storeID, token string, lg LaunchFileLogger) {
	if token == "" {
		return
	}
	if err := reclaimLaunchFiles(storeID, token); err != nil {
		launchFileWarning(lg, "WARN: launch file reclaim: store_id=%q launch_token=%q: %v", storeID, token, err)
	}
}

func reclaimLaunchFiles(storeID, token string) (err error) {
	return reclaimSelectedLaunchFiles(storeID, token, generatedLaunchFileNames())
}

// ReclaimCodexReadinessFiles reclaims only the previous Start's readiness
// record and log folder through the shared traversal. Resume calls it after
// an applied move and create outcome, only with no old session and a gone or
// unrecorded old process. Wake, settings and native evidence remain untouched.
func ReclaimCodexReadinessFiles(storeID, token string, lg LaunchFileLogger) {
	if token == "" {
		return
	}
	if err := reclaimSelectedLaunchFiles(storeID, token, []string{codexReadinessFile}); err != nil {
		launchFileWarning(lg, "WARN: launch file reclaim: store_id=%q launch_token=%q: %v", storeID, token, err)
	}
}

func reclaimSelectedLaunchFiles(storeID, token string, names []string) (err error) {
	d, err := openLaunchDirectories(storeID, token, false)
	defer func() { err = errors.Join(err, d.close(false, defaultLaunchFileOps())) }()
	if errors.Is(err, unix.ENOENT) {
		return nil
	}
	if err != nil {
		return launchFileFailure("open reclaim directory", err)
	}
	fd := d.fds[len(d.fds)-1]
	var failures []error
	for _, name := range names {
		var st unix.Stat_t
		err := unix.Fstatat(fd, name, &st, unix.AT_SYMLINK_NOFOLLOW)
		if errors.Is(err, unix.ENOENT) {
			continue
		}
		if err == nil && (st.Mode&unix.S_IFMT != unix.S_IFREG || st.Uid != uint32(os.Geteuid())) {
			err = fmt.Errorf("entry is not a regular file owned by the current user")
		}
		if err == nil {
			err = unix.Unlinkat(fd, name, 0)
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("%s retained: %w", name, err))
		}
	}
	path, _ := LaunchDirectory(storeID, token) // already validated by openLaunchDirectories
	failures = append(failures, reclaimCodexLogs(fd, filepath.Join(path, codexLogDirectory)))
	if err := unix.Unlinkat(d.fds[len(d.fds)-2], token, unix.AT_REMOVEDIR); err != nil && !errors.Is(err, unix.ENOTEMPTY) && !errors.Is(err, unix.EEXIST) && !errors.Is(err, unix.ENOENT) {
		failures = append(failures, err)
	}
	return errors.Join(failures...)
}

// reclaimCodexLogs visits one level through a checked directory descriptor.
// It never removes links, special/foreign entries or nested directories, and
// does not include their potentially private names in diagnostics.
func reclaimCodexLogs(parent int, path string) (err error) {
	fd, err := unix.Openat(parent, codexLogDirectory, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		return nil
	}
	if err != nil {
		return launchFileFailure("open Codex log directory", err)
	}
	f := os.NewFile(uintptr(fd), path)
	defer func() { err = errors.Join(err, launchFileFailure("close Codex log directory", f.Close())) }()
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return launchFileFailure("stat Codex log directory", err)
	}
	if st.Uid != uint32(os.Geteuid()) || !privateLaunchDirMode(uint32(st.Mode)) {
		return launchFileFailure("validate Codex log directory", &unsafeLaunchDirectoryError{path: path, owner: st.Uid, mode: uint32(st.Mode & 07777), private: true})
	}
	var failures []error
	for {
		names, readErr := f.Readdirnames(128)
		for _, name := range names {
			var st unix.Stat_t
			err := unix.Fstatat(fd, name, &st, unix.AT_SYMLINK_NOFOLLOW)
			if errors.Is(err, unix.ENOENT) {
				continue
			}
			if err == nil && (st.Mode&unix.S_IFMT != unix.S_IFREG || st.Uid != uint32(os.Geteuid())) {
				err = errors.New("entry is not a regular file owned by the current user")
			}
			if err == nil {
				err = unix.Unlinkat(fd, name, 0)
			}
			failures = append(failures, launchFileFailure("reclaim Codex log entry", err))
		}
		if readErr != nil {
			if !errors.Is(readErr, io.EOF) {
				failures = append(failures, launchFileFailure("read Codex log directory", readErr))
			}
			break
		}
	}
	if err := unix.Unlinkat(parent, codexLogDirectory, unix.AT_REMOVEDIR); err != nil && !errors.Is(err, unix.ENOTEMPTY) && !errors.Is(err, unix.EEXIST) && !errors.Is(err, unix.ENOENT) {
		failures = append(failures, launchFileFailure("remove Codex log directory", err))
	}
	return errors.Join(failures...)
}

// DefinitelyNotStarted permits cleanup only for classified no-launch evidence.
// An unrecognized failure and even a killed unlabelled session retain files.
func (out CreateOutcome) DefinitelyNotStarted() bool {
	if out.BeforeCreate || out.Kind == CreateUnavailable || out.Kind == CreateDuplicate {
		return true
	}
	return out.Kind == CreateFailed && out.Cause != nil && (out.Cause.Failure == tmux.FailNoServer || out.Cause.Failure == tmux.FailNoSocket)
}

// ReportRetainedLaunchFiles reports exceptional, possibly unreachable files with
// ownership metadata only. It does not scan or attempt additional cleanup.
func ReportRetainedLaunchFiles(storeID, token, rowState string, lg LaunchFileLogger) {
	if lg == nil {
		return
	}
	path, err := LaunchDirectory(storeID, token)
	if err != nil {
		launchFileWarning(lg, "WARN: retained launch files: store_id=%q launch_token=%q step=%q", storeID, token, "resolve directory")
		return
	}
	launchFileWarning(lg, "WARN: retained launch files may be unreachable after failed launch: store_id=%q launch_token=%q row_state=%q owning_path=%q", storeID, token, rowState, path)
}
