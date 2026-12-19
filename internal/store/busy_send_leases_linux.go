//go:build linux

package store

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"sync"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

const busySendLeaseRecordMagic = "ADBSL001"
const busySendLeaseRecordSize = 24 // versioned magic, uint64 device, uint64 inode

// Reachable *os.Files, rather than raw descriptors, prevent finalization from
// releasing evidence while its owning hook is still alive. Never close these.
var busySendHeldLeases = struct {
	sync.Mutex
	files map[string]*os.File
}{files: make(map[string]*os.File)}

func validBusySendHelperLease(storeID, launchID string, process BusySendLaunchProcess) bool {
	return storeID != "" && launchID != "" && process.Role == BusySendProcessHelper &&
		process.PID > 0 && process.StartTime != "" && process.PIDNamespace != ""
}

func takeBusySendHelperLease(dbPath, storeID, launchID string, issuer BusySendIssuer) error {
	process := BusySendLaunchProcess{Role: issuer.Role, PID: issuer.PID,
		StartTime: issuer.StartTime, PIDNamespace: issuer.PIDNamespace}
	if !validBusySendHelperLease(storeID, launchID, process) {
		return errors.New("store: helper lease requires a complete helper identity")
	}
	busySendHeldLeases.Lock()
	defer busySendHeldLeases.Unlock()
	directory, err := openBusySendLeaseDirectory(dbPath, true)
	if err != nil {
		return err
	}
	defer directory.Close()
	name := busySendHelperLeaseName(storeID, launchID, process)
	path := filepath.Join(directory.Name(), name)
	if _, held := busySendHeldLeases.files[path]; held {
		return nil
	}
	file, err := publishBusySendHelperLease(context.Background(), directory, name)
	if err != nil {
		return err
	}
	busySendHeldLeases.files[path] = file
	return nil
}

func tombstoneBusySendHelperLease(ctx context.Context, dbPath, storeID, launchID string, process BusySendLaunchProcess) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// Write and fsync cannot be canceled or bounded by a context. A deadline
	// caller (notably keyless pause) keeps its process proof without starting
	// optional filesystem work that could outlive the shared call budget.
	if _, bounded := ctx.Deadline(); bounded {
		return nil
	}
	if !validBusySendHelperLease(storeID, launchID, process) {
		return errors.New("store: helper tombstone requires a complete helper identity")
	}
	directory, err := openBusySendLeaseDirectory(dbPath, true)
	if err != nil {
		return err
	}
	defer directory.Close()
	if err := ctx.Err(); err != nil {
		return err
	}
	name := busySendHelperLeaseName(storeID, launchID, process)
	var existing unix.Stat_t
	err = unix.Fstatat(int(directory.Fd()), name, &existing, unix.AT_SYMLINK_NOFOLLOW)
	if err == nil {
		return nil // Any existing entry, including a dangling link, is immutable.
	}
	if !errors.Is(err, unix.ENOENT) {
		return err
	}
	file, err := publishBusySendHelperLease(ctx, directory, name)
	if errors.Is(err, unix.EEXIST) {
		return nil // Existing held, released or unknown evidence is immutable.
	}
	if err != nil {
		return err
	}
	return file.Close() // Only a proven-gone identity may publish a tombstone.
}

func probeBusySendHelperLease(dbPath, storeID, launchID string, process BusySendLaunchProcess) BusySendLeaseState {
	if !validBusySendHelperLease(storeID, launchID, process) {
		return BusySendLeaseUnknown
	}
	directory, err := openBusySendLeaseDirectory(dbPath, false)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return BusySendLeaseAbsent
		}
		return BusySendLeaseUnknown
	}
	defer directory.Close()
	file, err := openBusySendLeaseFile(directory, busySendHelperLeaseName(storeID, launchID, process))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return BusySendLeaseAbsent
		}
		return BusySendLeaseUnknown
	}
	defer file.Close()
	if !validBusySendLeaseRecord(file) {
		return BusySendLeaseUnknown
	}
	switch err := flockBusySendLease(file, unix.LOCK_SH|unix.LOCK_NB); {
	case err == nil:
		return BusySendLeaseReleased
	case errors.Is(err, unix.EWOULDBLOCK):
		return BusySendLeaseHeld
	default:
		return BusySendLeaseUnknown
	}
}

