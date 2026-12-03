package codexreadiness

import (
	"encoding/json"
	"errors"
	"fmt"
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
	if !l.Bundle.Cleanup || l.Manifest.RunID == "" || l.Manifest.Started.IsZero() || l.Manifest.Finished.IsZero() || l.Manifest.Finished.Before(l.Manifest.Started) {
		return l, errors.New("prior phase cleanup was not verified")
	}
	seen := map[string]bool{}
	for _, owned := range l.Manifest.Owned {
		key := owned.InstanceID + "/" + owned.LaunchToken
		if seen[key] || !strings.HasPrefix(owned.InstanceID, "live-"+l.Manifest.RunID+"-") || owned.LaunchToken == "" || owned.Socket == "" || owned.CWD != campaign.CWD {
			return l, errors.New("prior phase ownership is incomplete or conflicting")
		}
		seen[key] = true
		if !owned.Exited || owned.PID <= 0 || owned.ProcessStart == "" || owned.Started.IsZero() || owned.StoppedAt.Before(owned.Started) || owned.StoppedAt.After(l.Manifest.Finished) {
			return l, errors.New("prior owned process exit was not verified")
		}
		if _, err := strconv.ParseUint(owned.ProcessStart, 10, 64); err != nil {
			return l, errors.New("prior owned process start identity is invalid")
		}
		if owned.Native {
			if err := checkKeeperOwnership(l, owned); err != nil {
				return l, err
			}
		} else if err := checkCleanupIdentity(l, owned); err != nil {
			return l, err
		}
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
			return l, errors.New("prior Start has no retained owned process")
		}
	}
	return l, nil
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
