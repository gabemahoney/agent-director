package spawn

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"unicode/utf8"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/inputdelivery"
	"github.com/gabemahoney/agent-director/internal/store"
	"golang.org/x/sys/unix"
)

const (
	codexReadinessFile = "codex-readiness.json"
	codexLogDirectory  = "codex-log"
	// Experimental, like inputdelivery.CodexReady: a module rename loses the marker,
	// leaving rows pending for a person; see CodexReady's rationale.
	codexReadinessDirective   = "codex_tui::app::startup=info"
	codexReadinessRecordLimit = 4096
)

// CodexReadinessRecord describes whether this Start can be watched. Reason is
// empty exactly when Watched is true; unwatched reasons are open strings so
// resume preparation can use the same format without another record reader.
type CodexReadinessRecord struct {
	Watched bool   `json:"watched"`
	Reason  string `json:"reason"`
}

type codexReadinessPreparation struct {
	version     inputdelivery.ProgramVersion
	record      CodexReadinessRecord
	environment map[string]string
	err         error
}

// ResolveCodexReadiness observes only fresh/reused Codex Starts without a
// Startup Prompt, after argument resolution/validation and before composition
// or any launch-resource write. It preserves caller intent and carries failed
// observations too, so native preparation never runs a second version probe.
func ResolveCodexReadiness(r Resolved, cfg config.Config) Resolved {
	r.codexReadiness = nil
	if r.Agent != store.AgentCodex || len(ReadCodexArgs(r.AgentArgs).Positionals) != 0 {
		return r
	}
	r.codexReadiness = observeCodexReadiness(r, cfg)
	return r
}

func observeCodexReadiness(r Resolved, cfg config.Config) *codexReadinessPreparation {
	// Use the launch's BASH_ENV policy too: a shell wrapper's version probe
	// must not source an ambient startup file that its actual launch suppresses.
	v := inputdelivery.ObserveProgramVersion(codexProgram(cfg), composeEnv(r))
	record := CodexReadinessRecord{Watched: true}
	// Native input qualifies version output separately. Readiness requires
	// only a resolved executable and this launch's actual startup marker.
	if v.Program == "" {
		record = CodexReadinessRecord{Reason: "executable_unavailable"}
	}
	return &codexReadinessPreparation{version: v, record: record}
}

// ResolveCodexResumeReadiness prepares every Codex resume, which never replays
// its saved Startup Prompt. It observes the executable once before checking
// the goal, carrying even a failed observation into composition and create.
// A nil check uses the production component; the per-call seam lets callers
// exercise orchestration without duplicating the provider-protocol test matrix.
func ResolveCodexResumeReadiness(in RelaunchInput, cfg config.Config, client CodexGoalEnvironment, check func(CodexGoalEnvironment, CodexGoalInput) CodexGoalResult) RelaunchInput {
	in.codexReadiness = nil
	if in.Row.Agent != store.AgentCodex {
		return in
	}
	r := relaunchResolved(in)
	p := observeCodexReadiness(r, cfg)
	if p.record.Watched {
		goalInput := CodexGoalInput{
			ExtraEnv: in.Row.ExtraEnv, Args: CodexRelaunchArgs(in.Row.AgentArgs),
			CWD: in.Row.CWD, SessionID: in.SessionID, TranscriptPath: in.Row.JSONLPath,
			Socket: in.Socket, ClientEnv: os.Environ(), Program: p.version.Program,
		}
		if check == nil {
			check = CheckCodexResumeGoal
			var err error
			p.environment, err = codexGoalEnvironment(client, goalInput)
			if err != nil {
				p.record = CodexReadinessRecord{Reason: "resume_goal"}
				in.codexReadiness = p
				return in
			}
			goalInput.Environment = maps.Clone(p.environment)
		}
		goal := check(client, goalInput)
		if goal.Fatal != nil {
			p.err = &CodexGoalCleanupError{}
		}
		if goal.Reason != "" {
			p.record = CodexReadinessRecord{Reason: "resume_goal"}
		}
	}
	in.codexReadiness = p
	return in
}

// codexReadinessEnv adds only generated per-Start settings to a fresh env map;
// saved caller intent must never accumulate this directive across resumes.
func codexReadinessEnv(r Resolved, env map[string]string) {
	if r.codexReadiness != nil && r.codexReadiness.record.Watched {
		if rustLog, explicit := r.ExtraEnv["RUST_LOG"]; explicit {
			if rustLog != "" {
				rustLog += ","
			}
			env["RUST_LOG"] = rustLog + codexReadinessDirective
		}
	}
}

