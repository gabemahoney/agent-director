package apitest

import (
	"fmt"
	"strings"

	"github.com/gabemahoney/agent-director/internal/config"
)

// descriptions_find_missing.go holds the shared description helper's texts of
// find-missing's manifest texts: its pending grace statement
// (DescFindMissingGrace, Epic 12), its liveness and same-environment rules
// (DescFindMissingManifest), its ids and unverified_ids result fields
// (DescFindMissingField), SR-18.2's "not proof" statement for any text that
// describes missing, in full (DescMissingNotProof) or in its short form
// (DescMissingNotProofShort), and FindMissingOwnText, which cuts
// the description down to the text before SR-18.6's pointer to the live-row
// sequence (LiveRowPointer), so a pin checks find-missing's own sentences
// only.

// DescFindMissingGrace is find-missing's pending grace statement as its
// manifest description states it (SR-18.9, SR-11.2): ordinary liveness is
// protected inside the pending grace period (pending_grace_seconds, its default
// config.DefaultPendingGraceSeconds), measured from its launch start rather
// than its started_at, and a pending row can be a resume's launch; except that
// neither protection holds a Cursor row whose exact gateway is gone (b.x9o,
// MI Q2A); never the old claim that the scan judges every pending row. Check
// it with AssertAgentTextCase on FindMissingOwnText of the description.
func DescFindMissingGrace() DescCase {
	return DescCase{
		Name: "find-missing manifest, pending grace statement",
		Require: []string{
			"Liveness protects pending launches while launching or within",
			fmt.Sprintf("pending_grace_seconds (default %d s)", config.DefaultPendingGraceSeconds),
			"of launch start, not started_at",
			"an unreadable start is judged at once",
			"Cursor uses its exact gateway: gone overrides pending protections",
		},
		MustNot: []string{"live-state rows (including pending)"},
	}
}

// FindMissingOwnText returns the part of the canonical sweep description before
// LiveRowPointer, the sentence that ends it (SR-18.6). Pass it sweep's text:
// the find-missing alias carries only a compatibility pointer to sweep, with
// no LiveRowPointer, and is checked as that pointer. It panics when text
// does not carry the pointer, so a description that lost it fails the calling
// test instead of being pinned whole.
func FindMissingOwnText(text string) string {
	i := strings.Index(text, LiveRowPointer)
	if i < 0 {
		panic("apitest: FindMissingOwnText: find-missing description does not carry LiveRowPointer: " + text)
	}
	return text[:i]
}

// findMissingKillPointer is find-missing's pointer to kill for SR-18.7's two
// consequences of a run in the wrong environment, which kill's manifest
// description states in full (SR-18.7 amendment, b.ssz Epic 4).
const findMissingKillPointer = "see kill."

// DescFindMissingManifest is find-missing's liveness and same-environment
// rules as its manifest description states them (SR-18.9, SR-18.7, SR-3.8),
// by key phrase: liveness comes only from the agent process; tmux is
// consulted, on the row's recorded socket, only for a row whose process
// cannot be checked or was never recorded; the sweep runs as the agents'
// user in their tmux environment, and a run as another user, as root or
// against another tmux server can mark live rows missing; and, for SR-18.7's
// two consequences, a pointer to kill (findMissingKillPointer), which states
// them in full (DescKillManifest; the help guard leaves find-missing no room
// to repeat them). It must not carry the dropped
// claims: the environment probe-set scan and "never marked missing on
// ambiguous evidence". Check it with AssertAgentTextCase on
// FindMissingOwnText of the description.
func DescFindMissingManifest() DescCase {
	return DescCase{
		Name: "find-missing manifest, liveness and same environment",
		Require: []string{
			"Liveness uses the agent process at its recorded start identity, never children or copied IDs",
			"Only an uncheckable or unrecorded process uses tmux (Cursor only if unrecorded)",
			"once per recorded socket (else caller's)",
			"Run as the agents' user in their tmux environment",
			"another user, root or another server can mark live rows missing",
			findMissingKillPointer,
		},
		MustNot: []string{"probe-set", "environ probe", "environment scan", "on ambiguous evidence"},
	}
}

// FindMissingField names one of find-missing's id-list result fields for
// DescFindMissingField.
type FindMissingField string

// The id-list result fields of find-missing.
const (
	FindMissingIDs           FindMissingField = "ids"
	FindMissingUnverifiedIDs FindMissingField = "unverified_ids"
)

