package codexreadiness

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/test/claude-live/internal/readinessfix"
	"github.com/gabemahoney/agent-director/test/claude-live/qualification"
	"github.com/gabemahoney/agent-director/test/claude-live/runner"
)

func TestCodexReadinessCompleteAndSelectedScope(t *testing.T) {
	var roots []string
	for _, f := range readinessfix.Campaign(t) {
		l, err := Load(f.Root)
		if err != nil && !isMissing(err) {
			t.Fatalf("campaign load: %v", err)
		}
		if p := l.Bundle.Campaign.Contract; p.ID != "codex-0166-fallback-20s-v1" || p.PendingSeconds != 20 || !reflect.DeepEqual(p.Inputs, retainedContractInputs) {
			t.Fatalf("retained capture lost its recorded profile: %+v", p)
		}
		roots = append(roots, f.Root)
	}
	r := Analyze(roots, true)
	requireStatus(t, r, "not_completed")
	if r.Scope != "SR-7.2-items-1-5-only" || !r.PendingObserved || r.WaitingObserved || !r.PlannedWaiting || !r.ConcurrentObserved || len(r.ValidSizeCaptures) != 1 || r.Counts.Codex != 13 || r.Counts.Planned != 12 || r.Counts.Waiting != 1 || r.Counts.Repair != 0 || r.Counts.Claude != 0 {
		t.Fatalf("wrong complete scope/observations: %+v", r)
	}
	checkHistory := func(r Report) {
		t.Helper()
		obligation, refusal := false, false
		for _, row := range r.Attempts {
			if row.Attempt == "lifecycle-resume-1" && row.Result.SignalID == "cleanup/lifecycle-resume-1" {
				obligation = row.Result.Status == "not_completed" && row.Result.Observed == false && row.SupersededBy == ""
			}
			if row.Attempt == "cleanup-1" && row.Result.SignalID == "cleanup/runtime/phase" {
				refusal = row.Result.Status == "not_completed" && row.Result.Reason == "prior phase has unresolved owned processes; configuration retained" && row.SupersededBy == "cleanup-2"
			}
		}
		resolved := result(t, r, "cleanup/lifecycle-resume-1", "pass")
		if !obligation || !refusal || resolved.Observed != "cleanup-2" || len(resolved.Evidence) != 3 {
			t.Fatalf("real cleanup history lost: obligation=%t refusal=%t resolution=%+v", obligation, refusal, resolved)
		}
	}
	checkHistory(r)
	for _, kind := range []string{"fresh", "resume", "reuse-codex", "reuse-claude"} {
		c := r.Coverage[kind]
		if !c.Immediate || !c.Ordinary || c.SeparateEnter || c.NoInput || c.Lifecycle || c.StartCommand == "" || c.SendCommand == "" {
			t.Fatalf("%s coverage: %+v", kind, c)
		}
	}
	selectedRoot := specimenFor(t, "fresh-ordinary").Root
	selected := Analyze([]string{selectedRoot}, false)
	requireStatus(t, selected, "not_completed")
	if selected.Scope != "selected-phases" {
		t.Fatal(selected.Scope)
	}
	result(t, selected, "fresh-ordinary/resume-ordinary/item2", "pass")
	requireStatus(t, Analyze([]string{selectedRoot}, true), "not_completed")
	duplicate := Analyze(append(roots, roots...), true)
	if len(duplicate.Sources) != len(r.Sources) || len(duplicate.Delays) != len(r.Delays) || duplicate.Counts.Codex != 13 {
		t.Fatal("duplicate imports added observations or charges")
	}
	for left, right := 0, len(roots)-1; left < right; left, right = left+1, right-1 {
		roots[left], roots[right] = roots[right], roots[left]
	}
	// Historical failures and their repairs must survive reversed import order.
	reversed := Analyze(roots, true)
	requireStatus(t, reversed, "not_completed")
	checkHistory(reversed)
}

func TestCodexReadinessRetainedV2Profile(t *testing.T) {
	f := specimenFor(t, "cr-e37i-fresh-ordinary-1")
	l, err := Load(f.Root)
	if err != nil {
		t.Fatal(err)
	}
	p := l.Bundle.Campaign.Contract
	if p.ID != "codex-0166-fallback-20s-v2" || p.PendingSeconds != 20 || !reflect.DeepEqual(p.Inputs, retainedV2ContractInputs) {
		t.Fatalf("retained cr-e37i capture lost its recorded profile: %+v", p)
	}
	r := Analyze([]string{f.Root}, false)
	requireStatus(t, r, "not_completed")
	// b.e37 CR-1: a historical product-row absence is not a filesystem
	// observation. Independent input, transport and timing remain measured.
	result(t, r, "fresh-ordinary/item1", "not_completed")
	result(t, r, "fresh-ordinary/item2", "pass")
}

// Synthetic loader controls derived only in a temporary copy. These
// substituted build/profile pins grant no v3/v4 live-capture credit.
func rebindSyntheticProfile(t *testing.T, f *specimen, profile Profile, toolchain string) {
	t.Helper()
	f.b.Campaign.Contract = profile
	f.b.Campaign.Contract.Inputs = maps.Clone(profile.Inputs)
	for _, kit := range []*runner.Kit{&f.b.Kit, &f.b.Campaign.Kit} {
		for name, hash := range profile.Inputs {
			asset := kit.Files["readiness/"+name]
			asset.SHA256 = hash
			kit.Files["readiness/"+name] = asset
		}
	}
	for _, product := range []*qualification.ProductSource{&f.b.Product, &f.b.Campaign.Product} {
		product.Toolchain = toolchain
		for name, hash := range profile.Inputs {
			if strings.HasPrefix(name, "pkg/") || strings.HasPrefix(name, "internal/") {
				product.Files[name] = hash
			}
		}
		var err error
		product.Product, err = qualification.ProductDigest(*product)
		if err != nil {
			t.Fatal(err)
		}
	}
	proof := readinessfix.Decode[runner.CandidateEvidence](f.Fixture, "raw/candidate-installed.json")
	proof.Kit = f.b.Kit
	f.JSON("raw/candidate-installed.json", proof)
}

