package codexreadiness

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/gabemahoney/agent-director/test/claude-live/runner"
	"github.com/google/uuid"
)

const zeroAttemptLimit = 4

type zeroAttemptCount struct {
	Schema   int    `json:"schema"`
	Campaign string `json:"campaign"`
	Attempts int    `json:"attempts"`
}

// reserveZeroAttempt runs under LockCampaign, before any Start or send for the
// attempt. Failed and interrupted attempts stay consumed across phase reruns.
// Missing or invalid persistence refuses work rather than resetting the count.
func reserveZeroAttempt(c Campaign) (int, error) {
	var stored struct {
		Schema   int    `json:"schema"`
		Campaign string `json:"campaign"`
		Attempts *int   `json:"attempts"`
	}
	if err := readJSON(c.Root, "zero-attempts.json", &stored); err != nil {
		return 0, err
	}
	// An absent or null count is lost accounting, not an unused allowance.
	if stored.Attempts == nil {
		return 0, errors.New("cumulative zero-turn attempt count requires an explicit integer")
	}
	n := zeroAttemptCount{Schema: stored.Schema, Campaign: stored.Campaign, Attempts: *stored.Attempts}
	if n.Schema != Schema || n.Campaign == "" || n.Campaign != c.ID || n.Attempts < 0 || n.Attempts > zeroAttemptLimit {
		return 0, errors.New("invalid cumulative zero-turn attempt count")
	}
	if n.Attempts == zeroAttemptLimit {
		return 0, fmt.Errorf("zero-turn attempt limit exhausted (%d/%d); no further attempt authorized", n.Attempts, zeroAttemptLimit)
	}
	attempt := n.Attempts
	n.Attempts++
	b, err := json.MarshalIndent(n, "", "  ")
	if err == nil {
		err = atomicReplace(filepath.Join(c.Root, "zero-attempts.json"), append(b, '\n'))
	}
	return attempt, err
}

func (n Counts) Validate() error {
	other := n.Startup + n.Paused + n.Complete + n.StartupContingency + n.PausedContingency
	if n.Schema != Schema || n.Campaign == "" || n.Planned < 0 || n.Waiting < 0 || n.Repair < 0 || n.Planned > 12 || n.Waiting > 1 || n.Repair > 5 || n.Planned+n.Waiting+n.Repair > 18 || n.Startup < 0 || n.Startup > 1 || n.Paused < 0 || n.Paused > 1 || n.Complete < 0 || n.Complete > 1 || n.StartupContingency < 0 || n.StartupContingency > 1 || n.PausedContingency < 0 || n.PausedContingency > 1 || n.Codex > 18 || n.Claude != 0 || n.Codex != n.Planned+n.Waiting+n.Repair+other || n.Codex != len(n.Charges) {
		return errors.New("invalid cumulative prompt-capable send counts")
	}
	counts := map[string]int{}
	ids := map[string]bool{}
	planned := map[string]bool{}
	for _, c := range n.Charges {
		if c.ID == "" || ids[c.ID] || c.Case == "" || c.Attempt == "" || c.At.IsZero() {
			return errors.New("invalid issued-send identity")
		}
		ids[c.ID] = true
		switch c.Share {
		case "planned":
			if !matrixCase(c.Case) || planned[c.Case] {
				return errors.New("planned case charged more than once or outside matrix")
			}
			planned[c.Case] = true
		case "waiting":
			if c.Case != "fresh-waiting-path" {
				return errors.New("waiting share used for another case")
			}
		case "repair":
			if !matrixCase(c.Case) || !planned[c.Case] {
				return errors.New("repair share requires a previously charged matrix case")
			}
		case "startup", "paused-goal", "completed-goal", "startup-contingency", "paused-goal-contingency":
			if c.Case != taskTwoCase(c.Share) {
				return errors.New("Task 2 share used for another case")
			}
			if c.Share == "startup-contingency" && counts["startup"] == 0 || c.Share == "paused-goal-contingency" && counts["paused-goal"] == 0 {
				return errors.New("contingency requires its prior charged fixture")
			}
		default:
			return errors.New("unknown turn share")
		}
		counts[c.Share]++
	}
	if counts["planned"] != n.Planned || counts["waiting"] != n.Waiting || counts["repair"] != n.Repair || counts["startup"] != n.Startup || counts["paused-goal"] != n.Paused || counts["completed-goal"] != n.Complete || counts["startup-contingency"] != n.StartupContingency || counts["paused-goal-contingency"] != n.PausedContingency {
		return errors.New("counter/share mismatch")
	}
	return nil
}

