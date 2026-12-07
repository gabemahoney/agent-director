package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/test/claude-live/codexreadiness"
	"github.com/gabemahoney/agent-director/test/claude-live/internal/readinessfix"
	"github.com/gabemahoney/agent-director/test/claude-live/runner"
)

func TestCodexReadinessOfflineCLI(t *testing.T) {
	for _, mode := range []string{"retained", "fail", "not_completed", "pass"} {
		t.Run(mode, func(t *testing.T) {
			status := mode
			if mode == "retained" {
				status = "not_completed"
			}
			f := readinessfix.New(t, "fresh-ordinary")
			b := readinessfix.Decode[codexreadiness.Bundle](f, "raw/readiness.json")
			switch mode {
			case "fail":
				b.Cases[0].Sends[0].Argv = append(b.Cases[0].Sends[0].Argv, "--no-enter")
				var lines []byte
				for _, line := range bytes.Split(bytes.TrimSpace(f.Read("commands.jsonl")), []byte{'\n'}) {
					var c runner.Command
					if err := json.Unmarshal(line, &c); err != nil {
						t.Fatal(err)
					}
					if c.Stdout == b.Cases[0].Sends[0].Stdout {
						c = b.Cases[0].Sends[0]
					}
					raw, err := json.Marshal(c)
					if err != nil {
						t.Fatal(err)
					}
					lines = append(lines, append(raw, '\n')...)
				}
				f.Put("commands.jsonl", lines)
			case "not_completed":
				b.Cases[0].Count = nil
			}
			f.JSON("raw/readiness.json", b)
			f.Reindex()
			if mode == "pass" {
				// Synthetic success exercises exit 0; it earns no live credit.
				f.ModeledObservations()
			}
			roots, complete := []string{f.Root}, "false"
			if mode == "retained" {
				roots, complete = nil, "true"
				for _, capture := range readinessfix.Campaign(t) {
					roots = append(roots, capture.Root)
				}
			}
			out := filepath.Join(t.TempDir(), "derived")
			var stdout, stderr bytes.Buffer
			code := run([]string{"codex-readiness-analyze", "--captures", strings.Join(roots, ","), "--out", out, "--complete=" + complete}, &stdout, &stderr)
			wantCode := 1
			if mode == "pass" {
				wantCode = 0
			}
			var got runner.Verdict
			if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
				t.Fatalf("CLI JSON: %v stderr=%s", err, &stderr)
			}
			if code != wantCode || stderr.Len() != 0 || got.Status != status {
				t.Fatalf("exit=%d verdict=%s stderr=%s", code, got.Status, &stderr)
			}
			want := codexreadiness.Analyze(roots, mode == "retained")
			canonical := func(v any) any {
				b, err := json.Marshal(v)
				if err != nil {
					t.Fatal(err)
				}
				var decoded any
				if err := json.Unmarshal(b, &decoded); err != nil {
					t.Fatal(err)
				}
				return decoded
			}
			if !reflect.DeepEqual(canonical(got), canonical(want.Verdict)) {
				t.Fatal("CLI/callable verdicts differ")
			}
			for _, name := range []string{"verdict.json", "report.json", "measurements.json", "report.txt"} {
				data, err := os.ReadFile(filepath.Join(out, name))
				if err != nil {
					t.Fatal(err)
				}
				if name == "verdict.json" && !reflect.DeepEqual(canonical(json.RawMessage(data)), canonical(got)) {
					t.Fatal("export and stdout disagree")
				}
				if name == "report.txt" && !strings.Contains(string(data), "not full SR-7.2 qualification") {
					t.Fatal("CLI lost scope disclaimer")
				}
			}
			if mode == "retained" {
				// Historical captures retain input proof, but lack rollout observations.
				for signal, expected := range map[string]string{
					"fresh-ordinary/item1":           "not_completed",
					"fresh-ordinary/no-input-prefix": "not_completed",
					"fresh-ordinary/item2":           "pass",
				} {
					found := false
					for _, row := range got.Results {
						found = found || row.SignalID == signal && row.Status == expected
					}
					if !found {
						t.Fatalf("retained CLI signal %s: want %s", signal, expected)
					}
				}
			}
			if mode != "retained" {
				found := false
				for _, row := range got.Results {
					found = found || row.SignalID == "fresh-ordinary/item2" && row.Status == status
				}
				if !found {
					t.Fatal("CLI lost named semantic diagnosis")
				}
			}
		})
	}
}

