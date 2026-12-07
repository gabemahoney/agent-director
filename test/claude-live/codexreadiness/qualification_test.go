package codexreadiness

import (
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/test/claude-live/internal/readinessfix"
	"github.com/gabemahoney/agent-director/test/claude-live/qualification"
	"github.com/gabemahoney/agent-director/test/claude-live/runner"
)

func TestCodexReadinessWholeQualification(t *testing.T) {
	for _, mode := range []string{"matrix-only", "missing-kind", "missing-adjacency", "marker-gate", "other-kind", "planned-substitute", "zero-substitute", "all-waiting", "missing-planned", "wrong-planned", "cleanup", "observed-failure"} {
		t.Run(mode, func(t *testing.T) {
			var roots []string
			var campaign string
			for _, capture := range readinessfix.Campaign(t) {
				f := &specimen{capture, readinessfix.Decode[Bundle](capture, "raw/readiness.json"), readinessfix.Decode[runner.Manifest](capture, "manifest.json")}
				campaign = f.b.Campaign.ID
				if mode == "missing-kind" && f.b.Phase == "reuse-claude-immediate" || mode == "missing-planned" && f.b.Phase == "waiting-path" {
					continue
				}
				for n := range f.b.Cases {
					c := &f.b.Cases[n]
					if c.Role == "matrix" && c.Form == "immediate" {
						if mode == "all-waiting" {
							f.trail(c, func(events []TrailEvent) []TrailEvent {
								for n := range events {
									if events[n].Event == "ad.send_keys.called" {
										events[n].RowState = "waiting"
									}
								}
								return events
							})
						}
						if c.Kind == "fresh" {
							switch mode {
							case "missing-adjacency":
								c.Operations = nil
							case "marker-gate":
								c.Operations = append(c.Operations[:1], append([]Operation{{Kind: "marker-wait"}}, c.Operations[1:]...)...)
							case "other-kind":
								c.Kind = "reuse-codex"
							case "planned-substitute":
								c.Role = "planned-waiting"
							case "zero-substitute":
								c.Role = "zero-turn"
							}
						}
					}
					if mode == "wrong-planned" && c.Role == "planned-waiting" {
						f.trail(c, func(events []TrailEvent) []TrailEvent {
							for n := range events {
								if events[n].Event == "ad.send_keys.called" {
									events[n].RowState = "pending"
								}
							}
							return events
						})
					}
					if mode == "observed-failure" && f.b.Phase == "fresh-ordinary" && c.Kind == "fresh" {
						duplicateInput(f, c)
					}
				}
				if mode == "cleanup" && f.b.Attempt == "cleanup-2" {
					f.b.Cleanup = false
				}
				f.save()
				if _, err := Load(f.Root); err != nil && !isMissing(err) {
					t.Fatalf("qualification control broke capture integrity: %v", err)
				}
				roots = append(roots, f.Root)
			}
			// Explicitly select the retained run for both slots: it may supply
			// matrix measurements, but cannot invent any missing Task 2 case.
			q := Qualify(roots, nil, campaign, campaign)
			want := "not_completed"
			if mode == "marker-gate" || mode == "other-kind" || mode == "planned-substitute" || mode == "zero-substitute" || mode == "observed-failure" {
				want = "fail"
			}
			if q.Verdict.Status != want {
				t.Fatalf("whole qualification = %s, want %s: %+v", q.Verdict.Status, want, q.Verdict.Results)
			}
			r := Report{Verdict: q.Verdict}
			matrixStatus := want
			result(t, r, "items-1-5", matrixStatus)
			result(t, r, "SR-7.2/completed-goal/item4", "not_completed")
			result(t, r, "source/comparison", "not_completed")
			if q.ObservedItem4["resume"] || len(q.ModeledControls) != 1 || q.ModeledControls[0].ID != "SR-5.3" || q.ModeledControls[0].Kind != "modeled-only" || q.ModeledControls[0].LiveObserved {
				t.Fatalf("modeled or no-session seed counted as after-resume observation: %+v", q)
			}
			if mode != "matrix-only" {
				return
			}
			matrix := q.Runs[campaign]
			shares := map[string]int{"startup": 1, "paused-goal": 1, "completed-goal": 1, "startup-contingency": 1, "paused-goal-contingency": 1}
			counts := q.Counts[campaign]
			if q.CodexSends != 13 || q.ClaudeSends != 0 || counts.Planned != 12 || counts.Waiting != 1 || counts.Repair != 0 || counts.Startup != 0 || counts.Paused != 0 || counts.Complete != 0 || counts.StartupContingency != 0 || counts.PausedContingency != 0 || counts.Codex != 13 || counts.Claude != 0 || len(counts.Charges) != 13 || !reflect.DeepEqual(counts, matrix.Counts) || q.TaskTwoCodexCap != 5 || q.TaskTwoClaudeCap != 0 || q.Contingency != 2 || !reflect.DeepEqual(q.TaskTwoShares, shares) {
				t.Fatal("whole export lost persisted task allocations")
			}
			budget := result(t, r, "budget/task2", "not_completed")
			if budget.Expected != "persisted original Startup Prompt / paused goal / completed goal; one verdict-gated startup and paused-goal contingency each; campaign cap 18 Codex, 0 Claude; no refunds" {
				t.Fatalf("whole export lost the campaign total/contingency contract: %+v", budget)
			}
			for _, kind := range startKinds {
				if matrix.Coverage[kind].Path == "" || !matrix.Coverage[kind].Immediate || q.DelaySummary[kind].Count == 0 {
					// Field-level adjacency/path assertions already live upstream;
					// the whole report must retain that same populated map.
					t.Fatalf("whole export lost %s map/delay", kind)
				}
			}
			duplicate := Qualify(append(append([]string{}, roots...), roots...), nil, campaign, campaign)
			if len(duplicate.Inputs) != len(q.Inputs) || duplicate.CodexSends != 13 || !reflect.DeepEqual(duplicate.Delays, q.Delays) || !reflect.DeepEqual(duplicate.Sizes, q.Sizes) || !reflect.DeepEqual(duplicate.Runs[campaign].Attempts, matrix.Attempts) {
				t.Fatal("duplicate imports changed histories, samples, inventories or charges")
			}
			out := filepath.Join(t.TempDir(), "derived")
			if err := WriteQualification(out, q); err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(filepath.Join(out, "qualification.json"))
			if err != nil {
				t.Fatal(err)
			}
			var exported QualificationReport
			if err := json.Unmarshal(raw, &exported); err != nil {
				t.Fatal(err)
			}
			if exported.TaskTwoCodexCap != 5 || exported.TaskTwoClaudeCap != 0 || exported.Contingency != 2 || !reflect.DeepEqual(exported.TaskTwoShares, shares) || !reflect.DeepEqual(exported.Counts, q.Counts) {
				t.Fatal("whole serialization changed share limits or actual persisted counters")
			}
			if !reflect.DeepEqual(exported.DelaySummary, q.DelaySummary) || !reflect.DeepEqual(exported.Runs[campaign].Coverage, matrix.Coverage) || !reflect.DeepEqual(exported.Profiles[campaign], matrix.Campaign.Contract) || !reflect.DeepEqual(exported.Delays, q.Delays) || !reflect.DeepEqual(exported.Sizes, q.Sizes) || exported.PollMilliseconds != 250 || exported.TimeConvention != "VM UTC; first waiting status return minus first marker timestamp; actual sampling gaps retained" {
				t.Fatal("whole serialization lost map/profile/measurement provenance")
			}
			text, err := os.ReadFile(filepath.Join(out, "release-content.txt"))
			if err != nil || string(text) != releaseContent(q) || !bytes.Contains(text, []byte("Unpublished readiness qualification handoff\nStatus: not_completed")) || !bytes.Contains(text, []byte("283687 bytes")) || !bytes.Contains(text, []byte("modeled-only Task 1 harness control; no live coverage claimed")) || !bytes.Contains(text, []byte("Task 2 shares: Startup Prompt=0 paused-goal=0 completed-goal=0; startup-contingency=0 paused-goal-contingency=0; campaign cap 18 Codex/0 Claude.")) {
				t.Fatalf("unpublished release output diverges: %v", err)
			}
			for _, d := range q.Delays {
				if d.Attempt == "fresh-ordinary-1" {
					n := 0
					if d.Kind == "resume" {
						n = 1
					}
					if d.Milliseconds != ordinaryDelayMS[n] || !reflect.DeepEqual(d.GapsMS, ordinaryGapsMS[n]) || !bytes.Contains(text, []byte(d.Log)) || !bytes.Contains(text, []byte(d.Status)) {
						t.Fatal("whole release changed independently checked VM measurements")
					}
				}
			}
		})
	}
}

