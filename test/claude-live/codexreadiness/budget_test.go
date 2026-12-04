package codexreadiness

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/test/claude-live/runner"
)

func TestCodexReadinessBudgetRefusals(t *testing.T) {
	// Independent case names keep a registry omission from shrinking this budget.
	planned := []string{
		"fresh-ordinary", "fresh-separate-enter", "fresh-immediate",
		"reuse-codex-ordinary", "reuse-codex-separate-enter", "reuse-codex-immediate",
		"reuse-claude-ordinary", "reuse-claude-separate-enter", "reuse-claude-immediate",
		"resume-ordinary", "resume-separate-enter", "resume-immediate",
	}
	for _, tc := range []struct {
		name                            string
		planned, waiting, repair, total int
		caseID, share, agent, refusal   string
	}{
		{"planned cap", 12, 0, 0, 12, "fresh-ordinary", "planned", "codex", "invalid cumulative prompt-capable send counts"},
		{"waiting cap", 0, 1, 0, 1, "fresh-waiting-path", "waiting", "codex", "invalid cumulative prompt-capable send counts"},
		{"repair cap", 1, 0, 5, 6, "fresh-ordinary", "repair", "codex", "invalid cumulative prompt-capable send counts"},
		{"overall cap", 12, 1, 5, 18, "fresh-ordinary", "repair", "codex", "invalid cumulative prompt-capable send counts"},
		{"Claude forbidden", 0, 0, 0, 0, "fresh-ordinary", "planned", "claude", "Claude prompt budget is zero"},
		{"planned replay", 1, 0, 0, 1, "fresh-ordinary", "planned", "codex", "planned case charged more than once or outside matrix"},
		{"repair needs prior send", 0, 0, 0, 0, "fresh-ordinary", "repair", "codex", "repair share requires a previously charged matrix case"},
		{"waiting share restricted", 0, 0, 0, 0, "fresh-ordinary", "waiting", "codex", "waiting share used for another case"},
		{"unplanned share", 0, 0, 0, 0, "fresh-ordinary", "calibration", "codex", "unplanned prompt refused"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := Campaign{ID: "budget-campaign", Root: t.TempDir()}
			path := filepath.Join(c.Root, "counts.json")
			if err := writeJSON(path, Counts{Schema: Schema, Campaign: c.ID}); err != nil {
				t.Fatal(err)
			}
			now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
			var history []Charge
			for _, id := range planned[:tc.planned] {
				history = append(history, Charge{Case: id, Share: "planned"})
			}
			for i := 0; i < tc.waiting; i++ {
				history = append(history, Charge{Case: "fresh-waiting-path", Share: "waiting"})
			}
			for i := 0; i < tc.repair; i++ {
				history = append(history, Charge{Case: "fresh-ordinary", Share: "repair"})
			}
			for i, charge := range history {
				if _, _, err := ChargeSend(c, charge.Case, fmt.Sprintf("attempt-%d", i), charge.Share, "codex", now); err != nil {
					t.Fatalf("charge %d within budget: %v", i, err)
				}
			}
			before, err := LoadCounts(c)
			if err != nil {
				t.Fatal(err)
			}
			if got, want := [5]int{before.Planned, before.Waiting, before.Repair, before.Codex, before.Claude}, [5]int{tc.planned, tc.waiting, tc.repair, tc.total, 0}; got != want {
				t.Fatalf("counts at boundary = %v, want %v", got, want)
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			_, charge, err := ChargeSend(c, tc.caseID, "next-attempt", tc.share, tc.agent, now)
			if err == nil || err.Error() != tc.refusal {
				t.Fatalf("refusal = %v, want %q", err, tc.refusal)
			}
			if charge != (Charge{}) {
				t.Errorf("refused send returned a charge: %+v", charge)
			}
			after, err := LoadCounts(Campaign{ID: c.ID, Root: c.Root})
			if err != nil || !reflect.DeepEqual(after, before) {
				t.Fatalf("refusal changed persisted counts: %+v, error %v; want %+v", after, err, before)
			}
			afterRaw, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(afterRaw, raw) {
				t.Fatalf("refusal rewrote counts.json: %v", err)
			}
		})
	}
}

