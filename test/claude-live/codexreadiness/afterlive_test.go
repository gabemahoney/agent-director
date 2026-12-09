package codexreadiness

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/test/claude-live/internal/readinessfix"
)

func checkFinalHistory(t *testing.T, r Report) {
	t.Helper()
	var records struct {
		Counts Counts `json:"counts"`
		Closed struct {
			Campaign      string `json:"campaign"`
			Closed        string `json:"closed"`
			StoreRestored bool   `json:"store_restored"`
		} `json:"closed"`
		Receipts map[string]Receipt `json:"receipts"`
	}
	if err := json.Unmarshal(readinessfix.FinalRecords(t), &records); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(r.Counts, records.Counts) || r.Counts.Codex != 18 || r.Counts.Claude != 0 || r.Counts.Planned != 12 || r.Counts.Waiting != 1 || r.Counts.Repair != 0 || r.Counts.Startup != 1 || r.Counts.Paused != 1 || r.Counts.Complete != 1 || r.Counts.StartupContingency != 1 || r.Counts.PausedContingency != 1 || len(r.Counts.Charges) != 18 {
		t.Fatal("final campaign lost the actual 18-charge ledger")
	}
	if records.Closed.Campaign != r.Campaign.ID || records.Closed.Closed != "2026-12-05T06:27:57.235039822Z" || records.Closed.StoreRestored {
		t.Fatal("final campaign closeout changed")
	}
	for _, charge := range r.Counts.Charges {
		start, haveStart := records.Receipts[charge.Attempt+"-started.json"]
		end, haveEnd := records.Receipts[charge.Attempt+"-finished.json"]
		if !haveStart || !haveEnd || start.Campaign != r.Campaign.ID || end.Campaign != start.Campaign || start.Finished || !end.Finished || start.Attempt != charge.Attempt || end.Attempt != charge.Attempt || start.Evidence != end.Evidence {
			t.Fatalf("charge lost immutable attempt receipts: %+v", charge)
		}
	}
	for _, attempt := range []string{"pre-trust-off-1", "pre-trust-off-2", "pre-trust-off-3", "not-signed-in-1", "startup-prompt-1", "paused-goal-1"} {
		start, haveStart := records.Receipts[attempt+"-started.json"]
		end, haveEnd := records.Receipts[attempt+"-finished.json"]
		if !haveStart || !haveEnd || start.Attempt != attempt || end.Attempt != attempt || start.Campaign != r.Campaign.ID || end.Campaign != r.Campaign.ID || !end.Finished {
			t.Fatalf("retained non-PASS attempt lost receipts: %s", attempt)
		}
		found := false
		for _, row := range r.Attempts {
			if row.Attempt == attempt && row.Result.Status == "not_completed" {
				found = true
			}
		}
		if !found {
			t.Fatalf("whole PASS hid retained non-PASS attempt %s", attempt)
		}
	}
}

func TestCodexReadinessAfterLiveCapture(t *testing.T) {
	var roots []string
	threads, charges := map[string]string{}, map[string]string{}
	for _, f := range readinessfix.FinalCampaign(t) {
		l, err := Load(f.Root)
		if err != nil && (!isMissing(err) || !l.Attributable) {
			t.Fatalf("registered final capture: %v", err)
		}
		b := readinessfix.Decode[Bundle](f, "raw/readiness.json")
		if b.Attempt == "paused-goal-2" || b.Attempt == "completed-goal-1" {
			threads[b.Phase] = b.Goal.Thread
			charges[b.Phase] = b.Cases[0].Count.ID
		}
		roots = append(roots, f.Root)
	}
	if threads["paused-goal"] == "" || threads["completed-goal"] == "" || threads["paused-goal"] == threads["completed-goal"] || charges["paused-goal"] == "" || charges["paused-goal"] == charges["completed-goal"] {
		t.Fatal("canonical goal positives lost independent counted threads")
	}
	r := Analyze(roots, true)
	if r.Verdict.Status != "not_completed" {
		for _, row := range r.Verdict.Results {
			if row.Status != "pass" {
				t.Errorf("final capture: %+v", row)
			}
		}
		t.FailNow()
	}
	checkFinalHistory(t, r)
	if len(r.Sources) != 28 {
		t.Fatalf("final capture history has %d sources", len(r.Sources))
	}
}

