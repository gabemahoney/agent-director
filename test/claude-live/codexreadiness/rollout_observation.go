package codexreadiness

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/test/claude-live/runner"
	"golang.org/x/sys/unix"
)

const rolloutObservationVersion = 1
const rolloutEntryLimit = 4096
const rolloutHeaderLimit = 64 << 10
const rolloutReadLimit = 8 << 20
const rolloutInventoryLimit = 2 * time.Second
const rolloutMinOffsetSeconds = -12 * 60 * 60
const rolloutMaxOffsetSeconds = 14 * 60 * 60

// These observations are an optional evidence extension, independent of the
// versioned readiness/send contract. No provider record body is retained here.
type RolloutFile struct {
	Owner      uint32  `json:"owner"`
	GID        *uint32 `json:"gid,omitempty"`
	Mode       uint32  `json:"mode"`
	Device     uint64  `json:"device"`
	Inode      uint64  `json:"inode"`
	Bytes      int64   `json:"bytes"`
	ModifiedNS int64   `json:"modified_ns"`
	ChangedNS  int64   `json:"changed_ns"`
}

type RolloutRoot struct {
	Path   string      `json:"path"`
	Absent bool        `json:"absent,omitempty"`
	File   RolloutFile `json:"file"`
}

type RolloutCandidate struct {
	Path    string      `json:"path"`
	File    RolloutFile `json:"file"`
	Session string      `json:"session"`
	CWD     string      `json:"cwd"`
	Version string      `json:"version"`
	Created time.Time   `json:"created"`
	Resume  bool        `json:"resume,omitempty"`
}

type RolloutSnapshot struct {
	ObserverEGID *uint32            `json:"observer_egid,omitempty"`
	Started      time.Time          `json:"started"`
	Ended        time.Time          `json:"ended"`
	From         time.Time          `json:"from"`
	Until        time.Time          `json:"until"`
	Dates        []string           `json:"dates"`
	LocalOffsets []int              `json:"local_offsets"`
	Roots        []RolloutRoot      `json:"roots"`
	Entries      int                `json:"entries"`
	HeaderBytes  int                `json:"header_bytes"`
	Excluded     int                `json:"excluded"`
	Candidates   []RolloutCandidate `json:"candidates,omitempty"`
	Complete     bool               `json:"complete"`
	Problems     []string           `json:"problems,omitempty"`
}

type RolloutBaseline struct {
	Version            int             `json:"version"`
	Store              string          `json:"store"`
	Instance           string          `json:"instance"`
	Socket             string          `json:"socket"`
	CWD                string          `json:"cwd"`
	Home               string          `json:"home"`
	Selector           string          `json:"selector"`
	Owner              uint32          `json:"owner"`
	Resume             *Capture        `json:"resume,omitempty"`
	ResumePrefixSHA256 string          `json:"resume_prefix_sha256,omitempty"`
	Snapshot           RolloutSnapshot `json:"snapshot"`
}

type RolloutObservation struct {
	Version     int             `json:"version"`
	Identity    Identity        `json:"identity"`
	Start       runner.Command  `json:"start"`
	BaselineRef string          `json:"baseline_ref"`
	Baseline    RolloutBaseline `json:"baseline"`
	Snapshot    RolloutSnapshot `json:"snapshot"`
}

// File metadata for unrelated histories lives only in memory until this Start
// ends. Its durable projection contains aggregate counts, never their paths,
// session IDs, headers, messages or goals.
type rolloutObserver struct {
	providerVersion string // invocation-selected; empty is the retained fixture default
	baseline        RolloutBaseline
	ref             string
	start           runner.Command
	files           map[string]RolloutFile

	// inventoryContext is a test seam; nil in production.
	inventoryContext func(context.Context, time.Duration) (context.Context, context.CancelFunc)
}

func fileMetadata(st unix.Stat_t) RolloutFile {
	return RolloutFile{Owner: st.Uid, GID: &st.Gid, Mode: uint32(st.Mode), Device: uint64(st.Dev), Inode: uint64(st.Ino), Bytes: st.Size, ModifiedNS: st.Mtim.Sec*1e9 + st.Mtim.Nsec, ChangedNS: st.Ctim.Sec*1e9 + st.Ctim.Nsec}
}

