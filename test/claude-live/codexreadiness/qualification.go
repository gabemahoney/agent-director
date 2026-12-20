package codexreadiness

import (
	"bufio"
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"

	"github.com/gabemahoney/agent-director/test/claude-live/qualification"
	"github.com/gabemahoney/agent-director/test/claude-live/runner"
)

// QualificationReport extends, rather than replaces, the items-1-5 Report.
// Its per-run reports retain their own profiles, provenance and full history.
// Future whole-readiness exports must reuse Qualify and WriteQualification.
type QualificationReport struct {
	Schema           int                     `json:"schema"`
	Scope            string                  `json:"scope"`
	Verdict          runner.Verdict          `json:"verdict"`
	MatrixCampaign   string                  `json:"matrix_campaign"`
	OtherCampaign    string                  `json:"other_campaign"`
	Runs             map[string]Report       `json:"runs"`
	Profiles         map[string]Profile      `json:"recorded_profiles"`
	Counts           map[string]Counts       `json:"persisted_run_root_counts"`
	CodexSends       int                     `json:"codex_prompt_capable_sends"`
	ClaudeSends      int                     `json:"claude_prompt_capable_sends"`
	TaskTwoShares    map[string]int          `json:"task_two_share_limits"`
	TaskTwoCodexCap  int                     `json:"task_two_codex_cap"`
	TaskTwoClaudeCap int                     `json:"task_two_claude_cap"`
	Contingency      int                     `json:"task_two_contingency"`
	Sources          []SourceProof           `json:"source_proofs"`
	Differences      []SourceDifference      `json:"source_differences"`
	ObservedItem4    map[string]bool         `json:"observed_item4"`
	ModeledControls  []ModeledControl        `json:"modeled_controls"`
	Delays           []Delay                 `json:"raw_delays"`
	DelaySummary     map[string]DelaySummary `json:"delay_summary"`
	Sizes            []QualifiedSize         `json:"measured_log_folders"`
	PollMilliseconds int                     `json:"poll_milliseconds"`
	TimeConvention   string                  `json:"time_convention"`
	Inputs           []string                `json:"capture_inputs"`
	sourceData       []sourceSnapshot
}

type ModeledControl struct {
	ID           string `json:"id"`
	Kind         string `json:"kind"`
	Reference    string `json:"reference"`
	LiveObserved bool   `json:"live_observed"`
}

type QualifiedSize struct {
	Campaign string     `json:"campaign"`
	Attempt  string     `json:"attempt"`
	Evidence string     `json:"evidence"`
	Folder   string     `json:"generated_log_folder"`
	Kit      runner.Kit `json:"kit"`
	Value    Inventory  `json:"inventory"`
}

type SourceProof struct {
	InputRoot    string                      `json:"input_root"`
	Kit          runner.Kit                  `json:"kit"`
	Product      qualification.ProductSource `json:"product"`
	InventoryRef string                      `json:"inventory_ref"`
	DiffRef      string                      `json:"diff_ref"`
	DiffPaths    []string                    `json:"diff_paths"`
	TreeRef      string                      `json:"tree_entries_ref,omitempty"`
	TreeFormat   string                      `json:"tree_entries_format,omitempty"`
}

type SourceDifference struct {
	From           string   `json:"from_snapshot"`
	To             string   `json:"to_snapshot"`
	Changed        []string `json:"changed_files"`
	ModeChanged    []string `json:"mode_changed,omitempty"`
	TypeChanged    []string `json:"type_changed,omitempty"`
	Classification string   `json:"classification"`
}

type sourceSnapshot struct {
	Proof     SourceProof
	Inventory []byte
	Diff      []byte
	Files     map[string]string
	Entries   map[string]SourceTreeEntry
	TreeData  []byte
}

// Qualify is file-only. Source roots are explicit immutable kit/source receipts,
// never a request to discover HOME, query git, inspect a VM or rerun a phase.
func Qualify(roots, sourceRoots []string, matrixCampaign, otherCampaign string) QualificationReport {
	return qualifyForHome(roots, sourceRoots, matrixCampaign, otherCampaign, runner.TestHome)
}

