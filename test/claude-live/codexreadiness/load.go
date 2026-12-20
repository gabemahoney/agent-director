package codexreadiness

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"time"

	"github.com/gabemahoney/agent-director/internal/spawn"
	"github.com/gabemahoney/agent-director/test/claude-live/qualification"
	"github.com/gabemahoney/agent-director/test/claude-live/runner"
)

type Loaded struct {
	Root         string
	Bundle       Bundle
	Manifest     runner.Manifest
	Commands     []runner.Command
	Attributable bool
}

func Load(root string) (Loaded, error) {
	return loadForHome(root, runner.TestHome)
}

// loadForHome changes only the expected HOME for hermetic scheduler callers.
// Load always requires TestHome; all identity, hash and ownership checks remain.
func loadForHome(root, home string) (_ Loaded, loadErr error) {
	l := Loaded{Root: root}
	var problems []error
	defer func() {
		loadErr = errors.Join(append(problems, loadErr)...)
	}()
	m, manifestErr := runner.ReadManifest(root)
	l.Manifest = m
	if manifestErr != nil && (!isMissing(manifestErr) || m.Schema != runner.Schema || m.Artifacts == nil) {
		return l, manifestErr
	}
	// A missing indexed artifact must not hide a contradiction in another
	// artifact. Every read below still checks its own index, hash and ownership.
	problems = append(problems, manifestErr)
	for name := range m.Artifacts {
		if _, err := l.read(name); err != nil {
			problems = append(problems, err)
		}
	}
	data, err := l.read("raw/readiness.json")
	if err != nil {
		return l, err
	}
	if err = json.Unmarshal(data, &l.Bundle); err != nil {
		return l, err
	}
	b := l.Bundle
	if b.Schema != Schema || b.Campaign.Schema != Schema || b.PollMilliseconds != 250 {
		return l, fmt.Errorf("%w: unsupported readiness schema or polling contract", ErrMissing)
	}
	if b.RunID != m.RunID || b.Attempt == "" || m.Phase != "codex-readiness-"+b.Phase {
		return l, errors.New("mismatched phase identity")
	}
	if b.Phase != "setup" {
		if _, err := FindPhase(b.Phase); err != nil && !(b.Phase == "version-unqualified" && b.Campaign.Contract.ID != currentProfileID && b.Campaign.Contract.ID != retainedV41ProfileID) {
			return l, fmt.Errorf("%w: unknown readiness phase", ErrMissing)
		}
	}
	if b.Campaign.ID == "" || !providerVersionAllowed(b.Campaign.Contract, b.Campaign.CodexVersion) {
		return l, ErrMissing
	}
	if b.Campaign.Home != home || b.Campaign.Store == "" || b.Campaign.StoreSchema <= 0 || b.Campaign.ClaudeVersion == "" || b.Campaign.ConfigOverlay == "" || b.Campaign.CodexSHA256 == "" {
		return l, ErrMissing
	}
	if err = b.Campaign.Contract.Validate(); err != nil {
		return l, err
	}
	for name, hash := range b.Campaign.Contract.Inputs {
		if b.Campaign.Kit.Files["readiness/"+name].SHA256 != hash || b.Kit.Files["readiness/"+name].SHA256 != hash {
			return l, errors.New("profile does not match candidate kit assets")
		}
		if (strings.HasPrefix(name, "pkg/") || strings.HasPrefix(name, "internal/")) && b.Product.Files[name] != hash {
			return l, errors.New("profile does not match tested product source")
		}
	}
	if b.Kit.BaseCommit+"/"+b.Kit.SnapshotTree != m.Candidate {
		return l, errors.New("candidate identity mismatch")
	}
	if err = qualification.VerifyProductKit(b.Product, b.Kit); err != nil {
		return l, err
	}
	executionDigest, err := qualification.ProductDigest(b.Product)
	if err != nil || executionDigest != b.Product.Product || b.Product.Product != b.Campaign.Product.Product || b.Kit.Version != b.Campaign.Kit.Version || b.Kit.CommitStamp != b.Campaign.Kit.CommitStamp {
		return l, errors.New("execution kit changes qualified product inputs/version")
	}
	if err = qualification.VerifyProductKit(b.Campaign.Product, b.Campaign.Kit); err != nil {
		return l, err
	}
	digest, err := qualification.ProductDigest(b.Campaign.Product)
	if err != nil || digest != b.Campaign.Product.Product {
		return l, errors.New("product provenance mismatch")
	}
	// Only a validated semantic envelope permits analysis of partial evidence.
	// Callers that require complete captures still receive the combined error.
	l.Attributable = true
	if b.Counts.Schema == 0 && b.Counts.Campaign == "" {
		problems = append(problems, ErrMissing)
	} else {
		problems = append(problems, b.Counts.Validate())
		if b.Counts.Campaign != b.Campaign.ID {
			problems = append(problems, errors.New("budget identity mismatch"))
		}
	}
	data, err = l.read("commands.jsonl")
	problems = append(problems, err)
	if err == nil {
		commands := map[string]bool{}
		s := bufio.NewScanner(bytes.NewReader(data))
		s.Buffer(make([]byte, 4096), 1<<20)
		for s.Scan() {
			var c runner.Command
			if json.Unmarshal(s.Bytes(), &c) != nil || c.Stdout == "" {
				problems = append(problems, errors.New("invalid command evidence"))
				continue
			}
			if commands[c.Stdout] {
				problems = append(problems, errors.New("duplicate command reference"))
			}
			commands[c.Stdout] = true
			l.Commands = append(l.Commands, c)
		}
		problems = append(problems, s.Err())
	}
	if b.Phase != "cleanup" {
		problems = append(problems, checkPrerequisites(l))
	}
	if b.Goal != nil {
		g := b.Goal
		_, err := readMatchingGoalRPC(l, g.RPC)
		problems = append(problems, err)
		problems = append(problems, checkCommandEvidence(l, g.RPC.Command), checkCaptureEvidence(l, g.RPC.Before), checkCaptureEvidence(l, g.RPC.After))
		_, err = l.read(g.Location.Ref)
		problems = append(problems, err)
		_, err = l.read(g.Preflight.Ref)
		problems = append(problems, err)
	}
	ids := map[string]bool{}
	for _, c := range b.Cases {
		if c.ID == "" || ids[c.ID] {
			problems = append(problems, errors.New("duplicate or empty case identity"))
		}
		ids[c.ID] = true
		for _, command := range append([]runner.Command{c.Start, c.Pause}, c.Sends...) {
			problems = append(problems, checkCommandEvidence(l, command))
		}
		for _, sample := range c.Samples {
			problems = append(problems, checkSampleEvidence(l, sample))
		}
		for _, cap := range []*Capture{c.Before, c.AfterText, c.BeforeAgent, &c.After, &c.Ended, c.Baseline} {
			if cap != nil {
				problems = append(problems, checkCaptureEvidence(l, *cap))
			}
		}
		if c.LaunchArgvRef != "" {
			_, err := l.read(c.LaunchArgvRef)
			problems = append(problems, err)
		}
		if c.LaunchProcess != nil {
			for _, ref := range []string{c.LaunchProcess.BeforeIdentityRef, c.LaunchProcess.AfterIdentityRef} {
				_, err := l.read(ref)
				problems = append(problems, err)
			}
		}
		if c.Startup != nil {
			s := c.Startup
			for _, ref := range []string{s.TemplateRef, s.OracleRef, s.WrapperRef, s.ConfigDeltaRef} {
				if ref != "" {
					_, err := l.read(ref)
					problems = append(problems, err)
				}
			}
			if s.Auth != nil {
				problems = append(problems, checkCommandEvidence(l, *s.Auth))
			}
			for _, command := range s.Reads {
				problems = append(problems, checkCommandEvidence(l, command))
			}
			for _, person := range s.Reobserves {
				problems = append(problems, checkCommandEvidence(l, person.Pane), checkCaptureEvidence(l, person.Before))
			}
			for _, person := range s.People {
				problems = append(problems, checkCommandEvidence(l, person.Pane), checkCommandEvidence(l, person.Send), checkCaptureEvidence(l, person.Before))
			}
		}
		if c.Size != nil {
			raw, err := l.read(c.Size.Ref)
			problems = append(problems, err)
			if err == nil {
				var v Inventory
				if json.Unmarshal(raw, &v) != nil || !reflect.DeepEqual(v, *c.Size) {
					problems = append(problems, errors.New("size inventory differs from retained observation"))
				}
			}
		}
	}
	for _, life := range b.Lifecycles {
		if life.NoSession != nil {
			problems = append(problems, checkCommandEvidence(l, *life.NoSession))
		}
	}
	return l, nil
}

