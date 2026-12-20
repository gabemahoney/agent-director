package codexreadiness

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gabemahoney/agent-director/internal/inputdelivery"
	"github.com/gabemahoney/agent-director/internal/spawn"
	"github.com/gabemahoney/agent-director/test/claude-live/runner"
	"golang.org/x/sys/unix"
)

func ReadIdentity(ctx context.Context, c Campaign, id string) (Identity, runner.Snapshot, error) {
	s, err := runner.ObserveIdentity(ctx, filepath.Join(c.Home, ".config/agent-director/state.db"), id)
	if err != nil {
		return Identity{}, s, err
	}
	if s.StoreID != c.Store {
		return Identity{}, s, errors.New("current store identity changed")
	}
	if len(s.Tables["spawns"]) != 1 {
		return Identity{}, s, errors.New("owned launch row absent")
	}
	return identityFrom(c.Store, s), s, nil
}

// rebindOwner permits a late agent PID on the same owned Start. A previously
// bound process cannot be replaced, and default owners never infer pane exit.
func (e *exercise) rebindOwner(ctx context.Context, campaign Campaign, prior Identity) (Identity, error) {
	current, snapshot, err := ReadIdentity(ctx, campaign, prior.Instance)
	if err != nil {
		return Identity{}, err
	}
	if !prior.SameStart(current) {
		return Identity{}, errors.New("owned Start changed before process check")
	}
	for _, owned := range e.r.Manifest.Owned {
		if owned.InstanceID != current.Instance || owned.LaunchToken != current.Launch {
			continue
		}
		if owned.PID > 0 && (current.PID != owned.PID || owned.ProcessStart != "" && current.ProcessStart != owned.ProcessStart) {
			return Identity{}, errors.New("owned agent process identity changed")
		}
		if err = e.r.BindOwned(snapshot); err != nil {
			return Identity{}, err
		}
		if !owned.AllowPaneExit && (current.PID <= 0 || current.ProcessStart == "") {
			return current, fmt.Errorf("%w: owned Start has not recorded an agent process identity", ErrMissing)
		}
		return current, nil
	}
	return Identity{}, errors.New("process check has no bound owner")
}

func identityFrom(store string, s runner.Snapshot) Identity {
	if len(s.Tables["spawns"]) != 1 || s.StoreID != store {
		return Identity{}
	}
	r := s.Tables["spawns"][0]
	return Identity{Store: store, Instance: s.InstanceID, Life: runner.Number(r, "life_number"), Launch: runner.Text(r, "launch_token"), Agent: runner.Text(r, "agent"), Socket: runner.Text(r, "tmux_socket"), Pane: runner.Text(r, "pane_id"), PID: int(runner.Number(r, "pid")), ProcessStart: runner.Text(r, "proc_starttime"), Session: runner.Text(r, "session_id"), Transcript: runner.Text(r, "jsonl_path"), State: runner.Text(r, "state"), EndReported: runner.Number(r, "end_reported_at")}
}

// openDirectory walks every component without following links. Validation of
// private launch/log ownership is done on these descriptors, not pathname stats.
func openDirectory(path string) (*os.File, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, errors.New("directory must be absolute and clean")
	}
	fd, err := unix.Open("/", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	for _, part := range strings.Split(strings.TrimPrefix(path, "/"), "/") {
		next, e := unix.Openat(fd, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		unix.Close(fd)
		if e != nil {
			return nil, e
		}
		fd = next
	}
	return os.NewFile(uintptr(fd), path), nil
}

func privateDirectory(f *os.File) error {
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		return err
	}
	if st.Uid != uint32(os.Geteuid()) || st.Mode&0777 != 0700 || st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return errors.New("unsafe private directory")
	}
	return nil
}

