package codexreadiness

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/test/claude-live/runner"
)

func TestCodexReadinessContractDiagnostic(t *testing.T) {
	for _, tc := range []struct {
		profile     Profile
		pin         *contractPin
		declaration string
	}{
		{retainedV37TestProfile(t), &retainedV37CallerContractPin, "retainedV37CallerContractPin"},
		{retainedV38TestProfile(t), &retainedV38CallerContractPin, "retainedV38CallerContractPin"},
		{retainedV39TestProfile(t), &retainedV39CallerContractPin, "retainedV39CallerContractPin"},
		{retainedV40TestProfile(t), &retainedV40CallerContractPin, "retainedV40CallerContractPin"},
		{retainedV41TestProfile(t), &retainedV41CallerContractPin, "retainedV41CallerContractPin"},
		{retainedV42TestProfile(t), &retainedV42CallerContractPin, "retainedV42CallerContractPin"},
		{currentTestProfile(t), &callerContractPin, "callerContractPin"},
	} {
		t.Run(tc.profile.ID, func(t *testing.T) {
			p := tc.profile
			p.Inputs = maps.Clone(p.Inputs)
			p.CallerContract = bytes.Replace(p.CallerContract, []byte("## Ordinary text submission\n"), []byte("## Ordinary text submission\n\nChanged send contract.\n"), 1)
			p.Inputs[callerContractPath] = runner.Digest(p.CallerContract)
			selected, selectErr := callerContractSectionsV37(p.CallerContract)
			if selectErr != nil {
				t.Fatal(selectErr)
			}
			want := fmt.Sprintf("unsupported send contract: docs/caller-contract.md changed; profile %s; pin %s; actual sha256 %s; actual section sha256 %s; re-read the contract before updating the pin", p.ID, tc.pin.Location, runner.Digest(p.CallerContract), runner.Digest(selected))
			if err := p.Validate(); err == nil || err.Error() != want {
				t.Fatalf("mismatch diagnostic = %v; want %s", err, want)
			}
			// b.gop: the captured location identifies this profile's declaration.
			file, line, ok := strings.Cut(tc.pin.Location, ":")
			n, parseErr := strconv.Atoi(line)
			source, readErr := os.ReadFile("contract.go")
			if !ok || file != "test/claude-live/codexreadiness/contract.go" || parseErr != nil || readErr != nil {
				t.Fatalf("pin location %q: %v %v", tc.pin.Location, parseErr, readErr)
			}
			lines := strings.Split(string(source), "\n")
			if n <= 0 || n > len(lines) || !strings.Contains(lines[n-1], "var "+tc.declaration+" = reviewedContractPin(") {
				t.Fatalf("pin location %q does not identify its declaration", tc.pin.Location)
			}
			var kit string
			if p.ID == currentProfileID {
				kit = readinessKit(t)
				putTestFile(t, filepath.Join(kit, "readiness", callerContractPath), p.CallerContract)
				if _, err := LoadProfile(kit); err == nil || err.Error() != want {
					t.Fatalf("kit mismatch diagnostic = %v; want %s", err, want)
				}
			}
			// Follow the diagnostic only in memory and temporary kit files; retained
			// profiles and repository documents are never rewritten by this control.
			originalPin := *tc.pin
			t.Cleanup(func() { *tc.pin = originalPin })
			tc.pin.SHA256 = runner.Digest(selected)
			if err := p.Validate(); err != nil {
				t.Fatalf("reviewed pin update did not accept the named actual hash: %v", err)
			}
			if kit != "" {
				if _, err := LoadProfile(kit); err != nil {
					t.Fatalf("reviewed kit pin update: %v", err)
				}
			}
		})
	}
}

// Reuse actual source bytes without building another native kit for pure oracle
// controls. The LoadProfile test below separately exercises packaged assets.
func currentTestProfile(t *testing.T) Profile {
	t.Helper()
	live := sectionTestProfile(t, currentProfileID, contractInputs, "../../../docs/caller-contract.md")
	frozen := sectionTestProfile(t, currentProfileID, contractInputs, "testdata/contracts/v43-caller-contract.md")
	if !bytes.Equal(live.CallerContract, frozen.CallerContract) {
		t.Fatal("current caller contract differs from the frozen v43 copy")
	}
	return live
}

func retainedV42TestProfile(t *testing.T) Profile {
	t.Helper()
	return sectionTestProfile(t, retainedV42ProfileID, retainedV42ContractInputs, "testdata/contracts/v42-caller-contract.md")
}

func retainedV41TestProfile(t *testing.T) Profile {
	t.Helper()
	return sectionTestProfile(t, retainedV41ProfileID, retainedV41ContractInputs, "testdata/contracts/v41-caller-contract.md")
}