func qualifyForHome(roots, sourceRoots []string, matrixCampaign, otherCampaign, home string) QualificationReport {
	q := QualificationReport{
		Schema: Schema, Scope: "whole-SR-7.2", MatrixCampaign: matrixCampaign, OtherCampaign: otherCampaign,
		Verdict: runner.Verdict{Schema: runner.Schema, Phase: "codex-readiness-qualification", ProviderVersion: CodexVersion},
		Runs:    map[string]Report{}, Profiles: map[string]Profile{}, Counts: map[string]Counts{}, ObservedItem4: map[string]bool{},
		TaskTwoShares: map[string]int{"startup": 1, "paused-goal": 1, "completed-goal": 1, "startup-contingency": 1, "paused-goal-contingency": 1}, TaskTwoCodexCap: 5, Contingency: 2,
		ModeledControls:  []ModeledControl{{ID: "SR-5.3", Kind: "modeled-only", Reference: "test/claude-live/codexreadiness/phase_test.go:TestCodexReadinessDriverHistories; temporary saved-empty mutation, no live coverage in cr-e37d"}},
		PollMilliseconds: 250, TimeConvention: "VM UTC; first waiting status return minus first marker timestamp; actual sampling gaps retained",
	}
	add := func(id string, expected, observed any, err error, refs ...string) {
		q.Verdict.Results = append(q.Verdict.Results, verdictResult(id, expected, observed, err, refs...))
	}
	roots = append([]string(nil), roots...)
	sort.Strings(roots)
	groups := map[string][]string{}
	loaded := map[string][]Loaded{}
	seen := map[string]bool{}
	var matrixCandidates, otherCandidates []string
	for _, root := range roots {
		clean := filepath.Clean(root)
		if seen[clean] {
			continue
		}
		seen[clean] = true
		q.Inputs = append(q.Inputs, clean)
		l, err := loadForHome(clean, home)
		if !l.Attributable {
			add("load/"+clean, "attributable immutable phase envelope", nil, err)
			continue
		}
		groups[l.Bundle.Campaign.ID] = append(groups[l.Bundle.Campaign.ID], clean)
		loaded[l.Bundle.Campaign.ID] = append(loaded[l.Bundle.Campaign.ID], l)
	}
	sort.Strings(q.Inputs)
	ids := make([]string, 0, len(groups))
	for id := range groups {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		hasMatrix, hasOther := false, false
		for _, l := range loaded[id] {
			phase := l.Bundle.Phase
			hasOther = hasOther || startupCase(phase) || goalPhase(phase)
			hasMatrix = hasMatrix || strings.HasPrefix(phase, "lifecycle-") || phase == "waiting-path" || phase == "concurrent"
			for _, c := range l.Bundle.Cases {
				hasMatrix = hasMatrix || c.Role == "matrix"
			}
		}
		if hasMatrix {
			matrixCandidates = append(matrixCandidates, id)
		}
		if hasOther {
			otherCandidates = append(otherCandidates, id)
		}
	}
	if q.MatrixCampaign == "" && len(matrixCandidates) == 1 {
		q.MatrixCampaign = matrixCandidates[0]
	}
	if q.OtherCampaign == "" && len(otherCandidates) == 1 {
		q.OtherCampaign = otherCandidates[0]
	}
	issued := map[string]bool{}
	for _, id := range ids {
		report := analyzeForHome(groups[id], id == q.MatrixCampaign, home)
		q.Runs[id], q.Profiles[id], q.Counts[id] = report, report.Campaign.Contract, report.Counts
		// Every imported contradiction remains visible, even in an explicitly
		// unselected historical campaign. Missing replacement coverage stays
		// in that report; it cannot silently select another paid exercise.
		for _, result := range report.Verdict.Results {
			if result.Status == "not_completed" && strings.HasPrefix(result.SignalID, "cleanup/") {
				add("run/"+id+"/"+result.SignalID, result.Expected, result.Observed, ErrMissing, result.Evidence...)
			}
			if result.Status == "fail" {
				add("run/"+id+"/"+result.SignalID, result.Expected, result.Observed, errors.New(result.Reason), result.Evidence...)
			}
		}
		if report.Counts.Validate() != nil {
			add("budget/"+id, "one valid persisted cumulative history", report.Counts, ErrMissing)
		} else {
			q.CodexSends += report.Counts.Codex
			q.ClaudeSends += report.Counts.Claude
			for _, charge := range report.Counts.Charges {
				if issued[charge.ID] {
					add("budget/duplicate/"+charge.ID, "issued prompt counted in one run-root history", id, errors.New("same issued-send identity imported under different campaigns"))
				}
				issued[charge.ID] = true
			}
		}
	}
	matrix, matrixOK := q.Runs[q.MatrixCampaign]
	other, otherOK := q.Runs[q.OtherCampaign]
	if !matrixOK || !otherOK {
		add("selection", "explicit/unambiguous matrix and other-case campaign selections", []string{q.MatrixCampaign, q.OtherCampaign}, ErrMissing)
		q.Verdict.Aggregate()
		return q
	}
	q.Verdict.RunID = q.OtherCampaign
	q.Verdict.Candidate = other.Verdict.Candidate
	q.Verdict.ProviderVersion = other.Campaign.CodexVersion
	add("items-1-5", "shared complete matrix analyzer passes, including its four-kind immediate adjacency/path map and item-3 obligations", matrix.Coverage, reportFailure(matrix), matrixCampaignRefs(matrix)...)
	add("other-cases", "selected other-case analyzer passes with original attempt history and cleanup", other.Verdict.Status, reportFailure(other), matrixCampaignRefs(other)...)
	signals := []string{"pre-trust-off/startup", "not-signed-in/startup", "startup-prompt/startup", "paused-goal/fixture", "paused-goal/resume", "completed-goal/fixture", "completed-goal/item4"}
	// b.xdb: only profiles before v41 require the retired version-exclusion phase.
	if other.Campaign.Contract.ID != currentProfileID && other.Campaign.Contract.ID != retainedV41ProfileID {
		signals = append(signals, "version-unqualified/startup")
	}
	for _, id := range signals {
		result, found := reportSignal(other, id)
		var err error
		if !found || result.Status == "not_completed" {
			err = ErrMissing
		} else if result.Status != "pass" {
			err = errors.New(result.Reason)
		}
		add("SR-7.2/"+id, "required named case independently passes", result, err, result.Evidence...)
	}
	q.Delays, q.DelaySummary = matrix.Delays, matrix.DelaySummary
	// The shared matrix analyzer is the only immediate/map validator. No
	// second tally or local replacement can fill an absent immediate slot.
	for _, kind := range startKinds {
		var err error
		if q.DelaySummary[kind].Count == 0 {
			err = ErrMissing
		}
		add("release/delay/"+kind, "validated upstream count/minimum/median/maximum with raw VM samples", q.DelaySummary[kind], err)
	}
	for _, l := range loaded[q.MatrixCampaign] {
		for _, c := range l.Bundle.Cases {
			if c.Size != nil {
				sizeErr := validateSizeExport(l, c)
				add("release/size/"+l.Bundle.Attempt+"/"+c.ID, "upstream inventory, owned worked session and generated database/log files", c.Size, sizeErr, l.Root+"/"+c.Size.Ref)
				if sizeErr != nil {
					continue
				}
				key := c.After.Identity.Store + "/" + c.After.Identity.Launch
				duplicate := false
				for _, size := range q.Sizes {
					duplicate = duplicate || size.Value.Identity.Store+"/"+size.Value.Identity.Launch == key
				}
				if !duplicate {
					folder := filepath.Join(l.Bundle.Campaign.Home, ".config/agent-director/launch", c.After.Identity.Store, c.After.Identity.Launch, "codex-log")
					q.Sizes = append(q.Sizes, QualifiedSize{Campaign: l.Bundle.Campaign.ID, Attempt: l.Bundle.Attempt, Evidence: l.Root, Folder: folder, Kit: l.Bundle.Kit, Value: *c.Size})
				}
			}
		}
	}
	var sizeErr error
	if len(q.Sizes) == 0 {
		sizeErr = ErrMissing
	}
	add("release/log-folder-size", "complete validated inventory after an already-counted Watched turn and before reclaim", q.Sizes, sizeErr)
	q.observeItem4(loaded[q.MatrixCampaign], other, add)
	var budgetErr error
	if other.Counts.Startup != 1 || other.Counts.Paused != 1 || other.Counts.Complete != 1 {
		budgetErr = ErrMissing
	}
	add("budget/task2", "persisted original Startup Prompt / paused goal / completed goal; one verdict-gated startup and paused-goal contingency each; campaign cap 18 Codex, 0 Claude; no refunds", other.Counts, budgetErr)
	var paused, complete *GoalEvidence
	for _, l := range loaded[q.OtherCampaign] {
		if l.Bundle.Phase == "paused-goal" && l.Bundle.Goal != nil && goalResultsPass(l) {
			paused = l.Bundle.Goal
		}
		if l.Bundle.Phase == "completed-goal" && l.Bundle.Goal != nil && goalResultsPass(l) {
			complete = l.Bundle.Goal
		}
	}
	var independentErr error
	if paused == nil || complete == nil {
		independentErr = ErrMissing
	} else if paused.Thread == complete.Thread || !canonicalThread(paused.Thread) || !canonicalThread(complete.Thread) {
		independentErr = errors.New("goal cases reused the same conversation instead of independent counted fixtures")
	}
	add("goals/independent", "two distinct owned canonical conversations", nil, independentErr)
	q.compareSources(loaded, sourceRoots, add)
	q.Verdict.NamedPremises = []runner.NamedPremise{
		{ID: "SR-5.3-modeled", Reference: "Task 1 saved-empty temporary harness mutation", Reason: "modeled control only; no live saved-empty coverage claimed"},
		{ID: "authorization", Reference: "t2.hm7.k7.2q", Reason: "any further Task 2 turn needs the Managing Intelligence; Task 1 reruns need fresh authorization"},
	}
	q.Verdict.Aggregate()
	return q
}