func checkCommandRecord(l Loaded, c runner.Command) error {
	if c.Stdout == "" {
		return ErrMissing
	}
	found := false
	for _, actual := range l.Commands {
		if actual.Stdout == c.Stdout {
			found = true
			if !reflect.DeepEqual(actual, c) {
				return errors.New("case command differs from command log")
			}
		}
	}
	if !found && l.Manifest.Artifacts != nil {
		return ErrMissing
	}
	return nil
}

func checkCommandEvidence(l Loaded, c runner.Command) error {
	if err := checkCommandRecord(l, c); err != nil {
		return err
	}
	var clockErr error
	if c.Started.IsZero() || c.Ended.Before(c.Started) || c.ClockJump {
		clockErr = errors.New("invalid VM command clock window")
	}
	_, err := l.read(c.Stdout)
	return errors.Join(clockErr, err)
}

// The CLI writes successful replies to stdout and error replies to stderr.
func (l Loaded) commandReply(c runner.Command) ([]byte, error) {
	if c.ExitCode != 0 {
		return l.read(c.Stderr)
	}
	return l.read(c.Stdout)
}

func checkSampleEvidence(l Loaded, sample Sample) error {
	commandErr := checkCommandEvidence(l, sample.Command)
	if sample.Error != "" {
		// Canceled polls and polls that straddle a launch have no state proof.
		return commandErr
	}
	if sample.Command.ExitCode != 0 || sample.Command.Timeout || sample.Command.SpawnError != "" || sample.Scheduled.IsZero() {
		return errors.New("successful status sample contradicts command")
	}
	if argValue(sample.Command.Argv, "--instance-id") != sample.Identity.Instance || len(sample.Command.Argv) < 2 || sample.Command.Argv[1] != "status" {
		return errors.New("sample is not the bound instance status")
	}
	data, err := l.read(sample.Command.Stdout)
	if err == nil {
		var actual struct {
			State         string `json:"state"`
			Unavailable   string `json:"readiness_unavailable"`
			Confirmations struct {
				State struct {
					Source string `json:"source"`
				} `json:"state"`
			} `json:"confirmations"`
		}
		if json.Unmarshal(data, &actual) != nil || actual.State != sample.State || actual.Unavailable != sample.Unavailable || actual.Confirmations.State.Source != sample.EvidenceSource {
			err = errors.New("status sample differs from CLI response")
		}
	}
	before, beforeErr := readIdentityEvidence(l, sample.BeforeIdentityRef)
	after, afterErr := readIdentityEvidence(l, sample.AfterIdentityRef)
	var bindingErr error
	if beforeErr == nil && afterErr == nil && (!before.SameStart(after) || !reflect.DeepEqual(after, sample.Identity)) {
		bindingErr = errors.New("status sample launch binding differs from raw identity")
	}
	return errors.Join(commandErr, err, beforeErr, afterErr, bindingErr)
}