// Repair 8: limits describe possible sends; exports must retain actual use.
func TestCodexReadinessTaskTwoMetadata(t *testing.T) {
	c := contingencyCampaign(t, "startup-contingency", "not_completed")
	original, err := LoadCounts(c)
	if err != nil || len(original.Charges) != 1 {
		t.Fatalf("original startup charge: %+v %v", original, err)
	}
	counts, _, err := ChargeSend(c, "startup-prompt", "metadata-contingency", "startup-contingency", "codex", original.Charges[0].At.AddDate(0, 0, 1))
	if err != nil {
		t.Fatal(err)
	}
	q := Qualify(nil, nil, c.ID, c.ID)
	// Controlled export input, using real persisted accounting. This supplies
	// no case/qualification PASS and never changes the retained attempt.
	q.Runs[c.ID] = Report{Campaign: c, Counts: counts}
	q.Counts[c.ID], q.CodexSends = counts, counts.Codex
	if q.TaskTwoCodexCap != 5 || q.TaskTwoClaudeCap != 0 || q.Contingency != 2 || !reflect.DeepEqual(q.TaskTwoShares, map[string]int{"startup": 1, "paused-goal": 1, "completed-goal": 1, "startup-contingency": 1, "paused-goal-contingency": 1}) {
		t.Fatalf("Task 2 metadata lost separate one-use limits: %+v", q.TaskTwoShares)
	}
	out := filepath.Join(t.TempDir(), "metadata")
	if err := WriteQualification(out, q); err != nil {
		t.Fatal(err)
	}
	var exported QualificationReport
	if err := readJSON(out, "qualification.json", &exported); err != nil || !reflect.DeepEqual(exported.Counts[c.ID], counts) || !reflect.DeepEqual(exported.Runs[c.ID].Counts, counts) || exported.CodexSends != 2 || exported.TaskTwoCodexCap != 5 || exported.Contingency != 2 || !reflect.DeepEqual(exported.TaskTwoShares, q.TaskTwoShares) {
		t.Fatalf("export confused actual two charges with five possible sends: %+v %v", exported.Counts, err)
	}
	text, err := os.ReadFile(filepath.Join(out, "release-content.txt"))
	if err != nil || !bytes.Contains(text, []byte("Task 2 shares: Startup Prompt=1 paused-goal=0 completed-goal=0; startup-contingency=1 paused-goal-contingency=0; campaign cap 18 Codex/0 Claude.")) {
		t.Fatalf("release content lost actual contingency use/shared cap: %q %v", text, err)
	}
}

