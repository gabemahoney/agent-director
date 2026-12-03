package codexreadiness

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"time"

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
	if n.Schema != Schema || n.Campaign == "" || n.Planned < 0 || n.Waiting < 0 || n.Repair < 0 || n.Planned > 12 || n.Waiting > 1 || n.Repair > 5 || n.Codex > 18 || n.Claude != 0 || n.Codex != n.Planned+n.Waiting+n.Repair || n.Codex != len(n.Charges) {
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
		default:
			return errors.New("unknown turn share")
		}
		counts[c.Share]++
	}
	if counts["planned"] != n.Planned || counts["waiting"] != n.Waiting || counts["repair"] != n.Repair {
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
