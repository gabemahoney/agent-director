package codexreadiness

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/test/claude-live/runner"
)

func TestCodexReadinessCompleteAndSelectedScope(t *testing.T) {
	var roots []string
	for _, p := range Registry() {
		if p.ID == "cleanup" || p.ID == "waiting-path" {
			continue
		}
		f := specimenFor(t, p.ID)
		if _, err := Load(f.Root); err != nil {
			t.Fatalf("%s load: %v", p.ID, err)
		}
		roots = append(roots, f.Root)
	}
	r := Analyze(roots, true)
	requireStatus(t, r, "pass")
	if r.Scope != "SR-7.2-items-1-5-only" || !r.PendingObserved || !r.WaitingObserved || r.PlannedWaiting || !r.ConcurrentObserved || len(r.ValidSizeCaptures) != 1 || r.Counts.Codex != 12 {
		t.Fatalf("wrong complete scope/observations: %+v", r)
	}
	for _, kind := range []string{"fresh", "resume", "reuse-codex", "reuse-claude"} {
		c := r.Coverage[kind]
		if !c.Immediate || !c.Ordinary || !c.SeparateEnter || !c.NoInput || !c.Lifecycle || c.StartCommand == "" || c.SendCommand == "" {
			t.Fatalf("%s coverage: %+v", kind, c)
		}
	}
	selected := Analyze(roots[:1], false)
	requireStatus(t, selected, "pass")
	if selected.Scope != "selected-phases" {
		t.Fatal(selected.Scope)
	}
	result(t, selected, "fresh-ordinary/resume-ordinary/item2", "pass")
	requireStatus(t, Analyze(roots[:1], true), "not_completed")
	duplicate := Analyze(append(roots, roots...), true)
	if len(duplicate.Sources) != len(r.Sources) || len(duplicate.Delays) != len(r.Delays) || duplicate.Counts.Codex != 12 {
		t.Fatal("duplicate imports added observations or charges")
	}
	for left, right := 0, len(roots)-1; left < right; left, right = left+1, right-1 {
		roots[left], roots[right] = roots[right], roots[left]
	}
	// CR-4: the unobserved zero-turn import precedes its immediate witness.
	requireStatus(t, Analyze(roots, true), "pass")
}