func TestCodexReadinessObservedItem4(t *testing.T) {
	for _, phase := range []string{"lifecycle-fresh", "lifecycle-reuse-codex", "lifecycle-reuse-claude"} {
		for _, saved := range []bool{false, true} {
			t.Run(phase+map[bool]string{false: "/observed", true: "/saved-control"}[saved], func(t *testing.T) {
				f := specimenFor(t, phase)
				life := &f.b.Lifecycles[0]
				firstIndex := 0
				for n := range f.b.Cases {
					if f.b.Cases[n].ID == life.Start {
						firstIndex = n
					}
				}
				first := &f.b.Cases[firstIndex]
				if saved {
					thread := "30000000-0000-4000-8000-000000000099"
					for _, cap := range []*Capture{first.Before, &first.After, &first.Ended} {
						cap.Identity.Session, cap.Identity.Transcript = thread, filepath.Join(f.b.Campaign.CodexHome, "sessions", thread+".jsonl")
						cap.RolloutRef, cap.RolloutAbsent = cap.IdentityRef+".saved-rollout", false
						f.JSON(cap.RolloutRef, map[string]any{"type": "session_meta", "payload": map[string]string{"id": thread, "cwd": f.b.Campaign.CWD, "cli_version": "0.166.0"}})
						cap.RolloutBytes = int64(len(f.Read(cap.RolloutRef)))
					}
					initial := *first
					// Preserve a required Claude seed for the reuse-claude case.
					f.b.Cases = f.b.Cases[:firstIndex+1]
					resumed := f.goalContinuation(t, initial, "lifecycle-resumed", "resume")
					f.b.Cases = append(f.b.Cases, resumed)
					reused := f.goalContinuation(t, resumed, "lifecycle-reused", "reuse-codex")
					f.b.Cases = append(f.b.Cases, reused)
					f.b.Lifecycles[0].NoSession = nil
					f.b.Lifecycles[0].Resume, f.b.Lifecycles[0].Reuse = resumed.ID, reused.ID
				}
				f.modeledObservations(t)
				l := f.loaded(t)
				err := checkLifecycle(l, l.Bundle.Lifecycles[0])
				if !saved && err != nil || saved && (err == nil || isMissing(err)) {
					t.Fatalf("item-4 semantic control is not an upstream-accepted branch: %v", err)
				}
				q := Qualify([]string{f.Root}, nil, f.b.Campaign.ID, f.b.Campaign.ID)
				kind := l.Bundle.Lifecycles[0].Kind
				status := "pass"
				if saved {
					status = "not_completed"
					row := result(t, Report{Verdict: q.Verdict}, phase+"/"+l.Bundle.Lifecycles[0].Start+"/item4-observed", "fail")
					if row.Reason != "SR-5.1 finding for the Managing Intelligence: fresh/reuse captured a saved-session branch; it cannot count as observed" {
						t.Fatal(row)
					}
				}
				result(t, Report{Verdict: q.Verdict}, "SR-7.2/item4/"+kind, status)
				if q.ObservedItem4[kind] == saved || q.ObservedItem4["resume"] {
					t.Fatalf("item-4 observation/control boundary lost: %+v", q.ObservedItem4)
				}
			})
		}
	}
}