func sameRolloutFile(a, b RolloutFile) bool { return a.Device == b.Device && a.Inode == b.Inode }

// safeRolloutDirectory must be reused by live inventories and loaded-observation
// validation so both enforce the same ownership and permissions.
// Group writes are safe only for the observer's effective group. Missing group
// metadata keeps legacy evidence under the original strict permissions rule.
func safeRolloutDirectory(file RolloutFile, owner uint32, observerEGID *uint32) bool {
	return file.Owner == owner && file.Mode&unix.S_IFMT == unix.S_IFDIR && file.Mode&0002 == 0 &&
		(file.Mode&0020 == 0 || file.GID != nil && observerEGID != nil && *file.GID == *observerEGID)
}

func rolloutDates(from, until time.Time, offsets []int) []string {
	dates := map[string]bool{}
	for _, offset := range append([]int{0}, offsets...) {
		zone := time.FixedZone("observed", offset)
		a, b := from.In(zone), until.In(zone)
		day := time.Date(a.Year(), a.Month(), a.Day(), 0, 0, 0, 0, time.UTC)
		last := time.Date(b.Year(), b.Month(), b.Day(), 0, 0, 0, 0, time.UTC)
		for !day.After(last) && len(dates) < rolloutEntryLimit {
			dates[day.Format("2006/01/02")] = true
			day = day.AddDate(0, 0, 1)
		}
	}
	out := make([]string, 0, len(dates))
	for date := range dates {
		out = append(out, date)
	}
	sort.Strings(out)
	return out
}

func resolvedRolloutHome(values map[string]string, cwd string) (string, string, error) {
	home, selector := values["CODEX_HOME"], "CODEX_HOME"
	if home == "" {
		if values["HOME"] == "" {
			return "", "", ErrMissing
		}
		home, selector = filepath.Join(values["HOME"], ".codex"), "HOME/.codex"
	}
	if !filepath.IsAbs(cwd) || strings.ContainsAny(home, "\x00\r\n") {
		return "", "", ErrMissing
	}
	if !filepath.IsAbs(home) {
		home = filepath.Join(cwd, home)
	}
	return filepath.Clean(home), selector, nil
}

// observeStart must be reused by matrix, lifecycle, startup and goal launches
// to retain an independent pre-Start baseline.
// Observe before AD, including before the immediate-send Start. Binding the
// resulting command is memory-only, so it adds no foreground product operation
// between that Start and its immediate send.
func (e *exercise) observeStart(ctx context.Context, campaign Campaign, id, label string, extra map[string]string, resume *Capture) (*rolloutObserver, error) {
	observer := &rolloutObserver{providerVersion: codexRelease(campaign), ref: "raw/" + label + "-rollout-baseline.json"}
	observer.baseline = RolloutBaseline{Version: rolloutObservationVersion, Store: campaign.Store, Instance: id, Socket: e.r.Socket, CWD: campaign.CWD, Home: campaign.CodexHome, Owner: uint32(os.Geteuid())}
	client := e.goalEnvironment
	if client == nil {
		client = tmux.New("", tmux.Timeouts{Query: time.Second, WaitDelay: 100 * time.Millisecond})
	}
	values, err := client.LaunchEnvironment(e.r.Socket, e.r.Commands.Environment, extra, []string{"HOME", "CODEX_HOME"})
	if err != nil {
		return nil, fmt.Errorf("%w: rollout launch environment unavailable", ErrMissing)
	}
	home, selector, err := resolvedRolloutHome(values, campaign.CWD)
	if err != nil || home != campaign.CodexHome {
		return nil, fmt.Errorf("%w: rollout launch home differs from the fixture", ErrMissing)
	}
	observer.baseline.Home, observer.baseline.Selector = home, selector
	if resume != nil {
		// Keep the retained byte boundary without recursively embedding its
		// older observation. The original capture remains separately indexed.
		copy := *resume
		copy.RolloutObservation, copy.RolloutObservationRef = nil, ""
		observer.baseline.Resume = &copy
	}
	observer.baseline.Snapshot, observer.files = observeRollouts(ctx, observer, true, e.r.Now)
	if resume != nil {
		prefix, prefixErr := runner.Read(e.r.Evidence.Root, resume.RolloutRef)
		current, currentErr := ReadRollout(campaign, resume.Identity)
		if prefixErr != nil || currentErr != nil || int64(len(prefix)) != resume.RolloutBytes || !bytes.HasPrefix(current, prefix) {
			observer.baseline.Snapshot.Complete = false
			observer.baseline.Snapshot.Problems = append(observer.baseline.Snapshot.Problems, "saved resume prefix unavailable or changed before Start")
		} else {
			observer.baseline.ResumePrefixSHA256 = runner.Digest(prefix)
		}
	}
	if err = e.r.Evidence.JSON(observer.ref, observer.baseline); err != nil {
		return nil, err
	}
	if e.rollouts == nil {
		e.rollouts = make(map[string]*rolloutObserver)
	}
	e.rollouts[id] = observer
	return observer, nil
}