func retainedV40TestProfile(t *testing.T) Profile {
	t.Helper()
	return sectionTestProfile(t, retainedV40ProfileID, retainedV40ContractInputs, "testdata/contracts/v40-caller-contract.md")
}

func retainedV39TestProfile(t *testing.T) Profile {
	t.Helper()
	return sectionTestProfile(t, retainedV39ProfileID, retainedV39ContractInputs, "testdata/contracts/v39-caller-contract.md")
}

func retainedV38TestProfile(t *testing.T) Profile {
	t.Helper()
	return sectionTestProfile(t, retainedV38ProfileID, retainedV38ContractInputs, "testdata/contracts/v38-caller-contract.md")
}

func retainedV37TestProfile(t *testing.T) Profile {
	t.Helper()
	return sectionTestProfile(t, retainedV37ProfileID, retainedV37ContractInputs, "testdata/contracts/v37-caller-contract.md")
}

func sectionTestProfile(t *testing.T, id string, sources map[string]string, path string) Profile {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	doc, err := os.ReadFile(filepath.Join(filepath.Dir(file), path))
	if err != nil {
		t.Fatal(err)
	}
	inputs := maps.Clone(sources)
	inputs[callerContractPath] = runner.Digest(doc)
	return Profile{ID: id, Inputs: inputs, PendingSeconds: 20, CallerContract: doc}
}