func TestCodexReadinessSizeQualification(t *testing.T) {
	for _, mode := range []string{"valid", "absent-sidecars", "lost-session", "no-database", "partial"} {
		t.Run(mode, func(t *testing.T) {
			f := specimenFor(t, "fresh-ordinary")
			c := &f.b.Cases[0]
			status := "fail"
			switch mode {
			case "valid":
				status = "pass"
			case "absent-sidecars", "no-database":
				var files []FileSize
				var total int64
				for _, file := range c.Size.Files {
					if strings.HasSuffix(file.Name, "-shm") || strings.HasSuffix(file.Name, "-wal") || mode == "no-database" && file.Name == "logs_2.sqlite" {
						continue
					}
					files, total = append(files, file), total+file.Bytes
				}
				c.Size.Files, c.Size.Total, c.Size.Sidecars = files, &total, nil
				if mode == "absent-sidecars" {
					status = "pass"
				}
			case "lost-session":
				c.Size.Identity.Session = ""
			case "partial":
				c.Size.Complete, c.Size.Total, c.Size.Status = false, nil, "truncated"
				status = "not_completed"
			}
			f.loaded(t)
			q := Qualify([]string{f.Root}, nil, f.b.Campaign.ID, f.b.Campaign.ID)
			result(t, Report{Verdict: q.Verdict}, "release/size/"+f.b.Attempt+"/"+c.ID, status)
		})
	}
}