func TestCodexReadinessSyntheticProfileControls(t *testing.T) {
	for _, profile := range []Profile{
		{ID: retainedV3ProfileID, Inputs: retainedV3ContractInputs, PendingSeconds: 20},
		{ID: retainedV7ProfileID, Inputs: retainedV7ContractInputs, PendingSeconds: 20},
		{ID: retainedV8ProfileID, Inputs: retainedV8ContractInputs, PendingSeconds: 20},
		{ID: retainedV9ProfileID, Inputs: retainedV9ContractInputs, PendingSeconds: 20},
		{ID: retainedV10ProfileID, Inputs: retainedV10ContractInputs, PendingSeconds: 20},
		{ID: retainedV11ProfileID, Inputs: retainedV11ContractInputs, PendingSeconds: 20},
		{ID: retainedV12ProfileID, Inputs: retainedV12ContractInputs, PendingSeconds: 20},
		{ID: retainedV13ProfileID, Inputs: retainedV13ContractInputs, PendingSeconds: 20},
		{ID: retainedV14ProfileID, Inputs: retainedV14ContractInputs, PendingSeconds: 20},
		{ID: retainedV15ProfileID, Inputs: retainedV15ContractInputs, PendingSeconds: 20},
		{ID: retainedV16ProfileID, Inputs: retainedV16ContractInputs, PendingSeconds: 20},
		{ID: retainedV17ProfileID, Inputs: retainedV17ContractInputs, PendingSeconds: 20},
		{ID: retainedV18ProfileID, Inputs: retainedV18ContractInputs, PendingSeconds: 20},
		{ID: retainedV19ProfileID, Inputs: retainedV19ContractInputs, PendingSeconds: 20},
		{ID: retainedV20ProfileID, Inputs: retainedV20ContractInputs, PendingSeconds: 20},
		{ID: retainedV21ProfileID, Inputs: retainedV21ContractInputs, PendingSeconds: 20},
		{ID: retainedV22ProfileID, Inputs: retainedV22ContractInputs, PendingSeconds: 20},
		{ID: retainedV23ProfileID, Inputs: retainedV23ContractInputs, PendingSeconds: 20},
		{ID: retainedV24ProfileID, Inputs: retainedV24ContractInputs, PendingSeconds: 20},
		{ID: retainedV25ProfileID, Inputs: retainedV25ContractInputs, PendingSeconds: 20},
		{ID: retainedV26ProfileID, Inputs: retainedV26ContractInputs, PendingSeconds: 20},
		{ID: retainedV27ProfileID, Inputs: retainedV27ContractInputs, PendingSeconds: 20},
		{ID: retainedV28ProfileID, Inputs: retainedV28ContractInputs, PendingSeconds: 20},
		{ID: retainedV29ProfileID, Inputs: retainedV29ContractInputs, PendingSeconds: 20},
		{ID: retainedV30ProfileID, Inputs: retainedV30ContractInputs, PendingSeconds: 20},
		{ID: retainedV31ProfileID, Inputs: retainedV31ContractInputs, PendingSeconds: 20},
		{ID: retainedV32ProfileID, Inputs: retainedV32ContractInputs, PendingSeconds: 20},
		{ID: retainedV33ProfileID, Inputs: retainedV33ContractInputs, PendingSeconds: 20},
		{ID: retainedV34ProfileID, Inputs: retainedV34ContractInputs, PendingSeconds: 20},
		{ID: retainedV35ProfileID, Inputs: retainedV35ContractInputs, PendingSeconds: 20},
		{ID: retainedV36ProfileID, Inputs: retainedV36ContractInputs, PendingSeconds: 20},
		retainedV37TestProfile(t),
		retainedV38TestProfile(t),
		retainedV40TestProfile(t), retainedV39TestProfile(t),
		retainedV41TestProfile(t),
		currentTestProfile(t),
	} {
		t.Run(profile.ID, func(t *testing.T) {
			f := specimenFor(t, "cr-e37i-fresh-ordinary-1")
			rebindSyntheticProfile(t, f, profile, "synthetic-profile-control")
			if profile.ID == currentProfileID || profile.ID == retainedV41ProfileID {
				// b.erq: retaining v41 must preserve b.xdb's provider acceptance.
				f.b.Campaign.CodexVersion = "codex-cli 0.179.0"
				f.Put(f.command(t, "codex-version").Stdout, []byte("codex-cli 0.179.0\n"))
			}
			f.save()
			l, err := Load(f.Root)
			if err != nil || !reflect.DeepEqual(l.Bundle.Campaign.Contract, profile) {
				t.Fatalf("synthetic profile %s did not load unchanged: %v", profile.ID, err)
			}
			r := Analyze([]string{f.Root}, false)
			requireStatus(t, r, "not_completed")
			result(t, r, "fresh-ordinary/item1", "not_completed")
			result(t, r, "fresh-ordinary/item2", "pass")
			if profile.ID == currentProfileID || profile.ID == retainedV41ProfileID {
				// b.erq: the retired phase stays absent from v41's qualification
				// requirements and rejected by both loading and startup analysis.
				q := Qualify([]string{f.Root}, nil, f.b.Campaign.ID, f.b.Campaign.ID)
				result(t, Report{Verdict: q.Verdict}, "SR-7.2/startup-prompt/startup", "not_completed")
				for _, row := range q.Verdict.Results {
					if row.SignalID == "SR-7.2/version-unqualified/startup" {
						t.Fatal("unpinned readiness acquired a retired qualification requirement")
					}
				}
				phase, manifestPhase := f.b.Phase, f.m.Phase
				f.b.Phase, f.m.Phase = "version-unqualified", "codex-readiness-version-unqualified"
				f.save()
				if _, err := Load(f.Root); err == nil || err.Error() != ErrMissing.Error()+": unknown readiness phase" {
					t.Fatalf("retired phase load = %v", err)
				}
				f.b.Phase, f.m.Phase = phase, manifestPhase
				startup := startupSpecimen(t, "version-unqualified").loaded(t)
				startup.Bundle.Campaign.Contract = profile
				if err := checkStartup(startup, startup.Bundle.Cases[0]); err == nil || err.Error() != "v40 has no version-unqualified startup phase" {
					t.Fatalf("retired startup phase = %v", err)
				}
				// b.jf1: copying the counter source into a kit is insufficient
				// if the tested product was built from different writer bytes.
				f.b.Product.Files["internal/store/codex_turn.go"] = strings.Repeat("0", 64)
				f.save()
				if _, err := Load(f.Root); err == nil || err.Error() != "profile does not match tested product source" {
					t.Fatalf("counter writer provenance mismatch=%v", err)
				}
			}
		})
	}
}

