package codexreadiness

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"

	"github.com/gabemahoney/agent-director/test/claude-live/runner"
)

// loadCleanup accepts missing behavioral evidence, never missing cleanup
// authority. It reads retained facts only; the caller must recheck each process
// before restoring campaign configuration.
func loadCleanup(root string, campaign Campaign, attempt string) (Loaded, error) {
	return loadCleanupForHome(root, campaign, attempt, runner.TestHome)
}

func loadCleanupForHome(root string, campaign Campaign, attempt, home string) (Loaded, error) {
	l, err := loadForHome(root, home)
	if err != nil && (!l.Attributable || !isMissing(err)) {
		return l, err
	}
	if !l.Attributable || !reflect.DeepEqual(l.Bundle.Campaign, campaign) || l.Bundle.Attempt != attempt {
		return l, errors.New("cleanup evidence belongs to another campaign or attempt")
	}
	return l, checkCleanupOwnership(l)
}

// checkCleanupOwnership validates retained authority only. A never-launched
// owner can explain an old false cleanup flag, but cannot prove campaign close.
func checkCleanupOwnership(l Loaded) error {
	if l.Manifest.RunID == "" || l.Manifest.Started.IsZero() || l.Manifest.Finished.IsZero() || l.Manifest.Finished.Before(l.Manifest.Started) {
		return errors.New("prior phase cleanup was not verified")
	}
	seen := map[string]bool{}
	neverLaunched := false
	for i, owned := range l.Manifest.Owned {
		if !strings.HasPrefix(owned.InstanceID, "live-"+l.Manifest.RunID+"-") || owned.Socket == "" || owned.CWD != l.Bundle.Campaign.CWD {
			return errors.New("prior phase ownership is incomplete or conflicting")
		}
		if ownedNeverLaunched(l, i) {
			neverLaunched = true
			continue
		}
		key := owned.InstanceID + "/" + owned.LaunchToken
		if seen[key] || owned.LaunchToken == "" {
			return errors.New("prior phase ownership is incomplete or conflicting")
		}
		seen[key] = true
		if !owned.Exited || owned.PID <= 0 || owned.ProcessStart == "" || owned.Started.IsZero() || owned.StoppedAt.Before(owned.Started) || owned.StoppedAt.After(l.Manifest.Finished) {
			return errors.New("prior owned process exit was not verified")
		}
		if _, err := strconv.ParseUint(owned.ProcessStart, 10, 64); err != nil {
			return errors.New("prior owned process start identity is invalid")
		}
		if owned.Native {
			if err := checkKeeperOwnership(l, owned); err != nil {
				return err
			}
		} else if err := checkCleanupIdentity(l, owned); err != nil {
			return err
		}
	}
	if !l.Bundle.Cleanup && !neverLaunched {
		return errors.New("prior phase cleanup was not verified")
	}
	// Every retained Start must still have an ownership entry, including a
	// failed Start whose process binding was never completed.
	for _, c := range l.Bundle.Cases {
		instance := argValue(c.Start.Argv, "--instance-id")
		found := false
		for _, owned := range l.Manifest.Owned {
			if !owned.Native && owned.InstanceID == instance && (c.After.Identity.Launch == "" || owned.LaunchToken == c.After.Identity.Launch) {
				found = true
			}
		}
		if !found {
			return errors.New("prior Start has no retained owned process")
		}
	}
	return nil
}

// provenNoSessionRefusal is shared by live dispatch and retained cleanup.
// The reader supplies either current command artifacts or sealed, indexed ones.
func provenNoSessionRefusal(command runner.Command, read func(string) ([]byte, error)) (bool, error) {
	data, err := read(command.Stderr)
	var reply struct {
		Name string `json:"err_name"`
	}
	return command.ExitCode > 0 && !command.Timeout && command.SpawnError == "" && err == nil && json.Unmarshal(data, &reply) == nil && reply.Name == "ErrNoSessionId", err
}

// ownedNeverLaunched binds only the unique resume between this registration
// and the next same-instance owner or non-resume command. Command log rows are
// completion-ordered, so use their start times, not their slice positions.
// Multiple resumes in that window are ambiguous; never choose a convenient one.
func ownedNeverLaunched(l Loaded, index int) bool {
	owned := l.Manifest.Owned[index]
	if owned.Exited || owned.Native || (owned.Agent != "codex" && owned.Agent != "claude") || owned.PID != 0 || owned.ProcessStart != "" || owned.Started.IsZero() || owned.Started.Before(l.Manifest.Started) || !owned.Started.Before(l.Manifest.Finished) || l.Manifest.Artifacts == nil {
		return false
	}
	until := l.Manifest.Finished
	for i, other := range l.Manifest.Owned {
		if i == index || other.InstanceID != owned.InstanceID {
			continue
		}
		if other.Started.IsZero() || i < index && !other.Started.Before(owned.Started) || i > index && !other.Started.After(owned.Started) {
			return false
		}
		if i > index && other.Started.Before(until) {
			until = other.Started
		}
	}
	args := []string{filepath.Join(l.Bundle.Campaign.Home, ".config/agent-director/bin/agent-director"), "resume", "--instance-id", owned.InstanceID}
	for _, command := range l.Commands {
		if !hasArg(command.Argv, owned.InstanceID) && !hasArg(command.Argv, "--instance-id="+owned.InstanceID) {
			continue
		}
		if command.Started.IsZero() || command.Started.Before(l.Manifest.Started) || command.Ended.Before(command.Started) || command.Ended.After(l.Manifest.Finished) || command.ClockJump {
			return false
		}
		if !command.Started.Before(owned.Started) && command.Started.Before(until) && !reflect.DeepEqual(command.Argv, args) {
			until = command.Started
		}
	}
	var bound *runner.Command
	for i := range l.Commands {
		command := &l.Commands[i]
		if reflect.DeepEqual(command.Argv, args) && !command.Started.Before(owned.Started) && command.Started.Before(until) {
			if bound != nil {
				return false
			}
			bound = command
		}
	}
	if bound == nil || checkCommandEvidence(l, *bound) != nil {
		return false
	}
	proven, _ := provenNoSessionRefusal(*bound, l.read)
	return proven
}