// Controlled Git receipts share the production tree reconstruction and loader.
// Blob IDs and content hashes describe the same bytes; no arbitrary tree ID or
// modified historical kit is used to prove cross-tree carry-over.
// An unindexed receipt models cr-e37d: neither source.diff nor tree records
// shipped in its kit, so both are supplied without changing kit metadata.
func sourceReceiptSpecimen(t *testing.T, indexed bool, change func(map[string][]byte, map[string]SourceTreeEntry, *qualification.ProductSource)) sourceSnapshot {
	t.Helper()
	contents := map[string][]byte{
		"go.mod": []byte("module source-receipt-test\n"), "go.sum": []byte("module pins\n"),
		"pkg/api/send_keys.go": []byte("package api\n"), "docs/usage.md": []byte("old docs\n"),
		"test/claude-live/codexreadiness/goals_test.go": []byte("package codexreadiness\n"),
		"cmd/install.sh": []byte("installer\n"), "Makefile": []byte("build\n"), "internal/spawn/runtime.sh": []byte("runtime\n"),
	}
	entries := map[string]SourceTreeEntry{}
	for name := range contents {
		entries[name] = SourceTreeEntry{Mode: "100644", Type: "blob"}
	}
	p := qualification.ProductSource{Schema: qualification.Schema, Algorithm: qualification.ProductAlgorithm,
		Toolchain: "controlled-toolchain", Platform: "linux/amd64", Files: map[string]string{}}
	if change != nil {
		change(contents, entries, &p)
	}
	files := map[string]string{}
	for name, content := range contents {
		entry, exists := entries[name]
		if !exists {
			entry = SourceTreeEntry{Mode: "100644", Type: "blob"}
		}
		object := append([]byte(fmt.Sprintf("blob %d\x00", len(content))), content...)
		sum := sha1.Sum(object)
		entry.Object = hex.EncodeToString(sum[:])
		entries[name] = entry
		if !excludedSourceEntry(name) {
			files[name] = runner.Digest(content)
		}
	}
	for _, name := range []string{"go.mod", "go.sum", "pkg/api/send_keys.go"} {
		p.Files[name] = files[name]
	}
	var err error
	p.Product, err = qualification.ProductDigest(p)
	if err != nil {
		t.Fatal(err)
	}
	tree, err := hashSourceTree(entries)
	if err != nil {
		t.Fatal(err)
	}
	var records bytes.Buffer
	var names []string
	for name := range entries {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		e := entries[name]
		fmt.Fprintf(&records, "%s %s %s\t%s\x00", e.Mode, e.Type, e.Object, name)
	}
	k := runner.Kit{BaseCommit: strings.Repeat("1", 40), SnapshotTree: tree, SourceSHA256: runner.Digest([]byte("controlled archive")),
		Version: "controlled-version", CommitStamp: "controlled-stamp"}
	p.Snapshot, p.SourceArchive = tree, k.SourceSHA256
	inventory, err := json.Marshal(map[string]any{"revision": k.BaseCommit, "tree": tree, "files": files})
	if err != nil {
		t.Fatal(err)
	}
	diff := []byte("diff --git a/docs/usage.md b/docs/usage.md\n")
	p.InventorySHA256, k.DiffSHA256 = runner.Digest(inventory), runner.Digest(diff)
	k.Files = map[string]runner.Artifact{"qualification/source-inventory.json": {SHA256: p.InventorySHA256, Bytes: int64(len(inventory))}}
	if indexed {
		k.Files["qualification/source-tree.records"] = runner.Artifact{SHA256: runner.Digest(records.Bytes()), Bytes: int64(records.Len())}
		k.Files["qualification/source.diff"] = runner.Artifact{SHA256: runner.Digest(diff), Bytes: int64(len(diff))}
	}
	root := t.TempDir()
	putTestJSON(t, filepath.Join(root, "kit.json"), k)
	putTestFile(t, filepath.Join(root, "qualification/source-inventory.json"), inventory)
	putTestFile(t, filepath.Join(root, "qualification/source.diff"), diff)
	putTestFile(t, filepath.Join(root, "qualification/source-tree.records"), records.Bytes())
	s, err := loadSourceSnapshot(root, k, p)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestCodexReadinessSourceCarryOver(t *testing.T) {
	for _, mode := range []string{"identical", "docs-tests", "product", "toolchain", "platform", "installer", "build", "runtime", "missing-diff", "missing-inventory"} {
		t.Run(mode, func(t *testing.T) {
			a := sourceReceiptSpecimen(t, false, nil)
			b := sourceReceiptSpecimen(t, true, func(content map[string][]byte, _ map[string]SourceTreeEntry, p *qualification.ProductSource) {
				switch mode {
				case "docs-tests":
					content["docs/usage.md"], content["test/claude-live/codexreadiness/goals_test.go"] = []byte("new docs\n"), []byte("new tests\n")
				case "product":
					content["pkg/api/send_keys.go"] = []byte("package api // changed\n")
				case "toolchain":
					p.Toolchain = "different-toolchain"
				case "platform":
					p.Platform = "linux/arm64"
				case "installer":
					content["cmd/install.sh"] = []byte("installer edit\n")
				case "build":
					content["Makefile"] = []byte("build edit\n")
				case "runtime":
					content["internal/spawn/runtime.sh"] = []byte("runtime edit\n")
				}
			})
			if strings.HasPrefix(mode, "missing-") {
				name := "source.diff"
				if mode == "missing-inventory" {
					name = "source-inventory.json"
				}
				if err := os.Remove(filepath.Join(b.Proof.InputRoot, "qualification", name)); err != nil {
					t.Fatal(err)
				}
				if _, err := loadSourceSnapshot(b.Proof.InputRoot, b.Proof.Kit, b.Proof.Product); err == nil || !isMissing(err) {
					t.Fatalf("absent provenance was accepted or treated as contradiction: %v", err)
				}
				return
			}
			d, err := compareSourceSnapshots(a, b)
			valid := mode == "identical" || mode == "docs-tests"
			if (err == nil) != valid || !valid && !strings.Contains(err.Error(), "Managing Intelligence") {
				t.Fatalf("same version source carry-over %s: %+v %v", mode, d, err)
			}
			if mode == "docs-tests" && !reflect.DeepEqual(d.Changed, []string{"docs/usage.md", "test/claude-live/codexreadiness/goals_test.go"}) {
				t.Fatalf("actual source differences were not enumerated: %+v", d)
			}
			if mode == "identical" && (a.Proof.Kit.SnapshotTree != b.Proof.Kit.SnapshotTree || d.Classification != "identical-source-tree") {
				t.Fatalf("identical content did not retain its actual Git tree: %+v", d)
			}
		})
	}
}

func TestCodexReadinessSourceEntryModes(t *testing.T) {
	// CR-2q-2: matching content hashes cannot hide runtime executable/type changes.
	for _, mode := range []string{"installer-mode", "runtime-mode", "build-mode", "runtime-symlink", "docs-mode", "tests-mode", "ancillary-only", "missing-one", "missing-both", "same-tree-no-receipt"} {
		t.Run(mode, func(t *testing.T) {
			a := sourceReceiptSpecimen(t, false, nil)
			path := map[string]string{"installer-mode": "cmd/install.sh", "runtime-mode": "internal/spawn/runtime.sh", "build-mode": "Makefile", "runtime-symlink": "internal/spawn/runtime.sh", "docs-mode": "docs/usage.md", "tests-mode": "test/claude-live/codexreadiness/goals_test.go"}[mode]
			b := sourceReceiptSpecimen(t, false, func(content map[string][]byte, entries map[string]SourceTreeEntry, _ *qualification.ProductSource) {
				if path != "" {
					e := entries[path]
					e.Mode = "100755"
					if mode == "runtime-symlink" {
						e.Mode = "120000"
					}
					entries[path] = e
				}
				if mode != "same-tree-no-receipt" {
					if mode == "ancillary-only" {
						content["tickets/old.md"], content[".scratch/note"], content[".ad-test-ssh/note"], content[".release-work/note"] = []byte("ticket"), []byte("scratch"), []byte("ssh"), []byte("release")
					} else if mode == "missing-one" || mode == "missing-both" {
						e := entries["cmd/install.sh"]
						e.Mode = "100755"
						entries["cmd/install.sh"] = e
					} else if mode != "docs-mode" && mode != "tests-mode" {
						content["docs/usage.md"] = []byte("allowed accompanying docs change\n")
					}
				}
			})
			if mode == "missing-one" || mode == "missing-both" || mode == "same-tree-no-receipt" {
				for n, s := range []*sourceSnapshot{&a, &b} {
					if mode == "missing-one" && n == 0 {
						continue
					}
					if err := os.Remove(filepath.Join(s.Proof.InputRoot, "qualification/source-tree.records")); err != nil {
						t.Fatal(err)
					}
					var err error
					*s, err = loadSourceSnapshot(s.Proof.InputRoot, s.Proof.Kit, s.Proof.Product)
					if err != nil {
						t.Fatal(err)
					}
				}
			}
			d, err := compareSourceSnapshots(a, b)
			status := "fail"
			if mode == "docs-mode" || mode == "tests-mode" || mode == "ancillary-only" || mode == "same-tree-no-receipt" {
				status = "pass"
			} else if mode == "missing-one" || mode == "missing-both" {
				status = "not_completed"
			}
			row := verdictResult("source/compare", "all content/mode/type differences proven and limited to tests/docs", d, err)
			result(t, Report{Verdict: runner.Verdict{Results: []runner.Result{row}}}, row.SignalID, status)
			if path != "" && (!reflect.DeepEqual(d.ModeChanged, []string{path}) || a.Files[path] != b.Files[path] || a.Entries[path].Object != b.Entries[path].Object) {
				t.Fatalf("mode-only source difference was lost: %+v", d)
			}
			if mode == "runtime-symlink" && !reflect.DeepEqual(d.TypeChanged, []string{path}) {
				t.Fatalf("regular-to-symlink source difference was lost: %+v", d)
			}
			if status == "fail" && (!strings.Contains(err.Error(), path) || !slices.Contains(d.Changed, path)) {
				t.Fatalf("non-test/docs path was not attributed: %+v %v", d, err)
			}
			if mode == "ancillary-only" && (len(d.Changed) != 0 || d.Classification != "identical-build-source-entries") {
				t.Fatalf("verified excluded entries contaminated the build scope: %+v", d)
			}
		})
	}
}

func TestCodexReadinessSourceTreeReceipts(t *testing.T) {
	// CR-2q-2: Git sorts a directory as "foo/", after the leaf "foo.bar".
	// This root was independently hashed from the two Git tree object bodies.
	emptyBlob := "e69de29bb2d1d6434b8b29ae775ad8c2e48c5391"
	nested := []byte("100644 blob " + emptyBlob + "\tfoo/child\x00100644 blob " + emptyBlob + "\tfoo.bar\x00")
	entries, err := readSourceTree(nested, "89280ed1e57e18ff5f97af614bd12a5b4123a2e7")
	if err != nil || len(entries) != 2 {
		t.Fatalf("nested Git directory ordering: %v", err)
	}
	for _, mode := range []string{"indexed", "supplement", "supplement-diff-mismatch", "wrong-root", "duplicate", "path-conflict", "missing-build-entry", "excluded-tamper", "indexed-digest", "unterminated"} {
		t.Run(mode, func(t *testing.T) {
			s := sourceReceiptSpecimen(t, mode == "indexed" || mode == "indexed-digest", func(content map[string][]byte, _ map[string]SourceTreeEntry, _ *qualification.ProductSource) {
				content["tickets/old.md"] = []byte("excluded after root verification\n")
			})
			root, k, p := s.Proof.InputRoot, s.Proof.Kit, s.Proof.Product
			kitBefore, err := os.ReadFile(filepath.Join(root, "kit.json"))
			if err != nil {
				t.Fatal(err)
			}
			records := append([]byte(nil), s.TreeData...)
			reason := ""
			switch mode {
			case "supplement-diff-mismatch":
				putTestFile(t, filepath.Join(root, "qualification/source.diff"), []byte("unrelated supplemental diff\n"))
				reason = "source diff does not match recorded snapshot/base receipt"
			case "wrong-root", "indexed-digest":
				records = bytes.Replace(records, []byte("100644 blob "), []byte("100755 blob "), 1)
				reason = "source entry modes/types do not reproduce the recorded snapshot tree"
				if mode == "indexed-digest" {
					reason = "source entry receipt differs from the recorded kit asset"
				}
			case "duplicate":
				line := bytes.Split(records, []byte{0})[0]
				records = append(records, append(append([]byte(nil), line...), 0)...)
				reason = "duplicate source tree entry"
			case "path-conflict":
				records = append(records, []byte("100644 blob "+emptyBlob+"\tdocs\x00")...)
				reason = "source tree"
			case "missing-build-entry":
				var inventory struct {
					Revision string            `json:"revision"`
					Tree     string            `json:"tree"`
					Files    map[string]string `json:"files"`
				}
				if err := json.Unmarshal(s.Inventory, &inventory); err != nil {
					t.Fatal(err)
				}
				inventory.Files["missing-build.sh"] = runner.Digest([]byte("missing entry"))
				raw, err := json.Marshal(inventory)
				if err != nil {
					t.Fatal(err)
				}
				p.InventorySHA256 = runner.Digest(raw)
				k.Files["qualification/source-inventory.json"] = runner.Artifact{SHA256: p.InventorySHA256, Bytes: int64(len(raw))}
				putTestFile(t, filepath.Join(root, "qualification/source-inventory.json"), raw)
				putTestJSON(t, filepath.Join(root, "kit.json"), k)
				reason = "source tree and full content inventory cover different build entries"
			case "excluded-tamper":
				lines := bytes.Split(records[:len(records)-1], []byte{0})
				for n, line := range lines {
					if bytes.HasSuffix(line, []byte("\ttickets/old.md")) {
						lines[n] = bytes.Replace(line, []byte("100644"), []byte("100755"), 1)
					}
				}
				records = append(bytes.Join(lines, []byte{0}), 0)
				reason = "source entry modes/types do not reproduce the recorded snapshot tree"
			case "unterminated":
				records = records[:len(records)-1]
				reason = "complete source tree entry receipt unavailable"
			}
			putTestFile(t, filepath.Join(root, "qualification/source-tree.records"), records)
			got, err := loadSourceSnapshot(root, k, p)
			if reason != "" {
				if err == nil || !strings.Contains(err.Error(), reason) || mode != "unterminated" && isMissing(err) || mode == "unterminated" && !isMissing(err) {
					t.Fatalf("source tree corruption %s: %v", mode, err)
				}
				return
			}
			if err != nil || got.Proof.TreeFormat != "git-ls-tree-rz-v1" || got.Proof.TreeRef == "" || len(got.Entries) != len(got.Files) {
				t.Fatalf("complete source tree receipt: %+v %v", got.Proof, err)
			}
			if _, excluded := got.Entries["tickets/old.md"]; excluded {
				t.Fatal("excluded ancillary entry leaked into the build inventory")
			}
			q := QualificationReport{Sources: []SourceProof{got.Proof}, sourceData: []sourceSnapshot{got}, Runs: map[string]Report{}}
			out := filepath.Join(t.TempDir(), "derived")
			if err := WriteQualification(out, q); err != nil {
				t.Fatal(err)
			}
			for ref, want := range map[string][]byte{got.Proof.TreeRef: records, got.Proof.InventoryRef: s.Inventory, got.Proof.DiffRef: s.Diff} {
				raw, err := os.ReadFile(filepath.Join(out, ref))
				if err != nil || !bytes.Equal(raw, want) {
					t.Fatalf("source receipt export changed %s: %v", ref, err)
				}
			}
			kitAfter, err := os.ReadFile(filepath.Join(root, "kit.json"))
			if err != nil || !bytes.Equal(kitBefore, kitAfter) {
				t.Fatalf("supplemental tree proof rewrote kit metadata: %v", err)
			}
			if mode == "supplement" {
				for _, name := range []string{"qualification/source.diff", "qualification/source-tree.records"} {
					if _, indexed := got.Proof.Kit.Files[name]; indexed {
						t.Fatalf("historical supplemental receipt was restamped into kit assets: %s", name)
					}
				}
				if runner.Digest(got.Diff) != got.Proof.Kit.DiffSHA256 {
					t.Fatal("unindexed supplemental source.diff lost its recorded hash binding")
				}
				comparison := t.TempDir()
				oldRoot, fullRoot := filepath.Join(comparison, "a-old"), filepath.Join(comparison, "z-supplement")
				for _, receiptRoot := range []string{oldRoot, fullRoot} {
					putTestFile(t, filepath.Join(receiptRoot, "kit.json"), kitBefore)
					putTestFile(t, filepath.Join(receiptRoot, "qualification/source-inventory.json"), got.Inventory)
					putTestFile(t, filepath.Join(receiptRoot, "qualification/source.diff"), got.Diff)
				}
				putTestFile(t, filepath.Join(fullRoot, "qualification/source-tree.records"), records)
				selection := QualificationReport{MatrixCampaign: "matrix", OtherCampaign: "other"}
				selection.compareSources(map[string][]Loaded{"matrix": {{Bundle: Bundle{Kit: k, Product: p}}}}, []string{oldRoot, fullRoot},
					func(id string, expected, observed any, err error, refs ...string) {
						selection.Verdict.Results = append(selection.Verdict.Results, verdictResult(id, expected, observed, err, refs...))
					})
				if len(selection.Sources) != 1 || selection.Sources[0].InputRoot != fullRoot || selection.Sources[0].TreeRef == "" {
					t.Fatal("an earlier matching kit without entry proof displaced the complete supplemental receipt")
				}
			}
		})
	}
}