func TestCodexReadinessSectionBoundaries(t *testing.T) {
	for _, base := range []Profile{retainedV37TestProfile(t), retainedV38TestProfile(t), retainedV39TestProfile(t), retainedV40TestProfile(t), retainedV41TestProfile(t), retainedV42TestProfile(t), currentTestProfile(t)} {
		t.Run(base.ID, func(t *testing.T) {
			if err := base.Validate(); err != nil {
				t.Fatal(err)
			}
			// Independent requirements: do not derive expected outcomes from the
			// production classification, which could itself omit a shared contract.
			expectedIncluded := map[string]bool{
				"Guarding an action with a row version":   true,
				"CLI arguments":                           true,
				"Bounded recovery on state reads":         true,
				"Delivery Setting":                        true,
				"Busy-send coverage":                      true,
				"Busy-send options":                       true,
				"Notes":                                   false,
				"Reading many agents":                     true,
				"Sweep results":                           true,
				"Failure reasons":                         true,
				"Confirmations":                           true,
				"Pending rows and startup screens":        true,
				"Experimental context fullness":           false,
				"Family reporting limits":                 false,
				"A Codex turn that ends in an error":      true,
				"State change time":                       true,
				"Needs-intelligence and idle-screen rows": true,
				"Ordinary text submission":                true,
				"Manual input ownership":                  true,
				"Transcript recovery":                     true,
				"Cursor operation boundaries":             false,
				"When pause cannot confirm exit":          true,
				"When a Codex agent exits":                true,
				"Launch size and representation":          true,
				"Spawn and template input refusals":       true,
				"Permission relay":                        true,
			}
			for section, included := range expectedIncluded {
				t.Run(section, func(t *testing.T) {
					p := base
					p.Inputs = maps.Clone(base.Inputs)
					heading := "## " + section + "\n"
					if bytes.Count(base.CallerContract, []byte(heading)) != 1 {
						t.Fatal("section heading changed; re-read its contract")
					}
					p.CallerContract = bytes.Replace(base.CallerContract, []byte(heading), []byte(heading+"\nChanged contract.\n"), 1)
					p.Inputs[callerContractPath] = runner.Digest(p.CallerContract)
					if bytes.Equal(p.CallerContract, base.CallerContract) {
						t.Fatal("section mutation did not change the document")
					}
					if err := p.Validate(); (err != nil) != included {
						t.Fatalf("section included=%v; validation=%v", included, err)
					}
				})
			}
			for _, tc := range []struct {
				name, from, to string
			}{
				{"preamble", "Rules for programs", "Changed rules for programs"},
				{"missing", "## Ordinary text submission\n", "### Ordinary text submission\n"},
				{"duplicate", "## Ordinary text submission\n", "## Ordinary text submission\n\n## Ordinary text submission\n"},
				{"renamed", "## Ordinary text submission\n", "## New submission rules\n"},
				{"unclassified", "## Notes\n", "## Notes\n\n## New section\n"},
				{"duplicate-excluded", "## Notes\n", "## Notes\n\n## Notes\n"},
				{"setext", "## Notes\n", "## Notes\n\nUnclassified heading\n---\n"},
				{"tab-heading", "## Ordinary text submission\n", "##\tOrdinary text submission\n"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					p := base
					p.Inputs = maps.Clone(base.Inputs)
					if bytes.Count(base.CallerContract, []byte(tc.from)) != 1 {
						t.Fatal("mutation target changed; re-read its contract")
					}
					p.CallerContract = bytes.Replace(base.CallerContract, []byte(tc.from), []byte(tc.to), 1)
					p.Inputs[callerContractPath] = runner.Digest(p.CallerContract)
					if err := p.Validate(); err == nil {
						t.Fatal("accepted changed or ambiguous contract")
					}
				})
			}
			t.Run("unterminated-fence", func(t *testing.T) {
				for _, fence := range []string{"````", "~~~~"} {
					t.Run(fence, func(t *testing.T) {
						// Longer than the existing fences: an example's closing
						// triple backticks must not terminate this injected opener.
						heading := []byte("## Notes\n")
						if bytes.Count(base.CallerContract, heading) != 1 {
							t.Fatal("Notes heading changed; re-read its contract")
						}
						p := base
						p.Inputs = maps.Clone(base.Inputs)
						p.CallerContract = bytes.Replace(base.CallerContract, heading, []byte("## Notes\n\n"+fence+"\n"), 1)
						p.Inputs[callerContractPath] = runner.Digest(p.CallerContract)
						_, err := callerContractSectionsV37(p.CallerContract)
						if err == nil || err.Error() != "unterminated caller contract fence" {
							t.Fatalf("unterminated fence selection: %v", err)
						}
						if err := p.Validate(); err == nil || !strings.Contains(err.Error(), "; section selection failed: unterminated caller contract fence;") {
							t.Fatalf("unterminated fence profile validation: %v", err)
						}
					})
				}
			})
			for _, fence := range []string{"```", "~~~~"} {
				t.Run("fenced-headings-"+fence, func(t *testing.T) {
					heading := []byte("## Notes\n")
					if bytes.Count(base.CallerContract, heading) != 1 {
						t.Fatal("Notes heading changed; re-read its contract")
					}
					block := "\n" + fence + "markdown\n## Ordinary text submission\n" + fence + "\n"
					doc := bytes.Replace(base.CallerContract, heading, append(append([]byte{}, heading...), []byte(block)...), 1)
					selected, err := callerContractSectionsV37(doc)
					original, originalErr := callerContractSectionsV37(base.CallerContract)
					if err != nil || originalErr != nil || !bytes.Equal(selected, original) {
						t.Fatalf("fenced heading changed section boundaries: %v %v", err, originalErr)
					}
					// A fence inside a depended-on section must remain in the digest,
					// including a heading that would otherwise switch to excluded Notes.
					heading = []byte("## Ordinary text submission\n")
					if bytes.Count(base.CallerContract, heading) != 1 {
						t.Fatal("submission heading changed; re-read its contract")
					}
					block = "\n" + fence + "markdown\n## Notes\nretained fenced content\n" + fence + "\n"
					doc = bytes.Replace(base.CallerContract, heading, append(append([]byte{}, heading...), []byte(block)...), 1)
					selected, err = callerContractSectionsV37(doc)
					if err != nil || !bytes.Contains(selected, []byte(block)) || bytes.Equal(selected, original) {
						t.Fatalf("fence hid depended-on bytes: %v", err)
					}
				})
			}
		})
	}
}

func TestCodexReadinessSharedLifecycleContract(t *testing.T) {
	for _, base := range []Profile{retainedV37TestProfile(t), retainedV38TestProfile(t), retainedV39TestProfile(t), retainedV40TestProfile(t), retainedV41TestProfile(t), retainedV42TestProfile(t), currentTestProfile(t)} {
		t.Run(base.ID, func(t *testing.T) {
			if err := base.Validate(); err != nil {
				t.Fatal(err)
			}
			resume := "Every `resume` continues the agent's own conversation: the same instance ID,\ncwd, session and transcript, with no startup prompt replayed."
			if base.ID == currentProfileID {
				resume = "An ordinary `resume` continues the agent's own conversation: the\nsame instance ID, cwd, session and transcript, with no startup prompt replayed."
			}
			// b.rzi review 1: these are real shared promises nested under busy-send
			// headings. Rejection is required independently of the classification table.
			for _, tc := range []struct {
				name, from, to string
			}{
				{
					"resume-preserves-conversation",
					resume,
					"Every `resume` starts a new conversation with a new session and transcript.",
				},
				{
					"reuse-starts-fresh",
					"fresh reuse starts a new\nconversation even with the same agent.",
					"fresh reuse continues the prior\nconversation even with the same agent.",
				},
			} {
				t.Run(tc.name, func(t *testing.T) {
					if bytes.Count(base.CallerContract, []byte(tc.from)) != 1 {
						t.Fatal("shared lifecycle paragraph changed; re-read its contract")
					}
					p := base
					p.Inputs = maps.Clone(base.Inputs)
					p.CallerContract = bytes.Replace(base.CallerContract, []byte(tc.from), []byte(tc.to), 1)
					p.Inputs[callerContractPath] = runner.Digest(p.CallerContract)
					if err := p.Validate(); err == nil || !strings.Contains(err.Error(), "; actual section sha256 ") {
						t.Fatalf("accepted changed shared lifecycle contract: %v", err)
					}
				})
			}
		})
	}
}

