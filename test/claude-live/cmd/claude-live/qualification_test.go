package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/test/claude-live/internal/qualificationfix"
	q "github.com/gabemahoney/agent-director/test/claude-live/qualification"
	"github.com/gabemahoney/agent-director/test/claude-live/runner"
)

func TestQualificationOfflineCommand(t *testing.T) {
	for _, kind := range []string{"missing-scope", "explicit-failure", "missing-capture"} {
		t.Run(kind, func(t *testing.T) {
			f := qualificationfix.New(t, "groups")
			if kind == "explicit-failure" {
				f.Manifest.Problems = append(f.Manifest.Problems, runner.Result{SignalID: "unit-explicit-failure", Status: "fail", Reason: "synthetic command-boundary failure"})
				f.Reindex()
			}
			var stdout, stderr bytes.Buffer
			if kind == "missing-capture" {
				root := filepath.Join(t.TempDir(), "absent")
				code := run([]string{"qualification-analyze", "--evidence", root}, &stdout, &stderr)
				var got runner.Verdict
				if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
					t.Fatal(err)
				}
				want, _ := json.Marshal(q.AnalyzePhase(root))
				actual, _ := json.Marshal(got)
				if code != 1 || stderr.Len() != 0 || !bytes.Equal(actual, want) {
					t.Fatalf("exit=%d stderr=%s stdout=%s", code, &stderr, &stdout)
				}
				return
			}
			ledgerPath := filepath.Join(t.TempDir(), "ledger.json")
			b, _ := json.Marshal(f.Ledger)
			if err := os.WriteFile(ledgerPath, b, 0600); err != nil {
				t.Fatal(err)
			}
			var captures []q.Capture
			var roots []string
			if kind == "explicit-failure" {
				captures = []q.Capture{f.Capture()}
				roots = []string{f.Root}
			}
			want, err := q.AggregateQualification(f.Ledger, captures, nil)
			if err != nil {
				t.Fatal(err)
			}
			out := filepath.Join(t.TempDir(), "export")
			args := []string{"qualification-summary", "--ledger", ledgerPath, "--out", out}
			if len(roots) > 0 {
				args = append(args, "--captures", strings.Join(roots, ","))
			}
			code := run(args, &stdout, &stderr)
			var got q.QualificationSummary
			if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
				t.Fatalf("summary: %v stderr=%s", err, &stderr)
			}
			canonical := func(v any) any { b, _ := json.Marshal(v); var out any; _ = json.Unmarshal(b, &out); return out }
			if code != 1 || stderr.Len() != 0 || !reflect.DeepEqual(canonical(got), canonical(want)) {
				t.Fatalf("CLI/callable differ: exit=%d stderr=%s", code, &stderr)
			}
			wantStatus := "not_completed"
			if kind == "explicit-failure" {
				wantStatus = "fail"
			}
			if got.Status != wantStatus || got.FullStatus == "pass" || got.MeasurementStatus == "pass" {
				t.Fatalf("blanket qualification claim: selected=%s full=%s b3=%s", got.Status, got.FullStatus, got.MeasurementStatus)
			}
			file, err := os.ReadFile(filepath.Join(out, "summary.json"))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(canonical(got), canonical(json.RawMessage(file))) {
				t.Fatal("machine-readable file differs")
			}
			report, err := os.ReadFile(filepath.Join(out, "report.txt"))
			if err != nil {
				t.Fatal(err)
			}
			first := strings.SplitN(string(report), "\n", 2)[0]
			wantLine := strings.ToUpper(want.Status) + " selected=" + want.SelectedStatus + " full=" + want.FullStatus + " b3=" + want.MeasurementStatus
			if first != wantLine {
				t.Fatalf("report scope = %q; want %q", first, wantLine)
			}
		})
	}
}

func TestIsolatedQualificationInitCommand(t *testing.T) {
	for _, authority := range []struct {
		kind  string
		turns int
	}{{q.DeliverySwitchPhase, 6}, {q.StaticWakePhase, 2}} {
		t.Run(authority.kind, func(t *testing.T) {
			for _, tc := range []struct {
				name  string
				extra []string
			}{
				{"isolated", nil}, {"selection", []string{"--phase", "groups"}},
				{"ci", []string{"--ci-turns", "1"}}, {"ci-capture", []string{"--ci-capture", "/synthetic/ci"}},
				{"prior", []string{"--prior-ledger", "/synthetic/prior"}},
				{"rerun", []string{"--allowance", "1"}}, {"dialogs", []string{"--dialog-cases", "D1"}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					path := filepath.Join(t.TempDir(), "ledger.json")
					args := []string{"qualification-init", "--kind", authority.kind, "--phase", authority.kind, "--ci-turns", "0", "--ledger", path, "--qualification-id", "synthetic", "--attempt", "once", "--candidate", "candidate", "--product", "product", "--provider", "provider", "--kit-id", "kit"}
					args = append(args, tc.extra...)
					var out, errout bytes.Buffer
					code := run(args, &out, &errout)
					if tc.extra == nil {
						if code != 0 || out.Len() != 0 || errout.Len() != 0 {
							t.Fatalf("init: %d %s %s", code, &out, &errout)
						}
						l, err := q.LoadLedger(path)
						if err != nil || l.Kind != authority.kind || !reflect.DeepEqual(l.Selected, []string{authority.kind}) || l.Allowances["once"] != authority.turns || l.Signals != (q.SignalCharge{}) || l.Prior != nil {
							t.Fatalf("persisted authority: %+v %v", l, err)
						}
						before, _ := os.ReadFile(path)
						if run(args, &out, &errout) == 0 {
							t.Fatal("existing ledger overwritten")
						}
						after, _ := os.ReadFile(path)
						if !bytes.Equal(before, after) {
							t.Fatal("second init changed ledger")
						}
					} else {
						if code != 2 || out.Len() != 0 || errout.Len() == 0 {
							t.Fatalf("bad flags: %d %s %s", code, &out, &errout)
						}
						if _, err := os.Stat(path); !os.IsNotExist(err) {
							t.Fatalf("bad flags wrote ledger: %v", err)
						}
					}
				})
			}
		})
	}
}