func checkCleanupIdentity(l Loaded, owned runner.Owned) error {
	if owned.Agent != "codex" && owned.Agent != "claude" {
		return errors.New("prior managed process has an unknown agent")
	}
	bound, err := checkCleanupFinalIdentity(l, owned)
	if err != nil && !isMissing(err) {
		return err
	}
	var refs []string
	for _, c := range l.Bundle.Cases {
		for _, cap := range []*Capture{c.Before, c.AfterText, &c.After, &c.Ended, c.Baseline} {
			if cap != nil && cap.Identity.Instance == owned.InstanceID && cap.Identity.Launch == owned.LaunchToken {
				refs = append(refs, cap.IdentityRef)
			}
		}
		for _, sample := range c.Samples {
			if sample.Identity.Instance == owned.InstanceID && sample.Identity.Launch == owned.LaunchToken {
				refs = append(refs, sample.BeforeIdentityRef, sample.AfterIdentityRef)
			}
		}
	}
	for _, ref := range refs {
		identity, err := readIdentityEvidence(l, ref)
		if err != nil {
			if isMissing(err) {
				continue
			}
			return err
		}
		if identity.Instance != owned.InstanceID || identity.Launch != owned.LaunchToken {
			continue
		}
		// Polling can precede the process binding on a pending row. Such a
		// snapshot supplies no authority; a later complete identity is required.
		if identity.PID <= 0 || identity.ProcessStart == "" || identity.Agent == "" || identity.Socket == "" {
			continue
		}
		if identity.Store != l.Bundle.Campaign.Store || identity.Agent != owned.Agent || identity.Socket != owned.Socket || identity.PID != owned.PID || identity.ProcessStart != owned.ProcessStart {
			return errors.New("prior owned process differs from its retained identity")
		}
		bound = true
	}
	if bound {
		return nil
	}
	return fmt.Errorf("%w: prior owned process lacks a retained identity", ErrMissing)
}

// The shared cleanup snapshot predates ObserveIdentity: it binds the store
// through its matching launch row rather than Snapshot.StoreID, and does not
// carry the provider field. Read its actual schema instead of treating absent
// readiness-only fields as a conflicting identity.
func checkCleanupFinalIdentity(l Loaded, owned runner.Owned) (bool, error) {
	data, err := l.read("raw/final-" + owned.InstanceID + "-" + owned.LaunchToken + "-store.json")
	if err != nil {
		return false, err
	}
	var snapshot runner.Snapshot
	if json.Unmarshal(data, &snapshot) != nil || snapshot.InstanceID != owned.InstanceID || len(snapshot.Tables["spawns"]) != 1 {
		return false, errors.New("invalid final cleanup snapshot")
	}
	row := snapshot.Tables["spawns"][0]
	if runner.Text(row, "instance_id") != owned.InstanceID || runner.Text(row, "launch_token") != owned.LaunchToken || runner.Text(row, "tmux_socket") != owned.Socket || int(runner.Number(row, "pid")) != owned.PID || runner.Text(row, "proc_starttime") != owned.ProcessStart {
		return false, errors.New("final cleanup snapshot differs from the owned process")
	}
	bound := snapshot.StoreID == l.Bundle.Campaign.Store
	if snapshot.StoreID != "" && !bound {
		return false, errors.New("final cleanup snapshot belongs to another store")
	}
	for _, launch := range snapshot.Tables["launches"] {
		if runner.Text(launch, "launch_token") != owned.LaunchToken {
			continue
		}
		if runner.Text(launch, "store_id") != l.Bundle.Campaign.Store || runner.Text(launch, "instance_id") != owned.InstanceID {
			return false, errors.New("final cleanup launch belongs to another store or instance")
		}
		bound = true
	}
	return bound, nil
}

func checkKeeperOwnership(l Loaded, owned runner.Owned) error {
	if owned.Agent != "fixture" || owned.InstanceID != "live-"+l.Manifest.RunID+"-keeper" || owned.LaunchToken != l.Manifest.RunID || !strings.HasPrefix(owned.TmuxID, "$") {
		return errors.New("prior native process is not the campaign keeper")
	}
	for _, command := range l.Commands {
		if command.Name != "keeper-start" || !commandOK(command) {
			continue
		}
		if err := checkCommandEvidence(l, command); err != nil {
			return err
		}
		data, err := l.read(command.Stdout)
		if err != nil {
			return err
		}
		fields := strings.Fields(string(data))
		if argValue(command.Argv, "-s") != owned.InstanceID || argValue(command.Argv, "-S") != owned.Socket || argValue(command.Argv, "-c") != owned.CWD || len(fields) != 2 || fields[0] != owned.TmuxID || fields[1] != strconv.Itoa(owned.PID) {
			return errors.New("prior keeper differs from its creation receipt")
		}
		return nil
	}
	return fmt.Errorf("%w: prior keeper creation receipt unavailable", ErrMissing)
}