func TestCodexReadinessResumeFromContract(t *testing.T) {
	base := currentTestProfile(t)
	for _, from := range []string{
		"the Target's busy-send conversation keeps",
		"**Resume From** instead adopts another row's current session.",
		"does not itself\nestablish startup readiness or report-in.",
		"1. Target support: distinct Cursor and Codex adoption are unavailable",
		"A distinct `resume_from` skips the Target's session-ID check",
		"| `ErrResumeFromMismatch` | `ResumeFromMismatchDetails`:",
		"`err_details.cause` `transcript_empty`.",
		"not empty; it never checks a non-empty transcript's contents.",
	} {
		t.Run(from, func(t *testing.T) {
			if bytes.Count(base.CallerContract, []byte(from)) != 1 {
				t.Fatal("Resume From paragraph changed; re-read its contract")
			}
			p := base
			p.Inputs = maps.Clone(base.Inputs)
			p.CallerContract = bytes.Replace(base.CallerContract, []byte(from), []byte("Changed Resume From contract."), 1)
			p.Inputs[callerContractPath] = runner.Digest(p.CallerContract)
			if err := p.Validate(); err == nil || !strings.Contains(err.Error(), "; actual section sha256 ") {
				t.Fatalf("Resume From text escaped the section pin: %v", err)
			}
		})
	}
}

func TestCodexReadinessSectionProfileFormats(t *testing.T) {
	for _, base := range []Profile{retainedV37TestProfile(t), retainedV38TestProfile(t), retainedV39TestProfile(t), retainedV40TestProfile(t), retainedV41TestProfile(t), retainedV42TestProfile(t), currentTestProfile(t)} {
		t.Run(base.ID, func(t *testing.T) {
			for _, mode := range []string{"missing-bytes", "hash-mismatch", "missing-doc-hash", "extra-input", "missing-source", "wrong-source", "budget", "wrong-id"} {
				t.Run(mode, func(t *testing.T) {
					p := base
					p.Inputs = maps.Clone(base.Inputs)
					switch mode {
					case "missing-bytes":
						p.CallerContract = nil
					case "hash-mismatch":
						p.Inputs[callerContractPath] = strings.Repeat("0", 64)
					case "missing-doc-hash":
						delete(p.Inputs, callerContractPath)
					case "extra-input":
						p.Inputs["unreviewed"] = strings.Repeat("0", 64)
					case "missing-source":
						delete(p.Inputs, "pkg/api/sendkeys.go")
					case "wrong-source":
						p.Inputs["pkg/api/sendkeys.go"] = strings.Repeat("0", 64)
					case "budget":
						p.PendingSeconds++
					case "wrong-id":
						p.ID = "unsupported"
					}
					if err := p.Validate(); err == nil {
						t.Fatal("accepted invalid scoped profile")
					}
				})
			}
			// New payloads cannot reinterpret a historical whole-file profile, even
			// when v36 and the retained v37 have the same original document bytes.
			old := Profile{ID: retainedV36ProfileID, Inputs: maps.Clone(retainedV36ContractInputs), PendingSeconds: 20, CallerContract: base.CallerContract}
			if err := old.Validate(); err == nil || err.Error() != "unexpected caller contract bytes for whole-file profile" {
				t.Fatalf("mixed retained format: %v", err)
			}
			data, err := json.Marshal(base)
			if err != nil || len(data) >= runner.MaxArtifactBytes {
				t.Fatalf("profile serialization: bytes=%d error=%v", len(data), err)
			}
			var decoded Profile
			if err := json.Unmarshal(data, &decoded); err != nil || decoded.Validate() != nil || !reflect.DeepEqual(decoded, base) {
				t.Fatalf("profile lost exact bytes through JSON: %v", err)
			}
		})
	}
}

