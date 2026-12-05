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
	for _, status := range []string{"pass", "fail", "not_completed"} {
		t.Run(status, func(t *testing.T) {
			f := readinessfix.New(t, "fresh-ordinary")
			b := readinessfix.Decode[codexreadiness.Bundle](f, "raw/readiness.json")
			switch status {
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
			roots, complete := []string{f.Root}, "false"
			if status == "pass" {
				roots, complete = nil, "true"
				for _, capture := range readinessfix.Campaign(t) {
					roots = append(roots, capture.Root)
				}
			}
			out := filepath.Join(t.TempDir(), "derived")
			var stdout, stderr bytes.Buffer
			code := run([]string{"codex-readiness-analyze", "--captures", strings.Join(roots, ","), "--out", out, "--complete=" + complete}, &stdout, &stderr)
			wantCode := 1
			if status == "pass" {
				wantCode = 0
			}
			var got runner.Verdict
			if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
				t.Fatalf("CLI JSON: %v stderr=%s", err, &stderr)
			}
			if code != wantCode || stderr.Len() != 0 || got.Status != status {
				t.Fatalf("exit=%d verdict=%s stderr=%s", code, got.Status, &stderr)
			}
			want := codexreadiness.Analyze(roots, status == "pass")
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
			if status != "pass" {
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
	for _, status := range []string{"pass", "not_completed", "fail"} {
		t.Run(status, func(t *testing.T) {
			var roots []string
			var sources []string
			var campaign string
			var captures []*readinessfix.Fixture
			if status == "pass" {
				// Real cr-e37i observations, explicitly altered TEST source kits.
				captures = readinessfix.FinalCampaign(t)
				sources = readinessfix.AlteredSources(t, captures, "docs-tests")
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
			if status == "pass" {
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
				if status == "pass" {
					otherStatus = "pass"
				}
				found = found || row.SignalID == "SR-7.2/startup-prompt/startup" && row.Status == otherStatus
			}
			if !found {
				t.Fatal("matrix-only imports invented a required other-case result")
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
				if status == "pass" {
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
					if status == "pass" && (q.CodexSends != 18 || q.ClaudeSends != 0 || len(q.Runs) != 1 || len(q.Sources) != 2) {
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