func goalResultsPass(l Loaded) bool {
	for _, result := range checkGoals(l) {
		if result.Status != "pass" {
			return false
		}
	}
	return true
}

func matrixCampaignRefs(r Report) []string {
	var refs []string
	for _, p := range r.Sources {
		refs = append(refs, p.Evidence)
	}
	return refs
}

func reportFailure(r Report) error {
	if r.Verdict.Status == "pass" {
		return nil
	}
	if r.Verdict.Status == "fail" {
		return errors.New("shared analyzer contains observed failures; stop for the Managing Intelligence")
	}
	return ErrMissing
}

func reportSignal(r Report, id string) (runner.Result, bool) {
	for _, result := range r.Verdict.Results {
		if result.SignalID == id {
			return result, true
		}
	}
	return runner.Result{}, false
}

type qualificationAdder func(string, any, any, error, ...string)

func (q *QualificationReport) observeItem4(matrix []Loaded, other Report, add qualificationAdder) {
	for _, l := range matrix {
		for _, life := range l.Bundle.Lifecycles {
			if life.Kind == "resume" {
				continue
			}
			var first *Case
			for i := range l.Bundle.Cases {
				if l.Bundle.Cases[i].ID == life.Start {
					first = &l.Bundle.Cases[i]
				}
			}
			if first == nil {
				continue // Missing history stays in the shared analyzer.
			}
			id := "lifecycle-" + life.Kind + "/" + first.ID + "/item4-observed"
			if first.Ended.Identity.Session != "" || first.Ended.Identity.Transcript != "" {
				add(id, "fresh/reuse observed item 4 takes the no-session branch", first.Ended.Identity, errors.New("SR-5.1 finding for the Managing Intelligence: fresh/reuse captured a saved-session branch; it cannot count as observed"))
				continue
			}
			if life.NoSession != nil && checkLifecycle(l, life) == nil && checkNoSessionEvidence(l, *first) == nil {
				q.ObservedItem4[life.Kind] = true
			}
		}
	}
	result, ok := reportSignal(other, "completed-goal/item4")
	q.ObservedItem4["resume"] = ok && result.Status == "pass"
	for _, kind := range startKinds {
		var err error
		if !q.ObservedItem4[kind] {
			err = ErrMissing
		}
		add("SR-7.2/item4/"+kind, "observed no-session fresh/reuse or complete-goal retained-session after-resume chain", q.ObservedItem4[kind], err)
	}
}