// Both publication forms prepare a locked self-inode record before linking
// its final name. Copies with different inodes supply no exit proof; see
// ProbeBusySendHelperLease for the shared-filesystem requirement.
// After link succeeds the descriptor must reach its lifetime owner even if
// removing the temporary name fails; closing it would fake release.
func publishBusySendHelperLease(ctx context.Context, directory *os.File, name string) (*os.File, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if busySendLeaseBeforePublish != nil {
		busySendLeaseBeforePublish()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	temp := busySendLeaseTempPrefix + uuid.NewString()
	fd, err := unix.Openat(int(directory.Fd()), temp,
		unix.O_RDWR|unix.O_CREAT|unix.O_EXCL|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), temp)
	published := false
	defer func() {
		// A failed unlink leaves a reserved temp; later GC can collect it.
		_ = unix.Unlinkat(int(directory.Fd()), temp, 0)
		if !published {
			_ = file.Close()
		}
	}()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := unix.Fchmod(fd, 0600); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := flockBusySendLease(file, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return nil, err
	}
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		return nil, err
	}
	var record [busySendLeaseRecordSize]byte
	copy(record[:8], busySendLeaseRecordMagic)
	// Keep the device for 0.21.1 readers. This reader validates only the inode:
	// pod restarts can renumber the device of the same filesystem.
	binary.LittleEndian.PutUint64(record[8:16], uint64(stat.Dev))
	binary.LittleEndian.PutUint64(record[16:24], stat.Ino)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, err := file.Write(record[:]); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := file.Sync(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := unix.Linkat(int(directory.Fd()), temp, int(directory.Fd()), name, 0); err != nil {
		return nil, err
	}
	published = true
	return file, nil
}

func validBusySendLeaseRecord(file *os.File) bool {
	var stat unix.Stat_t
	if unix.Fstat(int(file.Fd()), &stat) != nil || stat.Mode&unix.S_IFMT != unix.S_IFREG ||
		stat.Mode&07777 != 0600 || stat.Uid != uint32(os.Geteuid()) || stat.Size != busySendLeaseRecordSize {
		return false
	}
	var record [busySendLeaseRecordSize]byte
	if _, err := file.ReadAt(record[:], 0); err != nil {
		return false
	}
	return string(record[:8]) == busySendLeaseRecordMagic &&
		binary.LittleEndian.Uint64(record[16:24]) == stat.Ino
}

func flockBusySendLease(file *os.File, how int) error {
	for {
		err := unix.Flock(int(file.Fd()), how)
		if !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}

func openBusySendLeaseFile(directory *os.File, name string) (*os.File, error) {
	// O_NONBLOCK prevents an unexpected FIFO from blocking before fstat.
	fd, err := unix.Openat(int(directory.Fd()), name,
		unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), name)
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		_ = file.Close()
		return nil, err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFREG {
		_ = file.Close()
		return nil, errors.New("store: helper lease is not a regular file")
	}
	return file, nil
}

const busySendLeaseDirectoryFlags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC | unix.O_NOFOLLOW

// Source readers never mkdir. Writers create only the reserved parent and
// leaf through directory fds; neither level can redirect us through a link.
func openBusySendLeaseDirectory(dbPath string, create bool) (*os.File, error) {
	path := busySendLeaseDirectory(dbPath)
	if path == "" || !filepath.IsAbs(path) {
		return nil, errors.New("store: physical helper lease directory is unresolved")
	}
	parentPath := filepath.Dir(path)
	parentFD, err := unix.Open(parentPath, busySendLeaseDirectoryFlags, 0)
	if errors.Is(err, os.ErrNotExist) && create && filepath.Base(parentPath) == ".busy-send-leases" {
		baseFD, baseErr := unix.Open(filepath.Dir(parentPath), busySendLeaseDirectoryFlags, 0)
		if baseErr != nil {
			return nil, baseErr
		}
		parent, parentErr := openBusySendLeaseDirectoryAt(baseFD, ".busy-send-leases", parentPath, true)
		_ = unix.Close(baseFD)
		if parentErr != nil {
			return nil, parentErr
		}
		defer parent.Close()
		return openBusySendLeaseDirectoryAt(int(parent.Fd()), filepath.Base(path), path, true)
	}
	if err != nil {
		return nil, err
	}
	parent := os.NewFile(uintptr(parentFD), parentPath)
	defer parent.Close()
	if filepath.Base(parentPath) == ".busy-send-leases" {
		if err := privateBusySendLeaseDirectory(parent); err != nil {
			return nil, err
		}
	}
	return openBusySendLeaseDirectoryAt(parentFD, filepath.Base(path), path, create)
}

func openBusySendLeaseDirectoryAt(parentFD int, name, path string, create bool) (*os.File, error) {
	created := false
	if create {
		err := unix.Mkdirat(parentFD, name, 0700)
		if err != nil && !errors.Is(err, unix.EEXIST) {
			return nil, err
		}
		created = err == nil
	}
	fd, err := unix.Openat(parentFD, name, busySendLeaseDirectoryFlags, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	if created {
		if err := unix.Fchmod(fd, 0700); err != nil {
			_ = file.Close()
			return nil, err
		}
	}
	if err := privateBusySendLeaseDirectory(file); err != nil {
		_ = file.Close()
		return nil, err
	}
	return file, nil
}

func privateBusySendLeaseDirectory(file *os.File) error {
	var stat unix.Stat_t
	if err := unix.Fstat(int(file.Fd()), &stat); err != nil {
		return err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFDIR || stat.Mode&07777 != 0700 || stat.Uid != uint32(os.Geteuid()) {
		return errors.New("store: helper lease directory must be private to its owner (0700)")
	}
	return nil
}