func readNoFollow(path string, limit int64) ([]byte, error) {
	d, err := openDirectory(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer d.Close()
	fd, err := unix.Openat(int(d.Fd()), filepath.Base(path), unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	var st unix.Stat_t
	if err = unix.Fstat(fd, &st); err != nil {
		return nil, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Uid != uint32(os.Geteuid()) || st.Size > limit {
		return nil, errors.New("unsafe or oversized owned file")
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if int64(len(b)) > limit {
		return nil, errors.New("owned file grew past capture bound")
	}
	return b, err
}

func markerTime(data []byte) (*time.Time, string) {
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		if !bytes.Contains(line, []byte("tui startup initial frame scheduled")) {
			continue
		}
		fields := strings.Fields(string(line))
		if len(fields) == 0 {
			return nil, string(line)
		}
		if t, err := time.Parse(time.RFC3339Nano, fields[0]); err == nil {
			t = t.UTC()
			return &t, string(line)
		}
		return nil, string(line)
	}
	return nil, ""
}

// Collect keeps each boundary immutable, before pause/resume/reuse can reclaim
// launch files. Absence is explicit; an error is never an empty transcript.
func Collect(ctx context.Context, r *runner.Run, c Campaign, expected Identity, label string, since time.Time, observers ...*rolloutObserver) (out Capture) {
	out.Started = r.Now().UTC()
	defer func() { out.Ended = r.Now().UTC() }()
	problem := func(err error) {
		if err != nil {
			out.Errors = append(out.Errors, err.Error())
		}
	}
	i, s, err := ReadIdentity(ctx, c, expected.Instance)
	out.Identity = i
	if err != nil {
		problem(err)
		return
	}
	if !expected.SameStart(i) {
		problem(errors.New("Start changed before capture"))
		return
	}
	out.IdentityRef = "raw/" + label + "-identity.json"
	problem(r.Evidence.JSON(out.IdentityRef, s))
	if i.Agent == "codex" {
		if len(observers) != 0 && observers[0] != nil {
			out.RolloutObservation, out.RolloutObservationRef, err = observers[0].capture(ctx, r, i, label)
			problem(err)
		}
		record, found, e := spawn.ReadCodexReadinessRecord(c.Store, i.Launch)
		problem(e)
		if !found && e == nil {
			out.RecordAbsent = true
			dir, dirErr := spawn.LaunchDirectory(c.Store, i.Launch)
			if dirErr == nil {
				_, statErr := os.Lstat(filepath.Join(dir, "codex-log"))
				out.LogFolderAbsent = os.IsNotExist(statErr)
				if statErr != nil && !os.IsNotExist(statErr) {
					problem(statErr)
				}
			} else {
				problem(dirErr)
			}
		}
		if found && e == nil {
			out.Record = &record
			dir, e := spawn.LaunchDirectory(c.Store, i.Launch)
			problem(e)
			if e == nil {
				b, e := readNoFollow(filepath.Join(dir, "codex-readiness.json"), 4096)
				if e == nil {
					out.RecordRef = "raw/" + label + "-readiness.json"
					e = r.Evidence.Put(out.RecordRef, b)
				}
				problem(e)
				if record.Watched {
					path := filepath.Join(dir, "codex-log/codex-tui.log")
					out.Ready, e = inputdelivery.CodexReady(path)
					problem(e)
					b, e = readNoFollow(path, 8<<20)
					if e == nil {
						out.LogRef = "raw/" + label + "-codex-tui.log"
						problem(r.Evidence.Put(out.LogRef, b))
						out.Marker, out.MarkerLine = markerTime(b)
					} else if !os.IsNotExist(e) {
						problem(e)
					}
				}
			}
		}
		if i.Session == "" && i.Transcript == "" {
			// Historical rollout_absent values are not independent evidence.
			// A new capture claims absence only through its scoped observation.
		} else {
			b, e := ReadRollout(c, i)
			if os.IsNotExist(e) {
				out.RolloutAbsent = true
			} else if e != nil {
				problem(e)
			} else {
				out.RolloutRef = "raw/" + label + "-rollout.jsonl"
				out.RolloutBytes = int64(len(b))
				problem(r.Evidence.Put(out.RolloutRef, b))
			}
		}
	}
	b, e := collectTrail(c.Home, i.Instance, since, r.Now().UTC())
	if e == nil {
		out.TrailRef = "raw/" + label + "-trail.jsonl"
		e = r.Evidence.Put(out.TrailRef, b)
	}
	problem(e)
	after, _, e := ReadIdentity(ctx, c, i.Instance)
	problem(e)
	if e == nil && !i.SameStart(after) {
		problem(errors.New("Start changed during capture"))
	}
	return
}

func collectTrail(home, id string, from, until time.Time) ([]byte, error) {
	b, err := readNoFollow(filepath.Join(home, ".config/agent-director/ad-trail.jsonl"), runner.MaxArtifactBytes)
	if err != nil {
		return nil, err
	}
	var out []byte
	s := bufio.NewScanner(bytes.NewReader(b))
	s.Buffer(make([]byte, 4096), 1<<20)
	for s.Scan() {
		var event struct {
			Instance string    `json:"instance_id"`
			Time     time.Time `json:"ts"`
		}
		if json.Unmarshal(s.Bytes(), &event) != nil {
			return nil, errors.New("malformed trail record")
		}
		if event.Instance == id && !event.Time.Before(from.Add(-time.Millisecond)) && !event.Time.After(until) {
			out = append(out, s.Bytes()...)
			out = append(out, '\n')
		}
	}
	return out, s.Err()
}

func ReadRollout(c Campaign, i Identity) ([]byte, error) {
	if i.Agent != "codex" || i.Session == "" || i.Transcript == "" {
		return nil, errors.New("rollout identity incomplete")
	}
	home := c.CodexHome
	if !filepath.IsAbs(home) {
		return nil, errors.New("Codex home not recorded")
	}
	rel, err := filepath.Rel(home, i.Transcript)
	if err != nil || !(strings.HasPrefix(rel, "sessions/") || strings.HasPrefix(rel, "archived_sessions/")) {
		return nil, errors.New("owned rollout outside signed-in Codex home")
	}
	if _, err = runner.Confined(home, rel); err != nil {
		return nil, err
	}
	// Attribute the first record before reading any message body, even when
	// the product supplied the path. A wrong binding must not copy history.
	dir, err := openDirectory(filepath.Dir(i.Transcript))
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	var st unix.Stat_t
	if err = unix.Fstatat(int(dir.Fd()), filepath.Base(i.Transcript), &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), rolloutInventoryLimit)
	defer cancel()
	fd, err := unix.Openat(int(dir.Fd()), filepath.Base(i.Transcript), unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), i.Transcript)
	defer f.Close()
	header, _, err := readRolloutHeaderFile(ctx, f, fileMetadata(st), rolloutReadLimit)
	if err != nil || header.Session != i.Session || header.CWD != c.CWD || header.Version != codexRelease(c) {
		return nil, errors.New("rollout header does not identify the owned conversation")
	}
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	b, err := io.ReadAll(io.LimitReader(f, runner.MaxArtifactBytes+1))
	if err != nil {
		return nil, err
	}
	if len(b) > runner.MaxArtifactBytes {
		return nil, errors.New("owned rollout exceeds capture bound")
	}
	first := bytes.SplitN(b, []byte{'\n'}, 2)[0]
	var meta struct {
		Type    string `json:"type"`
		Payload struct {
			ID      string `json:"id"`
			CWD     string `json:"cwd"`
			Version string `json:"cli_version"`
		} `json:"payload"`
	}
	if json.Unmarshal(first, &meta) != nil || meta.Type != "session_meta" || meta.Payload.ID != i.Session || meta.Payload.CWD != c.CWD || meta.Payload.Version != codexRelease(c) {
		return nil, fmt.Errorf("rollout metadata does not match the owned provider conversation")
	}
	return b, nil
}