func checkCaptureBinding(l Loaded, cap Capture) error {
	if cap.Identity.Store == "" || cap.Identity.Launch == "" || cap.Identity.Instance == "" {
		return ErrMissing
	}
	if cap.Identity.Store != l.Bundle.Campaign.Store {
		return errors.New("capture belongs to another store")
	}
	identity, err := readIdentityEvidence(l, cap.IdentityRef)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(identity, cap.Identity) {
		return errors.New("capture identity differs from raw snapshot")
	}
	for _, owned := range l.Manifest.Owned {
		if owned.InstanceID == identity.Instance && owned.LaunchToken == identity.Launch && owned.Socket == identity.Socket && owned.Agent == identity.Agent {
			return nil
		}
	}
	return ErrMissing
}

func checkCaptureEvidence(l Loaded, cap Capture) error {
	var problems []error
	problems = append(problems, checkCaptureBinding(l, cap), checkRolloutObservationEvidence(l, cap))
	if len(cap.Errors) != 0 {
		problems = append(problems, ErrMissing)
	}
	for _, ref := range []string{cap.RecordRef, cap.LogRef, cap.TrailRef, cap.RolloutRef} {
		if ref != "" {
			_, err := l.read(ref)
			problems = append(problems, err)
		}
	}
	if cap.RecordAbsent && (cap.Record != nil || cap.RecordRef != "") || cap.LogFolderAbsent && cap.LogRef != "" {
		problems = append(problems, errors.New("explicit readiness absence contradicts captured evidence"))
	}
	if cap.Record != nil {
		problems = append(problems, checkReadinessEvidence(l, cap))
	}
	if cap.TrailRef != "" {
		events, err := trailEvents(l, cap.TrailRef)
		problems = append(problems, err)
		for _, event := range events {
			if event.Instance != cap.Identity.Instance {
				problems = append(problems, errors.New("trail capture includes another instance"))
			}
		}
	}
	if cap.RolloutRef != "" {
		raw, err := l.read(cap.RolloutRef)
		problems = append(problems, err)
		if err == nil && (cap.RolloutAbsent || cap.RolloutBytes != int64(len(raw))) {
			problems = append(problems, errors.New("rollout byte boundary or absence contradicts capture"))
		}
	}
	return errors.Join(problems...)
}

