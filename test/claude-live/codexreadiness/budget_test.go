package codexreadiness

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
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
		name                          string
		used                          [8]int // planned, waiting, repair, startup, paused, complete, Codex, Claude
		caseID, share, agent, refusal string
	}{
		{"planned cap", [8]int{12, 0, 0, 0, 0, 0, 12, 0}, "fresh-ordinary", "planned", "codex", "invalid cumulative prompt-capable send counts"},
		{"waiting cap", [8]int{0, 1, 0, 0, 0, 0, 1, 0}, "fresh-waiting-path", "waiting", "codex", "invalid cumulative prompt-capable send counts"},
		{"repair cap", [8]int{1, 0, 5, 0, 0, 0, 6, 0}, "fresh-ordinary", "repair", "codex", "invalid cumulative prompt-capable send counts"},
		{"overall cap", [8]int{12, 1, 5, 0, 0, 0, 18, 0}, "fresh-ordinary", "repair", "codex", "invalid cumulative prompt-capable send counts"},
		{"Claude forbidden", [8]int{}, "fresh-ordinary", "planned", "claude", "Claude prompt budget is zero"},
		{"planned replay", [8]int{1, 0, 0, 0, 0, 0, 1, 0}, "fresh-ordinary", "planned", "codex", "planned case charged more than once or outside matrix"},
		{"repair needs prior send", [8]int{}, "fresh-ordinary", "repair", "codex", "repair share requires a previously charged matrix case"},
		{"waiting share restricted", [8]int{}, "fresh-ordinary", "waiting", "codex", "waiting share used for another case"},
		{"unplanned share", [8]int{}, "fresh-ordinary", "calibration", "codex", "unplanned prompt refused"},
		{"startup cap with other shares unused", [8]int{0, 0, 0, 1, 0, 0, 1, 0}, "startup-prompt", "startup", "codex", "invalid cumulative prompt-capable send counts"},
		{"paused cap with other shares unused", [8]int{0, 0, 0, 0, 1, 0, 1, 0}, "paused-goal-fixture", "paused-goal", "codex", "invalid cumulative prompt-capable send counts"},
		{"complete cap with other shares unused", [8]int{0, 0, 0, 0, 0, 1, 1, 0}, "completed-goal-fixture", "completed-goal", "codex", "invalid cumulative prompt-capable send counts"},
		{"Task 2 overall cap", [8]int{0, 0, 0, 1, 1, 1, 3, 0}, "startup-prompt", "startup", "codex", "invalid cumulative prompt-capable send counts"},
		{"combined allowances", [8]int{12, 1, 3, 1, 1, 0, 18, 0}, "completed-goal-fixture", "completed-goal", "codex", "invalid cumulative prompt-capable send counts"},
		{"Task 1 cannot borrow Task 2", [8]int{12, 1, 4, 1, 0, 0, 18, 0}, "fresh-ordinary", "repair", "codex", "invalid cumulative prompt-capable send counts"},
		{"startup cannot borrow paused share", [8]int{0, 0, 0, 1, 0, 0, 1, 0}, "startup-prompt", "paused-goal", "codex", "Task 2 share used for another case"},
		{"paused cannot borrow complete share", [8]int{0, 0, 0, 0, 1, 0, 1, 0}, "paused-goal-fixture", "completed-goal", "codex", "Task 2 share used for another case"},
		{"complete cannot borrow startup share", [8]int{0, 0, 0, 0, 0, 1, 1, 0}, "completed-goal-fixture", "startup", "codex", "Task 2 share used for another case"},
		{"Task 2 cannot borrow planned", [8]int{}, "startup-prompt", "planned", "codex", "planned case charged more than once or outside matrix"},
		{"Task 2 cannot borrow waiting", [8]int{}, "paused-goal-fixture", "waiting", "codex", "waiting share used for another case"},
		{"Task 2 cannot borrow repair", [8]int{}, "completed-goal-fixture", "repair", "codex", "repair share requires a previously charged matrix case"},
		{"no Task 2 contingency", [8]int{0, 0, 0, 1, 0, 0, 1, 0}, "startup-prompt", "contingency", "codex", "unplanned prompt refused"},
		{"startup Claude forbidden", [8]int{}, "startup-prompt", "startup", "claude", "Claude prompt budget is zero"},
		{"paused Claude forbidden", [8]int{}, "paused-goal-fixture", "paused-goal", "claude", "Claude prompt budget is zero"},
		{"complete Claude forbidden", [8]int{}, "completed-goal-fixture", "completed-goal", "claude", "Claude prompt budget is zero"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := Campaign{ID: "budget-campaign", Root: t.TempDir()}
			path := filepath.Join(c.Root, "counts.json")
			if err := writeJSON(path, Counts{Schema: Schema, Campaign: c.ID}); err != nil {
				t.Fatal(err)
			}
			now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
			var history []Charge
			for _, id := range planned[:tc.used[0]] {
				history = append(history, Charge{Case: id, Share: "planned"})
			}
			for i := 0; i < tc.used[1]; i++ {
				history = append(history, Charge{Case: "fresh-waiting-path", Share: "waiting"})
			}
			for i := 0; i < tc.used[2]; i++ {
				history = append(history, Charge{Case: "fresh-ordinary", Share: "repair"})
			}
			for i, charge := range []Charge{
				{Case: "startup-prompt", Share: "startup"},
				{Case: "paused-goal-fixture", Share: "paused-goal"},
				{Case: "completed-goal-fixture", Share: "completed-goal"},
			} {
				if tc.used[3+i] == 1 {
					history = append(history, charge)
				}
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
			if got := [8]int{before.Planned, before.Waiting, before.Repair, before.Startup, before.Paused, before.Complete, before.Codex, before.Claude}; got != tc.used {
				t.Fatalf("counts at boundary = %v, want %v", got, tc.used)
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

	for _, operation := range []struct {
		phase, caseID, role, share string
		want                       [8]int
	}{
		{"startup-prompt", "startup-prompt", "startup", "startup", [8]int{1, 0, 0, 1, 0, 0, 2, 0}},
		{"paused-goal", "paused-goal-fixture", "goal-fixture", "paused-goal", [8]int{1, 0, 0, 0, 1, 0, 2, 0}},
		{"completed-goal", "completed-goal-fixture", "goal-fixture", "completed-goal", [8]int{1, 0, 0, 0, 0, 1, 2, 0}},
	} {
		for _, result := range []struct {
			name, response string
			exit           int
			wantErr        bool
		}{
			{"success", `{}`, 0, false},
			{"error", `{"err_name":"ErrTmuxSendKeys"}`, 1, true},
			{"uncertain", `{"err_name":"ErrSubmissionUnconfirmed","err_details":{"keys_sent":true,"submission_confirmed":false}}`, 1, false},
		} {
			t.Run(operation.phase+"/"+result.name, func(t *testing.T) {
				c := Campaign{ID: "budget-campaign", Root: t.TempDir()}
				c.Home = filepath.Join(c.Root, "home")
				c.CWD, c.CodexHome = c.Root, filepath.Join(c.Home, ".codex")
				if err := os.MkdirAll(c.CodexHome, 0700); err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(c.Root, "counts.json")
				if err := writeJSON(path, Counts{Schema: Schema, Campaign: c.ID}); err != nil {
					t.Fatal(err)
				}
				if _, _, err := ChargeSend(c, "fresh-ordinary", "Task-1", "planned", "codex", now); err != nil {
					t.Fatal(err)
				}
				before, err := LoadCounts(c)
				if err != nil {
					t.Fatal(err)
				}
				evidence, err := runner.NewEvidence(filepath.Join(t.TempDir(), "capture"))
				if err != nil {
					t.Fatal(err)
				}
				r := &runner.Run{Home: c.Home, Kit: filepath.Join(c.Root, "kit"), Evidence: evidence, Now: func() time.Time { return now }}
				r.Manifest.RunID = "budget"
				// The startup poller is stopped by cancellation, without wall sleeps
				// or a simulated store. A successful launch receipt then stops at
				// the genuinely absent identity; only issuance is exercised here.
				r.Sleep = func(ctx context.Context, _ time.Duration) error {
					<-ctx.Done()
					return ctx.Err()
				}
				if operation.role == "startup" {
					oracle, err := os.ReadFile("startup-states-050aee2d.txt")
					if err != nil {
						t.Fatal(err)
					}
					oracleDir := filepath.Join(r.Kit, "readiness/base-050aee2d")
					if err := os.MkdirAll(oracleDir, 0700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(oracleDir, "usage.md"), oracle, 0600); err != nil {
						t.Fatal(err)
					}
				}
				calls := 0
				var atDispatch Counts
				r.Commands = &runner.Commands{Evidence: evidence, Now: r.Now}
				r.Commands.Execute = func(_ context.Context, argv, _ []string, out, errout io.Writer) (int, error) {
					switch argv[1] {
					case "make-template":
						dir := filepath.Join(c.Home, ".config/agent-director/templates")
						if err := os.MkdirAll(dir, 0700); err != nil {
							return 1, err
						}
						return 0, os.WriteFile(filepath.Join(dir, "live-budget-startup-prompt.toml"), []byte(strings.Join(argv, "\n")), 0600)
					case "status":
						_, err := io.WriteString(out, `{}`)
						return 0, err
					case "spawn", "send-keys":
						calls++
						atDispatch, err = LoadCounts(Campaign{ID: c.ID, Root: c.Root})
						if err != nil {
							t.Fatal(err)
						}
						if got := [8]int{atDispatch.Planned, atDispatch.Waiting, atDispatch.Repair, atDispatch.Startup, atDispatch.Paused, atDispatch.Complete, atDispatch.Codex, atDispatch.Claude}; got != operation.want {
							t.Fatalf("persisted pre-issue counts = %v, want %v", got, operation.want)
						}
						if result.exit != 0 {
							out = errout
						}
						_, err := io.WriteString(out, result.response)
						return result.exit, err
					default:
						t.Fatalf("unexpected command at budget boundary: %v", argv)
						return 1, nil
					}
				}
				for _, repair := range []bool{false, true} {
					if repair {
						fresh, err := runner.NewEvidence(filepath.Join(t.TempDir(), "repair-capture"))
						if err != nil {
							t.Fatal(err)
						}
						r.Evidence, r.Commands.Evidence = fresh, fresh
					}
					calls = 0
					e := exercise{r: r, c: c, o: Options{Phase: operation.phase, Attempt: "selected-first", Repair: repair}, b: &Bundle{}}
					e.goalEnvironment = goalEnvironmentFixture{home: c.Home, codexHome: c.CodexHome, socket: r.Socket}
					if repair {
						e.o.Attempt = "fresh-repair-selection"
					}
					item := Case{ID: operation.caseID, Role: operation.role}
					if operation.role == "startup" {
						if repair {
							raw, err := os.ReadFile(path)
							if err != nil {
								t.Fatal(err)
							}
							r.Commands.Execute = func(_ context.Context, argv, _ []string, _, _ io.Writer) (int, error) {
								calls++
								t.Errorf("startup repair issued a command: %v", argv)
								return 1, nil
							}
							err = e.startup(context.Background())
							if !errors.Is(err, os.ErrNotExist) || !strings.HasPrefix(err.Error(), "contingency requires a recorded original charged fixture attempt: ") || calls != 0 || len(e.b.Cases) != 0 || item.Count != nil || len(item.Sends) != 0 || len(item.Start.Argv) != 0 {
								t.Fatalf("startup repair admission: error %v, recorded %d cases; want pre-launch refusal and no case", err, len(e.b.Cases))
							}
							afterRaw, err := os.ReadFile(path)
							if err != nil || !bytes.Equal(afterRaw, raw) {
								t.Fatalf("startup repair changed persisted counts: %v", err)
							}
							continue
						}
						err = e.startup(context.Background())
						if len(e.b.Cases) != 1 {
							t.Fatalf("startup recorded %d cases, want one", len(e.b.Cases))
						}
						item = e.b.Cases[0]
					} else {
						err = e.send(context.Background(), &item, "budget", "owned-id", "birch", false, false, true)
					}
					if repair {
						refused := err != nil && err.Error() == "invalid cumulative prompt-capable send counts"
						if operation.phase == "paused-goal" {
							refused = errors.Is(err, os.ErrNotExist) && strings.HasPrefix(err.Error(), "contingency requires a recorded original charged fixture attempt: ")
						}
						if !refused || calls != 0 || len(e.b.Cases) != 0 || item.Count != nil || len(item.Sends) != 0 || len(item.Start.Argv) != 0 {
							t.Fatalf("used-share repair: error %v, issued %d, charge %+v", err, calls, item.Count)
						}
					} else {
						if operation.role == "startup" {
							if err == nil {
								t.Fatal("startup unexpectedly passed without an identity")
							}
						} else if (err != nil) != result.wantErr {
							t.Fatalf("send error = %v, want error %t", err, result.wantErr)
						}
						if calls != 1 || item.Count == nil || item.Count.ID == "" || item.Count.ID == before.Charges[0].ID {
							t.Fatalf("issued %d commands, charge %+v; want one fresh charge", calls, item.Count)
						}
						wantCharge := Charge{ID: item.Count.ID, Case: operation.caseID, Attempt: "selected-first", Share: operation.share, At: now}
						want := Counts{Schema: Schema, Campaign: c.ID, Planned: 1, Startup: operation.want[3], Paused: operation.want[4], Complete: operation.want[5], Codex: 2, Charges: append(before.Charges[:1:1], wantCharge)}
						if *item.Count != wantCharge || !reflect.DeepEqual(atDispatch, want) {
							t.Fatalf("charge %+v, pre-issue counts %+v; want %+v", item.Count, atDispatch, want)
						}
					}
					after, err := LoadCounts(Campaign{ID: c.ID, Root: c.Root})
					if err != nil || !reflect.DeepEqual(after, atDispatch) {
						t.Fatalf("issued count lost across reload/repair: %+v, error %v; want %+v", after, err, atDispatch)
					}
				}
			})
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
		{"startup lost history", `{"schema":1,"campaign":"budget-campaign","startup_prompt":1,"codex":1}`},
		{"paused lost history", `{"schema":1,"campaign":"budget-campaign","paused_goal_prompt":1,"codex":1}`},
		{"complete lost history", `{"schema":1,"campaign":"budget-campaign","completed_goal_prompt":1,"codex":1}`},
		{"startup history mismatch", `{"schema":1,"campaign":"budget-campaign","startup_prompt":1,"codex":1,"charges":[{"id":"issued","case":"paused-goal-fixture","attempt":"earlier-phase","share":"paused-goal","at":"2026-11-17T12:00:00Z"}]}`},
		{"paused history mismatch", `{"schema":1,"campaign":"budget-campaign","paused_goal_prompt":1,"codex":1,"charges":[{"id":"issued","case":"completed-goal-fixture","attempt":"earlier-phase","share":"completed-goal","at":"2026-11-17T12:00:00Z"}]}`},
		{"complete history mismatch", `{"schema":1,"campaign":"budget-campaign","completed_goal_prompt":1,"codex":1,"charges":[{"id":"issued","case":"startup-prompt","attempt":"earlier-phase","share":"startup","at":"2026-11-17T12:00:00Z"}]}`},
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