// DescFindMissingField is find-missing's ids or unverified_ids result field
// as the manifest states it (SR-11.7, SR-18.3, SR-18.11), by key phrase. ids:
// rows marked missing on process or tmux evidence (a dead agent process, or a
// row whose process could not be checked with no session or pane of its
// current launch in tmux), a pending row only past the pending grace period
// and never while its launch runs, except a Cursor row whose exact recorded
// gateway is gone (b.x9o, MI Q2A), not proof of exit. unverified_ids: rows left unverified with a note,
// written or already current, never a pending row inside the pending grace
// period; never the old "left untouched" meaning. Both: a row whose guarded
// write found it changed or gone, or failed, is in neither list; never null.
// Check it with AssertAgentTextCase. It panics on another field.
func DescFindMissingField(f FindMissingField) DescCase {
	both := []string{"changed or gone, or failed", "in neither list", "Never null"}
	switch f {
	case FindMissingIDs:
		return DescCase{
			Name: "find-missing result field, ids",
			Require: append([]string{
				"marked `missing`, on process or tmux evidence", "agent process",
				"could not be checked", "no session or pane of their current launch",
				"a pending row only past the pending grace period",
				"never while the spawn, reuse or resume that began its launch still runs",
				"except a Cursor row whose exact recorded gateway is gone",
				"not proof that the agent has exited",
			}, both...),
			MustNot: []string{"left untouched"},
		}
	case FindMissingUnverifiedIDs:
		return DescCase{
			Name: "find-missing result field, unverified_ids",
			Require: append([]string{
				"left unverified with a liveness note", "already current",
				"could not be checked", "Never a pending row inside the pending grace period",
			}, both...),
			MustNot: []string{"left untouched"},
		}
	}
	panic("apitest: DescFindMissingField: not an id-list field of find-missing: " + string(f))
}

// missingNotProofFull is SR-18.2's full statement, by its two key phrases.
var missingNotProofFull = []string{
	"is a check's judgement on available evidence",
	"not proof that the agent has exited",
}

// missingNotProofShort is SR-18.2's short form (decision-0930e), verbatim,
// and missingNotProofShortMarks the phrases that mark a text as carrying it,
// reworded or not, in its wording since b.7vf or before.
const missingNotProofShort = "`missing` is not proof of exit (see sweep)."

var missingNotProofShortMarks = []string{"is not proof of exit", "is not proof the agent exited"}

// missingNotProofClaims are the claims that present ended or missing as dead
// or safe to delete, which no text describing missing may make.
var missingNotProofClaims = []string{
	"means the agent is dead", "means the agent has exited", "means the agent exited",
	"is proof that", "proves that the agent", "confirms that the agent",
	"can safely be deleted", "can safely delete", "so it is safe to delete",
	"so the row is safe to delete",
}

// DescMissingNotProof is SR-18.2's full statement for a text that states it
// in full (find-missing's Description, the status/get state, list spawns and
// find-missing ids result fields, a Go doc): missing is the sweep's judgement
// on the evidence available to it, not proof that the agent has exited. Such
// a text must not carry the short form (DescMissingNotProofShort) instead or
// as well. Its other must-not phrases are claims that present ended or
// missing as dead or safe to delete; negations ("neither ended nor missing
// means that the agent is dead") pass. Check it with AssertAgentTextCase.
func DescMissingNotProof() DescCase {
	return DescCase{
		Name:    "SR-18.2, missing is not proof that the agent exited",
		Require: append([]string(nil), missingNotProofFull...),
		MustNot: concatStrings(missingNotProofShortMarks, missingNotProofClaims),
	}
}

// DescMissingNotProofShort is SR-18.2's short form (decision-0930e) for the
// verb Descriptions that reach help and MCP but do not produce missing (kill,
// resume, pause, expire): "`missing` is not proof of exit (see sweep).",
// verbatim. Such a text must not carry the full statement
// (DescMissingNotProof) instead or as well, the old "(see find-missing)"
// pointer, nor the claims that present ended or missing as dead or safe to
// delete. Check it with AssertAgentTextCase.
func DescMissingNotProofShort() DescCase {
	return DescCase{
		Name:    "SR-18.2 short form, missing is not proof the agent exited",
		Require: []string{missingNotProofShort},
		MustNot: concatStrings(missingNotProofFull, missingNotProofClaims, []string{"(see find-missing)"}),
	}
}