func sourceKey(k runner.Kit) string { return k.SnapshotTree + "-" + k.DiffSHA256 }

func validSourceHash(hash string) bool {
	raw, err := hex.DecodeString(hash)
	return err == nil && len(raw) == 32 && hash == strings.ToLower(hash)
}

// loadSourceSnapshot reads supplemental immutable source receipts, which can
// be copied from a retained kit without changing any historical capture.
// Missing historical diff/inventory is incomplete, never an equal-source guess.
func loadSourceSnapshot(root string, k runner.Kit, product qualification.ProductSource) (sourceSnapshot, error) {
	s := sourceSnapshot{Proof: SourceProof{InputRoot: root, Kit: k, Product: product}}
	for _, hash := range []string{k.BaseCommit, k.SnapshotTree} {
		raw, err := hex.DecodeString(hash)
		if err != nil || len(raw) != 20 || hash != strings.ToLower(hash) {
			return s, errors.New("invalid source commit/tree identity")
		}
	}
	if !validSourceHash(k.SourceSHA256) || !validSourceHash(k.DiffSHA256) || !validSourceHash(product.Product) || !validSourceHash(product.InventorySHA256) {
		return s, errors.New("incomplete source/archive/diff identity")
	}
	var actual runner.Kit
	if err := readJSON(root, "kit.json", &actual); err != nil {
		return s, err
	}
	if !reflect.DeepEqual(actual, k) {
		return s, errors.New("supplemental source receipt names another kit")
	}
	raw, err := runner.Read(root, "qualification/source-inventory.json")
	if err != nil {
		return s, err
	}
	asset, ok := k.Files["qualification/source-inventory.json"]
	if !ok || asset.SHA256 != runner.Digest(raw) || asset.Bytes != int64(len(raw)) || product.InventorySHA256 != asset.SHA256 {
		return s, errors.New("source inventory does not match recorded kit/product binding")
	}
	var inventory struct {
		Revision string            `json:"revision"`
		Tree     string            `json:"tree"`
		Files    map[string]string `json:"files"`
	}
	if json.Unmarshal(raw, &inventory) != nil || inventory.Revision != k.BaseCommit || inventory.Tree != k.SnapshotTree || len(inventory.Files) == 0 {
		return s, errors.New("source base/snapshot identity differs from inventory")
	}
	for name, hash := range inventory.Files {
		if name == "." || name == ".." || filepath.IsAbs(name) || filepath.ToSlash(filepath.Clean(name)) != name || strings.HasPrefix(name, "../") || strings.ContainsAny(name, "\\\r\n\t") || !validSourceHash(hash) {
			return s, errors.New("invalid source inventory path/hash")
		}
	}
	for name, hash := range product.Files {
		if inventory.Files[name] != hash {
			return s, errors.New("full inventory disagrees with product build inputs")
		}
	}
	diff, err := runner.Read(root, "qualification/source.diff")
	if err != nil {
		return s, err
	}
	if runner.Digest(diff) != k.DiffSHA256 {
		return s, errors.New("source diff does not match recorded snapshot/base receipt")
	}
	paths := map[string]bool{}
	scan := bufio.NewScanner(bytes.NewReader(diff))
	scan.Buffer(make([]byte, 4096), 4<<20)
	for scan.Scan() {
		line := scan.Text()
		if !strings.HasPrefix(line, "diff --git ") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 4 || !strings.HasPrefix(fields[2], "a/") || !strings.HasPrefix(fields[3], "b/") || strings.ContainsAny(fields[2]+fields[3], "\"\\") {
			return s, fmt.Errorf("%w: ambiguous source-diff filename; retain evidence for intelligence", ErrMissing)
		}
		paths[strings.TrimPrefix(fields[2], "a/")] = true
		paths[strings.TrimPrefix(fields[3], "b/")] = true
	}
	if err := scan.Err(); err != nil {
		return s, err
	}
	if len(diff) > 0 && len(paths) == 0 {
		return s, fmt.Errorf("%w: nonempty source diff has no unambiguous file records", ErrMissing)
	}
	for path := range paths {
		s.Proof.DiffPaths = append(s.Proof.DiffPaths, path)
	}
	sort.Strings(s.Proof.DiffPaths)
	base := "sources/" + sourceKey(k)
	s.Proof.InventoryRef, s.Proof.DiffRef = base+"/source-inventory.json", base+"/source.diff"
	s.Inventory, s.Diff, s.Files = raw, diff, inventory.Files
	tree, treeErr := runner.Read(root, "qualification/source-tree.records")
	asset, treeIndexed := k.Files["qualification/source-tree.records"]
	if treeErr != nil {
		if !os.IsNotExist(treeErr) || treeIndexed {
			return s, treeErr
		}
		// Earlier captures remain unchanged. Cross-tree comparison requires
		// a supplemental original tree receipt before it can qualify.
		return s, nil
	}
	if treeIndexed && (asset.SHA256 != runner.Digest(tree) || asset.Bytes != int64(len(tree))) {
		return s, errors.New("source entry receipt differs from the recorded kit asset")
	}
	entries, err := readSourceTree(tree, k.SnapshotTree)
	if err != nil {
		return s, err
	}
	// prepare.sh omits these ancillary trees from its build inventory and
	// archive. Verify the complete Git root first, then use that same scope.
	for name := range entries {
		if excludedSourceEntry(name) {
			delete(entries, name)
		}
	}
	if len(entries) != len(inventory.Files) {
		return s, errors.New("source tree and full content inventory cover different build entries")
	}
	for name := range inventory.Files {
		if _, ok := entries[name]; !ok {
			return s, errors.New("source tree omits a content-inventory entry")
		}
	}
	s.Entries, s.TreeData = entries, tree
	s.Proof.TreeRef, s.Proof.TreeFormat = base+"/source-tree.records", "git-ls-tree-rz-v1"
	return s, nil
}