// Captures/measurements/profile are real cr-e37i. Source receipts below are
// deliberately altered TEST kits; the real four-kit comparison is the live
// qualification-cr-e37i Epic artifact, never a portable 180 MB test fixture.
func TestCodexReadinessAfterLiveQualification(t *testing.T) {
	for _, mode := range []string{"identical", "docs-tests", "product", "profile-input", "missing-phase", "missing-source"} {
		t.Run(mode, func(t *testing.T) {
			fixtures := readinessfix.FinalCampaign(t)
			original := readinessfix.Decode[Bundle](fixtures[0], "raw/readiness.json")
			variant := mode
			if mode == "missing-phase" || mode == "missing-source" {
				variant = "identical"
			}
			sources := readinessfix.AlteredSources(t, fixtures, variant)
			var roots []string
			for _, f := range fixtures {
				b := readinessfix.Decode[Bundle](f, "raw/readiness.json")
				if !strings.HasPrefix(b.Kit.Version, "0.0.0-test-only-") || !reflect.DeepEqual(b.Campaign.Contract, original.Campaign.Contract) {
					t.Fatal("test-kit alteration lost its label or changed the captured profile")
				}
				if mode == "missing-phase" && b.Phase == "completed-goal" {
					continue
				}
				roots = append(roots, f.Root)
			}
			if mode == "missing-source" {
				sources = nil
			}
			q := Qualify(roots, sources, original.Campaign.ID, original.Campaign.ID)
			want := "not_completed"
			if mode == "product" || mode == "profile-input" {
				want = "fail"
			}
			if strings.HasPrefix(mode, "missing-") {
				want = "not_completed"
			}
			if q.Verdict.Status != want {
				for _, row := range q.Verdict.Results {
					if row.Status != "pass" {
						t.Errorf("%s: %+v", mode, row)
					}
				}
				t.Fatalf("qualification=%s want %s", q.Verdict.Status, want)
			}
			if mode == "profile-input" {
				found := false
				for _, row := range q.Verdict.Results {
					if row.Status == "fail" && row.Reason == "profile does not match candidate kit assets" {
						found = true
					}
				}
				if !found {
					t.Fatalf("changed profile input escaped candidate binding: %+v", q.Verdict.Results)
				}
				return
			}
			if mode == "product" {
				found := false
				for _, d := range q.Differences {
					if d.Classification == "product-or-build-asset-changed" && reflect.DeepEqual(d.Changed, []string{"runtime.sh"}) {
						found = true
					}
				}
				if !found {
					t.Fatalf("product asset change escaped source comparison: %+v", q.Differences)
				}
				return
			}
			if strings.HasPrefix(mode, "missing-") {
				return
			}
			checkFinalHistory(t, q.Runs[original.Campaign.ID])
			if len(q.Runs) != 1 || q.CodexSends != 18 || q.ClaudeSends != 0 || !reflect.DeepEqual(q.Profiles[original.Campaign.ID], original.Campaign.Contract) {
				t.Fatal("one-run qualification changed counts/profile")
			}
			for _, signal := range []string{"pre-trust-off/startup", "not-signed-in/startup", "startup-prompt/startup", "version-unqualified/startup", "paused-goal/fixture", "paused-goal/resume", "completed-goal/fixture", "completed-goal/item4"} {
				status := "not_completed"
				if signal == "startup-prompt/startup" {
					status = "pass"
				}
				result(t, Report{Verdict: q.Verdict}, "SR-7.2/"+signal, status)
			}
			for _, kind := range startKinds {
				if q.ObservedItem4[kind] {
					t.Fatalf("unobserved rollout absence credited item4 %s", kind)
				}
			}
			result(t, Report{Verdict: q.Verdict}, "goals/independent", "not_completed")
			wantSummary := map[string]DelaySummary{"fresh": {10, 103.778534, 183.46007450000002, 268.091212}, "reuse-codex": {8, 108.013983, 147.726631, 217.591335}, "reuse-claude": {4, 113.322295, 209.881622, 240.071561}, "resume": {3, 95.623353, 160.267575, 240.470441}}
			if !reflect.DeepEqual(q.DelaySummary, wantSummary) || !reflect.DeepEqual(q.Delays, q.Runs[original.Campaign.ID].Delays) || len(q.Sizes) != 1 || q.Sizes[0].Value.Total == nil || *q.Sizes[0].Value.Total != 283686 {
				t.Fatal("qualification changed captured measurements or references")
			}
			classification := "identical-source-tree"
			if mode == "docs-tests" {
				classification = "test-material-and-docs-only"
			}
			found := false
			for _, d := range q.Differences {
				if d.Classification == classification {
					found = true
				}
			}
			if !found {
				t.Fatalf("missing source classification %s: %+v", classification, q.Differences)
			}
			out := filepath.Join(t.TempDir(), "derived")
			if err := WriteQualification(out, q); err != nil {
				t.Fatal(err)
			}
			for _, proof := range q.Sources {
				for _, pair := range [][2]string{{"qualification/source-inventory.json", proof.InventoryRef}, {"qualification/source.diff", proof.DiffRef}, {"qualification/source-tree.records", proof.TreeRef}} {
					before, err := os.ReadFile(filepath.Join(proof.InputRoot, pair[0]))
					if err != nil {
						t.Fatal(err)
					}
					after, err := os.ReadFile(filepath.Join(out, pair[1]))
					if err != nil || !bytes.Equal(before, after) {
						t.Fatal("test-kit source receipt export changed bytes")
					}
				}
			}
			var exported QualificationReport
			var serialized QualificationReport
			wire, err := json.Marshal(q)
			if err != nil {
				t.Fatal(err)
			}
			if err = json.Unmarshal(wire, &serialized); err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(filepath.Join(out, "qualification.json"))
			if err != nil {
				t.Fatal(err)
			}
			if err = json.Unmarshal(raw, &exported); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(exported.Counts, serialized.Counts) || !reflect.DeepEqual(exported.Profiles, serialized.Profiles) || !reflect.DeepEqual(exported.Delays, serialized.Delays) || !reflect.DeepEqual(exported.Runs[original.Campaign.ID].Attempts, serialized.Runs[original.Campaign.ID].Attempts) {
				t.Fatal("whole export changed real history/counts/profile/measurements")
			}
			text, err := os.ReadFile(filepath.Join(out, "release-content.txt"))
			if err != nil || !bytes.Contains(text, []byte("Unpublished readiness qualification handoff\nStatus: not_completed")) || !bytes.Contains(text, []byte("283686 bytes")) {
				t.Fatal("whole release handoff lost captured figures/uncredited absence")
			}
			if mode == "identical" {
				for _, line := range []string{
					"fresh delay: n=10 min=103.779 median=183.460 max=268.091 ms",
					"reuse-codex delay: n=8 min=108.014 median=147.727 max=217.591 ms",
					"reuse-claude delay: n=4 min=113.322 median=209.882 max=240.072 ms",
					"resume delay: n=3 min=95.623 median=160.268 max=240.470 ms",
				} {
					if !strings.Contains("\n"+string(text), "\n"+line+"\n") {
						t.Fatalf("release handoff lost exact captured delay line %q", line)
					}
				}
				duplicate := Qualify(append(append([]string{}, roots...), roots...), sources, original.Campaign.ID, original.Campaign.ID)
				if duplicate.CodexSends != 18 || len(duplicate.Inputs) != 28 || !reflect.DeepEqual(duplicate.Counts, q.Counts) || !reflect.DeepEqual(duplicate.Runs[original.Campaign.ID].Attempts, q.Runs[original.Campaign.ID].Attempts) {
					t.Fatal("duplicate import changed one-run history or charges")
				}
			}
		})
	}
}