func TestCodexReadinessSemanticControls(t *testing.T) {
	for _, tc := range []struct {
		name, phase, suffix, status, reason string
		change                              func(*specimen, *Case)
	}{
		{"duplicate-with-missing-count", "fresh-ordinary", "item2", "fail", "first input was duplicated, split, truncated or joined", func(f *specimen, c *Case) {
			c.Count = nil
			duplicateInput(f, c)
		}},
		{"duplicate-with-missing-working", "fresh-ordinary", "item2", "fail", "first input was duplicated, split, truncated or joined", func(f *specimen, c *Case) {
			c.Samples = c.Samples[:2]
			duplicateInput(f, c)
		}},
		{"duplicate-with-collection-gap", "fresh-ordinary", "item2", "fail", "first input was duplicated, split, truncated or joined", func(f *specimen, c *Case) {
			c.After.Errors = []string{"interim collection interrupted"}
			duplicateInput(f, c)
		}},
		{"missing-after-text", "fresh-separate-enter", "no-enter-boundary", "not_completed", "required evidence unavailable", func(_ *specimen, c *Case) {
			c.AfterText = nil
		}},
		{"after-text-submission", "fresh-separate-enter", "no-enter-boundary", "fail", "unexpected user message in zero-input boundary", func(f *specimen, c *Case) {
			cap := c.After
			cap.Started, cap.Ended = c.AfterText.Started, c.AfterText.Ended
			c.AfterText = &cap
		}},
		{"after-text-too-late", "fresh-separate-enter", "no-enter-boundary", "fail", "no-enter capture is outside the text/Enter boundary", func(_ *specimen, c *Case) {
			c.AfterText.Ended = c.After.Ended
		}},
		{"no-input-submit", "fresh-ordinary", "item1", "fail", "input appeared inside no-input prefix", func(f *specimen, c *Case) {
			f.trail(c, func(events []TrailEvent) []TrailEvent {
				events[0].Trigger = "UserPromptSubmit"
				return events
			})
		}},
		{"missing-move", "fresh-ordinary", "item1", "not_completed", "required evidence unavailable", func(f *specimen, c *Case) {
			f.trail(c, func(events []TrailEvent) []TrailEvent {
				events[0].Cause = "other"
				return events
			})
		}},
		{"wrong-state", "fresh-ordinary", "states", "fail", "observed state contradicts the no-input/turn contract", func(_ *specimen, c *Case) {
			c.Samples[0].State = "working"
		}},
		{"wrong-no-enter-result", "fresh-separate-enter", "item2", "fail", "send result violates tested-release path profile", func(f *specimen, c *Case) {
			f.Put(c.Sends[0].Stdout, []byte("{\"accepted\":true}\n"))
		}},
		{"missing-result-invalid-form", "fresh-ordinary", "item2", "fail", "send form/allow_pending differs from assigned case", func(f *specimen, c *Case) {
			if err := os.Remove(filepath.Join(f.Root, c.Sends[0].Stdout)); err != nil {
				t.Fatal(err)
			}
			c.Sends[0].Argv = append(c.Sends[0].Argv, "--no-enter")
		}},
		{"missing-route-bad-result", "fresh-ordinary", "item2", "fail", "send result violates tested-release path profile", func(f *specimen, c *Case) {
			f.trail(c, func(events []TrailEvent) []TrailEvent {
				return events[:1]
			})
			f.Put(c.Sends[0].Stdout, []byte("{\"err_name\":\"ErrNotReady\"}\n"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := specimenFor(t, tc.phase)
			c := &f.b.Cases[0]
			tc.change(f, c)
			f.save()
			if _, err := Load(f.Root); err != nil && !isMissing(err) {
				t.Fatalf("semantic control broke integrity: %v", err)
			}
			r := Analyze([]string{f.Root}, false)
			row := result(t, r, caseSignal(tc.phase, c.ID, tc.suffix), tc.status)
			if !strings.Contains(row.Reason, tc.reason) {
				t.Fatalf("wrong diagnosis: %+v", row)
			}
			if tc.suffix == "item2" && (row.Expected != "whole First Input, correct route result, working then waiting" || row.Observed != c.Form || !reflect.DeepEqual(row.Evidence, []string{c.After.RolloutRef, c.After.TrailRef})) {
				t.Fatalf("diagnostic lost its expected/observed/evidence attribution: %+v", row)
			}
		})
	}
}

func duplicateInput(f *specimen, c *Case) {
	f.rollout(&c.After, func(raw []byte) []byte {
		lines := bytes.Split(bytes.TrimSpace(raw), []byte{'\n'})
		return append(raw, append(bytes.Join(lines[1:3], []byte{'\n'}), '\n')...)
	})
}

func TestCodexReadinessImmediatePerKind(t *testing.T) {
	for _, phase := range []string{"fresh-immediate", "reuse-codex-immediate", "reuse-claude-immediate"} {
		f := specimenFor(t, phase)
		requireStatus(t, Analyze([]string{f.Root}, false), "pass")
		for index, original := range f.b.Cases {
			if original.Role != "matrix" {
				continue
			}
			for _, mode := range []string{"marker-wait", "foreground-command", "missing-adjacency", "other-kind", "planned-substitution", "zero-substitution"} {
				t.Run(original.Kind+"/"+mode, func(t *testing.T) {
					f := specimenFor(t, phase)
					c := &f.b.Cases[index]
					status, suffix := "fail", "immediate"
					switch mode {
					case "marker-wait":
						c.Operations = append(c.Operations[:1], append([]Operation{{Kind: "marker-wait"}}, c.Operations[1:]...)...)
					case "foreground-command":
						// Same valid poll command, now omitted from independent poller membership.
						c.Samples = c.Samples[1:]
					case "missing-adjacency":
						c.Operations = nil
						status = "not_completed"
					case "other-kind":
						c.Kind = "other"
						suffix = "identity"
					case "planned-substitution":
						c.Role = "planned-waiting"
						suffix = "identity"
					case "zero-substitution":
						c.Role = "zero-turn"
						suffix = "identity"
					}
					f.save()
					r := Analyze([]string{f.Root}, false)
					result(t, r, caseSignal(phase, original.ID, suffix), status)
					if r.Coverage[original.Kind].Immediate {
						t.Fatal("invalid case filled immediate slot")
					}
				})
			}
		}
	}
}

func TestCodexReadinessRepairsKeepHistory(t *testing.T) {
	// CR-4: a missing-only attempt is recoverable, and contradictions are sticky.
	for _, mode := range []string{"missing-only", "alone", "empty", "other-phase", "incompatible", "divergent", "contradiction", "cleanup"} {
		for _, reverse := range []bool{false, true} {
			t.Run(mode+map[bool]string{false: "/AB", true: "/BA"}[reverse], func(t *testing.T) {
				a := specimenFor(t, "fresh-ordinary")
				a.b.Cases[0].After.Errors = []string{"interim collection gap"}
				a.m.Problems = []runner.Result{{SignalID: "phase", Status: "not_completed", Reason: "collection gap"}}
				b := repair(t, "fresh-ordinary")
				want := "not_completed"
				switch mode {
				case "missing-only":
					want = "pass"
				case "empty":
					b.b.Cases = nil
				case "other-phase":
					b = specimenFor(t, "reuse-codex-ordinary")
				case "incompatible":
					b.b.Campaign.ID = "another-campaign"
					b.b.Counts.Campaign = b.b.Campaign.ID
					want = "fail"
				case "divergent":
					b.b.Counts.Charges[0].ID = "divergent-history"
					want = "fail"
				case "contradiction":
					duplicateInput(a, &a.b.Cases[0])
					want = "fail"
				case "cleanup":
					a.b.Cleanup = false
				}
				a.save()
				b.save()
				roots := []string{a.Root, b.Root}
				if reverse {
					roots[0], roots[1] = roots[1], roots[0]
				}
				if mode == "alone" {
					roots = []string{a.Root}
				}
				r := Analyze(roots, false)
				requireStatus(t, r, want)
				if mode == "cleanup" {
					result(t, r, "cleanup/"+a.b.Attempt, "not_completed")
				}
				if mode == "contradiction" {
					result(t, r, "fresh-ordinary/item2", "fail")
				}
				if mode == "missing-only" {
					found := false
					for _, row := range r.Attempts {
						if row.Attempt == a.b.Attempt && row.Result.SignalID == "fresh-ordinary/evidence" {
							found = row.Result.Status == "not_completed" && row.SupersededBy == b.b.Attempt && row.Result.Reason != ""
						}
					}
					if !found {
						t.Fatal("original missing diagnostic/supersession lost")
					}
				}
				for _, row := range r.Verdict.Results {
					if row.SignalID == "phase" || strings.HasPrefix(row.SignalID, "load/") {
						t.Fatalf("unscoped/unrepairable missing diagnostic: %+v", row)
					}
				}
			})
		}
	}
}

func TestCodexReadinessOptionalZeroTurnRepair(t *testing.T) {
	a := specimenFor(t, "concurrent")
	a.b.Cases[0].After.Errors = []string{"interim gap"}
	a.save()
	b := specimenFor(t, "concurrent")
	b.b.Attempt = "concurrent-B"
	b.b.Cases = nil
	b.save()
	witness := specimenFor(t, "fresh-immediate")
	for _, roots := range [][]string{{a.Root, b.Root, witness.Root}, {witness.Root, b.Root, a.Root}} {
		r := Analyze(roots, false)
		requireStatus(t, r, "pass")
		found := false
		for _, row := range r.Attempts {
			if row.Attempt == a.b.Attempt && row.Result.SignalID == "concurrent/zero-0/zero-turn" {
				found = row.Result.Status == "not_completed" && row.SupersededBy == b.b.Attempt
			}
		}
		if !found {
			t.Fatal("optional absent case did not retain superseded diagnostic")
		}
	}
}

func TestCodexReadinessLifecycleControls(t *testing.T) {
	for _, mode := range []string{"no-end-report", "missing-exit", "same-launch", "wrong-thread", "missing-baseline", "missing-chain", "no-session"} {
		t.Run(mode, func(t *testing.T) {
			f := specimenFor(t, "lifecycle-fresh")
			status := "not_completed"
			switch mode {
			// b.ern: delivered pause and verified exit need no SessionEnd.
			case "no-end-report":
				f.b.Cases[0].Ended.Identity.EndReported = 0
				*f.b.Cases[1].Baseline = f.b.Cases[0].Ended
				status = "pass"
			case "missing-exit":
				f.b.Cases[0].Exited = false
			case "same-launch":
				f.b.Cases[1].After.Identity.Launch = f.b.Cases[0].After.Identity.Launch
				status = "fail"
			case "wrong-thread":
				f.b.Cases[1].Ended.Identity.Session = "wrong-thread"
				status = "fail"
			case "missing-baseline":
				f.b.Cases[1].Baseline = nil
			case "missing-chain":
				f.b.Lifecycles = nil
			case "no-session":
				c := f.b.Cases[1].Start
				c.ExitCode = 1
				f.b.Cases[1].Start = c
				f.b.Lifecycles[0].NoSession = &c
				f.Put(c.Stdout, []byte("{\"err_name\":\"ErrNoSessionId\"}\n"))
				status = "fail"
			}
			f.save()
			r := Analyze([]string{f.Root}, false)
			result(t, r, "lifecycle-fresh/item4", status)
			if got, want := r.Coverage["fresh"].Lifecycle, status == "pass"; got != want {
				t.Fatalf("lifecycle coverage = %v; want %v", got, want)
			}
		})
	}
}

func TestCodexReadinessMeasurementExport(t *testing.T) {
	f := specimenFor(t, "fresh-ordinary")
	r := Analyze([]string{f.Root}, false)
	requireStatus(t, r, "pass")
	out := filepath.Join(t.TempDir(), "derived")
	if err := WriteReport(out, r); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(out, "measurements.json"))
	if err != nil {
		t.Fatal(err)
	}
	var exported struct {
		Schema     int                     `json:"schema"`
		Scope      string                  `json:"scope"`
		Campaign   Campaign                `json:"provenance"`
		Sources    []Provenance            `json:"attempt_sources"`
		Poll       int                     `json:"poll_milliseconds"`
		Convention string                  `json:"time_convention"`
		Delays     []Delay                 `json:"delays"`
		Summary    map[string]DelaySummary `json:"delay_summary"`
		Sizes      []Inventory             `json:"log_folder_inventories"`
		ValidSizes []string                `json:"valid_size_captures"`
	}
	if err := json.Unmarshal(data, &exported); err != nil {
		t.Fatal(err)
	}
	if exported.Schema != Schema || exported.Scope != "selected-phases" || exported.Poll != 250 || exported.Convention != "VM UTC; first waiting status return minus first marker timestamp; actual sampling gaps retained" {
		t.Fatalf("export scope/clock contract: %+v", exported)
	}
	if !reflect.DeepEqual(exported.Campaign, f.b.Campaign) || !reflect.DeepEqual(exported.Sources, []Provenance{{f.b.Attempt, f.Root, f.b.Kit, f.b.Product}}) {
		t.Fatal("measurement export lost campaign/source provenance")
	}
	if len(exported.Delays) != 2 {
		t.Fatalf("serialized delay count: %+v", exported.Delays)
	}
	for n, kind := range []string{"fresh", "resume"} {
		delay := exported.Delays[n]
		if delay.Kind != kind || delay.Milliseconds != 110 || delay.Log != f.b.Cases[n].After.LogRef || !reflect.DeepEqual(delay.GapsMS, []float64{250, 450, 250}) || exported.Summary[kind] != (DelaySummary{Count: 1, Minimum: 110, Median: 110, Maximum: 110}) {
			t.Fatalf("serialized %s delay: %+v", kind, delay)
		}
	}
	if len(exported.Sizes) != 1 || exported.Sizes[0].Total == nil || *exported.Sizes[0].Total != 21 || !reflect.DeepEqual(exported.Sizes[0].Files, []FileSize{{"codex-tui.log", 11}, {"state.db", 7}, {"state.db-wal", 3}}) || !reflect.DeepEqual(exported.Sizes[0].Sidecars, []string{"state.db-wal"}) || !reflect.DeepEqual(exported.ValidSizes, []string{f.b.Attempt + "/" + exported.Sizes[0].Ref}) || exported.Sizes[0].Ref != f.b.Cases[0].Size.Ref {
		t.Fatalf("serialized sizes/validated reference: %+v", exported.Sizes)
	}
	if err := WriteReport(out, r); err == nil {
		t.Fatal("overwrote a retained report")
	}
}

func TestCodexReadinessWaitingPathAndMissingKinds(t *testing.T) {
	for _, mode := range []string{"planned", "missing-planned", "wrong-planned-path", "all-waiting", "missing-kind"} {
		t.Run(mode, func(t *testing.T) {
			var roots []string
			for _, phase := range []string{"fresh-immediate", "reuse-codex-immediate", "reuse-claude-immediate"} {
				if mode == "missing-kind" && phase == "reuse-claude-immediate" {
					continue
				}
				f := specimenFor(t, phase)
				for n := range f.b.Cases {
					c := &f.b.Cases[n]
					if c.Role != "matrix" {
						continue
					}
					path := "pending"
					if mode == "all-waiting" {
						path = "waiting"
					}
					f.trail(c, func(events []TrailEvent) []TrailEvent {
						for n := range events {
							if events[n].Event == "ad.send_keys.called" {
								events[n].RowState = path
							}
						}
						return events
					})
				}
				f.save()
				roots = append(roots, f.Root)
			}
			if mode == "planned" || mode == "wrong-planned-path" {
				f := specimenFor(t, "waiting-path")
				if mode == "wrong-planned-path" {
					f.trail(&f.b.Cases[0], func(events []TrailEvent) []TrailEvent {
						events[1].RowState = "pending"
						return events
					})
					f.save()
				}
				roots = append(roots, f.Root)
			}
			r := Analyze(roots, true)
			if mode == "planned" {
				result(t, r, "item3-waiting", "pass")
				if !r.PlannedWaiting || r.WaitingObserved || r.Counts.Waiting != 1 {
					t.Fatal("planned prompt lost its distinct role/share")
				}
			} else if mode == "all-waiting" {
				result(t, r, "item3-pending", "not_completed")
			} else if mode == "missing-kind" {
				result(t, r, "reuse-claude/item3-immediate", "not_completed")
			} else {
				result(t, r, "item3-waiting", "not_completed")
			}
		})
	}
}