func LoadCounts(c Campaign) (Counts, error) {
	var n Counts
	if err := readJSON(c.Root, "counts.json", &n); err != nil {
		return n, err
	}
	if n.Campaign != c.ID {
		return n, errors.New("counter belongs to another campaign")
	}
	return n, n.Validate()
}

// ChargeSend is called immediately before issuing a prompt-capable send while
// LockCampaign is held. Publication precedes input; uncertainty never refunds a
// charge. A no_enter text and pause control are not prompt-capable sends.
func ChargeSend(c Campaign, caseID, attempt, share, agent string, now time.Time) (Counts, Charge, error) {
	n, err := LoadCounts(c)
	if err != nil {
		return n, Charge{}, err
	}
	if agent != "codex" {
		return n, Charge{}, errors.New("Claude prompt budget is zero")
	}
	if n.Codex >= 18 {
		return n, Charge{}, errors.New("invalid cumulative prompt-capable send counts")
	}
	if taskTwoCase(share) != "" {
		if caseID != taskTwoCase(share) {
			return n, Charge{}, errors.New("Task 2 share used for another case")
		}
		if share == "startup-contingency" || share == "paused-goal-contingency" {
			if err = checkTaskTwoCounts(c, n, share); err != nil {
				return n, Charge{}, err
			}
		}
	}
	charge := Charge{ID: uuid.NewString(), Case: caseID, Attempt: attempt, Share: share, At: now.UTC()}
	n.Charges = append(n.Charges, charge)
	n.Codex++
	switch share {
	case "planned":
		n.Planned++
	case "waiting":
		n.Waiting++
	case "repair":
		n.Repair++
	case "startup":
		n.Startup++
	case "paused-goal":
		n.Paused++
	case "completed-goal":
		n.Complete++
	case "startup-contingency":
		n.StartupContingency++
	case "paused-goal-contingency":
		n.PausedContingency++
	default:
		return n, Charge{}, errors.New("unplanned prompt refused")
	}
	if err = n.Validate(); err != nil {
		return n, Charge{}, err
	}
	b, err := json.MarshalIndent(n, "", "  ")
	if err == nil {
		err = atomicReplace(filepath.Join(c.Root, "counts.json"), append(b, '\n'))
	}
	return n, charge, err
}

func taskTwoCase(share string) string {
	switch share {
	case "startup", "startup-contingency":
		return "startup-prompt"
	case "paused-goal", "paused-goal-contingency":
		return "paused-goal-fixture"
	case "completed-goal":
		return "completed-goal-fixture"
	}
	return ""
}

// checkTaskTwoAllowance is a read-only admission check under the campaign lock.
// ChargeSend enforces the caps and contingency gate at issue; this reserves
// or resets nothing.
// Future Task 2 cases/tests must reuse this admission check and ChargeSend.
func checkTaskTwoAllowance(c Campaign, share string) error {
	n, err := LoadCounts(c)
	if err != nil {
		return err
	}
	return checkTaskTwoCounts(c, n, share)
}

func checkTaskTwoCounts(c Campaign, n Counts, share string) error {
	used := -1
	switch share {
	case "startup":
		used = n.Startup
	case "paused-goal":
		used = n.Paused
	case "completed-goal":
		used = n.Complete
	case "startup-contingency":
		used = n.StartupContingency
	case "paused-goal-contingency":
		used = n.PausedContingency
	}
	if used < 0 {
		return errors.New("unknown Task 2 share")
	}
	if used >= 1 || n.Codex >= 18 {
		return errors.New("Task 2 prompt share/cap exhausted; any further turn needs the Managing Intelligence")
	}
	if share == "startup-contingency" || share == "paused-goal-contingency" {
		return checkContingencyVerdict(c, n, share)
	}
	return nil
}

func (e *exercise) taskTwoShare(share string) string {
	if e.o.Repair && (share == "startup" || share == "paused-goal") {
		return share + "-contingency"
	}
	return share
}