func excludedSourceEntry(name string) bool {
	for _, directory := range []string{".scratch", "tickets", ".ad-test-ssh", ".release-work"} {
		if name == directory || strings.HasPrefix(name, directory+"/") {
			return true
		}
	}
	return false
}

func testOrDocSource(name string) bool {
	return name == "README.md" || strings.HasSuffix(name, "_test.go") || strings.HasPrefix(name, "docs/") || strings.HasPrefix(name, "test/claude-live/")
}

func compareSourceSnapshots(a, b sourceSnapshot) (SourceDifference, error) {
	d := SourceDifference{From: a.Proof.Kit.SnapshotTree, To: b.Proof.Kit.SnapshotTree, Classification: "test-material-and-docs-only"}
	pa, pb := a.Proof.Product, b.Proof.Product
	if pa.Product != pb.Product || pa.Toolchain != pb.Toolchain || pa.Platform != pb.Platform || !reflect.DeepEqual(pa.Files, pb.Files) {
		d.Classification = "product-changed"
		return d, errors.New("product source changed; the Managing Intelligence must authorize a new items-1-5 run on the final build")
	}
	sameTree := d.From != "" && d.From == d.To
	if sameTree {
		if !reflect.DeepEqual(a.Files, b.Files) || a.Entries != nil && b.Entries != nil && !reflect.DeepEqual(a.Entries, b.Entries) {
			return d, errors.New("one snapshot tree has contradictory source inventories")
		}
		d.Classification = "identical-source-tree"
		return d, nil
	}
	modesKnown := len(a.Entries) > 0 && len(b.Entries) > 0 && len(a.Entries) == len(a.Files) && len(b.Entries) == len(b.Files)
	names := map[string]bool{}
	for name := range a.Files {
		names[name] = true
		if _, ok := a.Entries[name]; !ok {
			modesKnown = false
		}
	}
	for name := range b.Files {
		names[name] = true
		if _, ok := b.Entries[name]; !ok {
			modesKnown = false
		}
	}
	var problems []error
	if !modesKnown {
		d.Classification = "unproven-entry-modes-or-types"
		problems = append(problems, fmt.Errorf("%w: different snapshot trees require original mode/type entry receipts", ErrMissing))
	}
	ordered := make([]string, 0, len(names))
	for name := range names {
		ordered = append(ordered, name)
	}
	sort.Strings(ordered)
	for _, name := range ordered {
		changed := a.Files[name] != b.Files[name]
		ea, haveA := a.Entries[name]
		eb, haveB := b.Entries[name]
		if haveA && haveB {
			changed = changed || ea != eb
			if ea.Mode != eb.Mode {
				d.ModeChanged = append(d.ModeChanged, name)
			}
			if ea.Type != eb.Type || sourceEntryKind(ea) != sourceEntryKind(eb) {
				d.TypeChanged = append(d.TypeChanged, name)
			}
		} else if modesKnown && haveA != haveB {
			changed = true
		}
		if !changed {
			continue
		}
		d.Changed = append(d.Changed, name)
		if !testOrDocSource(name) {
			d.Classification = "product-or-build-asset-changed"
			problems = append(problems, fmt.Errorf("non-test/doc content/mode/type difference %s; stop for the Managing Intelligence before reauthorizing items 1-5", name))
		}
	}
	if len(d.Changed) == 0 && modesKnown {
		// Both complete tree receipts were verified before excluding the
		// ancillary paths prepare.sh never supplies to the build.
		d.Classification = "identical-build-source-entries"
	}
	return d, errors.Join(problems...)
}