// b.e37, t2.hm7.64.xw: both recorded snapshots enforce the directory rule,
// and old or partially recorded group metadata never grants new credit.
func TestCodexReadinessProjectionDirectoryGroups(t *testing.T) {
	for _, snapshot := range []string{"baseline", "current"} {
		for _, mode := range []string{"same-group", "other-group", "world-write", "legacy", "missing-gid", "missing-egid", "legacy-private"} {
			t.Run(snapshot+"/"+mode, func(t *testing.T) {
				f := specimenFor(t, "lifecycle-fresh")
				f.modeledObservations(t)
				c := &f.b.Cases[0]
				// Zero is a real group id, not an omitted-field sentinel.
				f.alterObservation(t, &c.After, func(o map[string]any) {
					s := o["snapshot"].(map[string]any)
					if snapshot == "baseline" {
						s = o["baseline"].(map[string]any)["snapshot"].(map[string]any)
					}
					s["observer_egid"] = 0
					for _, raw := range s["roots"].([]any) {
						file := raw.(map[string]any)["file"].(map[string]any)
						file["mode"], file["gid"] = 0042775, 0
						switch mode {
						case "other-group":
							file["gid"] = 1
						case "world-write":
							file["mode"] = 0042777
						case "legacy", "missing-gid", "legacy-private":
							delete(file, "gid")
						}
						if mode == "legacy-private" {
							file["mode"] = 0040755
						}
					}
					if mode == "legacy" || mode == "missing-egid" || mode == "legacy-private" {
						delete(s, "observer_egid")
					}
				})
				f.save()
				want := "not_completed"
				if mode == "same-group" || mode == "legacy-private" {
					want = "pass"
				}
				r := Analyze([]string{f.Root}, false)
				result(t, r, "lifecycle-fresh/item4", want)
				result(t, r, caseSignal(f.b.Phase, c.ID, "zero-input"), want)
			})
		}
	}
}