func TestCodexReadinessQualificationCLI(t *testing.T) {
	for _, mode := range []string{"retained", "not_completed", "fail", "pass"} {
		t.Run(mode, func(t *testing.T) {
			status := mode
			if mode == "retained" {
				status = "not_completed"
			}
			var roots []string
			var sources []string
			var campaign string
			var captures []*readinessfix.Fixture
			if mode == "retained" || mode == "pass" {
				// Real cr-e37i observations, explicitly altered TEST source kits.
				captures = readinessfix.FinalCampaign(t)
				sources = readinessfix.AlteredSources(t, captures, "docs-tests")
				if mode == "pass" {
					// Synthetic success exercises exit 0; it earns no live credit.
					for _, f := range captures {
						f.ModeledObservations()
					}
				}
			} else {
				captures = readinessfix.Campaign(t)
			}
			for _, f := range captures {
				b := readinessfix.Decode[codexreadiness.Bundle](f, "raw/readiness.json")
				campaign = b.Campaign.ID
				if status == "fail" && b.Phase == "fresh-ordinary" {
					m := readinessfix.Decode[runner.Manifest](f, "manifest.json")
					m.Problems = append(m.Problems, runner.Result{SignalID: "observed", Status: "fail", Reason: "controlled observed failure", Expected: "consistent observation", Observed: "contradiction"})
					f.JSON("manifest.json", m)
					f.Reindex()
				}
				roots = append(roots, f.Root)
			}
			out := filepath.Join(t.TempDir(), "derived")
			var stdout, stderr bytes.Buffer
			code := run([]string{"codex-readiness-qualify", "--captures", strings.Join(roots, ","), "--source-kits", strings.Join(sources, ","), "--matrix-campaign", campaign, "--other-campaign", campaign, "--out", out}, &stdout, &stderr)
			var got runner.Verdict
			wantCode := 1
			if mode == "pass" {
				wantCode = 0
			}
			if err := json.Unmarshal(stdout.Bytes(), &got); err != nil || code != wantCode || stderr.Len() != 0 || got.Status != status {
				for _, row := range got.Results {
					if row.Status != "pass" {
						t.Errorf("CLI: %+v", row)
					}
				}
				t.Fatalf("qualification CLI exit=%d verdict=%s stderr=%s err=%v", code, got.Status, &stderr, err)
			}
			want := codexreadiness.Qualify(roots, sources, campaign, campaign)
			directOut := filepath.Join(t.TempDir(), "direct-export")
			if err := codexreadiness.WriteQualification(directOut, want); err != nil {
				t.Fatal(err)
			}
			var serializedWant codexreadiness.QualificationReport
			wire, err := json.Marshal(want)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(wire, &serializedWant); err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(want.Verdict)
			if err != nil {
				t.Fatal(err)
			}
			var decoded runner.Verdict
			if err := json.Unmarshal(encoded, &decoded); err != nil || !reflect.DeepEqual(got, decoded) {
				t.Fatalf("qualification CLI/callable disagreement: %v", err)
			}
			found := false
			for _, row := range got.Results {
				otherStatus := "not_completed"
				if mode == "retained" || mode == "pass" {
					otherStatus = "pass"
				}
				found = found || row.SignalID == "SR-7.2/startup-prompt/startup" && row.Status == otherStatus
			}
			if !found {
				t.Fatal("matrix-only imports invented a required other-case result")
			}
			if mode == "retained" {
				for _, signal := range []string{"items-1-5", "other-cases", "SR-7.2/pre-trust-off/startup", "SR-7.2/not-signed-in/startup", "SR-7.2/version-unqualified/startup", "SR-7.2/paused-goal/fixture", "SR-7.2/paused-goal/resume", "SR-7.2/completed-goal/fixture", "SR-7.2/completed-goal/item4", "SR-7.2/item4/fresh", "SR-7.2/item4/reuse-codex", "SR-7.2/item4/reuse-claude", "SR-7.2/item4/resume", "goals/independent"} {
					found := false
					for _, row := range got.Results {
						found = found || row.SignalID == signal && row.Status == "not_completed"
					}
					if !found {
						t.Fatalf("retained qualification signal %s: want not_completed", signal)
					}
				}
			}
			for _, name := range []string{"qualification.json", "verdict.json", "release-content.txt", "derived-index.json", "runs/" + campaign + "/report.json"} {
				data, err := os.ReadFile(filepath.Join(out, name))
				if err != nil {
					t.Fatal(err)
				}
				direct, err := os.ReadFile(filepath.Join(directOut, name))
				if err != nil || !bytes.Equal(data, direct) {
					t.Fatalf("CLI/direct export differs for %s: %v", name, err)
				}
				size := "283687 bytes"
				if mode == "retained" || mode == "pass" {
					size = "283686 bytes"
				}
				if name == "release-content.txt" && (!strings.Contains(string(data), "Unpublished readiness qualification handoff\nStatus: "+status) || !strings.Contains(string(data), size) || !strings.Contains(string(data), "polling: 250 ms")) {
					t.Fatal("qualification release handoff lost verdict or captured figures")
				}
				if name == "qualification.json" {
					var q codexreadiness.QualificationReport
					if err := json.Unmarshal(data, &q); err != nil || !reflect.DeepEqual(q.Counts, serializedWant.Counts) || !reflect.DeepEqual(q.Profiles, serializedWant.Profiles) || !reflect.DeepEqual(q.Delays, serializedWant.Delays) || !reflect.DeepEqual(q.Runs[campaign].Attempts, serializedWant.Runs[campaign].Attempts) {
						t.Fatalf("CLI export changed callable history/counts/profile/measurements: %v", err)
					}
					if mode == "retained" && (q.CodexSends != 18 || q.ClaudeSends != 0 || len(q.Runs) != 1 || len(q.Sources) != 2) {
						t.Fatal("CLI lost one-campaign qualification/test-kit receipts")
					}
				}
				if name == "verdict.json" {
					var v runner.Verdict
					if err := json.Unmarshal(data, &v); err != nil || !reflect.DeepEqual(v, got) {
						t.Fatalf("CLI verdict file/stdout disagreement: %v", err)
					}
				}
			}
		})
	}
}