// The independent verdict and both immutable receipts must identify the paid
// original fixture. A loader failure may itself be the paused-goal failure,
// so this reads the bound bundle without requiring its analyzer to pass.
func checkContingencyVerdict(c Campaign, n Counts, share string) error {
	base := "startup"
	if share == "paused-goal-contingency" {
		base = "paused-goal"
	}
	for _, charge := range n.Charges {
		if charge.Share != base || charge.Case != taskTwoCase(base) {
			continue
		}
		var started, finished Receipt
		if err := readJSON(c.Root, "attempts/"+charge.Attempt+"-started.json", &started); err != nil {
			return fmt.Errorf("contingency requires a recorded original charged fixture attempt: %w", err)
		}
		if err := readJSON(c.Root, "attempts/"+charge.Attempt+"-finished.json", &finished); err != nil {
			return fmt.Errorf("contingency requires completed original attempt receipts: %w", err)
		}
		if started.Schema != Schema || started.Campaign != c.ID || started.Attempt != charge.Attempt || started.Evidence == "" || started.Finished || finished.Schema != Schema || finished.Campaign != c.ID || finished.Attempt != charge.Attempt || finished.Evidence != started.Evidence || !finished.Finished {
			return errors.New("contingency requires completed original attempt receipts")
		}
		m, err := runner.ReadManifest(started.Evidence)
		if err != nil {
			if base == "paused-goal" {
				return fmt.Errorf("%s: %w", pausedContingencyLoadDiagnostic, err)
			}
			return err
		}
		l := Loaded{Root: started.Evidence, Manifest: m}
		raw, err := l.read("raw/readiness.json")
		if err != nil {
			return err
		}
		var b Bundle
		if err = json.Unmarshal(raw, &b); err != nil {
			return err
		}
		phase := base
		if base == "startup" {
			phase = "startup-prompt"
		}
		if b.Schema != Schema || b.Campaign.ID != c.ID || b.Attempt != charge.Attempt || b.Phase != phase || b.RunID != m.RunID || m.Phase != "codex-readiness-"+phase {
			return errors.New("contingency original fixture identity mismatch")
		}
		bound := false
		for _, item := range b.Cases {
			if item.ID == charge.Case && item.Count != nil && *item.Count == charge {
				bound = true
			}
		}
		if !bound {
			return errors.New("contingency lacks its prior charged fixture")
		}
		var v runner.Verdict
		if err = readJSON(started.Evidence, "verdict.json", &v); err != nil {
			return err
		}
		// ExecutePhase retains the analyzer's campaign envelope. If loading
		// this sole import failed, that envelope has no campaign metadata;
		// its exact load/root signal and phase problem supply attribution.
		phaseVerdict := v.RunID == m.RunID && v.Phase == m.Phase && v.Candidate == m.Candidate && v.ProviderVersion == m.ProviderVersion
		campaignVerdict := v.RunID == c.ID && v.Phase == "codex-readiness" && v.Candidate == m.Candidate && v.ProviderVersion == c.CodexVersion
		loadOnly := v.RunID == "" && v.Phase == "codex-readiness" && v.Candidate == "" && v.ProviderVersion == ""
		if v.Schema != Schema || !phaseVerdict && !campaignVerdict && !loadOnly {
			return errors.New("contingency verdict identity mismatch")
		}
		incomplete, loadFailure := false, false
		for _, result := range v.Results {
			ownLoad := result.SignalID == "load/"+started.Evidence || phaseVerdict && result.SignalID == "load/"+charge.Attempt
			if result.Status == "fail" {
				if !ownLoad {
					return errors.New("contingency refuses a measured product failure")
				}
				loadFailure = true
			}
			phaseProblem := result.SignalID == phase || strings.HasPrefix(result.SignalID, phase+"/") || result.SignalID == "phase" || result.SignalID == "load/"+started.Evidence+"/runtime/phase"
			if phaseProblem && result.Status == "not_completed" {
				incomplete = true
			}
		}
		if incomplete && v.Status == "not_completed" && !loadFailure && !loadOnly {
			return nil
		}
		if incomplete && base == "paused-goal" && v.Status == "fail" && loadFailure {
			return checkPausedContingencyLoad(c, started.Evidence)
		}
		return errors.New("contingency requires an eligible non-PASS verdict")
	}
	return errors.New("contingency requires its prior charged fixture")
}