func (q *QualificationReport) compareSources(groups map[string][]Loaded, sourceRoots []string, add qualificationAdder) {
	roots := append([]string(nil), sourceRoots...)
	sort.Strings(roots)
	selected := map[string]bool{q.MatrixCampaign: true, q.OtherCampaign: true}
	snapshots := map[string]sourceSnapshot{}
	campaigns := make([]string, 0, len(groups))
	for id := range groups {
		campaigns = append(campaigns, id)
	}
	sort.Strings(campaigns)
	for _, campaign := range campaigns {
		captures := groups[campaign]
		if !selected[campaign] {
			continue
		}
		for _, l := range captures {
			k, p := l.Bundle.Kit, l.Bundle.Product
			key := sourceKey(k)
			if old, exists := snapshots[key]; exists {
				if !reflect.DeepEqual(old.Proof.Kit, k) || !reflect.DeepEqual(old.Proof.Product, p) {
					add("source/"+key, "one immutable source receipt per snapshot", nil, errors.New("source identity collides across recorded kits"))
				}
				continue
			}
			var found *sourceSnapshot
			var lastErr error = ErrMissing
			for _, root := range roots {
				var candidate runner.Kit
				if err := readJSON(root, "kit.json", &candidate); err != nil {
					add("source/input/"+root, "readable immutable source receipt", nil, err)
					continue
				}
				if !reflect.DeepEqual(candidate, k) {
					continue
				}
				s, err := loadSourceSnapshot(root, k, p)
				if err != nil {
					lastErr = errors.Join(lastErr, err)
					add("source/invalid/"+key+"/"+root, "valid immutable inventory/diff receipt", nil, err)
				} else if found == nil || found.Entries == nil && s.Entries != nil {
					found = &s
				}
			}
			if found == nil {
				add("source/"+key, "hash-bound base/snapshot/full inventory and exact source diff", nil, lastErr)
				continue
			}
			snapshots[key] = *found
		}
	}
	keys := make([]string, 0, len(snapshots))
	for key := range snapshots {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		s := snapshots[key]
		q.Sources, q.sourceData = append(q.Sources, s.Proof), append(q.sourceData, s)
	}
	if len(q.sourceData) == 0 {
		add("source/comparison", "retained source comparisons, never an asserted same-source boolean", nil, ErrMissing)
		return
	}
	reference := q.sourceData[0]
	for _, next := range q.sourceData {
		difference, err := compareSourceSnapshots(reference, next)
		q.Differences = append(q.Differences, difference)
		refs := []string{reference.Proof.InventoryRef, next.Proof.InventoryRef, reference.Proof.DiffRef, next.Proof.DiffRef}
		for _, proof := range []SourceProof{reference.Proof, next.Proof} {
			if proof.TreeRef != "" {
				refs = append(refs, proof.TreeRef)
			}
		}
		add("source/compare/"+sourceKey(next.Proof.Kit), "equal product inputs; every content/mode/type difference limited to test material/docs", difference, err, refs...)
	}
}

