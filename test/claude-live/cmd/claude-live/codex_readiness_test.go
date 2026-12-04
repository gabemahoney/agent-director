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