func checkReadinessEvidence(l Loaded, cap Capture) error {
	if cap.Record == nil {
		return ErrMissing
	}
	raw, err := l.read(cap.RecordRef)
	if err != nil {
		return err
	}
	var actual spawn.CodexReadinessRecord
	if json.Unmarshal(raw, &actual) != nil || actual != *cap.Record {
		return errors.New("readiness record differs from retained bytes")
	}
	return nil
}

func readIdentityEvidence(l Loaded, ref string) (Identity, error) {
	b, err := l.read(ref)
	if err != nil {
		return Identity{}, err
	}
	var s runner.Snapshot
	if json.Unmarshal(b, &s) != nil || len(s.Tables["spawns"]) != 1 {
		return Identity{}, errors.New("invalid identity snapshot")
	}
	return identityFrom(l.Bundle.Campaign.Store, s), nil
}

func sampleCommands(samples []Sample) []runner.Command {
	out := make([]runner.Command, 0, len(samples))
	for _, s := range samples {
		out = append(out, s.Command)
	}
	return out
}

func (l Loaded) read(ref string) ([]byte, error) {
	if ref == "" {
		return nil, ErrMissing
	}
	// Live finalization uses the same parser before the manifest is sealed.
	if l.Manifest.Artifacts != nil {
		if _, ok := l.Manifest.Artifacts[ref]; !ok {
			if _, err := runner.Confined(l.Root, ref); err != nil {
				return nil, err
			}
			return nil, fmt.Errorf("%w: unindexed evidence reference %q", ErrMissing, ref)
		}
	}
	b, err := runner.Read(l.Root, ref)
	if err == nil && l.Manifest.Artifacts != nil {
		want := l.Manifest.Artifacts[ref]
		if runner.Digest(b) != want.SHA256 || int64(len(b)) != want.Bytes {
			return nil, fmt.Errorf("artifact integrity: %s", ref)
		}
	}
	return b, err
}