func TestCodexReadinessBudgetSendBoundary(t *testing.T) {
	c := Campaign{ID: "budget-campaign", Root: t.TempDir()}
	if err := writeJSON(filepath.Join(c.Root, "counts.json"), Counts{Schema: Schema, Campaign: c.ID}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	previous := Counts{Schema: Schema, Campaign: c.ID}
	// Exercise only accounting at the existing command seam. c3 owns the
	// phase-level choice of counted sends, pause/lifecycle controls and refusal.
	for _, step := range []struct {
		name, caseID, role, attempt, text, share string
		repair, noEnter, counted, wantErr        bool
		exit                                     int
		response                                 string
		want                                     [5]int
	}{
		{"separate text", "fresh-separate-enter", "matrix", "separate-1", "birch", "", false, true, false, false, 0, `{}`, [5]int{0, 0, 0, 0, 0}},
		{"separate Enter", "fresh-separate-enter", "matrix", "separate-1", "", "planned", false, false, true, false, 0, `{}`, [5]int{1, 0, 0, 1, 0}},
		{"send error", "fresh-ordinary", "matrix", "ordinary-1", "birch", "planned", false, false, true, true, 1, `{"err_name":"ErrTmuxSendKeys"}`, [5]int{2, 0, 0, 2, 0}},
		{"uncertain repair", "fresh-ordinary", "matrix", "ordinary-2", "birch", "repair", true, false, true, false, 1, `{"err_name":"ErrSubmissionUnconfirmed","err_details":{"keys_sent":true,"submission_confirmed":false}}`, [5]int{2, 0, 1, 3, 0}},
		{"unissued repair partner", "resume-ordinary", "matrix", "ordinary-2", "recall", "planned", true, false, true, false, 0, `{}`, [5]int{3, 0, 1, 4, 0}},
		{"planned waiting", "fresh-waiting-path", "planned-waiting", "waiting-1", "birch", "waiting", false, false, true, false, 0, `{}`, [5]int{3, 1, 1, 5, 0}},
		{"zero-turn text", "zero-turn-concurrent", "concurrent", "concurrent-1", "birch", "", false, true, false, false, 0, `{}`, [5]int{3, 1, 1, 5, 0}},
	} {
		if !t.Run(step.name, func(t *testing.T) {
			evidence, err := runner.NewEvidence(filepath.Join(t.TempDir(), "capture"))
			if err != nil {
				t.Fatal(err)
			}
			item := Case{ID: step.caseID, Role: step.role}
			var atDispatch Counts
			calls := 0
			commands := &runner.Commands{Evidence: evidence, Now: func() time.Time { return now }}
			commands.Execute = func(_ context.Context, _ []string, _ []string, out, errout io.Writer) (int, error) {
				calls++
				atDispatch, err = LoadCounts(Campaign{ID: c.ID, Root: c.Root})
				if err != nil {
					t.Fatal(err)
				}
				if got := [5]int{atDispatch.Planned, atDispatch.Waiting, atDispatch.Repair, atDispatch.Codex, atDispatch.Claude}; got != step.want {
					t.Fatalf("persisted pre-send counts = %v, want %v", got, step.want)
				}
				if step.exit != 0 {
					out = errout
				}
				_, writeErr := io.WriteString(out, step.response)
				return step.exit, writeErr
			}
			r := &runner.Run{Home: filepath.Join(c.Root, "unused-home"), Evidence: evidence, Commands: commands, Now: commands.Now}
			e := exercise{r: r, c: Campaign{ID: c.ID, Root: c.Root}, o: Options{Attempt: step.attempt, Repair: step.repair}, b: &Bundle{}}
			err = e.send(context.Background(), &item, "budget", "owned-id", step.text, false, step.noEnter, step.counted)
			if (err != nil) != step.wantErr {
				t.Errorf("send error = %v, want error %t", err, step.wantErr)
			}
			if calls != 1 || len(item.Sends) != 1 {
				t.Fatalf("issued %d commands, recorded %d; want one", calls, len(item.Sends))
			}
			want := Counts{Schema: Schema, Campaign: c.ID, Planned: step.want[0], Waiting: step.want[1], Repair: step.want[2], Codex: step.want[3], Charges: append([]Charge(nil), previous.Charges...)}
			if step.counted {
				if item.Count == nil || item.Count.ID == "" {
					t.Fatal("issued prompt-capable send has no charge")
				}
				wantCharge := Charge{ID: item.Count.ID, Case: step.caseID, Attempt: step.attempt, Share: step.share, At: now}
				if *item.Count != wantCharge {
					t.Errorf("charge = %+v, want %+v", *item.Count, wantCharge)
				}
				for _, old := range previous.Charges {
					if old.ID == item.Count.ID {
						t.Errorf("issued send reused charge ID %q", old.ID)
					}
				}
				want.Charges = append(want.Charges, wantCharge)
			} else if item.Count != nil {
				t.Errorf("no_enter text received a charge: %+v", item.Count)
			}
			after, err := LoadCounts(Campaign{ID: c.ID, Root: c.Root})
			if err != nil || !reflect.DeepEqual(after, want) || !reflect.DeepEqual(atDispatch, want) {
				t.Fatalf("counts before result = %+v, after = %+v, error %v; want %+v", atDispatch, after, err, want)
			}
			previous = after
		}) {
			return
		}
	}
}

func TestCodexReadinessBudgetInvalidPersistence(t *testing.T) {
	for _, tc := range []struct {
		name, contents string
	}{
		{"missing", ""},
		{"truncated", `{"schema":1,"campaign":"budget-campaign",`},
		{"foreign campaign", `{"schema":1,"campaign":"other-campaign"}`},
		{"lost history", `{"schema":1,"campaign":"budget-campaign","planned":1,"codex":1}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := Campaign{ID: "budget-campaign", Root: t.TempDir()}
			path := filepath.Join(c.Root, "counts.json")
			if tc.contents != "" {
				if err := os.WriteFile(path, []byte(tc.contents), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := LoadCounts(c); err == nil {
				t.Fatal("invalid persisted counter was accepted")
			}
			_, charge, err := ChargeSend(c, "fresh-ordinary", "next-attempt", "planned", "codex", time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC))
			if err == nil || charge != (Charge{}) {
				t.Fatalf("invalid counter authorized a charge: %+v, error %v", charge, err)
			}
			raw, err := os.ReadFile(path)
			if tc.contents == "" {
				if !os.IsNotExist(err) {
					t.Fatalf("missing counter was recreated: %q, error %v", raw, err)
				}
			} else if err != nil || string(raw) != tc.contents {
				t.Fatalf("invalid counter was rewritten: %q, error %v", raw, err)
			}
		})
	}
}