func (e *exercise) collect(ctx context.Context, campaign Campaign, identity Identity, label string, since time.Time) Capture {
	return Collect(ctx, e.r, campaign, identity, label, since, e.rollouts[identity.Instance])
}

func (o *rolloutObserver) capture(ctx context.Context, r *runner.Run, identity Identity, label string) (*RolloutObservation, string, error) {
	snapshot, _ := observeRollouts(ctx, o, false, r.Now)
	v := &RolloutObservation{Version: rolloutObservationVersion, Identity: identity, Start: o.start, BaselineRef: o.ref, Baseline: o.baseline, Snapshot: snapshot}
	ref := "raw/" + label + "-rollout-observation.json"
	return v, ref, r.Evidence.JSON(ref, v)
}

// observeRollouts must be reused by observeStart and capture so baseline and
// current inventories share the same bounded filesystem and privacy rules.
// Each inventory walks only the date leaves covering UTC-12 through UTC+14
// over From..Until and the flat archive.
// Parent/date lookup is by name, never an enumeration of historical folders.
func observeRollouts(ctx context.Context, o *rolloutObserver, baseline bool, now func() time.Time) (v RolloutSnapshot, files map[string]RolloutFile) {
	withTimeout := context.WithTimeout
	if o.inventoryContext != nil {
		withTimeout = o.inventoryContext
	}
	ctx, cancel := withTimeout(ctx, rolloutInventoryLimit)
	defer cancel()
	v.Started = now().UTC()
	egid := uint32(os.Getegid())
	v.ObserverEGID = &egid
	defer func() { v.Ended = now().UTC() }()
	v.From, v.Until = o.baseline.Snapshot.Started, v.Started
	if baseline {
		v.From = v.Started
	}
	// Cover all supported offsets: time.Local can fall back to UTC when TZ is
	// a POSIX string and no zoneinfo is installed. The endpoint offsets cover
	// the UTC calendar dates of [From-12h, Until+14h], with UTC implied.
	v.LocalOffsets = []int{rolloutMinOffsetSeconds, rolloutMaxOffsetSeconds}
	v.Dates = rolloutDates(v.From, v.Until, v.LocalOffsets)
	files = make(map[string]RolloutFile)
	problem := func(reason string) { v.Problems = append(v.Problems, reason) }
	if len(v.Dates) >= rolloutEntryLimit {
		problem("date window exceeds inventory bound")
		return
	}
	opened := make(map[string]*os.File)
	missing := make(map[string]bool)
	defer func() {
		for _, f := range opened {
			f.Close()
		}
	}()
	// All path components are held/rechecked; a missing child is evidence
	// only under a verified home and verified existing ancestors.
	var open func(string) (*os.File, bool)
	open = func(rel string) (*os.File, bool) {
		if ctx.Err() != nil {
			problem("inventory deadline reached")
			return nil, false
		}
		if f := opened[rel]; f != nil {
			return f, true
		}
		if missing[rel] {
			return nil, true
		}
		var f *os.File
		var err error
		if rel == "." {
			f, err = openDirectory(o.baseline.Home)
		} else {
			parent, ok := open(filepath.Dir(rel))
			if !ok {
				return nil, false
			}
			if parent == nil {
				missing[rel] = true
				return nil, true
			}
			var fd int
			fd, err = unix.Openat(int(parent.Fd()), filepath.Base(rel), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
			if err == nil {
				f = os.NewFile(uintptr(fd), rel)
			}
		}
		if err != nil {
			if rel != "." && errors.Is(err, unix.ENOENT) {
				missing[rel] = true
				return nil, true
			}
			problem("unreadable or unsafe rollout directory")
			return nil, false
		}
		var st unix.Stat_t
		if unix.Fstat(int(f.Fd()), &st) != nil || !safeRolloutDirectory(fileMetadata(st), uint32(os.Geteuid()), v.ObserverEGID) {
			f.Close()
			problem("unsafe rollout directory ownership or type")
			return nil, false
		}
		opened[rel] = f
		v.Roots = append(v.Roots, RolloutRoot{Path: rel, File: fileMetadata(st)})
		return f, true
	}
	if _, ok := open("."); !ok {
		return
	}
	paths := []string{"archived_sessions"}
	for _, date := range v.Dates {
		paths = append(paths, filepath.Join("sessions", date))
	}
	for _, rel := range paths {
		folder, ok := open(rel)
		if !ok || folder == nil {
			continue
		}
		for {
			if ctx.Err() != nil {
				problem("inventory deadline reached")
				break
			}
			names, err := folder.Readdirnames(32)
			for _, name := range names {
				v.Entries++
				if v.Entries >= rolloutEntryLimit {
					problem("directory entry bound reached")
					return
				}
				if ctx.Err() != nil {
					problem("inventory deadline reached")
					return
				}
				var st unix.Stat_t
				if unix.Fstatat(int(folder.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW) != nil || st.Uid != uint32(os.Geteuid()) || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Size < 0 {
					problem("unreadable or unsafe rollout entry")
					continue
				}
				path := filepath.Join(rel, name)
				files[path] = fileMetadata(st)
			}
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				problem("directory enumeration incomplete")
				break
			}
		}
	}
	// The owned saved conversation may predate every searched date folder.
	resumePath := ""
	if saved := o.baseline.Resume; saved != nil {
		var err error
		resumePath, err = rolloutRelative(o.baseline.Home, saved.Identity.Transcript)
		if err != nil {
			problem("saved rollout location unverifiable")
		} else {
			folder, ok := open(filepath.Dir(resumePath))
			var st unix.Stat_t
			if !ok || folder == nil || unix.Fstatat(int(folder.Fd()), filepath.Base(resumePath), &st, unix.AT_SYMLINK_NOFOLLOW) != nil || st.Uid != uint32(os.Geteuid()) || st.Mode&unix.S_IFMT != unix.S_IFREG {
				problem("saved rollout unavailable")
			} else {
				files[resumePath] = fileMetadata(st)
			}
		}
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		meta := files[name]
		previous, existed := o.files[name]
		resume := name == resumePath && resumePath != ""
		if baseline && !resume || !baseline && existed && reflect.DeepEqual(meta, previous) && !resume {
			v.Excluded++
			continue
		}
		if !baseline && existed && (!sameRolloutFile(meta, previous) || meta.Bytes < previous.Bytes) {
			problem("rollout replaced or truncated")
			continue
		}
		candidate, n, err := readRolloutHeader(ctx, opened[filepath.Dir(name)], filepath.Base(name), meta, rolloutReadLimit-v.HeaderBytes)
		v.HeaderBytes += n
		if err != nil {
			problem("rollout header unavailable or exceeds bound")
			continue
		}
		if !canonicalThread(candidate.Session) || candidate.Version != o.providerRelease() || candidate.Created.IsZero() || candidate.Created.After(v.Until) {
			problem("owned rollout header or creation time unverifiable")
			continue
		}
		if candidate.CWD != o.baseline.CWD {
			v.Excluded++
			continue
		}
		if resume {
			if candidate.Session != o.baseline.Resume.Identity.Session {
				problem("saved rollout session changed")
				continue
			}
		} else if candidate.Created.Before(o.start.Started) || existed {
			problem("competing changed rollout cannot be attributed to this Start")
			continue
		}
		candidate.Path, candidate.File, candidate.Resume = name, meta, resume
		v.Candidates = append(v.Candidates, candidate)
	}
	if !baseline {
		for name := range o.files {
			if _, ok := files[name]; !ok {
				problem("baseline rollout disappeared")
			}
		}
	}
	for rel := range missing {
		v.Roots = append(v.Roots, RolloutRoot{Path: rel, Absent: true})
	}
	sort.Slice(v.Roots, func(i, j int) bool { return v.Roots[i].Path < v.Roots[j].Path })
	for _, root := range v.Roots {
		if ctx.Err() != nil {
			problem("inventory deadline reached")
			break
		}
		f, err := openDirectory(filepath.Join(o.baseline.Home, root.Path))
		if root.Absent {
			if f != nil {
				f.Close()
			}
			if !errors.Is(err, unix.ENOENT) {
				problem("missing rollout directory changed during observation")
			}
			continue
		}
		if err != nil {
			problem("rollout directory replaced during observation")
			continue
		}
		var st unix.Stat_t
		err = unix.Fstat(int(f.Fd()), &st)
		f.Close()
		if err != nil || !reflect.DeepEqual(fileMetadata(st), root.File) || st.Uid != uint32(os.Geteuid()) {
			problem("rollout directory changed during observation")
		}
	}
	if !baseline {
		for _, before := range o.baseline.Snapshot.Roots {
			for _, after := range v.Roots {
				if before.Path == after.Path && !before.Absent && (after.Absent || !sameRolloutFile(before.File, after.File)) {
					problem("rollout directory replaced since baseline")
				}
			}
		}
	}
	if v.HeaderBytes >= rolloutReadLimit {
		problem("aggregate header bound reached")
	}
	if ctx.Err() != nil {
		problem("inventory deadline reached")
	}
	v.Complete = len(v.Problems) == 0
	return
}

func rolloutRelative(home, path string) (string, error) {
	rel, err := filepath.Rel(home, path)
	if err != nil || !filepath.IsAbs(path) || filepath.Clean(path) != path || !(strings.HasPrefix(rel, "sessions/") || strings.HasPrefix(rel, "archived_sessions/")) {
		return "", ErrMissing
	}
	return rel, nil
}

// Read exactly the first record, without reading ahead into anybody's body.
func readRolloutHeader(ctx context.Context, folder *os.File, name string, expected RolloutFile, budget int) (RolloutCandidate, int, error) {
	var candidate RolloutCandidate
	if folder == nil || budget <= 0 {
		return candidate, 0, ErrMissing
	}
	fd, err := unix.Openat(int(folder.Fd()), name, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return candidate, 0, ErrMissing
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	return readRolloutHeaderFile(ctx, f, expected, budget)
}

func readRolloutHeaderFile(ctx context.Context, f *os.File, expected RolloutFile, budget int) (RolloutCandidate, int, error) {
	var candidate RolloutCandidate
	fd := int(f.Fd())
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || st.Uid != uint32(os.Geteuid()) || st.Mode&unix.S_IFMT != unix.S_IFREG || !reflect.DeepEqual(fileMetadata(st), expected) {
		return candidate, 0, ErrMissing
	}
	var raw []byte
	var byteBuf [1]byte
	for len(raw) < rolloutHeaderLimit && len(raw) < budget {
		if ctx.Err() != nil {
			return candidate, len(raw), ErrMissing
		}
		n, err := f.Read(byteBuf[:])
		if n == 1 {
			raw = append(raw, byteBuf[0])
		}
		if n == 1 && byteBuf[0] == '\n' {
			break
		}
		if err != nil {
			return candidate, len(raw), ErrMissing
		}
	}
	if len(raw) == 0 || len(raw) >= rolloutHeaderLimit || len(raw) >= budget || raw[len(raw)-1] != '\n' {
		return candidate, len(raw), ErrMissing
	}
	var header struct {
		Type    string    `json:"type"`
		Created time.Time `json:"timestamp"`
		Payload struct {
			ID      string `json:"id"`
			CWD     string `json:"cwd"`
			Version string `json:"cli_version"`
		} `json:"payload"`
	}
	if json.Unmarshal(raw, &header) != nil || header.Type != "session_meta" || !filepath.IsAbs(header.Payload.CWD) || filepath.Clean(header.Payload.CWD) != header.Payload.CWD {
		return candidate, len(raw), ErrMissing
	}
	if unix.Fstat(fd, &st) != nil || !reflect.DeepEqual(fileMetadata(st), expected) {
		return candidate, len(raw), ErrMissing
	}
	candidate.Session, candidate.CWD, candidate.Version, candidate.Created = header.Payload.ID, header.Payload.CWD, header.Payload.Version, header.Created
	return candidate, len(raw), nil
}

// Loading checks immutable references without requiring an observation on old
// captures, and without giving unknown versions semantic absence credit.
func checkRolloutObservationEvidence(l Loaded, cap Capture) error {
	if err := checkCurrentRolloutObservationEvidence(l, cap); err != nil {
		return err
	}
	if o := cap.RolloutObservation; o != nil && o.Baseline.Resume != nil {
		return checkCaptureEvidence(l, *o.Baseline.Resume)
	}
	return nil
}

// Current observation integrity is required before judging its candidates.
// Saved-capture completeness is separate: an unavailable old artifact cannot
// erase an independently observed extra rollout in this Start.
func checkCurrentRolloutObservationEvidence(l Loaded, cap Capture) error {
	if cap.RolloutObservation == nil && cap.RolloutObservationRef == "" {
		return nil
	}
	if cap.RolloutObservation == nil || cap.RolloutObservationRef == "" {
		return ErrMissing
	}
	raw, err := l.read(cap.RolloutObservationRef)
	if err != nil {
		return err
	}
	var actual RolloutObservation
	if json.Unmarshal(raw, &actual) != nil || !reflect.DeepEqual(actual, *cap.RolloutObservation) {
		return errors.New("rollout observation differs from indexed projection")
	}
	baseline, err := l.read(actual.BaselineRef)
	if err != nil {
		return err
	}
	var prior RolloutBaseline
	if json.Unmarshal(baseline, &prior) != nil || !reflect.DeepEqual(prior, actual.Baseline) {
		return errors.New("rollout baseline differs from indexed projection")
	}
	if actual.Identity.Store == "" || actual.Identity.Instance == "" || actual.Identity.Launch == "" || actual.Identity.Socket == "" {
		return ErrMissing
	}
	if !reflect.DeepEqual(actual.Identity, cap.Identity) {
		return errors.New("rollout observation belongs to another captured Start")
	}
	if actual.Baseline.Store == "" || actual.Baseline.Instance == "" || actual.Baseline.Socket == "" {
		return ErrMissing
	}
	if actual.Baseline.Store != cap.Identity.Store || actual.Baseline.Instance != cap.Identity.Instance || actual.Baseline.Socket != cap.Identity.Socket {
		return errors.New("rollout baseline belongs to another captured Start")
	}
	return nil
}

// checkRolloutObservation must be reused by no-input, lifecycle, startup and
// goal checks. Absent, incomplete or historical observation is ErrMissing; an
// attributable rollout contradicting the expected boundary is a measured failure.
func checkRolloutObservation(l Loaded, c Case, cap Capture, absent bool) error {
	if err := checkCurrentRolloutObservationEvidence(l, cap); err != nil {
		return err
	}
	o := cap.RolloutObservation
	if o == nil {
		return ErrMissing
	}
	b, v := o.Baseline, o.Snapshot
	start := c.Start
	for _, item := range l.Bundle.Cases {
		if item.After.Identity.SameStart(cap.Identity) {
			start = item.Start
			break
		}
	}
	if start.Stdout == "" {
		return ErrMissing
	}
	if c.Start.Stdout != "" && !reflect.DeepEqual(start, c.Start) {
		return errors.New("rollout boundary belongs to another case Start")
	}
	if !reflect.DeepEqual(start, o.Start) || b.Store != cap.Identity.Store || b.Instance != cap.Identity.Instance || b.Socket != cap.Identity.Socket || argValue(start.Argv, "--instance-id") != b.Instance {
		return errors.New("rollout observation Start binding contradicts the case")
	}
	if o.Version != rolloutObservationVersion || b.Version != rolloutObservationVersion {
		return ErrMissing
	}
	if err := checkCommandEvidence(l, start); err != nil {
		return err
	}
	home, cwd := l.Bundle.Campaign.CodexHome, l.Bundle.Campaign.CWD
	if c.Startup != nil {
		home, cwd = c.Startup.CodexHome, c.Startup.CWD
	}
	if b.Home != home || b.CWD != cwd || b.Selector != "CODEX_HOME" && b.Selector != "HOME/.codex" {
		return errors.New("rollout observation selects another fixture home or cwd")
	}
	rawIdentity, err := l.read(cap.IdentityRef)
	if err != nil {
		return err
	}
	var identity runner.Snapshot
	if json.Unmarshal(rawIdentity, &identity) != nil || len(identity.Tables["spawns"]) != 1 {
		return errors.New("invalid rollout observation launch snapshot")
	}
	if runner.Text(identity.Tables["spawns"][0], "cwd") == "" {
		return ErrMissing
	}
	if runner.Text(identity.Tables["spawns"][0], "cwd") != cwd {
		return errors.New("rollout observation cwd differs from recorded launch")
	}
	if b.Snapshot.Started.IsZero() || b.Snapshot.Ended.IsZero() || v.Started.IsZero() || v.Ended.IsZero() {
		return ErrMissing
	}
	if b.Snapshot.Ended.Before(b.Snapshot.Started) || !b.Snapshot.Ended.Before(start.Started) || v.Started.Before(start.Ended) || v.Ended.Before(v.Started) || v.Started.Before(cap.Started) || v.Ended.After(cap.Ended) || !v.From.Equal(b.Snapshot.Started) || !v.Until.Equal(v.Started) {
		return errors.New("rollout observation clocks contradict its Start boundary")
	}
	for _, next := range l.Bundle.Cases {
		if next.Start.Started.After(start.Started) && !next.Start.Started.After(v.Ended) {
			return errors.New("rollout observation overlaps a following serialized Start")
		}
	}
	problems := []error{}
	if b.Resume != nil {
		problems = append(problems, checkCaptureEvidence(l, *b.Resume))
	}
	if !b.Snapshot.From.Equal(b.Snapshot.Started) || !b.Snapshot.Until.Equal(b.Snapshot.Started) {
		problems = append(problems, errors.New("rollout baseline window contradicts its observation"))
	}
	for _, snap := range []RolloutSnapshot{b.Snapshot, v} {
		lowCovered, highCovered := false, false
		for _, offset := range snap.LocalOffsets {
			lowCovered = lowCovered || offset <= rolloutMinOffsetSeconds
			highCovered = highCovered || offset >= rolloutMaxOffsetSeconds
		}
		if !lowCovered || !highCovered {
			problems = append(problems, ErrMissing)
		}
		if !snap.Complete || len(snap.Problems) > 0 || snap.Entries >= rolloutEntryLimit || snap.HeaderBytes >= rolloutReadLimit || snap.Ended.Sub(snap.Started) > rolloutInventoryLimit {
			problems = append(problems, ErrMissing)
		}
		if snap.Entries < 0 || snap.HeaderBytes < 0 || snap.Excluded < 0 || !reflect.DeepEqual(snap.Dates, rolloutDates(snap.From, snap.Until, snap.LocalOffsets)) {
			problems = append(problems, errors.New("invalid rollout inventory projection"))
		}
		// Wider offsets can leave gaps between their projected dates.
		dates := make(map[string]bool, len(snap.Dates))
		for _, date := range snap.Dates {
			dates[date] = true
		}
		for _, date := range rolloutDates(snap.From, snap.Until, []int{rolloutMinOffsetSeconds, rolloutMaxOffsetSeconds}) {
			if !dates[date] {
				problems = append(problems, ErrMissing)
			}
		}
		homeSeen, sessionsSeen, archiveSeen := false, false, false
		roots := map[string]bool{}
		for _, root := range snap.Roots {
			if roots[root.Path] || filepath.IsAbs(root.Path) || filepath.Clean(root.Path) != root.Path || root.Path == ".." || strings.HasPrefix(root.Path, "../") {
				problems = append(problems, errors.New("invalid rollout directory projection"))
			}
			roots[root.Path] = true
			if !root.Absent && !safeRolloutDirectory(root.File, b.Owner, snap.ObserverEGID) {
				problems = append(problems, ErrMissing)
			}
			homeSeen = homeSeen || root.Path == "." && !root.Absent && root.File.Inode != 0
			sessionsSeen = sessionsSeen || root.Path == "sessions"
			archiveSeen = archiveSeen || root.Path == "archived_sessions"
		}
		if !homeSeen || !sessionsSeen || !archiveSeen {
			problems = append(problems, ErrMissing)
		}
		for _, date := range snap.Dates {
			if !roots[filepath.Join("sessions", date)] {
				problems = append(problems, ErrMissing)
			}
		}
	}
	for _, before := range b.Snapshot.Roots {
		for _, after := range v.Roots {
			if before.Path == after.Path && !before.Absent && (after.Absent || !sameRolloutFile(before.File, after.File)) {
				problems = append(problems, ErrMissing)
			}
		}
	}
	boundRolloutSeen := cap.RolloutRef == ""
	for _, candidate := range v.Candidates {
		if candidate.CWD != cwd || candidate.Version != codexRelease(l.Bundle.Campaign) || !canonicalThread(candidate.Session) || candidate.Created.IsZero() || candidate.Created.After(v.Until) || candidate.File.Inode == 0 {
			problems = append(problems, errors.New("attributed rollout metadata contradicts the Start"))
			continue
		}
		path := filepath.Join(home, candidate.Path)
		boundRolloutSeen = boundRolloutSeen || path == cap.Identity.Transcript && candidate.Session == cap.Identity.Session
		if candidate.File.Owner != b.Owner || candidate.File.Mode&unix.S_IFMT != unix.S_IFREG {
			problems = append(problems, ErrMissing)
			continue
		}
		if rel, err := rolloutRelative(home, path); err != nil || rel != candidate.Path {
			problems = append(problems, errors.New("attributed rollout location contradicts the home"))
			continue
		}
		if !candidate.Resume && candidate.Created.Before(start.Started) {
			problems = append(problems, errors.New("attributed new rollout predates Start"))
			continue
		}
		if candidate.Resume {
			if b.Resume == nil || candidate.Session != b.Resume.Identity.Session || path != b.Resume.Identity.Transcript {
				problems = append(problems, errors.New("rollout claims an unrecorded resume baseline"))
				continue
			}
			if len(b.Snapshot.Candidates) == 1 && !sameRolloutFile(candidate.File, b.Snapshot.Candidates[0].File) {
				problems = append(problems, ErrMissing)
				continue
			}
		}
		if !absent && c.Baseline != nil && candidate.Session == c.Baseline.Identity.Session && path == c.Baseline.Identity.Transcript {
			continue // checkedRollout separately validates the retained byte prefix.
		}
		problems = append(problems, errors.New("independently observed owned rollout contradicts absence of new conversation activity"))
	}
	if !boundRolloutSeen {
		problems = append(problems, ErrMissing)
	}
	if b.Resume != nil {
		if c.Baseline == nil || b.Resume.Identity.Session != c.Baseline.Identity.Session || b.Resume.RolloutRef != c.Baseline.RolloutRef {
			problems = append(problems, errors.New("rollout observer resume baseline contradicts the case"))
		}
		if len(b.Snapshot.Candidates) != 1 || !b.Snapshot.Candidates[0].Resume {
			problems = append(problems, ErrMissing)
		}
		prefix, err := l.read(b.Resume.RolloutRef)
		problems = append(problems, err)
		if err == nil && (b.ResumePrefixSHA256 == "" || runner.Digest(prefix) != b.ResumePrefixSHA256 || int64(len(prefix)) != b.Resume.RolloutBytes) {
			problems = append(problems, ErrMissing)
		}
		found := false
		for _, candidate := range v.Candidates {
			found = found || candidate.Resume && candidate.Session == b.Resume.Identity.Session && filepath.Join(home, candidate.Path) == b.Resume.Identity.Transcript
		}
		if !found {
			problems = append(problems, ErrMissing)
		}
	} else if len(start.Argv) > 1 && start.Argv[1] == "resume" {
		problems = append(problems, ErrMissing)
	}
	return errors.Join(problems...)
}

func (o *rolloutObserver) providerRelease() string {
	if o.providerVersion != "" {
		return o.providerVersion
	}
	return strings.TrimPrefix(CodexVersion, "codex-cli ")
}