func TestCodexReadinessSectionProfileOfflineMutation(t *testing.T) {
	for _, base := range []Profile{retainedV37TestProfile(t), retainedV38TestProfile(t), retainedV39TestProfile(t), retainedV40TestProfile(t), retainedV41TestProfile(t), retainedV42TestProfile(t), currentTestProfile(t)} {
		t.Run(base.ID, func(t *testing.T) {
			for _, tc := range []struct {
				name, heading, want string
			}{
				{"unrelated", "Notes", ""},
				{"depended-on", "Ordinary text submission", "unsupported send contract:"},
				{"unbound-bytes", "Notes", "caller contract bytes do not match whole-file provenance"},
				{"kit-mismatch", "Notes", "profile does not match candidate kit assets"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					f := specimenFor(t, "cr-e37i-fresh-ordinary-1")
					p := base
					p.Inputs = maps.Clone(base.Inputs)
					heading := "## " + tc.heading + "\n"
					if bytes.Count(base.CallerContract, []byte(heading)) != 1 {
						t.Fatal("mutation target changed; re-read its contract")
					}
					p.CallerContract = bytes.Replace(base.CallerContract, []byte(heading), []byte(heading+"\nOffline contract mutation.\n"), 1)
					if tc.name != "unbound-bytes" {
						p.Inputs[callerContractPath] = runner.Digest(p.CallerContract)
					}
					// b.rzi: update both manifests, tested-source provenance and the
					// candidate receipt coherently; only recomputing the section pin
					// can reject a changed depended-on section after these updates.
					rebindSyntheticProfile(t, f, p, "synthetic-section-mutation")
					for _, kit := range []*runner.Kit{&f.b.Kit, &f.b.Campaign.Kit} {
						asset := kit.Files["readiness/"+callerContractPath]
						asset.Bytes = int64(len(p.CallerContract))
						kit.Files["readiness/"+callerContractPath] = asset
					}
					if tc.name == "kit-mismatch" {
						asset := f.b.Kit.Files["readiness/"+callerContractPath]
						asset.SHA256 = base.Inputs[callerContractPath]
						f.b.Kit.Files["readiness/"+callerContractPath] = asset
					}
					var proof runner.CandidateEvidence
					if err := json.Unmarshal(f.Read("raw/candidate-installed.json"), &proof); err != nil {
						t.Fatal(err)
					}
					proof.Kit = f.b.Kit
					f.JSON("raw/candidate-installed.json", proof)
					f.save()
					loaded, err := Load(f.Root)
					if tc.want != "" {
						if err == nil || !strings.Contains(err.Error(), tc.want) {
							t.Fatalf("offline mutation: %v; want %s", err, tc.want)
						}
						if tc.name == "depended-on" && !strings.Contains(err.Error(), "; actual section sha256 ") {
							t.Fatalf("depended-on mutation failed before section comparison: %v", err)
						}
						return
					}
					if err != nil || loaded.Bundle.Campaign.Contract.ID != base.ID || !reflect.DeepEqual(loaded.Bundle.Campaign.Contract, p) {
						t.Fatalf("unrelated edit changed the profile or failed offline load: %v", err)
					}
				})
			}
		})
	}
}

func TestCodexReadinessUnrelatedSectionKit(t *testing.T) {
	kit := readinessKit(t)
	before, err := LoadProfile(kit)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Count(before.CallerContract, []byte("## Notes\n")) != 1 {
		t.Fatal("Notes heading changed; re-read its contract")
	}
	doc := bytes.Replace(before.CallerContract, []byte("## Notes\n"), []byte("## Notes\n\nUnrelated Notes edit.\n"), 1)
	putTestFile(t, filepath.Join(kit, "readiness", callerContractPath), doc)
	var index runner.Kit
	data, err := os.ReadFile(filepath.Join(kit, "kit.json"))
	if err != nil || json.Unmarshal(data, &index) != nil {
		t.Fatalf("read kit index: %v", err)
	}
	index.Files["readiness/"+callerContractPath] = runner.Artifact{SHA256: runner.Digest(doc), Bytes: int64(len(doc))}
	putTestJSON(t, filepath.Join(kit, "kit.json"), index)
	after, err := LoadProfile(kit)
	if err != nil || after.ID != before.ID || after.Inputs[callerContractPath] == before.Inputs[callerContractPath] {
		t.Fatalf("unrelated edit needs a profile change: %v", err)
	}
	if !bytes.Equal(after.CallerContract, doc) || after.Validate() != nil || after.Inputs[callerContractPath] != index.Files["readiness/"+callerContractPath].SHA256 {
		t.Fatal("unrelated edit lost whole-file provenance or retained bytes")
	}
}