// b.e37 CR-1: absent product bindings cannot stand in for provider evidence.
func TestCodexReadinessIndependentObservation(t *testing.T) {
	for _, mode := range []string{"empty", "extra-rollout", "missing", "unknown-version", "incomplete", "start", "clock", "home", "roots", "entries", "header-bytes"} {
		t.Run(mode, func(t *testing.T) {
			f := specimenFor(t, "lifecycle-fresh")
			f.modeledObservations(t)
			f.loaded(t)
			result(t, Analyze([]string{f.Root}, false), "lifecycle-fresh/item4", "pass")
			c := &f.b.Cases[0]
			want := "not_completed"
			if mode == "empty" {
				want = "pass"
			}
			if mode == "extra-rollout" || mode == "start" || mode == "clock" || mode == "home" {
				want = "fail"
			}
			f.alterObservation(t, &c.After, func(o map[string]any) {
				s := o["snapshot"].(map[string]any)
				switch mode {
				case "extra-rollout":
					s["candidates"] = []any{map[string]any{"path": "archived_sessions/modeled-new.jsonl", "file": map[string]any{"owner": os.Geteuid(), "mode": 0100600, "inode": 2}, "session": "30000000-0000-4000-8000-000000000099", "cwd": f.b.Campaign.CWD, "version": "0.166.0", "created": c.Start.Started}}
				case "missing", "incomplete":
					s["complete"] = false
				case "unknown-version":
					o["version"] = 99
				case "start":
					o["start"].(map[string]any)["name"] = "another-start"
				case "clock":
					s["started"] = c.Start.Started.Add(-time.Second)
				case "home":
					o["baseline"].(map[string]any)["home"] = "/another-home"
				case "roots":
					s["roots"] = nil
				case "entries":
					s["entries"] = 4096
				case "header-bytes":
					s["header_bytes"] = 8 << 20
				}
			})
			f.save()
			if mode == "missing" {
				if err := os.Remove(filepath.Join(f.Root, c.After.IdentityRef+".modeled-rollouts.json")); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := Load(f.Root); err != nil && !isMissing(err) {
				t.Fatalf("control broke integrity: %v", err)
			}
			r := Analyze([]string{f.Root}, false)
			result(t, r, "lifecycle-fresh/item4", want)
			result(t, r, caseSignal(f.b.Phase, c.ID, "zero-input"), want)
		})
	}
}

// CR-7m-1: incomplete inherited evidence cannot erase current presence proof.
func TestCodexReadinessResumeObservationPrecedence(t *testing.T) {
	for _, extra := range []bool{false, true} {
		t.Run(map[bool]string{false: "missing-old-log", true: "extra-with-missing-old-log"}[extra], func(t *testing.T) {
			f := specimenFor(t, "fresh-ordinary")
			f.modeledObservations(t)
			f.loaded(t)
			c := &f.b.Cases[1]
			signal := caseSignal(f.b.Phase, c.ID, "no-input-prefix")
			result(t, Analyze([]string{f.Root}, false), signal, "pass")
			if extra {
				f.alterObservation(t, c.Before, func(o map[string]any) {
					s := o["snapshot"].(map[string]any)
					candidate := map[string]any{"path": "archived_sessions/modeled-extra.jsonl", "file": map[string]any{"owner": os.Geteuid(), "mode": 0100600, "inode": 2}, "session": "30000000-0000-4000-8000-000000000099", "cwd": f.b.Campaign.CWD, "version": "0.166.0", "created": c.Start.Started}
					s["candidates"] = append(s["candidates"].([]any), candidate)
				})
			}
			f.save()
			if err := os.Remove(filepath.Join(f.Root, c.Baseline.LogRef)); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(f.Root); err == nil || !isMissing(err) {
				t.Fatalf("expected only missing inherited evidence, got %v", err)
			}
			want := "not_completed"
			if extra {
				want = "fail"
			}
			row := result(t, Analyze([]string{f.Root}, false), signal, want)
			if extra && !strings.Contains(row.Reason, "independently observed owned rollout") {
				t.Fatal(row)
			}
			if extra {
				pass := repair(t, "fresh-ordinary")
				pass.modeledObservations(t)
				result(t, Analyze([]string{pass.Root}, false), signal, "pass")
				for _, roots := range [][]string{{f.Root, pass.Root}, {pass.Root, f.Root}} {
					report := Analyze(roots, false)
					requireStatus(t, report, "fail")
					result(t, report, signal, "fail")
					found := false
					for _, attempt := range report.Attempts {
						if attempt.Attempt == f.b.Attempt && attempt.Result.SignalID == signal {
							found = attempt.Result.Status == "fail" && attempt.SupersededBy == ""
						}
					}
					if !found {
						t.Fatal("compatible pass erased the extra rollout with missing old evidence")
					}
				}
			}
		})
	}
}

func TestCodexReadinessObservationConsumers(t *testing.T) {
	// b.e37 CR-1: one missing observation at each independently guarded join.
	for _, tc := range []struct {
		name, phase, suffix string
		index               int
		boundary            string
	}{
		{"matrix", "fresh-ordinary", "no-input-prefix", 0, "before"},
		{"bound-resume", "fresh-ordinary", "item1", 1, "before"},
		{"separate-enter", "fresh-separate-enter", "no-enter-boundary", 0, "text"},
		{"seed", "reuse-codex-ordinary", "zero-input", 0, "ended"},
		{"lifecycle", "lifecycle-fresh", "zero-input", 0, "after"},
		{"no-session-before", "lifecycle-fresh", "item4", 0, "before"},
		{"no-session-ended", "lifecycle-fresh", "item4", 0, "ended"},
		{"no-session-reuse", "lifecycle-fresh", "item4", 1, "after"},
		{"zero-turn", "zero-turn", "zero-turn", 0, "ended"},
		{"startup", "not-signed-in", "startup", 0, "after"},
		{"goal-prefix", "paused-goal", "fixture", 0, "before"},
		{"goal-rpc", "paused-goal", "fixture", 0, "rpc"},
		{"goal-resume", "paused-goal", "resume", 1, "after"},
		{"completed-later", "completed-goal", "item4", 2, "ended"},
		{"completed-reuse", "completed-goal", "item4", 3, "after"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var f *specimen
			if tc.phase == "zero-turn" {
				f = zeroTurnControl(t)
			} else {
				f = specimenFor(t, tc.phase)
			}
			f.modeledObservations(t)
			f.loaded(t)
			c := &f.b.Cases[tc.index]
			signal := caseSignal(f.b.Phase, c.ID, tc.suffix)
			if tc.suffix == "item4" || goalPhase(f.b.Phase) {
				signal = f.b.Phase + "/" + tc.suffix
			}
			result(t, Analyze([]string{f.Root}, false), signal, "pass")
			var cap *Capture
			switch tc.boundary {
			case "before":
				cap = c.Before
			case "after":
				cap = &c.After
			case "ended":
				cap = &c.Ended
			case "text":
				cap = c.AfterText
			case "rpc":
				cap = &f.b.Goal.RPC.After
			}
			if cap == nil {
				t.Fatal("missing test boundary")
			}
			if err := json.Unmarshal([]byte(`{"rollout_observation":null,"rollout_observation_ref":""}`), cap); err != nil {
				t.Fatal(err)
			}
			f.loaded(t)
			result(t, Analyze([]string{f.Root}, false), signal, "not_completed")
		})
	}
}