func codexReadinessFiles(r Resolved) ([]LaunchFile, []string, error) {
	if r.codexReadiness == nil {
		return nil, nil, nil
	}
	dir, err := LaunchDirectory(r.LaunchStoreID, r.LaunchToken)
	if err != nil {
		return nil, nil, err
	}
	data, err := json.Marshal(r.codexReadiness.record)
	if err != nil {
		return nil, nil, err
	}
	var directories []string
	if r.codexReadiness.record.Watched {
		directories = []string{filepath.Join(dir, codexLogDirectory)}
	}
	return []LaunchFile{{Path: filepath.Join(dir, codexReadinessFile), Content: data}}, directories, nil
}

// ReadCodexReadinessRecord is the single reader for every readiness consumer
// (the active check, readiness_unavailable and resume). Call it with the
// selected Start's current store ID and launch token, never an instance ID or
// an earlier token. It performs no store access, mutation, probe or typing.
// Missing paths give found=false; unsafe or invalid records return an error
// with a zero record, so no partial decode supplies watched evidence or a reason.
func ReadCodexReadinessRecord(storeID, launchToken string) (record CodexReadinessRecord, found bool, err error) {
	d, openErr := openLaunchDirectories(storeID, launchToken, false)
	defer func() {
		err = errors.Join(err, launchFileFailure("close readiness directories", d.close(false, defaultLaunchFileOps())))
		if err != nil {
			record, found = CodexReadinessRecord{}, false
		}
	}()
	if errors.Is(openErr, unix.ENOENT) {
		return record, false, nil
	}
	if openErr != nil {
		return record, false, launchFileFailure("open readiness directory", openErr)
	}
	fd, openErr := unix.Openat(d.fds[len(d.fds)-1], codexReadinessFile, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if errors.Is(openErr, unix.ENOENT) {
		return record, false, nil
	}
	if openErr != nil {
		return record, false, launchFileFailure("open readiness record", openErr)
	}
	f := os.NewFile(uintptr(fd), codexReadinessFile)
	defer func() { err = errors.Join(err, launchFileFailure("close readiness record", f.Close())) }()
	var st unix.Stat_t
	if statErr := unix.Fstat(fd, &st); statErr != nil {
		return record, false, launchFileFailure("stat readiness record", statErr)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Mode&07777 != 0600 || st.Uid != uint32(os.Geteuid()) {
		return record, false, launchFileFailure("validate readiness record", errors.New("unsafe record"))
	}
	data, readErr := io.ReadAll(io.LimitReader(f, codexReadinessRecordLimit+1))
	if readErr != nil {
		return record, false, launchFileFailure("read readiness record", readErr)
	}
	if len(data) > codexReadinessRecordLimit || !utf8.Valid(data) {
		return record, false, launchFileFailure("validate readiness record", errors.New("invalid record size or encoding"))
	}
	record, err = decodeCodexReadinessRecord(data)
	return record, err == nil, launchFileFailure("decode readiness record", err)
}

func decodeCodexReadinessRecord(data []byte) (CodexReadinessRecord, error) {
	invalid := errors.New("invalid readiness record")
	d := json.NewDecoder(bytes.NewReader(data))
	token, err := d.Token()
	if err != nil || token != json.Delim('{') {
		return CodexReadinessRecord{}, invalid
	}
	var watched *bool
	var reason *string
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return CodexReadinessRecord{}, invalid
		}
		switch key {
		case "watched":
			if watched != nil || d.Decode(&watched) != nil || watched == nil {
				return CodexReadinessRecord{}, invalid
			}
		case "reason":
			if reason != nil || d.Decode(&reason) != nil || reason == nil {
				return CodexReadinessRecord{}, invalid
			}
		default:
			return CodexReadinessRecord{}, invalid
		}
	}
	token, err = d.Token()
	if err != nil || token != json.Delim('}') || watched == nil || reason == nil || *watched != (*reason == "") {
		return CodexReadinessRecord{}, invalid
	}
	if _, err := d.Token(); err != io.EOF {
		return CodexReadinessRecord{}, invalid
	}
	return CodexReadinessRecord{Watched: *watched, Reason: *reason}, nil
}