type TrailEvent struct {
	Event        string    `json:"event"`
	Time         time.Time `json:"ts"`
	Instance     string    `json:"instance_id"`
	Trigger      string    `json:"triggering_event_name"`
	Cause        string    `json:"cause"`
	Prior        string    `json:"prior_state"`
	New          string    `json:"new_state"`
	RowState     string    `json:"row_state"`
	AllowPending bool      `json:"allow_pending"`
	Outcome      string    `json:"outcome"`
	PID          int       `json:"caller_pid"`
}

func trailEvents(l Loaded, ref string) ([]TrailEvent, error) {
	b, err := l.read(ref)
	if err != nil {
		return nil, err
	}
	var out []TrailEvent
	s := bufio.NewScanner(bytes.NewReader(b))
	s.Buffer(make([]byte, 4096), 1<<20)
	for s.Scan() {
		var event TrailEvent
		if json.Unmarshal(s.Bytes(), &event) != nil || event.Time.IsZero() {
			return nil, errors.New("invalid trail envelope")
		}
		out = append(out, event)
	}
	return out, s.Err()
}

func sendEvent(l Loaded, c Case, index int) (TrailEvent, error) {
	if index >= len(c.Sends) {
		return TrailEvent{}, ErrMissing
	}
	cmd := c.Sends[index]
	if cmd.PID <= 0 {
		return TrailEvent{}, ErrMissing
	}
	events, err := trailEvents(l, c.After.TrailRef)
	if err != nil {
		return TrailEvent{}, err
	}
	var found []TrailEvent
	for _, event := range events {
		if event.Event == "ad.send_keys.called" && event.Instance == c.After.Identity.Instance && event.PID == cmd.PID && !event.Time.Before(cmd.Started.Add(-time.Millisecond)) && !event.Time.After(cmd.Ended) {
			found = append(found, event)
		}
	}
	if len(found) == 0 {
		return TrailEvent{}, ErrMissing
	}
	if len(found) != 1 {
		return TrailEvent{}, errors.New("ambiguous send/trail correlation")
	}
	return found[0], nil
}

func SendPath(l Loaded, c Case, index int) (string, error) {
	e, err := sendEvent(l, c, index)
	if err != nil {
		return "", err
	}
	if e.RowState != "pending" && e.RowState != "waiting" {
		return "", errors.New("first-read path was neither pending nor waiting")
	}
	return e.RowState, nil
}

func ImmediateAdjacent(c Case) bool {
	if c.Role != "matrix" || c.Form != "immediate" || len(c.Sends) != 1 || len(c.Operations) < 2 {
		return false
	}
	a, b := c.Operations[0], c.Operations[1]
	return a.Kind == "start" && a.Command == c.Start.Stdout && b.Kind == "send" && b.Command == c.Sends[0].Stdout && c.Start.Stdout != "" && !c.Sends[0].Started.Before(c.Start.Ended)
}

func isMissing(err error) bool {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, cause := range joined.Unwrap() {
			if !isMissing(cause) {
				return false
			}
		}
		return true
	}
	if wrapped, ok := err.(interface{ Unwrap() error }); ok {
		return isMissing(wrapped.Unwrap())
	}
	return errors.Is(err, ErrMissing) || errors.Is(err, os.ErrNotExist)
}

// Both the loader and contingency admission compare the same retained values,
// compacting RawMessage whitespace while keeping every RPC field and error.
// Future RPC cases/tests must reuse this normalized retained-value comparison.
func readMatchingGoalRPC(l Loaded, expected GoalRPC) (GoalRPC, error) {
	var rpc GoalRPC
	raw, err := l.read(expected.Ref)
	if err != nil {
		return rpc, err
	}
	decodeErr := json.Unmarshal(raw, &rpc)
	retained, retainedErr := json.Marshal(rpc)
	recorded, recordedErr := json.Marshal(expected)
	if decodeErr != nil || retainedErr != nil || recordedErr != nil || !bytes.Equal(retained, recorded) {
		return rpc, errors.Join(errors.New("goal RPC differs from retained exchange"), decodeErr, retainedErr, recordedErr)
	}
	return rpc, nil
}