func TestCodexReadinessPauseConsumers(t *testing.T) {
	// CR-2: an attributable completed failure reaches every shared exit join.
	for _, phase := range []string{"fresh-ordinary", "waiting-path", "zero-turn", "pre-trust-off", "paused-goal"} {
		t.Run(phase, func(t *testing.T) {
			var f *specimen
			if phase == "zero-turn" {
				f = zeroTurnControl(t)
			} else {
				f = specimenFor(t, phase)
			}
			f.modeledObservations(t)
			f.loaded(t)
			c := &f.b.Cases[0]
			signal := caseSignal(f.b.Phase, c.ID, "exit")
			if phase == "pre-trust-off" {
				signal = phase + "/startup"
			}
			if phase == "paused-goal" {
				signal = phase + "/fixture"
			}
			result(t, Analyze([]string{f.Root}, false), signal, "pass")
			c.Pause.ExitCode, c.Exited = 1, false
			f.JSON(c.Pause.Stderr, map[string]string{"err_name": "ErrPauseTimeout"})
			if c.Before != nil {
				if err := json.Unmarshal([]byte(`{"rollout_observation":null,"rollout_observation_ref":""}`), c.Before); err != nil {
					t.Fatal(err)
				}
			}
			f.loaded(t)
			row := result(t, Analyze([]string{f.Root}, false), signal, "fail")
			if !strings.Contains(row.Reason, "pause") {
				t.Fatal(row)
			}
		})
	}
	// TR-R2-1: classify interrupted commands at the shared pause boundary.
	// Ended remains ended, so no independent completed non-ended observation
	// can hide a regression that promotes an interrupted reply to a failure.
	for _, mode := range []string{"timeout", "spawn-error", "unknown-exit", "completed-error"} {
		t.Run("command/"+mode, func(t *testing.T) {
			f := specimenFor(t, "fresh-ordinary")
			f.modeledObservations(t)
			c := &f.b.Cases[0]
			c.Pause.ExitCode, c.Exited = 1, false
			f.JSON(c.Pause.Stderr, map[string]string{"err_name": "ErrPauseTimeout"})
			want := "not_completed"
			switch mode {
			case "timeout":
				c.Pause.Timeout = true
			case "spawn-error":
				c.Pause.SpawnError = "controlled spawn failure"
			case "unknown-exit":
				c.Pause.ExitCode = -1
			case "completed-error":
				want = "fail"
			}
			l := f.loaded(t)
			row := verdictResult("pause", "completed owned pause", c.Pause, checkPauseOutcome(l, l.Bundle.Cases[0]))
			if row.Status != want {
				t.Fatalf("pause verdict = %s, want %s: %s", row.Status, want, row.Reason)
			}
		})
	}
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
			c.Samples[1].State = "working"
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
		for _, line := range bytes.Split(bytes.TrimSpace(raw), []byte{'\n'}) {
			var row struct {
				Type    string `json:"type"`
				Payload struct {
					Role string `json:"role"`
				} `json:"payload"`
			}
			if json.Unmarshal(line, &row) != nil {
				panic("invalid captured rollout")
			}
			if row.Type == "response_item" && row.Payload.Role == "user" {
				return append(raw, append(line, '\n')...)
			}
		}
		panic("capture lacks native user input")
	})
}