// WriteQualification publishes an unpublished handoff. Packaging success is
// independent of Verdict.Status. CLI returns nonzero for fail/not_completed.
func WriteQualification(destination string, q QualificationReport) error {
	if len(q.Sources) != len(q.sourceData) {
		return errors.New("source receipt bytes unavailable; export the direct Qualify result")
	}
	e, err := runner.NewEvidence(destination)
	if err != nil {
		return err
	}
	if err = e.JSON("qualification.json", q); err != nil {
		return err
	}
	if err = e.JSON("verdict.json", q.Verdict); err != nil {
		return err
	}
	for _, s := range q.sourceData {
		if err = e.Put(s.Proof.InventoryRef, s.Inventory); err != nil {
			return err
		}
		if err = e.Put(s.Proof.DiffRef, s.Diff); err != nil {
			return err
		}
		if s.TreeData != nil {
			if err = e.Put(s.Proof.TreeRef, s.TreeData); err != nil {
				return err
			}
		}
		if err = e.JSON(filepath.Dir(s.Proof.InventoryRef)+"/kit.json", s.Proof.Kit); err != nil {
			return err
		}
	}
	ids := make([]string, 0, len(q.Runs))
	for id := range q.Runs {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	if err = os.Mkdir(filepath.Join(destination, "runs"), 0700); err != nil {
		return err
	}
	for _, id := range ids {
		if filepath.Base(id) != id || id == "." || id == ".." || strings.ContainsAny(id, "\\\r\n\t") {
			return errors.New("unsafe output campaign identity")
		}
		if err = WriteReport(filepath.Join(destination, "runs", id), q.Runs[id]); err != nil {
			return err
		}
	}
	if err = e.Put("release-content.txt", []byte(releaseContent(q))); err != nil {
		return err
	}
	index, err := e.Index()
	if err != nil {
		return err
	}
	return e.JSON("derived-index.json", index)
}

func releaseContent(q QualificationReport) string {
	var text strings.Builder
	fmt.Fprintf(&text, "Unpublished readiness qualification handoff\nStatus: %s; scope: %s\nCodex: %s; polling: %d ms\nConvention: %s\n", q.Verdict.Status, q.Scope, q.Verdict.ProviderVersion, q.PollMilliseconds, q.TimeConvention)
	text.WriteString("Figures below retain their source-run/build identities; inventories are bounded metadata observations, not atomic snapshots or growth bounds.\n")
	matrix := q.Runs[q.MatrixCampaign]
	other := q.Runs[q.OtherCampaign]
	fmt.Fprintf(&text, "Items 1-5 run %s; agent-director %s (%s); recorded profile %s\n", q.MatrixCampaign, matrix.Campaign.Kit.Version, matrix.Campaign.Kit.CommitStamp, matrix.Campaign.Contract.ID)
	fmt.Fprintf(&text, "Other-cases run %s; agent-director %s (%s); recorded profile %s\n", q.OtherCampaign, other.Campaign.Kit.Version, other.Campaign.Kit.CommitStamp, other.Campaign.Contract.ID)
	for _, kind := range startKinds {
		s, ok := q.DelaySummary[kind]
		if !ok {
			fmt.Fprintf(&text, "%s delay: not_completed\n", kind)
			continue
		}
		fmt.Fprintf(&text, "%s delay: n=%d min=%.3f median=%.3f max=%.3f ms\n", kind, s.Count, s.Minimum, s.Median, s.Maximum)
	}
	for _, sample := range q.Delays {
		fmt.Fprintf(&text, "  sample %s/%s (%s): marker=%s status=%s gaps_ms=%v role=%s\n", sample.Attempt, sample.Case, sample.Identity.Launch, sample.Log, sample.Status, sample.GapsMS, sample.Role)
	}
	for _, size := range q.Sizes {
		v := size.Value
		if v.Total == nil {
			continue
		}
		fmt.Fprintf(&text, "Log folder %s: %d bytes; run=%s attempt=%s case=%s launch=%s; agent-director=%s; capture=%s to %s; evidence=%s/%s\n", size.Folder, *v.Total, size.Campaign, size.Attempt, v.Case, v.Identity.Launch, size.Kit.Version, v.Started, v.Ended, size.Evidence, v.Ref)
		for _, file := range v.Files {
			fmt.Fprintf(&text, "  %s: %d bytes\n", file.Name, file.Bytes)
		}
		fmt.Fprintf(&text, "  sidecars present: %v; complete inventory includes all entries present in its capture window.\n", v.Sidecars)
	}
	fmt.Fprintf(&text, "Task 2 shares: Startup Prompt=%d paused-goal=%d completed-goal=%d; startup-contingency=%d paused-goal-contingency=%d; campaign cap 18 Codex/0 Claude. Further turns require the Managing Intelligence.\n", other.Counts.Startup, other.Counts.Paused, other.Counts.Complete, other.Counts.StartupContingency, other.Counts.PausedContingency)
	text.WriteString("SR-5.3 saved-empty branch: modeled-only Task 1 harness control; no live coverage claimed.\n")
	for _, result := range q.Verdict.Results {
		fmt.Fprintf(&text, "%s %s: %s\n", result.Status, result.SignalID, result.Reason)
	}
	text.WriteString("Source comparisons, every case/item verdict, immediate-send map, planned waiting-path/E3-1 observations, raw delay references, per-run persisted counts, cleanup and complete attempt histories: qualification.json and runs/*/report.json.\n")
	return text.String()
}

func validateSizeExport(l Loaded, c Case) error {
	if err := ValidateInventory(l, c); err != nil {
		return err
	}
	if c.Size == nil {
		return ErrMissing
	}
	i := c.Size.Identity
	if !canonicalThread(i.Session) || i.Session != c.After.Identity.Session || i.Transcript == "" || i.Transcript != c.After.Identity.Transcript {
		return errors.New("exported size inventory lost its worked session/transcript binding")
	}
	files := map[string]bool{}
	for _, file := range c.Size.Files {
		files[file.Name] = true
	}
	if !files["codex-tui.log"] || !files["logs_2.sqlite"] {
		return errors.New("exported provider inventory omits its generated log or logs database")
	}
	return nil
}

// SourceTreeEntry is a Git leaf entry, including its mode/type and object ID.
// Content inventories alone cannot establish executable bits or symlink types.
// New receipts and supplemental original receipts must reuse readSourceTree.
type SourceTreeEntry struct {
	Mode   string `json:"mode"`
	Type   string `json:"type"`
	Object string `json:"object"`
}

type sourceTreeNode struct {
	Entry    SourceTreeEntry
	Children map[string]*sourceTreeNode
}

// readSourceTree consumes the exact NUL-delimited output of git ls-tree -rz.
// Rebuilding Git tree objects binds the complete entry list to the immutable
// snapshot ID, even when an old kit did not index this supplemental receipt.
// SHA-1 here is Git's existing object identity format, not a new hash policy.
func readSourceTree(data []byte, expected string) (map[string]SourceTreeEntry, error) {
	if len(data) == 0 || data[len(data)-1] != 0 {
		return nil, fmt.Errorf("%w: complete source tree entry receipt unavailable", ErrMissing)
	}
	entries := map[string]SourceTreeEntry{}
	for _, record := range bytes.Split(data[:len(data)-1], []byte{0}) {
		head, name, ok := strings.Cut(string(record), "\t")
		fields := strings.Fields(head)
		if !ok || len(fields) != 3 || name == "" || name == "." || name == ".." || filepath.IsAbs(name) || filepath.ToSlash(filepath.Clean(name)) != name || strings.HasPrefix(name, "../") || strings.ContainsAny(name, "\\\r\n\t") {
			return nil, errors.New("invalid source tree entry path/record")
		}
		wantType := map[string]string{"100644": "blob", "100755": "blob", "120000": "blob", "160000": "commit"}[fields[0]]
		object, err := hex.DecodeString(fields[2])
		if wantType == "" || fields[1] != wantType || err != nil || len(object) != sha1.Size || fields[2] != strings.ToLower(fields[2]) {
			return nil, errors.New("invalid source tree entry mode/type/object")
		}
		if _, duplicate := entries[name]; duplicate {
			return nil, errors.New("duplicate source tree entry")
		}
		entries[name] = SourceTreeEntry{Mode: fields[0], Type: fields[1], Object: fields[2]}
	}
	tree, err := hashSourceTree(entries)
	if err != nil {
		return nil, err
	}
	if tree != expected {
		return nil, errors.New("source entry modes/types do not reproduce the recorded snapshot tree")
	}
	return entries, nil
}

// hashSourceTree is the shared pure Git-tree reconstruction for source receipts.
func hashSourceTree(entries map[string]SourceTreeEntry) (string, error) {
	root := &sourceTreeNode{Children: map[string]*sourceTreeNode{}}
	for path, entry := range entries {
		node := root
		parts := strings.Split(path, "/")
		for i, name := range parts {
			child := node.Children[name]
			if i == len(parts)-1 {
				if child != nil {
					return "", errors.New("source tree file/directory entry conflict")
				}
				node.Children[name] = &sourceTreeNode{Entry: entry}
				continue
			}
			if child == nil {
				child = &sourceTreeNode{Children: map[string]*sourceTreeNode{}}
				node.Children[name] = child
			}
			if child.Entry.Mode != "" {
				return "", errors.New("source tree leaf used as a directory")
			}
			node = child
		}
	}
	var digest func(*sourceTreeNode) (string, error)
	digest = func(node *sourceTreeNode) (string, error) {
		names := make([]string, 0, len(node.Children))
		for name := range node.Children {
			names = append(names, name)
		}
		sort.Slice(names, func(i, j int) bool {
			a, b := names[i], names[j]
			if node.Children[a].Entry.Mode == "" {
				a += "/"
			}
			if node.Children[b].Entry.Mode == "" {
				b += "/"
			}
			return a < b
		})
		var body bytes.Buffer
		for _, name := range names {
			child := node.Children[name]
			mode, object := child.Entry.Mode, child.Entry.Object
			if mode == "" {
				var err error
				mode = "40000"
				object, err = digest(child)
				if err != nil {
					return "", err
				}
			}
			raw, err := hex.DecodeString(object)
			if err != nil || len(raw) != sha1.Size {
				return "", errors.New("invalid source tree child object")
			}
			body.WriteString(mode + " " + name)
			body.WriteByte(0)
			body.Write(raw)
		}
		object := append([]byte(fmt.Sprintf("tree %d\x00", body.Len())), body.Bytes()...)
		sum := sha1.Sum(object)
		return hex.EncodeToString(sum[:]), nil
	}
	return digest(root)
}

func sourceEntryKind(entry SourceTreeEntry) string {
	switch entry.Mode {
	case "100644", "100755":
		return "regular"
	case "120000":
		return "symlink"
	case "160000":
		return "gitlink"
	}
	return ""
}