func TestCodexReadinessImmediatePerKind(t *testing.T) {
	for _, phase := range []string{"fresh-immediate", "reuse-codex-immediate", "reuse-claude-immediate"} {
		f := specimenFor(t, phase)
		f.modeledObservations(t)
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
	modes := []string{"missing-only", "alone", "empty", "other-phase", "incompatible", "divergent", "contradiction", "pause-failure", "cleanup"}
	for _, mode := range append(append([]string{}, neverLaunchedModes...), "history/original-only", "history/repair-only", "history/failed-close", "history/earlier-close", "history/tied-close", "history/incompatible-close", "history/missing-close", "history/observed-failure") {
		modes = append(modes, "never-launched/"+mode)
	}
	for _, mode := range modes {
		for _, reverse := range []bool{false, true} {
			t.Run(mode+map[bool]string{false: "/AB", true: "/BA"}[reverse], func(t *testing.T) {
				if variant, ok := strings.CutPrefix(mode, "never-launched/"); ok {
					checkNeverLaunchedHistory(t, variant, reverse)
					return
				}
				a := specimenFor(t, "fresh-ordinary")
				a.b.Cases[0].After.Errors = []string{"interim collection gap"}
				a.m.Problems = []runner.Result{{SignalID: "phase", Status: "not_completed", Reason: "collection gap"}}
				b := repair(t, "fresh-ordinary")
				a.modeledObservations(t)
				b.modeledObservations(t)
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
				case "pause-failure":
					// b.e37 CR-2: retain a measured failure even beside missing
					// observation evidence and a later compatible successful attempt.
					a.b.Cases[0].Pause.ExitCode = 1
					a.JSON(a.b.Cases[0].Pause.Stderr, map[string]string{"err_name": "ErrPauseTimeout"})
					a.b.Cases[0].Exited = false
					if err := json.Unmarshal([]byte(`{"rollout_observation":null,"rollout_observation_ref":""}`), a.b.Cases[0].Before); err != nil {
						t.Fatal(err)
					}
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
				if mode == "pause-failure" {
					result(t, r, "fresh-ordinary/exit", "fail")
					found := false
					for _, row := range r.Attempts {
						if row.Attempt == a.b.Attempt && row.Result.SignalID == "fresh-ordinary/exit" {
							found = row.Result.Status == "fail" && row.SupersededBy == ""
						}
					}
					if !found {
						t.Fatal("passing repair erased the measured failed pause")
					}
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

// b.e37 round 11: lifecycle repair cannot discharge historical ownership;
// resolution needs a later successful compatible campaign close.
func checkNeverLaunchedHistory(t *testing.T, mode string, reverse bool) {
	t.Helper()
	a := specimenFor(t, "lifecycle-fresh")
	a.b.Attempt = "lifecycle-resume-1"
	a.m.Problems = []runner.Result{{SignalID: "cleanup", Status: "not_completed", Reason: "unverified historical owner"}}
	shape := mode
	if strings.HasPrefix(mode, "history/") {
		shape = "refused"
	}
	if mode == "history/observed-failure" {
		a.m.Problems = append(a.m.Problems, runner.Result{
			SignalID: "observed-contradiction", Status: "fail", Reason: "retained contradiction",
			Expected: "consistent observations", Observed: "retained contradiction",
		})
	}
	a.neverLaunched(t, shape)
	b := repair(t, "lifecycle-resume")
	closed := specimenFor(t, "lifecycle-fresh")
	closed.b.RunID, closed.m.RunID = "interim-cleanup", "interim-cleanup"
	closed.b.Attempt, closed.b.Phase, closed.m.Phase = "cleanup-2", "cleanup", "codex-readiness-cleanup"
	closed.b.Cases, closed.b.Lifecycles, closed.m.Owned = nil, nil, nil
	closed.m.Started = a.m.Finished.Add(time.Millisecond)
	closed.m.Finished = closed.m.Started.Add(time.Second)
	closed.Put("commands.jsonl", nil)
	switch mode {
	case "history/failed-close":
		// Cleanup=true is insufficient when the phase/finalizer failed.
		closed.m.Problems = []runner.Result{{SignalID: "finalize", Status: "not_completed", Reason: "controlled finalization failure"}}
	case "history/earlier-close":
		closed.m.Started, closed.m.Finished = a.m.Started.Add(-2*time.Second), a.m.Started.Add(-time.Second)
	case "history/tied-close":
		closed.m.Started = a.m.Finished
	case "history/incompatible-close":
		closed.b.Campaign.ID = "another-campaign"
		closed.b.Counts.Campaign = closed.b.Campaign.ID
	}
	closed.save()
	if mode == "history/missing-close" {
		if err := os.Remove(filepath.Join(closed.Root, "raw/readiness.json")); err != nil {
			t.Fatal(err)
		}
	}
	roots := []string{a.Root, b.Root, closed.Root}
	if mode == "history/repair-only" {
		roots = roots[:2]
	} else if mode == "history/original-only" {
		roots = roots[:1]
	}
	if reverse {
		for i, j := 0, len(roots)-1; i < j; i, j = i+1, j-1 {
			roots[i], roots[j] = roots[j], roots[i]
		}
	}
	before := a.Read("manifest.json")
	r := Analyze(roots, false)
	if !bytes.Equal(a.Read("manifest.json"), before) {
		t.Fatal("analysis rewrote the unexited historical owner")
	}
	id := "cleanup/" + a.b.Attempt
	if mode == "unreadable-stderr" {
		result(t, r, "load/"+a.Root, "fail")
		for _, row := range r.Attempts {
			if row.Result.SignalID == id && row.Result.Status == "pass" {
				t.Fatal("unreadable refusal resolved historical cleanup")
			}
		}
		return
	}
	want := "not_completed"
	if mode == "refused" || mode == "history/observed-failure" {
		want = "pass"
	}
	got := result(t, r, id, want)
	original, resolution := 0, 0
	for _, row := range r.Attempts {
		if row.Result.SignalID != id {
			continue
		}
		switch row.Attempt {
		case a.b.Attempt:
			original++
			if row.Result.Status != "not_completed" || row.Result.Observed != false || row.Result.Reason == "" || row.SupersededBy != "" {
				t.Fatalf("original cleanup obligation was erased: %+v", row)
			}
		case closed.b.Attempt:
			resolution++
			if row.Phase != "cleanup" || row.Result.Status != "pass" || row.Result.Observed != closed.b.Attempt {
				t.Fatalf("resolution lost its successful cleanup attribution: %+v", row)
			}
		default:
			t.Fatalf("another attempt claimed cleanup authority: %+v", row)
		}
	}
	wantResolutions := 0
	if want == "pass" {
		wantResolutions = 1
		refs := []string{filepath.Join(a.Root, "manifest.json"), filepath.Join(a.Root, "commands.jsonl"), filepath.Join(closed.Root, "manifest.json")}
		if got.Observed != closed.b.Attempt || !reflect.DeepEqual(got.Evidence, refs) {
			t.Fatalf("resolution lost refusal/closure evidence: %+v", got)
		}
	}
	if original != 1 || resolution != wantResolutions {
		t.Fatalf("cleanup history: original=%d resolution=%d, want 1/%d", original, resolution, wantResolutions)
	}
	if want == "not_completed" && r.Verdict.Status == "pass" {
		t.Fatal("unresolved historical cleanup passed")
	}
	if mode == "history/observed-failure" {
		result(t, r, "lifecycle-resume/runtime/observed-contradiction", "fail")
		requireStatus(t, r, "fail")
	} else if mode == "refused" {
		requireStatus(t, r, "not_completed")
	}
}

func TestCodexReadinessOptionalZeroTurnRepair(t *testing.T) {
	a := zeroTurnControl(t)
	a.modeledObservations(t)
	if !a.loaded(t).Attributable {
		t.Fatal("zero-turn control is not attributable")
	}
	a.b.Cases[0].After.Errors = []string{"interim gap"}
	a.save()
	partial, err := Load(a.Root)
	if !partial.Attributable || err == nil || !isMissing(err) {
		a.observationDiffs(t)
		t.Fatalf("partial zero-turn control must stay attributable with only missing evidence: attributable=%t, err=%v", partial.Attributable, err)
	}
	b := zeroTurnControl(t)
	b.b.Attempt = "concurrent-B"
	b.b.Cases = nil
	b.save()
	witness := specimenFor(t, "fresh-immediate")
	witness.modeledObservations(t)
	for _, f := range []*specimen{b, witness} {
		if !f.loaded(t).Attributable {
			t.Fatal("repair control is not attributable")
		}
	}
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
	for _, tc := range []struct{ mode, status string }{
		{"saved-thread", "pass"},
		{"no-end-report", "pass"},
		{"missing-exit", "not_completed"},
		{"same-launch", "fail"},
		{"wrong-thread", "fail"},
		{"missing-baseline", "not_completed"},
		{"missing-chain", "not_completed"},
		{"saved-session-error", "fail"},
		{"saved-session-error-missing-artifact", "fail"},
		{"no-session/pass", "pass"},
		{"no-session/pause-failed", "fail"},
		{"no-session/not-ended", "fail"},
		{"no-session/missing-exit", "not_completed"},
		{"no-session/empty-session_id", "not_completed"},
		{"no-session/omitted-session_id", "not_completed"},
		{"no-session/empty-jsonl_path", "not_completed"},
		{"no-session/omitted-jsonl_path", "not_completed"},
		{"no-session/missing-capture", "not_completed"},
		{"no-session/missing-rollout-absence", "not_completed"},
		{"no-session/failed-rollout-scan", "not_completed"},
		{"no-session/unbounded-rollout-scan", "not_completed"},
		{"no-session/rollout-before-start", "fail"},
		{"no-session/recorded-rollout", "fail"},
		{"no-session/stdout-only", "fail"},
		{"no-session/exit-zero", "fail"},
		{"no-session/missing-stderr", "not_completed"},
		{"no-session/wrong-error", "fail"},
		{"no-session/timed-out", "not_completed"},
		{"no-session/spawn-error", "not_completed"},
		{"no-session/missing-exit-code", "not_completed"},
		{"no-session/wrong-resume-target", "fail"},
		{"no-session/missing-reuse", "not_completed"},
		{"no-session/reuse-not-waiting", "not_completed"},
		{"no-session/reuse-wrong-role", "fail"},
		{"no-session/reuse-input", "fail"},
		{"seed/wrong-lifecycle-kind", "fail"},
		{"seed/without-no-session", "fail"},
		{"seed/wrong-role", "fail"},
		{"seed/wrong-start-kind", "fail"},
	} {
		seedGuard := strings.HasPrefix(tc.mode, "seed/")
		check := func(t *testing.T, kind string) {
			if tc.mode == "saved-thread" || tc.mode == "no-end-report" || tc.mode == "same-launch" || tc.mode == "wrong-thread" || tc.mode == "missing-baseline" {
				// The live no-input lifecycle saved no session. Use its actual
				// counted matrix resume for saved-thread/launch/baseline controls;
				// Qualification controls separately reject newly created saved-empty rollouts.
				f := specimenFor(t, "fresh-ordinary")
				first, resumed := &f.b.Cases[0], &f.b.Cases[1]
				switch tc.mode {
				case "no-end-report":
					// b.ern: delivered pause and verified exit need no SessionEnd.
					first.Ended.Identity.EndReported = 0
					*resumed.Baseline = first.Ended
				case "same-launch":
					resumed.After.Identity.Launch = first.After.Identity.Launch
				case "wrong-thread":
					resumed.After.Identity.Session = "wrong-thread"
				case "missing-baseline":
					resumed.Baseline = nil
				}
				f.modeledObservations(t)
				r := Analyze([]string{f.Root}, false)
				result(t, r, "fresh-ordinary/resume-ordinary/identity", tc.status)
				if tc.status == "pass" {
					requireStatus(t, r, "pass")
					result(t, r, "fresh-ordinary/resume-ordinary/item2", "pass")
				}
				return
			}
			f := specimenFor(t, "lifecycle-"+kind)
			noSession := strings.HasPrefix(tc.mode, "no-session/") || seedGuard
			if noSession {
				// The failed resume creates no launch. Reuse follows the first
				// Start directly; retain its recorded pause, exit and waiting proof.
				f.noSession(t, tc.mode == "no-session/recorded-rollout")
			}
			first := &f.b.Cases[0]
			missingArtifact := ""
			switch tc.mode {
			case "missing-exit", "no-session/missing-exit":
				first.Exited = false
			case "missing-chain":
				f.b.Lifecycles = nil
			case "saved-session-error", "saved-session-error-missing-artifact":
				// Contradict the observed absence while retaining its real refusal.
				saved := specimenFor(t, "fresh-ordinary").b.Cases[0].Ended.Identity
				first.After.Identity.Session, first.Ended.Identity.Session = saved.Session, saved.Session
				first.After.Identity.Transcript, first.Ended.Identity.Transcript = saved.Transcript, saved.Transcript
				if tc.mode == "saved-session-error-missing-artifact" {
					missingArtifact = first.Before.LogRef
				}
			case "no-session/pause-failed":
				first.Pause.ExitCode = 1
				f.Put(first.Pause.Stdout, nil)
				f.JSON(first.Pause.Stderr, map[string]string{"err_name": "ErrPauseTimeout"})
			case "no-session/not-ended":
				first.Ended.Identity.State = "missing"
			case "no-session/missing-capture":
				first.Before = nil
			case "no-session/missing-rollout-absence":
				first.After.RolloutAbsent = false
			case "no-session/failed-rollout-scan":
				first.After.Errors = []string{"owned rollout scan failed"}
			case "no-session/unbounded-rollout-scan":
				first.After.Started = time.Time{}
			case "no-session/rollout-before-start":
				first.After.Started = first.Start.Started.Add(-time.Millisecond)
			case "no-session/recorded-rollout":
				first.After.RolloutRef = "raw/unexpected-rollout.jsonl"
				first.After.RolloutBytes, first.After.RolloutAbsent = int64(len(f.Read(first.After.RolloutRef))), false
			case "no-session/stdout-only":
				c := f.b.Lifecycles[0].NoSession
				f.Put(c.Stdout, f.Read(c.Stderr))
				f.Put(c.Stderr, nil)
			case "no-session/exit-zero":
				f.b.Lifecycles[0].NoSession.ExitCode = 0
			case "no-session/missing-stderr":
				missingArtifact = f.b.Lifecycles[0].NoSession.Stderr
			case "no-session/wrong-error":
				f.JSON(f.b.Lifecycles[0].NoSession.Stderr, map[string]string{"err_name": "ErrSpawnNotResumable"})
			case "no-session/timed-out":
				f.b.Lifecycles[0].NoSession.Timeout = true
			case "no-session/spawn-error":
				f.b.Lifecycles[0].NoSession.SpawnError = "resume executable unavailable"
			case "no-session/missing-exit-code":
				f.b.Lifecycles[0].NoSession.ExitCode = -1
			case "no-session/wrong-resume-target":
				f.b.Lifecycles[0].NoSession.Argv[3] = "another-instance"
			case "no-session/missing-reuse":
				f.b.Cases = f.b.Cases[:1]
			case "no-session/reuse-not-waiting":
				f.b.Cases[1].Samples = f.b.Cases[1].Samples[:1]
			case "no-session/reuse-wrong-role":
				f.b.Cases[1].Role = "lifecycle-start"
			case "no-session/reuse-input":
				reused := &f.b.Cases[1]
				f.trail(reused, func(events []TrailEvent) []TrailEvent {
					return append(events, TrailEvent{Event: "ad.send_keys.called", Instance: reused.After.Identity.Instance, Time: reused.Before.Ended})
				})
			case "seed/wrong-lifecycle-kind":
				f.b.Phase, f.m.Phase = "lifecycle-fresh", "codex-readiness-lifecycle-fresh"
				f.b.Lifecycles[0].Kind = "fresh"
			case "seed/without-no-session":
				f.b.Lifecycles[0].NoSession = nil
			case "seed/wrong-role":
				first.ID, first.Role = "seed-claude-fresh-none", "seed-claude"
				f.b.Lifecycles[0].Start = first.ID
			case "seed/wrong-start-kind":
				first.ID, first.Kind = "seed-codex-resume-none", "resume"
				f.b.Lifecycles[0].Start = first.ID
			}
			f.modeledObservations(t)
			if tc.mode == "no-session/missing-rollout-absence" {
				if err := json.Unmarshal([]byte(`{"rollout_observation":null,"rollout_observation_ref":""}`), &first.After); err != nil {
					t.Fatal(err)
				}
				f.save()
			}
			if !strings.HasPrefix(tc.mode, "saved-session-error") {
				f.noSessionRows(t, first, tc.mode)
			}
			if missingArtifact != "" {
				if err := os.Remove(filepath.Join(f.Root, missingArtifact)); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := Load(f.Root); err != nil && !isMissing(err) {
				t.Fatalf("semantic control broke specimen integrity: %v", err)
			}
			r := Analyze([]string{f.Root}, false)
			row := result(t, r, f.b.Phase+"/item4", tc.status)
			if seedGuard || strings.HasPrefix(tc.mode, "saved-session-error") {
				want := "no-session branch contradicts saved conversation or public result"
				if seedGuard {
					want = "wrong lifecycle first Start"
				}
				found := false
				for _, reason := range strings.Split(row.Reason, "\n") {
					found = found || reason == want
				}
				if !found {
					t.Fatalf("missing lifecycle diagnostic %q: %+v", want, row)
				}
			}
			if tc.status == "pass" {
				requireStatus(t, r, "pass")
			}
			if got, want := r.Coverage[kind].Lifecycle, tc.status == "pass"; got != want {
				t.Fatalf("lifecycle coverage = %v; want %v", got, want)
			}
			if kind == "resume" && r.Coverage["fresh"].Lifecycle {
				t.Fatal("resume's seed was counted as fresh lifecycle coverage")
			}
		}
		if !seedGuard {
			t.Run(tc.mode, func(t *testing.T) { check(t, "fresh") })
		}
		// Exercise the same five-condition mutations on resume's seed, plus
		// one rejection for each independently required exception condition.
		if seedGuard || strings.HasPrefix(tc.mode, "no-session/") || strings.HasPrefix(tc.mode, "saved-session-error") {
			t.Run("resume-seed/"+tc.mode, func(t *testing.T) { check(t, "resume") })
		}
	}
}

func TestCodexReadinessMeasurementExport(t *testing.T) {
	f := specimenFor(t, "fresh-ordinary")
	r := Analyze([]string{f.Root}, false)
	requireStatus(t, r, "not_completed")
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
		if delay.Kind != kind || delay.Milliseconds != ordinaryDelayMS[n] || delay.Log != f.b.Cases[n].After.LogRef || !reflect.DeepEqual(delay.GapsMS, ordinaryGapsMS[n]) || exported.Summary[kind] != (DelaySummary{Count: 1, Minimum: ordinaryDelayMS[n], Median: ordinaryDelayMS[n], Maximum: ordinaryDelayMS[n]}) {
			t.Fatalf("serialized %s delay: %+v", kind, delay)
		}
	}
	if len(exported.Sizes) != 1 || exported.Sizes[0].Total == nil || *exported.Sizes[0].Total != 283687 || !reflect.DeepEqual(exported.Sizes[0].Files, []FileSize{{"codex-tui.log", 86375}, {"logs_2.sqlite", 49152}, {"logs_2.sqlite-shm", 32768}, {"logs_2.sqlite-wal", 115392}}) || !reflect.DeepEqual(exported.Sizes[0].Sidecars, []string{"logs_2.sqlite-shm", "logs_2.sqlite-wal"}) || !reflect.DeepEqual(exported.ValidSizes, []string{f.b.Attempt + "/" + exported.Sizes[0].Ref}) || exported.Sizes[0].Ref != f.b.Cases[0].Size.Ref {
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
						for i := range events {
							if events[i].Event == "ad.send_keys.called" {
								events[i].RowState = "pending"
							}
						}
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
