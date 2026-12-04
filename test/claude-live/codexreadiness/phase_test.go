package codexreadiness

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/spawn"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
	"github.com/gabemahoney/agent-director/test/claude-live/internal/bindingfix"
	"github.com/gabemahoney/agent-director/test/claude-live/runner"
)

func phaseFixture(t *testing.T) *exercise {
	t.Helper()
	root := t.TempDir()
	evidence, err := runner.NewEvidence(filepath.Join(root, "evidence"))
	if err != nil {
		t.Fatal(err)
	}
	clock := tmuxfix.NewClock(time.Now())
	r := &runner.Run{Home: filepath.Join(root, "home"), Evidence: evidence, Now: clock.Now, Socket: filepath.Join(root, "socket")}
	r.Manifest = runner.Manifest{Schema: runner.Schema, RunID: "phase-test", Phase: "readiness-driver-test", Started: clock.Now(), Deadline: clock.Now().Add(runner.PhaseLimit)}
	r.Commands = &runner.Commands{Evidence: evidence, Now: clock.Now}
	r.Sleep = func(ctx context.Context, _ time.Duration) error {
		ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		<-ctx.Done()
		return ctx.Err()
	}
	c := Campaign{Schema: Schema, ID: "phase-test", Home: r.Home, Root: root, CWD: root, Store: "phase-store", CodexTemplate: "live-codex", ClaudeTemplate: "live-claude"}
	if err := writeJSON(filepath.Join(root, "counts.json"), Counts{Schema: Schema, Campaign: c.ID}); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(root, "zero-attempts.json"), zeroAttemptCount{Schema: Schema, Campaign: c.ID}); err != nil {
		t.Fatal(err)
	}
	b := &Bundle{Schema: Schema, Campaign: c, Attempt: "A", PollMilliseconds: 250}
	return &exercise{r: r, c: c, b: b, o: Options{Attempt: "A"}}
}

func TestCodexReadinessPhaseImmediateAndNoReplay(t *testing.T) {
	for _, kind := range []string{"fresh", "resume", "reuse-codex", "reuse-claude"} {
		t.Run(kind, func(t *testing.T) {
			e := phaseFixture(t)
			var mu sync.Mutex
			var foreground []string
			pollEntered := make(chan struct{})
			var entered sync.Once
			stop := errors.New("controlled send refusal")
			e.r.Commands.Execute = func(ctx context.Context, argv, _ []string, out, _ io.Writer) (int, error) {
				if argv[1] == "status" {
					// Independent poller cannot become a foreground prerequisite.
					entered.Do(func() {
						close(pollEntered)
					})
					<-ctx.Done()
					return -1, ctx.Err()
				}
				if argv[1] == "spawn" || argv[1] == "resume" {
					select {
					case <-pollEntered:
					case <-ctx.Done():
						return -1, ctx.Err()
					}
				}
				mu.Lock()
				foreground = append(foreground, argv[1])
				mu.Unlock()
				if argv[1] == "send-keys" {
					return 1, stop
				}
				_, err := io.WriteString(out, "{}")
				return 0, err
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			c, err := e.start(ctx, "owned-test", kind, "immediate", "matrix", nil, "saffron")
			if !errors.Is(err, stop) || len(foreground) != 2 || foreground[1] != "send-keys" || !ImmediateAdjacent(c) || len(c.Sends) != 1 || len(e.b.Cases) != 1 {
				t.Fatalf("immediate/retention/replay: calls=%v case=%+v err=%v", foreground, c, err)
			}
			want := "spawn"
			if kind == "resume" {
				want = "resume"
			}
			if foreground[0] != want || hasArg(c.Start.Argv, "--reuse-finished") != strings.HasPrefix(kind, "reuse-") {
				t.Fatal(c.Start.Argv)
			}
		})
	}
}

func TestCodexReadinessFixedPollSchedule(t *testing.T) {
	r, c, i, _ := collectorFixture(t)
	clock := tmuxfix.NewClock(time.Now())
	r.Now = clock.Now
	waits := make(chan time.Duration, 1)
	advance := make(chan struct{})
	r.Sleep = func(ctx context.Context, d time.Duration) error {
		select {
		case waits <- d:
		case <-ctx.Done():
			return ctx.Err()
		}
		select {
		case <-advance:
			clock.Advance(d)
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	r.Commands = &runner.Commands{Evidence: r.Evidence, Now: clock.Now}
	r.Commands.Execute = func(_ context.Context, argv, _ []string, out, _ io.Writer) (int, error) {
		if argv[1] != "status" || argValue(argv, "--instance-id") != i.Instance {
			return -1, errors.New("unexpected poll target")
		}
		clock.Advance(10 * time.Millisecond)
		_, err := io.WriteString(out, "{\"state\":\"waiting\"}")
		return 0, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	p := startPoller(ctx, r, c, i.Instance, "fixed")
	for n := 0; n < 3; n++ {
		select {
		case d := <-waits:
			if d != 240*time.Millisecond {
				cancel()
				p.stop()
				t.Fatalf("fixed cadence lost command time: %s", d)
			}
		case <-ctx.Done():
			p.stop()
			t.Fatal("poll barrier did not arrive")
		}
		if n < 2 {
			select {
			case advance <- struct{}{}:
			case <-ctx.Done():
				p.stop()
				t.Fatal("poll barrier did not accept advancement")
			}
		}
	}
	samples := p.stop()
	if len(samples) != 3 {
		t.Fatalf("samples=%d", len(samples))
	}
	for n, sample := range samples {
		if sample.Error != "" || !sample.Identity.SameStart(i) || sample.BeforeIdentityRef == "" || sample.AfterIdentityRef == "" {
			t.Fatalf("unbound observation: %+v", sample)
		}
		if n > 0 && sample.Scheduled.Sub(samples[n-1].Scheduled) != 250*time.Millisecond {
			t.Fatal("poller drifted from its fixed schedule")
		}
	}
}

func TestCodexReadinessPhaseWaitingImports(t *testing.T) {
	for _, mode := range []string{"repair", "partial-only", "contradiction", "missing-kind", "incompatible"} {
		t.Run(mode, func(t *testing.T) {
			a := specimenFor(t, "fresh-immediate")
			a.b.Cases[0].After.Errors = []string{"collection gap"}
			if mode == "contradiction" {
				duplicateInput(a, &a.b.Cases[0])
			}
			a.save()
			b := repair(t, "fresh-immediate")
			// All real immediate sends read pending. This selected-repair control
			// deliberately exercises the alternative waiting-origin skip path.
			b.trail(&b.b.Cases[0], func(events []TrailEvent) []TrailEvent {
				for i := range events {
					if events[i].Event == "ad.send_keys.called" {
						events[i].RowState = "waiting"
					}
				}
				return events
			})
			b.save()
			codex := specimenFor(t, "reuse-codex-immediate")
			claude := specimenFor(t, "reuse-claude-immediate")
			e := phaseFixture(t)
			e.c = a.b.Campaign
			e.o.Imports = []string{a.Root, b.Root, codex.Root, claude.Root}
			if mode == "partial-only" {
				e.o.Imports = []string{a.Root, codex.Root, claude.Root}
			}
			if mode == "missing-kind" {
				e.o.Imports = []string{b.Root, codex.Root}
			}
			if mode == "incompatible" {
				e.c.ID = "other"
			}
			calls := 0
			e.r.Commands.Execute = func(context.Context, []string, []string, io.Writer, io.Writer) (int, error) {
				calls++
				return -1, errors.New("unexpected case command")
			}
			err := e.waitingPath(context.Background())
			if mode == "repair" {
				if err != nil || e.b.Skipped != "immediate waiting-origin send already observed" {
					t.Fatalf("%v %+v", err, e.b)
				}
			} else if err == nil {
				t.Fatal("bad imports accepted")
			}
			if calls != 0 {
				t.Fatal("prerequisite refusal/skip issued a prompt")
			}
		})
	}
}

func TestCodexReadinessCleanupAuthority(t *testing.T) {
	modes := []string{"behavior-gap", "final-schema-early-unbound", "missing-owner", "missing-proof", "conflicting-final", "missing-keeper", "false-exit", "invalid-start", "corrupt", "campaign", "unfinished"}
	for _, mode := range neverLaunchedModes {
		modes = append(modes, "never-launched/"+mode)
	}
	for _, mode := range modes {
		t.Run(mode, func(t *testing.T) {
			if variant, ok := strings.CutPrefix(mode, "never-launched/"); ok {
				f := specimenFor(t, "lifecycle-fresh")
				f.neverLaunched(t, variant)
				// Except the deliberately missing/unreadable file, refuse semantic changes
				// with intact load evidence, not through incidental corruption.
				_, loadErr := Load(f.Root)
				switch variant {
				case "missing-stderr":
					if loadErr == nil || !isMissing(loadErr) {
						t.Fatalf("missing stderr did not retain partial load evidence: %v", loadErr)
					}
				case "unreadable-stderr":
					if loadErr == nil {
						t.Fatal("indexed directory was readable as stderr")
					}
				default:
					if loadErr != nil {
						t.Fatalf("cleanup control has unrelated load damage: %v", loadErr)
					}
				}
				l, err := loadCleanup(f.Root, f.b.Campaign, f.b.Attempt)
				if variant == "refused" {
					if err != nil || l.Bundle.Cleanup || len(l.Manifest.Owned) != 3 || l.Manifest.Owned[2].Exited || l.Manifest.Owned[2].PID != 0 || l.Manifest.Owned[2].ProcessStart != "" {
						t.Fatalf("proved refusal lost its historical ownership: %+v %v", l.Manifest.Owned, err)
					}
				} else if err == nil {
					t.Fatal("unproved zero-PID registration authorized cleanup")
				} else if (variant == "wrong-error" || variant == "before-registration") && err.Error() != "prior phase ownership is incomplete or conflicting" {
					t.Fatalf("never-launched control failed for another reason: %v", err)
				}
				return
			}
			f := specimenFor(t, "fresh-ordinary")
			f.b.Cases[0].After.Errors = []string{"unrelated collection gap"}
			for _, o := range f.m.Owned {
				f.JSON("raw/final-"+o.InstanceID+"-"+o.LaunchToken+"-store.json", runner.Snapshot{
					InstanceID: o.InstanceID, Tables: map[string][]runner.Row{
						"spawns":   {{"instance_id": o.InstanceID, "launch_token": o.LaunchToken, "tmux_socket": o.Socket, "pid": o.PID, "proc_starttime": o.ProcessStart}},
						"launches": {{"store_id": f.b.Campaign.Store, "instance_id": o.InstanceID, "launch_token": o.LaunchToken}},
					},
				})
			}
			switch mode {
			case "missing-owner":
				f.m.Owned = nil
			case "false-exit":
				f.m.Owned[0].Exited = false
			case "invalid-start":
				f.m.Owned[0].ProcessStart = "not-a-process-start"
			case "unfinished":
				f.b.Cleanup = false
			case "missing-keeper":
				// TR-12: keep the one real keeper and its valid command envelope;
				// remove only its creation proof, not an unrelated owner invariant.
				f.Put(f.command(t, "keeper-start").Stdout, nil)
			case "missing-proof", "final-schema-early-unbound":
				for n := range f.b.Cases {
					c := &f.b.Cases[n]
					for _, cap := range []*Capture{c.Before, c.AfterText, &c.After, &c.Ended, c.Baseline} {
						if cap != nil {
							cap.IdentityRef = ""
						}
					}
					for n := range c.Samples {
						c.Samples[n].Identity.PID = 0
						c.Samples[n].Identity.ProcessStart = ""
					}
				}
				if mode == "missing-proof" {
					for _, o := range f.m.Owned {
						if err := os.Remove(filepath.Join(f.Root, "raw/final-"+o.InstanceID+"-"+o.LaunchToken+"-store.json")); err != nil {
							t.Fatal(err)
						}
					}
				}
			case "conflicting-final":
				o := f.m.Owned[f.owner(t, f.b.Cases[0])]
				f.JSON("raw/final-"+o.InstanceID+"-"+o.LaunchToken+"-store.json", runner.Snapshot{InstanceID: "foreign"})
			}
			f.save()
			campaign := f.b.Campaign
			if mode == "campaign" {
				campaign.ID = "other"
			}
			if mode == "corrupt" {
				f.Put("raw/readiness.json", []byte("corrupt"))
			}
			l, err := loadCleanup(f.Root, campaign, f.b.Attempt)
			if mode == "behavior-gap" || mode == "final-schema-early-unbound" {
				if err != nil || len(l.Manifest.Owned) != 3 {
					t.Fatalf("valid exit authority refused: %v", err)
				}
				for _, o := range l.Manifest.Owned {
					gone, err := runner.ProcessGone(o.PID, o.ProcessStart)
					if err != nil || !gone {
						t.Fatalf("retained process not gone: %v", err)
					}
				}
			} else if err == nil {
				t.Fatal("invalid cleanup authority accepted")
			} else if mode == "missing-keeper" && err.Error() != "prior keeper differs from its creation receipt" {
				t.Fatalf("keeper-proof control failed for another reason: %v", err)
			}
		})
	}
}

func TestCodexReadinessCleanupReceiptRefusals(t *testing.T) {
	for _, mode := range []string{"missing-finished", "wrong-campaign", "wrong-evidence", "not-exited", "bad-start", "unfinished", "start-schema", "finish-schema", "start-attempt", "finish-attempt", "start-campaign", "missing-evidence", "start-exited"} {
		t.Run(mode, func(t *testing.T) {
			e := phaseFixture(t)
			dir := filepath.Join(e.c.Root, "attempts")
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			start := Receipt{Schema: Schema, Campaign: e.c.ID, Attempt: "old", Evidence: filepath.Join(e.c.Root, "old-evidence")}
			finish := start
			finish.Finished, finish.Exited = true, true
			switch mode {
			case "wrong-campaign":
				finish.Campaign = "other"
			case "wrong-evidence":
				finish.Evidence = "other"
			case "not-exited":
				finish.Exited = false
			case "bad-start":
				start.Finished = true
			case "unfinished":
				finish.Finished = false
			case "start-schema":
				start.Schema++
			case "finish-schema":
				finish.Schema++
			case "start-attempt":
				start.Attempt = "other"
			case "finish-attempt":
				finish.Attempt = "other"
			case "start-campaign":
				start.Campaign = "other"
			case "missing-evidence":
				start.Evidence = ""
			case "start-exited":
				start.Exited = true
			}
			if err := writeJSON(filepath.Join(dir, "old-started.json"), start); err != nil {
				t.Fatal(err)
			}
			if mode != "missing-finished" {
				if err := writeJSON(filepath.Join(dir, "old-finished.json"), finish); err != nil {
					t.Fatal(err)
				}
			}
			config := filepath.Join(e.c.Home, ".config/agent-director/config.toml")
			putTestFile(t, config, []byte("retained"))
			err := e.closeCampaign(context.Background())
			if err == nil || !strings.Contains(err.Error(), "configuration retained") {
				t.Fatal(err)
			}
			got, err := os.ReadFile(config)
			if err != nil || string(got) != "retained" {
				t.Fatal("refusal changed config")
			}
		})
	}
}

func TestCodexReadinessCleanupRechecksLiveProcess(t *testing.T) {
	f := specimenFor(t, "waiting-path")
	pid, start, stop := bindingfix.Child(t)
	f.bindProcess(t, f.owner(t, f.b.Cases[0]), pid, start)
	f.b.Campaign.Root = t.TempDir()
	f.save()
	dir := filepath.Join(f.b.Campaign.Root, "attempts")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	r := Receipt{Schema: Schema, Campaign: f.b.Campaign.ID, Attempt: f.b.Attempt, Evidence: f.Root}
	if err := writeJSON(filepath.Join(dir, r.Attempt+"-started.json"), r); err != nil {
		t.Fatal(err)
	}
	r.Finished, r.Exited = true, true
	if err := writeJSON(filepath.Join(dir, r.Attempt+"-finished.json"), r); err != nil {
		t.Fatal(err)
	}
	e := &exercise{c: f.b.Campaign, o: Options{Attempt: "cleanup"}}
	if err := e.closeCampaign(context.Background()); err == nil || err.Error() != "prior owned process exit cannot be verified" {
		t.Fatalf("live process was trusted: %v", err)
	}
	stop()
	if gone, err := runner.ProcessGone(pid, start); err != nil || !gone {
		t.Fatalf("owned child teardown: %v", err)
	}
}

func TestCodexReadinessConfigRestoration(t *testing.T) {
	for _, mode := range []string{"restore", "config-changed", "backup-changed", "template-changed"} {
		t.Run(mode, func(t *testing.T) {
			e := phaseFixture(t)
			c := e.c
			c.Backup = t.TempDir()
			c.CodexPath = filepath.Join(c.Root, "bin/codex")
			path := filepath.Join(c.Home, ".config/agent-director/config.toml")
			original := []byte("[launch]\ncodex_path = \"original\"\n[unrelated]\nkeep = true\n")
			putTestFile(t, path, original)
			if err := overlayConfig(&c); err != nil {
				t.Fatal(err)
			}
			overlay, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "config-changed":
				overlay = append(overlay, []byte("# operator edit\n")...)
				putTestFile(t, path, overlay)
			case "backup-changed":
				putTestFile(t, filepath.Join(c.Backup, "config-before-codex.toml"), []byte("changed"))
			case "template-changed":
				c.Templates = map[string]string{"live-owned": runner.Digest([]byte("original template"))}
				putTestFile(t, filepath.Join(c.Home, ".config/agent-director/templates/live-owned.toml"), []byte("changed"))
			}
			err = CleanupCampaign(c)
			got, readErr := os.ReadFile(path)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if mode == "restore" {
				if err != nil || !bytes.Equal(got, original) {
					t.Fatalf("restore: %q %v", got, err)
				}
				if _, err := os.Stat(filepath.Join(c.Root, "closed.json")); err != nil {
					t.Fatal(err)
				}
			} else {
				if err == nil || !bytes.Equal(got, overlay) {
					t.Fatalf("conflict overwrote config: %q %v", got, err)
				}
				if _, err := os.Stat(filepath.Join(c.Root, "closed.json")); !os.IsNotExist(err) {
					t.Fatal("refused cleanup closed campaign")
				}
			}
		})
	}
}

// CR-4/TR-3: restoration is reachable through the caller despite a missing-only
// behavioral gap, but a later invalid attempt must prevent any restoration.
func TestCodexReadinessCloseCampaignRestoresAfterAllAttempts(t *testing.T) {
	modes := []string{"restore", "corrupt-later", "unowned-later", "false-receipt", "never-launched/live-seed"}
	for _, mode := range neverLaunchedModes {
		modes = append(modes, "never-launched/"+mode)
	}
	for _, mode := range modes {
		t.Run(mode, func(t *testing.T) {
			scope := t.TempDir()
			first := specimenFor(t, "fresh-ordinary")
			variant, neverLaunched := strings.CutPrefix(mode, "never-launched/")
			if neverLaunched {
				first = specimenFor(t, "lifecycle-fresh")
			}
			second := specimenFor(t, "fresh-separate-enter")
			c := first.b.Campaign
			c.Home, c.Root, c.Backup = filepath.Join(scope, "home"), filepath.Join(scope, "campaign"), filepath.Join(scope, "backup")
			if err := os.MkdirAll(filepath.Join(c.Root, "attempts"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(c.Backup, 0700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(c.Home, ".config/agent-director/config.toml")
			original := []byte("[launch]\ncodex_path = \"original\"\n")
			putTestFile(t, path, original)
			if err := overlayConfig(&c); err != nil {
				t.Fatal(err)
			}
			overlay, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			c.Templates = map[string]string{"live-owned": runner.Digest([]byte("owned template"))}
			template := filepath.Join(c.Home, ".config/agent-director/templates/live-owned.toml")
			putTestFile(t, template, []byte("owned template"))
			history := map[string][]byte{}
			for n, f := range []*specimen{first, second} {
				f.inCampaign(t, c)
				f.b.Attempt = []string{"A", "B"}[n]
				for i := range f.b.Counts.Charges {
					f.b.Counts.Charges[i].Attempt = f.b.Attempt
				}
				for i := range f.b.Cases {
					if f.b.Cases[i].Count != nil {
						f.b.Cases[i].Count.Attempt = f.b.Attempt
					}
				}
				for i := range f.m.Owned {
					pid, start, stop := bindingfix.Child(t)
					if mode != "never-launched/live-seed" || n != 0 || i != f.owner(t, f.b.Cases[0]) {
						stop()
					}
					f.bindProcess(t, i, pid, start)
				}
				f.b.Cases[0].After.Errors = []string{"missing behavioral observation"}
				if mode == "unowned-later" && n == 1 {
					f.m.Owned = nil
				}
				if neverLaunched && n == 0 {
					shape := variant
					if shape == "live-seed" {
						shape = "refused"
					}
					f.neverLaunched(t, shape)
				} else {
					f.save()
				}
				if mode == "corrupt-later" && n == 1 {
					f.Put("raw/readiness.json", []byte("corrupt"))
				}
				receipt := Receipt{Schema: Schema, Campaign: c.ID, Attempt: f.b.Attempt, Evidence: f.Root}
				if err := writeJSON(filepath.Join(c.Root, "attempts", receipt.Attempt+"-started.json"), receipt); err != nil {
					t.Fatal(err)
				}
				receipt.Finished, receipt.Exited = true, true
				if n == 0 && (neverLaunched || mode == "false-receipt") {
					receipt.Exited = false
				}
				if err := writeJSON(filepath.Join(c.Root, "attempts", receipt.Attempt+"-finished.json"), receipt); err != nil {
					t.Fatal(err)
				}
				for _, path := range []string{filepath.Join(f.Root, "manifest.json"), filepath.Join(f.Root, "commands.jsonl"), filepath.Join(f.Root, "raw/readiness.json"), filepath.Join(c.Root, "attempts", receipt.Attempt+"-started.json"), filepath.Join(c.Root, "attempts", receipt.Attempt+"-finished.json")} {
					data, err := os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					history[path] = data
				}
			}
			e := &exercise{c: c, o: Options{Attempt: "cleanup", testRoot: scope}}
			err = e.closeCampaign(context.Background())
			for path, want := range history {
				got, err := os.ReadFile(path)
				if err != nil || !bytes.Equal(got, want) {
					t.Fatalf("campaign close rewrote historical evidence %s: %v", path, err)
				}
			}
			got, readErr := os.ReadFile(path)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if mode == "restore" || mode == "never-launched/refused" {
				if err != nil || !bytes.Equal(got, original) {
					t.Fatalf("missing-only evidence prevented restoration: %q %v", got, err)
				}
				var closed struct {
					Campaign string `json:"campaign"`
				}
				if err := readJSON(c.Root, "closed.json", &closed); err != nil || closed.Campaign != c.ID {
					t.Fatalf("missing closure receipt: %+v %v", closed, err)
				}
				if _, err := os.Stat(template); !os.IsNotExist(err) {
					t.Fatal("owned template survived successful cleanup")
				}
			} else {
				if mode == "never-launched/live-seed" && (err == nil || err.Error() != "prior owned process exit cannot be verified") {
					t.Fatalf("never-launched owner hid a live seed: %v", err)
				}
				if err == nil || !bytes.Equal(got, overlay) {
					t.Fatalf("later invalid attempt restored config: %q %v", got, err)
				}
				if variant == "wrong-error" || variant == "before-registration" {
					if err.Error() != "prior phase has unresolved owned processes; configuration retained\nprior phase ownership is incomplete or conflicting" {
						t.Fatalf("never-launched restoration control failed for another reason: %v", err)
					}
				}
				if _, err := os.Stat(filepath.Join(c.Root, "closed.json")); !os.IsNotExist(err) {
					t.Fatal("refused cleanup closed campaign")
				}
				if _, err := os.Stat(template); err != nil {
					t.Fatal("cleanup began before every attempt validated")
				}
			}
		})
	}
}

// Drive only command returns and clock barriers. Store rows, process identities,
// launch files, captures, counting and cleanup use the existing shared engines.
type readinessCall struct {
	ctx     context.Context
	argv    []string
	out     io.Writer
	errout  io.Writer
	done    chan error
	sleep   bool
	delay   time.Duration
	cleanup bool
}

func driveReadiness(t *testing.T, e *exercise, run func(context.Context) error, command func(readinessCall) error) error {
	t.Helper()
	// Cleanup gets a separate production context. Bound its test barriers too,
	// rather than inheriting the runner's nine-minute deadline after a miss.
	barriers, stopBarriers := context.WithTimeout(context.Background(), 8*time.Second)
	defer stopBarriers()
	ctx, cancel := context.WithTimeout(barriers, 5*time.Second)
	defer cancel()
	historyDeadline, _ := ctx.Deadline()
	calls := make(chan readinessCall)
	barrierFailures := make(chan error, 1)
	invoke := func(parent context.Context, argv []string, out, errout io.Writer, sleep bool, delay time.Duration) error {
		deadline, _ := parent.Deadline()
		callCtx, stop := context.WithTimeout(parent, 3*time.Second)
		defer stop()
		stopOnShutdown := context.AfterFunc(barriers, stop)
		defer stopOnShutdown()
		// The command owns a private buffer. A timed-out acknowledgement may
		// return without racing Commands' read of its retained output buffer.
		var output, errorOutput bytes.Buffer
		c := readinessCall{ctx: callCtx, argv: argv, out: &output, errout: &errorOutput, done: make(chan error, 1), sleep: sleep, delay: delay, cleanup: deadline.After(historyDeadline)}
		label := fmt.Sprintf("command %v", argv)
		if sleep {
			label = fmt.Sprintf("sleep %s (cleanup=%t)", delay, c.cleanup)
		}
		failed := func(stage string) error {
			err := fmt.Errorf("driver %s for %s: %w", stage, label, callCtx.Err())
			if errors.Is(callCtx.Err(), context.DeadlineExceeded) {
				select {
				case barrierFailures <- err:
				default:
				}
			}
			return err
		}
		select {
		case calls <- c:
		case <-callCtx.Done():
			return failed("queue")
		}
		select {
		case err := <-c.done:
			if errors.Is(callCtx.Err(), context.DeadlineExceeded) {
				return failed("acknowledgement")
			}
			if out != nil {
				_, copyErr := io.Copy(out, &output)
				err = errors.Join(err, copyErr)
			}
			if errout != nil {
				_, copyErr := io.Copy(errout, &errorOutput)
				err = errors.Join(err, copyErr)
			}
			return err
		case <-callCtx.Done():
			return failed("acknowledgement")
		}
	}
	e.r.Commands.Execute = func(ctx context.Context, argv, _ []string, out, errout io.Writer) (int, error) {
		runner.RecordCommandPID(ctx, os.Getpid())
		if err := invoke(ctx, argv, out, errout, false, 0); err != nil {
			return 1, err
		}
		return 0, nil
	}
	e.r.Sleep = func(ctx context.Context, delay time.Duration) error { return invoke(ctx, nil, nil, nil, true, delay) }
	clock := tmuxfix.NewClock(e.r.Manifest.Started)
	e.r.Now, e.r.Commands.Now = clock.Now, clock.Now
	finished := make(chan error, 1)
	go func() { finished <- run(ctx) }()
	var waiting []readinessCall
	var lastCommand []string
	watchdog, timedOut := ctx.Done(), false
	for {
		select {
		case err := <-finished:
			select {
			case failure := <-barrierFailures:
				t.Fatalf("missed causal barrier: %v; last command=%v, problems=%+v", failure, lastCommand, e.r.Manifest.Problems)
			default:
			}
			if timedOut || errors.Is(ctx.Err(), context.DeadlineExceeded) {
				t.Fatalf("driver history exceeded 5s: last command=%v, problems=%+v", lastCommand, e.r.Manifest.Problems)
			}
			return err
		case <-barriers.Done():
			cancel()
			t.Fatalf("driver did not finish within the 8s test bound; last command=%v, pending sleeps=%d", lastCommand, len(waiting))
		case <-watchdog:
			// Allow at most the remaining three seconds for cleanup to drain.
			watchdog, timedOut = nil, true
			cancel()
		case c := <-calls:
			if err := c.ctx.Err(); err != nil {
				c.done <- err
				continue
			}
			if c.sleep {
				if c.cleanup {
					// The independent poller has stopped before owned cleanup.
					// A grace/retry wait has no second actor to release it.
					clock.Advance(c.delay)
					c.done <- nil
					continue
				}
				live := waiting[:0]
				for _, old := range waiting {
					if old.ctx.Err() == nil {
						live = append(live, old)
					}
				}
				waiting = append(live, c)
				// A foreground observation wait and the poller's next scheduled
				// read advance together; no sleeps or polling races in the test.
				if len(waiting) == 2 {
					clock.Advance(PollInterval)
					for _, w := range waiting {
						w.done <- nil
					}
					waiting = nil
				}
			} else {
				lastCommand = append([]string(nil), c.argv...)
				err := command(c)
				clock.Advance(10 * time.Millisecond)
				c.done <- err
			}
		}
	}
}

func TestCodexReadinessDriverHistories(t *testing.T) {
	kit := readinessKit(t)
	for _, mode := range []string{
		"pair", "separate", "uncertain-text", "uncertain-send-stderr", "uncertain-send-stdout", "submitted-text", "claude-reuse", "lifecycle",
		"lifecycle-resume-saved", "lifecycle-resume-no-session", "lifecycle-resume-unexpected-success",
		"lifecycle-fresh-unexpected-success", "lifecycle-resume-error", "lifecycle-resume-cancel",
		"lifecycle-resume-unavailable", "lifecycle-resume-malformed", "lifecycle-resume-stdout",
		"zero-submitted", "zero-limit", "zero-last", "budget", "deadline", "planned-waiting", "pause-error", "zero-pause-error",
	} {
		t.Run(mode, func(t *testing.T) {
			zeroCompletion := mode == "zero-limit" || mode == "zero-last"
			pauseFailure := mode == "pause-error" || mode == "zero-pause-error"
			uncertainSend := mode == "uncertain-send-stderr" || mode == "uncertain-send-stdout"
			uncertainty := `{"err_name":"ErrSubmissionUnconfirmed","err_details":{"keys_sent":true,"submission_confirmed":false}}`
			resumeLifecycle := strings.HasPrefix(mode, "lifecycle-resume-")
			lifecycleHistory := resumeLifecycle || mode == "lifecycle-fresh-unexpected-success"
			noSessionSeed := lifecycleHistory && mode != "lifecycle-resume-saved"
			kind := "fresh"
			if resumeLifecycle {
				kind = "resume"
			}
			resumeOutcome := strings.TrimPrefix(mode, "lifecycle-"+kind+"-")
			unexpectedResume := noSessionSeed && resumeOutcome != "no-session"
			unresolvedResume := resumeOutcome == "unavailable"
			var e *exercise
			var prerequisites func(context.Context, []string, []string, io.Writer, io.Writer) (int, error)
			if noSessionSeed {
				// CR-7: retain the real RunPhase finalizer, receipt and runtime.
				f := setupReadinessFixture(t, kit, "valid")
				setup := f.newRun("setup")
				v, err := RunSetup(context.Background(), setup, f.o)
				if err != nil || v.Status != "pass" {
					t.Fatalf("driver campaign setup: %+v %v", v, err)
				}
				c, err := loadCampaignAt(f.o.testRoot, f.o.Root)
				if err != nil {
					t.Fatal(err)
				}
				f.o.Phase, f.o.Attempt = "lifecycle-"+kind, "phase"
				r := f.newRun(f.o.Phase)
				prerequisites = r.Commands.Execute
				e = &exercise{r: r, c: c, o: f.o, b: &Bundle{}}
			} else {
				e = phaseFixture(t)
				paths := e.c
				e.c = specimenFor(t, "fresh-ordinary").b.Campaign
				e.c.ID, e.c.Home, e.c.Root, e.c.CWD = paths.ID, paths.Home, paths.Root, paths.CWD
				e.o.testRoot = paths.Root
				e.c.CodexHome = filepath.Join(e.c.Home, ".codex")
				t.Setenv("HOME", e.c.Home)
				if _, err := apitest.InitStore(filepath.Join(e.c.Home, ".config/agent-director/state.db")); err != nil {
					t.Fatal(err)
				}
				var err error
				e.c.Store, e.c.StoreSchema, err = storeIdentity(context.Background(), e.c.Home)
				if err != nil {
					t.Fatal(err)
				}
				e.o.Phase = "fresh-ordinary"
			}
			priorAttempts := 0
			if mode == "zero-last" {
				priorAttempts = 3
				putTestJSON(t, filepath.Join(e.c.Root, "zero-attempts.json"), zeroAttemptCount{Schema: Schema, Campaign: e.c.ID, Attempts: priorAttempts})
			}
			dbPath := filepath.Join(e.c.Home, ".config/agent-director/state.db")
			var err error
			e.b.Campaign = e.c
			trailPath := filepath.Join(e.c.Home, ".config/agent-director/ad-trail.jsonl")
			putTestFile(t, trailPath, nil)
			if mode == "claude-reuse" {
				e.o.Phase = "reuse-claude-ordinary"
			}
			if zeroCompletion || mode == "lifecycle" {
				e.o.Phase = "concurrent"
				if mode == "lifecycle" {
					e.o.Phase = "lifecycle-fresh"
				}
				e.b.RunID, e.b.Phase = e.r.Manifest.RunID, e.o.Phase
				e.b.Kit, e.b.Product = e.c.Kit, e.c.Product
				e.r.Manifest.Phase = "codex-readiness-" + e.o.Phase
				e.r.Manifest.Candidate = e.c.Kit.BaseCommit + "/" + e.c.Kit.SnapshotTree
				e.r.Manifest.ProviderVersion = e.c.ClaudeVersion
			}
			if mode == "planned-waiting" {
				for _, phase := range []string{"fresh-immediate", "reuse-codex-immediate", "reuse-claude-immediate"} {
					f := specimenFor(t, phase)
					f.inCampaign(t, e.c)
					// Model the driver just before its one waiting-path prompt. The
					// real run had already spent that share before these captures.
					charges := f.b.Counts.Charges[:0]
					for _, charge := range f.b.Counts.Charges {
						if charge.Share != "waiting" {
							charges = append(charges, charge)
						}
					}
					f.b.Counts.Charges = charges
					f.b.Counts.Codex -= f.b.Counts.Waiting
					f.b.Counts.Waiting = 0
					for n := range f.b.Cases {
						c := &f.b.Cases[n]
						if c.Role == "matrix" {
							f.trail(c, func(events []TrailEvent) []TrailEvent {
								for j := range events {
									if events[j].Event == "ad.send_keys.called" {
										events[j].RowState = "pending"
									}
								}
								return events
							})
						}
					}
					f.save()
					e.o.Imports = append(e.o.Imports, f.Root)
				}
				report := analyzeForHome(e.o.Imports, false, e.c.Home)
				requireStatus(t, report, "pass")
				if !report.PendingObserved || report.WaitingObserved || report.Counts.Planned != 12 {
					t.Fatal("waiting-path control lacks completed pending-origin prerequisites")
				}
				putTestJSON(t, filepath.Join(e.c.Root, "counts.json"), report.Counts)
			}
			if mode == "budget" {
				for _, kind := range []string{"fresh", "resume", "reuse-codex", "reuse-claude"} {
					for _, form := range []string{"ordinary", "separate-enter", "immediate"} {
						if _, _, err := ChargeSend(e.c, kind+"-"+form, "prior", "planned", "codex", e.r.Now()); err != nil {
							t.Fatal(err)
						}
					}
				}
			}
			var session, transcript, launchDir, pendingText, nonce, instance, priorAgent string
			var lifeNumber int64
			readinessMoved := false
			var stop func()
			var keeperStop func()
			var processPID int
			var processStart string
			var resumePID int
			var resumeStart string
			resumeFailure := errors.New("controlled resume failure")
			starts, sends, pauses, kills := 0, 0, 0, 0
			var lifecycleVerbs []string
			var states []string
			var chargesAtSend []int
			var inventoryBeforePause Inventory
			stopReason := errors.New("controlled no-enter uncertainty")
			if pauseFailure {
				stopReason = errors.New("controlled pause timeout")
			}
			if uncertainSend {
				stopReason = errors.New("controlled counted-send uncertainty")
			}
			earlyCaptures, lateCaptures := map[string][]byte{}, map[string][]byte{}
			pauseLabel := "case-01"
			if mode == "zero-pause-error" {
				pauseLabel = "zero-0"
			}
			checkPauseCapture := func() error {
				for suffix, want := range lateCaptures {
					ref := "raw/" + pauseLabel + "-pause-error-" + suffix
					got, err := runner.Read(e.r.Evidence.Root, ref)
					if err != nil || !bytes.Equal(got, want) {
						return fmt.Errorf("post-pause capture not retained before cleanup: %s: %v", ref, err)
					}
				}
				for ref, want := range earlyCaptures {
					got, err := runner.Read(e.r.Evidence.Root, ref)
					if err != nil || !bytes.Equal(got, want) {
						return fmt.Errorf("pause error changed earlier capture %s: %v", ref, err)
					}
				}
				return nil
			}
			beforeCleanupStop := func() error {
				if !noSessionSeed {
					return nil
				}
				if st, err := os.Stat(filepath.Dir(e.r.Socket)); err != nil || !st.IsDir() {
					return fmt.Errorf("runtime removed before owned stop: %v", err)
				}
				for _, path := range []string{
					filepath.Join(e.c.Root, "attempts", e.o.Attempt+"-finished.json"),
					filepath.Join(e.r.Evidence.Root, "raw/readiness.json"),
				} {
					if _, err := os.Stat(path); !os.IsNotExist(err) {
						return fmt.Errorf("finalization preceded owned stop: %s: %v", path, err)
					}
				}
				return nil
			}
			command := func(call readinessCall) error {
				verb := call.argv[1]
				if noSessionSeed && call.argv[0] == "tmux" {
					if argValue(call.argv, "-S") != e.r.Socket {
						return errors.New("keeper escaped the private socket")
					}
					switch call.argv[3] {
					case "new-session":
						pid, _, end := bindingfix.Child(t)
						keeperStop = end
						_, err := fmt.Fprintf(call.out, "$1 %d", pid)
						return err
					case "set-option":
						return nil
					case "show-option":
						_, err := io.WriteString(call.out, e.r.Manifest.RunID)
						return err
					case "kill-session":
						if err := beforeCleanupStop(); err != nil {
							return err
						}
						if unexpectedResume {
							gone, err := runner.ProcessGone(resumePID, resumeStart)
							if err != nil || gone == unresolvedResume {
								return fmt.Errorf("resume exit before finalization: gone=%t unresolved=%t: %v", gone, unresolvedResume, err)
							}
						}
						keeperStop()
						return nil
					default:
						return fmt.Errorf("unexpected keeper command %v", call.argv)
					}
				}
				if noSessionSeed && (call.argv[0] == "claude" || call.argv[0] == e.c.CodexPath || verb == "version") {
					_, err := prerequisites(call.ctx, call.argv, nil, call.out, call.errout)
					return err
				}
				if lifecycleHistory && (verb == "spawn" || verb == "resume" || verb == "pause" || verb == "kill") {
					lifecycleVerbs = append(lifecycleVerbs, verb)
				}
				switch verb {
				case "spawn", "resume":
					directResume := noSessionSeed && verb == "resume"
					if directResume {
						if argValue(call.argv, "--instance-id") != instance {
							return errors.New("resume refusal targeted another instance")
						}
						if !unexpectedResume {
							_, err := io.WriteString(call.errout, `{"err_name":"ErrNoSessionId"}`)
							return errors.Join(errors.New("controlled no-session refusal"), err)
						}
						// Unproven replies may also have created a real child/launch.
					}
					starts++
					previousInstance := instance
					instance = argValue(call.argv, "--instance-id")
					if starts > 1 && previousInstance == instance {
						priorExited := len(e.b.Cases) > 0 && e.b.Cases[len(e.b.Cases)-1].Exited
						if noSessionSeed {
							// RunPhase owns its Bundle; check the last bound launch.
							for _, owned := range e.r.Manifest.Owned {
								if owned.InstanceID == instance && owned.LaunchToken != "" && !owned.Native {
									gone, err := runner.ProcessGone(owned.PID, owned.ProcessStart)
									priorExited = owned.Exited && gone && err == nil
								}
							}
						}
						if !priorExited {
							return errors.New("fixture reseed requires a verified prior exit")
						}
						if !unresolvedResume {
							s, err := store.Open(dbPath)
							if err != nil {
								return err
							}
							// Covered Claude fixture replacement also needs exit proof.
							err = storefix.DeleteWithExit(t, s, instance)
							s.Close()
							if err != nil {
								return err
							}
						}
					}
					agent := argValue(call.argv, "--agent")
					if agent == "" {
						agent = "codex"
					}
					// Same-provider resume/reuse changes Launch, not Life. Only
					// switching the provider on a reused ID increments its Life.
					if previousInstance != instance || lifeNumber == 0 {
						lifeNumber = 1
					} else if priorAgent != agent {
						lifeNumber++
					}
					priorAgent = agent
					if noSessionSeed && starts == 1 {
						session, transcript = "", ""
					} else if verb != "resume" {
						session = fmt.Sprintf("session-%d", starts)
						transcript = filepath.Join(e.c.CodexHome, "sessions", session+".jsonl")
						meta, _ := json.Marshal(map[string]any{"type": "session_meta", "payload": map[string]any{"id": session, "cwd": e.c.CWD, "cli_version": "0.166.0"}})
						putTestFile(t, transcript, append(meta, '\n'))
					}
					pid, start, end := bindingfix.Child(t)
					processPID, processStart, stop = pid, start, end
					if directResume {
						resumePID, resumeStart = pid, start
					}
					token := fmt.Sprintf("%016x", starts)
					opts := []apitest.SpawnOption{
						apitest.WithAgent(agent), apitest.WithPID(pid), apitest.WithProcStarttime(start),
						apitest.WithLifeNumber(lifeNumber), apitest.WithLaunchIdentity(store.LaunchIdentity{Token: token, Socket: e.r.Socket, PaneID: "%0", PanePID: pid, PaneStarttime: start}),
					}
					if transcript != "" {
						opts = append(opts, apitest.WithJsonlPath(transcript))
					}
					var err error
					if !directResume || !unresolvedResume {
						if _, err := apitest.SeedSpawn(dbPath, instance, "waiting", e.c.CWD, "off", session, false, opts...); err != nil {
							return err
						}
					}
					launchDir, err = spawn.LaunchDirectory(e.c.Store, token)
					if err != nil {
						return err
					}
					putTestFile(t, filepath.Join(launchDir, "codex-readiness.json"), []byte(`{"watched":true,"reason":""}`))
					putTestFile(t, filepath.Join(launchDir, "codex-log/codex-tui.log"), []byte(e.r.Now().Format(time.RFC3339Nano)+" INFO tui startup initial frame scheduled\n"))
					putTestFile(t, filepath.Join(launchDir, "codex-log/state.db"), []byte("1234567"))
					states = []string{"waiting"}
					if mode == "lifecycle" {
						// The first poll may straddle the Start. The second pending
						// return and later waiting move belong to this modeled launch.
						states = []string{"pending", "pending", "waiting"}
						readinessMoved = false
					}
					if directResume {
						switch resumeOutcome {
						case "error":
							_, err := io.WriteString(call.errout, `{"err_name":"ErrTmuxUnresponsive"}`)
							return errors.Join(resumeFailure, err)
						case "malformed":
							_, err := io.WriteString(call.errout, `{"err_name":"ErrNoSessionId"`)
							return errors.Join(resumeFailure, err)
						case "stdout":
							_, err := io.WriteString(call.out, `{"err_name":"ErrNoSessionId"}`)
							return errors.Join(resumeFailure, err)
						case "cancel":
							_, err := io.WriteString(call.errout, `{"err_name":"ErrNoSessionId"}`)
							return errors.Join(context.Canceled, err)
						}
					}
					_, err = fmt.Fprintf(call.out, `{"instance_id":%q}`, instance)
					return err
				case "status":
					state := "pending"
					if len(states) != 0 {
						state = states[0]
						if len(states) > 1 {
							states = states[1:]
						}
					}
					if mode == "lifecycle" && state == "waiting" {
						if !readinessMoved {
							event, err := json.Marshal(TrailEvent{Event: "ad.spawn.state_transition", Time: e.r.Now().UTC(), Instance: instance, Trigger: "codex_ready", Cause: "codex_tui_readiness_marker", Prior: "pending", New: "waiting"})
							if err != nil {
								return err
							}
							putTestFile(t, trailPath, append(event, '\n'))
							readinessMoved = true
						}
						_, err := fmt.Fprintf(call.out, `{"state":%q,"confirmations":{"state":{"source":"agent_log"}}}`, state)
						return err
					}
					_, err := fmt.Fprintf(call.out, `{"state":%q}`, state)
					return err
				case "send-keys":
					sends++
					n, err := LoadCounts(e.c)
					if err != nil {
						return err
					}
					chargesAtSend = append(chargesAtSend, n.Codex)
					if text := argValue(call.argv, "--text"); text != "" {
						pendingText = text
						if strings.HasPrefix(text, "Remember the word ") {
							nonce = strings.TrimSuffix(strings.Fields(text)[3], ".")
						}
					}
					if mode == "uncertain-text" {
						if _, err := io.WriteString(call.out, `{"err_name":"ErrSubmissionUnconfirmed","err_details":{"keys_sent":true,"submission_confirmed":false}}`); err != nil {
							return err
						}
						return stopReason
					}
					if mode == "deadline" {
						return context.DeadlineExceeded
					}
					outcome := "ok"
					if uncertainSend {
						outcome = "ErrSubmissionUnconfirmed"
					}
					event, _ := json.Marshal(map[string]any{"ts": e.r.Now().UTC(), "event": "ad.send_keys.called", "instance_id": instance, "caller_pid": os.Getpid(), "row_state": "waiting", "allow_pending": hasArg(call.argv, "--allow-pending"), "outcome": outcome})
					putTestFile(t, trailPath, append(event, '\n'))
					if !hasArg(call.argv, "--no-enter") || mode == "submitted-text" || mode == "zero-submitted" {
						b, err := os.ReadFile(transcript)
						if err != nil {
							return err
						}
						for _, payload := range []map[string]string{{"type": "user_message", "message": pendingText}, {"type": "task_complete", "last_agent_message": nonce}} {
							row, _ := json.Marshal(map[string]any{"type": "event_msg", "payload": payload})
							b = append(b, append(row, '\n')...)
						}
						putTestFile(t, transcript, b)
						if !hasArg(call.argv, "--no-enter") {
							states = []string{"working", "working", "waiting"}
						}
					}
					if uncertainSend {
						out := call.errout
						if mode == "uncertain-send-stdout" {
							out = call.out
						}
						_, err := io.WriteString(out, uncertainty)
						return errors.Join(stopReason, err)
					}
				case "pause", "kill":
					if verb == "pause" {
						pauses++
						if pauseFailure {
							index, err := e.r.Evidence.Index()
							if err != nil {
								return err
							}
							for ref := range index {
								if strings.HasPrefix(ref, "raw/"+pauseLabel+"-before-") || strings.HasPrefix(ref, "raw/"+pauseLabel+"-after-") {
									b, err := runner.Read(e.r.Evidence.Root, ref)
									if err != nil {
										return err
									}
									earlyCaptures[ref] = b
								}
							}
							trail, _ := json.Marshal(map[string]any{"ts": e.r.Now().UTC(), "event": "ad.pause.diagnostic", "instance_id": instance})
							for suffix, path := range map[string]string{"codex-tui.log": filepath.Join(launchDir, "codex-log/codex-tui.log"), "rollout.jsonl": transcript, "trail.jsonl": trailPath} {
								b, err := os.ReadFile(path)
								if err != nil {
									return err
								}
								addition := []byte(e.r.Now().Format(time.RFC3339Nano) + " INFO post-pause diagnostic\n")
								if suffix == "rollout.jsonl" {
									addition = []byte("{\"type\":\"event_msg\",\"payload\":{\"type\":\"task_complete\",\"last_agent_message\":\"post-pause diagnostic\"}}\n")
								} else if suffix == "trail.jsonl" {
									addition = append(trail, '\n')
								}
								lateCaptures[suffix] = append(b, addition...)
								putTestFile(t, path, lateCaptures[suffix])
							}
						}
						if mode == "pair" && pauses == 1 {
							if err := readJSON(e.r.Evidence.Root, "raw/case-01-sizes.json", &inventoryBeforePause); err != nil {
								return fmt.Errorf("inventory not retained before pause: %w", err)
							}
							if err := os.Remove(filepath.Join(launchDir, "codex-log/state.db")); err != nil {
								return err
							}
						}
					} else {
						kills++
						if err := beforeCleanupStop(); err != nil {
							return err
						}
						if unresolvedResume {
							// The readable row is still the exited seed. Its kill is a
							// no-op and cannot prove the unseen resumed child exited.
							_, err := io.WriteString(call.out, "{}")
							return err
						}
						if noSessionSeed {
							gone, err := runner.ProcessGone(resumePID, resumeStart)
							if err != nil || gone {
								return fmt.Errorf("resumed process not live before cleanup: gone=%t: %v", gone, err)
							}
						}
						if pauseFailure {
							if len(lateCaptures) != 3 || len(earlyCaptures) < 4 {
								return errors.New("pause error control did not reach both capture boundaries")
							}
							if err := checkPauseCapture(); err != nil {
								return err
							}
						}
					}
					stop()
					s, err := store.Open(dbPath)
					if err != nil {
						return err
					}
					defer s.Close()
					row, err := s.GetSpawn(instance)
					if err != nil {
						return err
					}
					if verb == "pause" && session != "" {
						applied := storefix.ApplyAgentHook(t, s, instance, "SessionEnd", session, storefix.HookAgent(row.Agent))
						if !applied.Applied {
							return errors.New("owned SessionEnd was not recorded")
						}
						row, err = s.GetSpawn(instance)
						if err != nil {
							return err
						}
					}
					// A kill only stops the child; pause also waits for the terminal row.
					if verb == "pause" && row.State != "ended" {
						gone, err := runner.ProcessGone(processPID, processStart)
						if err != nil || !gone {
							return fmt.Errorf("pause child exit unverified: gone=%t: %v", gone, err)
						}
						exit := store.ProcessExit{PID: processPID, Start: processStart, AtMillis: e.r.Now().UnixMilli()}
						var res store.CondResult
						var recorded bool
						if row.EndReportedAtMillis <= 0 {
							// b.e37: a no-session pause has no SessionEnd. Use the
							// deliberate-pause writer after the exact child's exit.
							_, res, recorded, err = s.MarkPauseEndedIfSameLifeFrom(instance, row.Snapshot, exit)
						} else {
							_, res, recorded, err = s.RecoveryWrites(row).MarkEndedIfSameLifeFrom(instance, row.Snapshot, exit)
						}
						if err != nil {
							return err
						}
						if res != store.CondApplied || !recorded {
							return fmt.Errorf("pause terminal update rejected: result=%v recorded=%t", res, recorded)
						}
					}
					if verb == "pause" && pauseFailure {
						return stopReason // Later get sees exit; the failed pause still failed.
					}
				case "read-pane", "get":
				default:
					return fmt.Errorf("unexpected driver command %v", call.argv)
				}
				_, err := io.WriteString(call.out, "{}")
				return err
			}
			run := func(ctx context.Context) error {
				switch mode {
				case "pair", "claude-reuse", "budget", "pause-error":
					return e.dispatch(ctx)
				case "planned-waiting":
					return e.waitingPath(ctx)
				case "lifecycle":
					return e.lifecycle(ctx, "fresh")
				case "lifecycle-resume-saved", "lifecycle-resume-no-session", "lifecycle-resume-unexpected-success":
					return e.lifecycle(ctx, "resume")
				case "uncertain-send-stderr", "uncertain-send-stdout":
					_, err := e.start(ctx, "live-"+e.r.Manifest.RunID+"-uncertain", "fresh", "ordinary", "matrix", nil, "saffron")
					return err
				case "zero-submitted", "zero-limit", "zero-last", "zero-pause-error":
					return e.concurrent(ctx)
				default:
					_, err := e.start(ctx, "live-"+e.r.Manifest.RunID+"-separate", "fresh", "separate-enter", "matrix", nil, "saffron")
					return err
				}
			}
			var phaseErr error
			err = driveReadiness(t, e, func(ctx context.Context) error {
				if noSessionSeed {
					phaseCtx, cancel := context.WithCancel(ctx)
					defer cancel()
					if resumeOutcome == "cancel" {
						// TR-8: cancel after invoke copies stderr, before Commands.Run
						// records Timeout; callback cancellation could lose the bytes.
						execute := e.r.Commands.Execute
						e.r.Commands.Execute = func(ctx context.Context, argv, env []string, out, errout io.Writer) (int, error) {
							exit, err := execute(ctx, argv, env, out, errout)
							if len(argv) > 1 && argv[1] == "resume" {
								cancel()
							}
							return exit, err
						}
					}
					_, err := RunPhase(phaseCtx, e.r, e.o)
					return err
				}
				e.r.Finalize = func(context.Context) error {
					if zeroCompletion || resumeLifecycle || mode == "lifecycle" {
						var err error
						e.b.Counts, err = LoadCounts(e.c)
						if err != nil {
							return err
						}
						e.b.Cleanup = true
						for _, owned := range e.r.Manifest.Owned {
							e.b.Cleanup = e.b.Cleanup && owned.Exited
						}
					}
					return e.r.Evidence.JSON("raw/readiness.json", e.b)
				}
				_, err := e.r.ExecutePhase(ctx, func(ctx context.Context, _ *runner.Run) error {
					phaseErr = run(ctx)
					return phaseErr
				}, nil)
				return err
			}, command)
			if err != nil {
				t.Fatalf("phase finalization: %v", err)
			}
			manifest, err := runner.ReadManifest(e.r.Evidence.Root)
			if err != nil || manifest.Artifacts["raw/readiness.json"].SHA256 == "" {
				t.Fatalf("phase lost retained evidence: %v", err)
			}
			cleanupProblems := map[string]bool{}
			for _, problem := range manifest.Problems {
				if noSessionSeed {
					if problem.SignalID == "phase" && phaseErr == nil && problem.Status == "not_completed" {
						phaseErr = errors.New(problem.Reason)
						continue
					}
					if unresolvedResume && problem.Status == "not_completed" {
						if problem.SignalID == "cleanup" && strings.Contains(problem.Reason, "owned process exit unverified; inspect before reusing") || problem.SignalID == "runtime-cleanup" && problem.Reason == "owned process exit unverified; private runtime directory retained" {
							cleanupProblems[problem.SignalID] = true
							continue
						}
					}
					t.Fatalf("unexpected RunPhase failure: %+v; phase error=%v; owned=%+v", problem, phaseErr, manifest.Owned)
				}
				if problem.SignalID != "phase" || phaseErr == nil || problem.Reason != phaseErr.Error() {
					t.Fatalf("unexpected cleanup/finalization failure: %+v; phase error=%v; owned=%+v", problem, phaseErr, manifest.Owned)
				}
			}
			var verdict runner.Verdict
			if err := readJSON(e.r.Evidence.Root, "verdict.json", &verdict); err != nil {
				t.Fatal(err)
			}
			wantStatus := "pass"
			if phaseErr != nil {
				wantStatus = "not_completed"
			}
			if noSessionSeed {
				// The real analyzer may add independent fixture-evidence results,
				// but it must retain the exact driver failure and never pass it.
				if unexpectedResume {
					found := false
					for _, result := range verdict.Results {
						found = found || phaseErr != nil && result.SignalID == "phase" && result.Status == "not_completed" && result.Reason == phaseErr.Error()
					}
					if !found || verdict.Status == "pass" {
						t.Fatalf("RunPhase verdict erased resume failure: %+v", verdict)
					}
				}
			} else if verdict.Status != wantStatus || len(verdict.Results) != 1 || verdict.Results[0].SignalID != "phase" || verdict.Results[0].Status != wantStatus || phaseErr != nil && verdict.Results[0].Reason != phaseErr.Error() {
				t.Fatalf("retained driver verdict: want %s, got %+v", wantStatus, verdict)
			}
			n, err := LoadCounts(e.c)
			if err != nil {
				t.Fatal(err)
			}
			if lifecycleHistory {
				ownedRows := manifest.Owned
				if noSessionSeed {
					ownedRows = nil
					keepers := 0
					for _, owned := range manifest.Owned {
						if owned.Native {
							keepers++
							gone, err := runner.ProcessGone(owned.PID, owned.ProcessStart)
							if !owned.Exited || !gone || err != nil {
								t.Fatalf("keeper exit unverified: %+v %v", owned, err)
							}
						} else {
							ownedRows = append(ownedRows, owned)
						}
					}
					if keepers != 1 {
						t.Fatalf("RunPhase lost its keeper: %+v", manifest.Owned)
					}
				}
				wantVerbs := []string{"spawn", "pause", "resume", "pause", "resume", "pause", "spawn", "pause"}
				wantCases := 4
				if noSessionSeed {
					wantVerbs, wantCases = []string{"spawn", "pause", "resume", "spawn", "pause"}, 2
				}
				wantOwned, wantKills := wantCases, 0
				if unexpectedResume {
					wantVerbs, wantCases = []string{"spawn", "pause", "resume", "kill"}, 1
					wantOwned, wantKills = 2, 1
					if unresolvedResume {
						wantVerbs = append(wantVerbs, "kill")
						wantKills = 2
					}
					wantError := "resume unexpectedly succeeded without a session; inspect before continuation"
					if resumeOutcome == "error" || resumeOutcome == "malformed" || resumeOutcome == "stdout" {
						wantError = resumeFailure.Error() + "\nresume refusal unproven; inspect before continuation"
					}
					if resumeOutcome == "cancel" {
						wantError = context.Canceled.Error() + "\nresume refusal unproven; inspect before continuation"
					}
					if phaseErr == nil || phaseErr.Error() != wantError {
						t.Fatalf("unproven resume did not stop with its own error: want %q, got %v", wantError, phaseErr)
					}
				} else if phaseErr != nil || len(manifest.Problems) != 0 {
					t.Fatalf("resume lifecycle/cleanup failed: %v %+v", phaseErr, manifest.Problems)
				}
				var retained Bundle
				if err := readJSON(e.r.Evidence.Root, "raw/readiness.json", &retained); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(lifecycleVerbs, wantVerbs) || starts != wantOwned || pauses != wantCases || kills != wantKills || sends != 0 || n.Codex != 0 || n.Claude != 0 || len(n.Charges) != 0 || len(retained.Cases) != wantCases || len(ownedRows) != wantOwned || len(retained.Lifecycles) != 1 || retained.Cleanup == unresolvedResume {
					t.Fatalf("resume lifecycle created extra work/ownership or lost cleanup: verbs=%v counts=%+v cases=%+v owned=%+v", lifecycleVerbs, n, retained.Cases, manifest.Owned)
				}
				seed := retained.Cases[0]
				life := retained.Lifecycles[0]
				wantRole := "seed-codex"
				if kind == "fresh" {
					wantRole = "lifecycle-start"
				}
				if seed.Role != wantRole || seed.Kind != "fresh" || life.Kind != kind {
					t.Fatalf("lifecycle lost its first Start: %+v %+v", seed, life)
				}
				for i, c := range retained.Cases {
					o := ownedRows[i]
					if len(c.Sends) != 0 || c.Count != nil || !c.Exited || !o.Exited || o.LaunchToken == "" || o.PID <= 0 || o.ProcessStart == "" || o.LaunchToken != c.Ended.Identity.Launch || o.InstanceID != seed.After.Identity.Instance || argValue(c.Start.Argv, "--instance-id") != seed.After.Identity.Instance {
						t.Fatalf("unbound or unexited lifecycle ownership: case=%+v owned=%+v", c, o)
					}
				}
				if noSessionSeed {
					if life.Start != seed.ID || life.Resume != "" || life.NoSession == nil || seed.Ended.Identity.Session != "" || seed.Ended.Identity.Transcript != "" || !seed.Ended.RolloutAbsent || seed.Ended.RolloutRef != "" {
						t.Fatalf("no-session seed/refusal binding lost: %+v %+v", seed, life)
					}
					var raw runner.Snapshot
					if err := readJSON(e.r.Evidence.Root, seed.Ended.IdentityRef, &raw); err != nil {
						t.Fatal(err)
					}
					for _, field := range []string{"session_id", "jsonl_path"} {
						if value, present := raw.Tables["spawns"][0][field]; !present || value != nil {
							t.Fatalf("seed %s is not explicitly null: %+v", field, raw)
						}
					}
					wantExit := 1
					if resumeOutcome == "unexpected-success" || unresolvedResume {
						wantExit = 0
					}
					if life.NoSession.ExitCode != wantExit || life.NoSession.Timeout != (resumeOutcome == "cancel") || life.NoSession.SpawnError != "" || !reflect.DeepEqual(life.NoSession.Argv, []string{seed.Start.Argv[0], "resume", "--instance-id", seed.After.Identity.Instance}) {
						t.Fatalf("wrong recorded resume: %+v", life.NoSession)
					}
					log, err := runner.Read(e.r.Evidence.Root, "commands.jsonl")
					if err != nil {
						t.Fatal(err)
					}
					matches := 0
					for _, line := range bytes.Split(bytes.TrimSpace(log), []byte{'\n'}) {
						var cmd runner.Command
						if err := json.Unmarshal(line, &cmd); err != nil {
							t.Fatal(err)
						}
						if reflect.DeepEqual(cmd, *life.NoSession) {
							matches++
						}
					}
					if matches != 1 {
						t.Fatalf("NoSession command recorded %d times", matches)
					}
					wantOut, wantErr := "", ""
					switch resumeOutcome {
					case "no-session", "cancel":
						wantErr = `{"err_name":"ErrNoSessionId"}`
					case "error":
						wantErr = `{"err_name":"ErrTmuxUnresponsive"}`
					case "malformed":
						wantErr = `{"err_name":"ErrNoSessionId"`
					case "stdout":
						wantOut = `{"err_name":"ErrNoSessionId"}`
					}
					if wantOut != "" || wantErr != "" {
						for ref, want := range map[string]string{life.NoSession.Stdout: wantOut, life.NoSession.Stderr: wantErr} {
							data, err := runner.Read(e.r.Evidence.Root, ref)
							if err != nil || string(data) != want {
								t.Fatalf("resume stream %s = %q, want %q: %v", ref, data, want, err)
							}
						}
					}
				} else {
					first, resumed := retained.Cases[1], retained.Cases[2]
					if life.NoSession != nil || life.Start != first.ID || life.Resume != resumed.ID || first.Role != "lifecycle-start" || first.Kind != "resume" || resumed.Role != "lifecycle-resumed" || seed.Ended.Identity.Session == "" || seed.Ended.Identity.Session != first.Ended.Identity.Session || first.Ended.Identity.Session != resumed.Ended.Identity.Session || first.Baseline == nil || resumed.Baseline == nil || !reflect.DeepEqual(*first.Baseline, seed.Ended) || !reflect.DeepEqual(*resumed.Baseline, first.Ended) {
						t.Fatalf("saved seed bypassed its normal resume chain: %+v", retained)
					}
				}
				if unexpectedResume {
					if life.Reuse != "" {
						t.Fatalf("unexpected success continued to reuse: %+v", life)
					}
					owned := ownedRows[len(ownedRows)-1]
					gone, exitErr := runner.ProcessGone(resumePID, resumeStart)
					if resumePID <= 0 || resumeStart == "" || resumePID == ownedRows[0].PID && resumeStart == ownedRows[0].ProcessStart || owned.InstanceID != seed.After.Identity.Instance || owned.Agent != "codex" || owned.Socket != e.r.Socket || owned.CWD != e.c.CWD || exitErr != nil || gone == unresolvedResume {
						t.Fatalf("resumed child/ownership lost: %+v gone=%t err=%v", owned, gone, exitErr)
					}
					if unresolvedResume {
						if owned.Exited || owned.PID != 0 || owned.ProcessStart != "" || owned.LaunchToken != "" || !cleanupProblems["cleanup"] || !cleanupProblems["runtime-cleanup"] {
							t.Fatalf("unavailable identity lost its unresolved obligation: %+v problems=%+v", owned, manifest.Problems)
						}
					} else if !owned.Exited || owned.PID != resumePID || owned.ProcessStart != resumeStart || owned.LaunchToken == "" || owned.LaunchToken == seed.Ended.Identity.Launch {
						t.Fatalf("unproven resume lacks distinct launch exit proof: %+v", owned)
					}
				} else {
					reused := retained.Cases[len(retained.Cases)-1]
					if life.Reuse != reused.ID || reused.Role != "lifecycle-reused" || reused.Kind != "reuse-codex" || !hasArg(reused.Start.Argv, "--reuse-finished") || reused.After.Identity.Launch == seed.After.Identity.Launch || reused.Before == nil || reused.Before.Identity.State != "waiting" {
						t.Fatalf("reuse lost new no-input waiting Start: %+v", reused)
					}
				}
				if noSessionSeed {
					for _, finished := range []bool{false, true} {
						suffix := "started"
						if finished {
							suffix = "finished"
						}
						var receipt Receipt
						want := Receipt{Schema: Schema, Campaign: e.c.ID, Attempt: e.o.Attempt, Evidence: e.r.Evidence.Root, Finished: finished, Exited: finished && !unresolvedResume}
						if err := readJSON(e.c.Root, "attempts/"+e.o.Attempt+"-"+suffix+".json", &receipt); err != nil || receipt != want {
							t.Fatalf("RunPhase %s receipt: got %+v, want %+v: %v", suffix, receipt, want, err)
						}
					}
					st, err := os.Stat(filepath.Dir(e.r.Socket))
					if unresolvedResume {
						if err != nil || !st.IsDir() {
							t.Fatalf("unresolved resume lost runtime: %v", err)
						}
					} else if !os.IsNotExist(err) {
						t.Fatalf("verified cleanup left runtime: %v", err)
					}
					if retained.RunID != manifest.RunID || retained.Attempt != e.o.Attempt || retained.Phase != e.o.Phase || !reflect.DeepEqual(retained.Counts, n) {
						t.Fatalf("RunPhase finalized another attempt or count: %+v", retained)
					}
				}
				return
			}
			if uncertainSend {
				// b.np2: an observed reply cannot turn uncertain transport into
				// success, replay the input, or refund its persisted charge.
				observe := mode == "uncertain-send-stderr"
				if starts != 1 || sends != 1 || len(e.b.Cases) != 1 || len(chargesAtSend) != 1 || chargesAtSend[0] != 1 || n.Codex != 1 || n.Planned != 1 || len(n.Charges) != 1 {
					t.Fatalf("uncertain send replayed or lost charge: starts=%d sends=%d counts=%+v at-send=%v", starts, sends, n, chargesAtSend)
				}
				c := e.b.Cases[0]
				if c.Count == nil || *c.Count != n.Charges[0] || len(c.Sends) != 1 || c.Sends[0].ExitCode != 1 || !manifest.Owned[0].Exited {
					t.Fatalf("uncertain command/charge/exit evidence lost: %+v", c)
				}
				wantOut, wantErr := uncertainty, ""
				if observe {
					wantOut, wantErr = "", uncertainty
				}
				for ref, want := range map[string]string{c.Sends[0].Stdout: wantOut, c.Sends[0].Stderr: wantErr} {
					got, err := runner.Read(e.r.Evidence.Root, ref)
					if err != nil || string(got) != want {
						t.Fatalf("retained send stream %s = %q, want %q: %v", ref, got, want, err)
					}
				}
				if observe {
					if phaseErr != nil || pauses != 1 || kills != 0 || !c.Exited || c.Problem != "" || c.After.Ended.Before(c.Sends[0].Ended) {
						t.Fatalf("stderr uncertainty did not finish observation: pauses=%d kills=%d case=%+v err=%v", pauses, kills, c, phaseErr)
					}
					if err := VerifyWholeInput(e.r.Evidence.Root, e.c, c); err != nil {
						t.Fatal(err)
					}
				} else if !errors.Is(phaseErr, stopReason) || pauses != 0 || kills != 1 || c.Exited || c.Problem != phaseErr.Error() {
					t.Fatalf("stdout uncertainty was accepted as continuation: pauses=%d kills=%d case=%+v err=%v", pauses, kills, c, phaseErr)
				}
				return
			}
			if pauseFailure {
				wantCount := 1
				if mode == "zero-pause-error" {
					wantCount = 0
				}
				if !errors.Is(phaseErr, stopReason) || starts != 1 || sends != 1 || pauses != 1 || kills != 1 || n.Codex != wantCount || n.Claude != 0 || len(e.b.Cases) != 1 || !manifest.Owned[0].Exited {
					t.Fatalf("pause error retried/sent/charged or lost cleanup: starts=%d sends=%d pauses=%d kills=%d count=%+v err=%v", starts, sends, pauses, kills, n, phaseErr)
				}
				c := e.b.Cases[0]
				if c.Exited || c.Problem != phaseErr.Error() || c.Pause.ExitCode != 1 || len(c.Ended.Errors) != 0 || c.Ended.Identity.State != "ended" || c.Ended.IdentityRef != "raw/"+pauseLabel+"-pause-error-identity.json" || c.Ended.RecordRef != "raw/"+pauseLabel+"-pause-error-readiness.json" || c.Ended.RolloutBytes != int64(len(lateCaptures["rollout.jsonl"])) {
					t.Fatalf("diagnostic capture promoted failed pause to success or lost facts: %+v", c)
				}
				if err := checkPauseCapture(); err != nil {
					t.Fatal(err)
				}
				for _, ref := range []string{c.Ended.IdentityRef, c.Ended.RecordRef, c.Ended.LogRef, c.Ended.RolloutRef, c.Ended.TrailRef} {
					b, err := runner.Read(e.r.Evidence.Root, ref)
					if err != nil || manifest.Artifacts[ref] != (runner.Artifact{SHA256: runner.Digest(b), Bytes: int64(len(b))}) {
						t.Fatalf("manifest lost pause-error artifact %s: %v", ref, err)
					}
				}
				return
			}
			if mode == "uncertain-text" || mode == "submitted-text" || mode == "zero-submitted" || mode == "budget" || mode == "deadline" {
				if phaseErr == nil || starts != 1 || pauses != 0 || kills != 1 || len(e.b.Cases) != 1 || e.b.Cases[0].Problem == "" || e.b.Cases[0].After.IdentityRef == "" || !e.r.Manifest.Owned[0].Exited {
					t.Fatalf("refusal lost evidence/cleanup or continued: starts=%d sends=%d pauses=%d kills=%d err=%v cases=%+v", starts, sends, pauses, kills, phaseErr, e.b.Cases)
				}
				wantSends, wantCount := 1, 0
				if mode == "budget" {
					wantSends, wantCount = 0, 12
				}
				if sends != wantSends || n.Codex != wantCount {
					t.Fatalf("refusal sent/charged again: %d %+v", sends, n)
				}
				if mode == "uncertain-text" && !errors.Is(phaseErr, stopReason) || mode == "deadline" && !errors.Is(phaseErr, context.DeadlineExceeded) {
					t.Fatalf("wrong refusal/deadline cause: %v", phaseErr)
				}
				if mode == "zero-submitted" {
					var attempts zeroAttemptCount
					if err := readJSON(e.c.Root, "zero-attempts.json", &attempts); err != nil || attempts.Attempts != 1 {
						t.Fatalf("submission caused another zero-turn attempt: %+v %v", attempts, err)
					}
				}
				if mode == "submitted-text" || mode == "zero-submitted" {
					if !strings.Contains(phaseErr.Error(), "unexpected user message in zero-input boundary") {
						t.Fatal(phaseErr)
					}
				}
				return
			}
			if phaseErr != nil {
				t.Fatal(phaseErr)
			}
			for _, c := range e.b.Cases {
				if !c.Exited || c.Ended.Identity.Session == "" || c.Ended.Identity.Launch == "" || c.After.IdentityRef == "" || !strings.Contains(c.Ended.IdentityRef, "-ended-identity.json") || c.Ended.Identity.Agent == "codex" && c.Ended.Identity.EndReported == 0 {
					t.Fatalf("missing retained launch/session/exit: %+v", c)
				}
			}
			switch mode {
			case "pair":
				a, b := e.b.Cases[0], e.b.Cases[1]
				if starts != 2 || sends != 2 || n.Codex != 2 || a.Count == nil || b.Count == nil || a.Nonce != b.Nonce || b.Baseline == nil || a.Ended.Identity.Session != b.After.Identity.Session || a.After.Identity.Launch == b.After.Identity.Launch || argValue(b.Start.Argv, "--instance-id") != argValue(a.Start.Argv, "--instance-id") {
					t.Fatal("fresh/resume pair lost counted seed identity")
				}
				log, err := runner.Read(e.r.Evidence.Root, a.After.LogRef)
				if err != nil {
					t.Fatal(err)
				}
				if !inventoryBeforePause.Complete || inventoryBeforePause.Total == nil || *inventoryBeforePause.Total != int64(len(log)+7) || a.Size == nil || a.Size.Total == nil || *a.Size.Total != *inventoryBeforePause.Total || a.Size.Charge != a.Count.ID || a.Size.Ended.After(a.Pause.Started) {
					t.Fatal("pre-pause inventory was lost or relabeled")
				}
			case "separate":
				c := e.b.Cases[0]
				if sends != 2 || n.Codex != 1 || len(chargesAtSend) != 2 || chargesAtSend[0] != 0 || chargesAtSend[1] != 1 || c.AfterText == nil || !hasArg(c.Sends[0].Argv, "--no-enter") || argValue(c.Sends[1].Argv, "--text") != "" || hasArg(c.Sends[1].Argv, "--no-enter") {
					t.Fatalf("text/charged Enter sequence: %+v counts=%+v", c, n)
				}
			case "claude-reuse":
				seed, reused := e.b.Cases[0], e.b.Cases[1]
				if starts != 2 || sends != 1 || n.Codex != 1 || n.Claude != 0 || len(seed.Sends) != 0 || seed.Count != nil || seed.Ended.Identity.Agent != "claude" || reused.After.Identity.Agent != "codex" || !hasArg(reused.Start.Argv, "--reuse-finished") || seed.Ended.Identity.Session == reused.After.Identity.Session {
					t.Fatal("Claude seed/reuse issued input or lost new conversation")
				}
			case "planned-waiting":
				c := e.b.Cases[0]
				if starts != 1 || sends != 1 || pauses != 1 || n.Waiting != 1 || n.Planned != 12 || n.Codex != 13 || n.Repair != 0 || c.Role != "planned-waiting" || c.Kind != "fresh" || c.Before == nil || !hasArg(c.Sends[0].Argv, "--allow-pending") || c.Count == nil || c.Count.Share != "waiting" {
					t.Fatalf("planned waiting issuance: %+v %+v", c, n)
				}
			case "lifecycle":
				if starts != 3 || sends != 0 || pauses != 3 || n.Codex != 0 || n.Claude != 0 || len(e.b.Lifecycles) != 1 || e.b.Lifecycles[0].Resume == "" || e.b.Lifecycles[0].Reuse == "" || e.b.Cases[0].Ended.Identity.Session != e.b.Cases[1].After.Identity.Session || e.b.Cases[1].Ended.Identity.Session == e.b.Cases[2].After.Identity.Session {
					t.Fatal("zero-prompt lifecycle lost resume/reuse history")
				}
				// cr-e37d observed no session here. Preserve analyzer coverage of
				// the saved-empty branch using this existing modeled driver history.
				retainDriverPrerequisites(t, e)
				if _, err := loadForHome(e.r.Evidence.Root, e.c.Home); err != nil {
					t.Fatal(err)
				}
				valid := analyzeForHome([]string{e.r.Evidence.Root}, false, e.c.Home)
				requireStatus(t, valid, "pass")
				result(t, valid, "lifecycle-fresh/item4", "pass")
				m, err := runner.ReadManifest(e.r.Evidence.Root)
				if err != nil {
					t.Fatal(err)
				}
				// All cases stay valid; only the resume link points back at the
				// initial Start. The lifecycle guard must name that lost chain.
				e.b.Lifecycles[0].Resume = e.b.Lifecycles[0].Start
				putTestJSON(t, filepath.Join(e.r.Evidence.Root, "raw/readiness.json"), e.b)
				m.Artifacts, err = e.r.Evidence.Index()
				if err != nil {
					t.Fatal(err)
				}
				putTestJSON(t, filepath.Join(e.r.Evidence.Root, "manifest.json"), m)
				if _, err := loadForHome(e.r.Evidence.Root, e.c.Home); err != nil {
					t.Fatal(err)
				}
				changed := analyzeForHome([]string{e.r.Evidence.Root}, false, e.c.Home)
				requireStatus(t, changed, "fail")
				row := result(t, changed, "lifecycle-fresh/item4", "fail")
				if row.Reason != "lifecycle resume lost conversation" {
					t.Fatalf("unattributed saved-empty lifecycle mutation: %+v", row)
				}
			case "zero-limit", "zero-last":
				// CR-6: consuming the final allowance is a completed observation,
				// not a fifth reservation failure that poisons compatible imports.
				want := 4 - priorAttempts
				var count zeroAttemptCount
				if err := readJSON(e.c.Root, "zero-attempts.json", &count); err != nil || count.Attempts != 4 || starts != want || sends != want || pauses != want || kills != 0 || n.Codex != 0 || n.Claude != 0 || len(e.b.Cases) != want || len(manifest.Owned) != want || len(manifest.Problems) != 0 {
					t.Fatalf("last valid attempt did not finish normally: count=%+v starts=%d sends=%d pauses=%d kills=%d problems=%+v err=%v", count, starts, sends, pauses, kills, manifest.Problems, err)
				}
				for j, c := range e.b.Cases {
					id := fmt.Sprintf("zero-%d", priorAttempts+j)
					if c.ID != id || c.Problem != "" || c.Count != nil || len(c.Sends) != 1 || !hasArg(c.Sends[0].Argv, "--no-enter") || !hasArg(c.Sends[0].Argv, "--allow-pending") || argValue(c.Start.Argv, "--instance-id") != "live-"+e.r.Manifest.RunID+"-"+id {
						t.Fatalf("lost cumulative zero-turn evidence: %+v", c)
					}
				}
				retainDriverPrerequisites(t, e)
				if _, err := loadForHome(e.r.Evidence.Root, e.c.Home); err != nil {
					t.Fatal(err)
				}
				only := analyzeForHome([]string{e.r.Evidence.Root}, false, e.c.Home)
				requireStatus(t, only, "not_completed")
				missing := result(t, only, "concurrent", "not_completed")
				if only.ConcurrentObserved || only.ConcurrentAttempts != want || missing.Reason != ErrMissing.Error() {
					t.Fatalf("missing overlap misclassified: %+v", missing)
				}
				for _, row := range only.Verdict.Results {
					if row.SignalID != "concurrent" && row.Status != "pass" {
						t.Fatalf("unobserved attempt manufactured another problem: %+v", row)
					}
				}
				result(t, only, "concurrent/runtime/phase", "pass")
				witness := specimenFor(t, "fresh-immediate")
				witness.inCampaign(t, e.c)
				witness.save()
				for _, roots := range [][]string{{e.r.Evidence.Root, witness.Root}, {witness.Root, e.r.Evidence.Root}} {
					report := analyzeForHome(roots, false, e.c.Home)
					requireStatus(t, report, "pass")
					result(t, report, "concurrent", "pass")
					result(t, report, "concurrent/runtime/phase", "pass")
					if !report.ConcurrentObserved || report.ConcurrentAttempts != want+2 {
						t.Fatal("compatible immediate witness lost zero-turn attempts")
					}
				}
			}
		})
	}
}

func TestCodexReadinessZeroAttemptCapPersistsAcrossDrivers(t *testing.T) {
	first := phaseFixture(t)
	campaign := first.c
	starts, sends := 0, 0
	startFailure := errors.New("controlled Start failure")
	for attempt := 0; attempt < 5; attempt++ {
		e := phaseFixture(t)
		e.c, e.b.Campaign = campaign, campaign
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		e.r.Commands.Execute = func(ctx context.Context, argv, _ []string, out, _ io.Writer) (int, error) {
			if argv[1] == "status" {
				<-ctx.Done()
				return 1, ctx.Err()
			}
			if argv[1] == "send-keys" {
				sends++
				return 1, errors.New("unexpected send after failed Start")
			}
			starts++
			var count zeroAttemptCount
			if err := readJSON(campaign.Root, "zero-attempts.json", &count); err != nil || count.Attempts != attempt+1 {
				t.Errorf("attempt was not durable before Start: %+v %v", count, err)
			}
			if argValue(argv, "--instance-id") != fmt.Sprintf("live-%s-zero-%d", e.r.Manifest.RunID, attempt) {
				t.Error("phase rerun reused a zero-turn attempt number")
			}
			if attempt%2 == 1 {
				cancel()
				return 1, ctx.Err()
			}
			return 1, startFailure
		}
		err := e.concurrent(ctx)
		contextErr := ctx.Err()
		deadline, _ := ctx.Deadline()
		expired := !time.Now().Before(deadline)
		cancel()
		if expired || errors.Is(contextErr, context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("attempt %d exceeded its watchdog: context=%v err=%v", attempt, contextErr, err)
		}
		var wantContextErr error
		if attempt%2 == 1 {
			wantContextErr = context.Canceled
		}
		if contextErr != wantContextErr {
			t.Fatalf("attempt %d context=%v, want %v", attempt, contextErr, wantContextErr)
		}
		if attempt < 4 {
			want := startFailure
			if attempt%2 == 1 {
				want = context.Canceled
			}
			if !errors.Is(err, want) {
				t.Fatalf("attempt %d returned %v, want %v", attempt, err, want)
			}
		}
		if err == nil {
			t.Fatal("failed Start or exhausted budget was accepted")
		}
		var count zeroAttemptCount
		if err := readJSON(campaign.Root, "zero-attempts.json", &count); err != nil || count.Attempts != min(attempt+1, 4) || count.Campaign != campaign.ID {
			t.Fatalf("failed/interrupted attempt was refunded: %+v %v", count, err)
		}
		if attempt < 4 && (len(e.b.Cases) != 1 || e.b.Cases[0].Start.Stdout == "" || e.b.Cases[0].Problem == "") {
			t.Fatal("failed attempt lost retained command/evidence")
		}
		if attempt == 4 && (len(e.b.Cases) != 0 || len(e.r.Manifest.Owned) != 0 || !strings.Contains(err.Error(), "zero-turn attempt limit exhausted (4/4)")) {
			t.Fatal("fifth driver reached Start instead of refusing")
		}
	}
	if starts != 4 || sends != 0 {
		t.Fatalf("campaign cap: starts=%d sends=%d", starts, sends)
	}
}

func TestCodexReadinessZeroAttemptPersistenceRefusals(t *testing.T) {
	// CR-5: absent/null accounting cannot become a fresh four-attempt allowance.
	for _, mode := range []string{"missing", "malformed", "omitted", "null", "wrong-type", "fractional", "negative", "invalid", "unreadable", "explicit-zero"} {
		t.Run(mode, func(t *testing.T) {
			e := phaseFixture(t)
			path := filepath.Join(e.c.Root, "zero-attempts.json")
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "malformed":
				putTestFile(t, path, []byte("not JSON"))
			case "omitted", "null", "wrong-type", "fractional":
				record := map[string]any{"schema": Schema, "campaign": e.c.ID}
				switch mode {
				case "null":
					record["attempts"] = nil
				case "wrong-type":
					record["attempts"] = "0"
				case "fractional":
					record["attempts"] = 0.5
				}
				putTestJSON(t, path, record)
			case "negative":
				putTestJSON(t, path, zeroAttemptCount{Schema: Schema, Campaign: e.c.ID, Attempts: -1})
			case "invalid":
				putTestJSON(t, path, zeroAttemptCount{Schema: Schema, Campaign: e.c.ID, Attempts: 5})
			case "unreadable":
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
			case "explicit-zero":
				putTestJSON(t, path, zeroAttemptCount{Schema: Schema, Campaign: e.c.ID, Attempts: 0})
			}
			before, _ := os.ReadFile(path)
			calls := 0
			startFailure := errors.New("controlled first Start failure")
			e.r.Commands.Execute = func(ctx context.Context, argv, _ []string, _, _ io.Writer) (int, error) {
				if mode == "explicit-zero" && argv[1] == "status" {
					<-ctx.Done()
					return 1, ctx.Err()
				}
				calls++
				if mode == "explicit-zero" && argv[1] == "spawn" {
					var count zeroAttemptCount
					if err := readJSON(e.c.Root, "zero-attempts.json", &count); err != nil || count.Attempts != 1 || count.Campaign != e.c.ID {
						t.Errorf("explicit zero was not reserved before Start: %+v %v", count, err)
					}
					return 1, startFailure
				}
				return 1, errors.New("unexpected command after persistence refusal")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			err := e.concurrent(ctx)
			deadline, _ := ctx.Deadline()
			if ctx.Err() != nil || !time.Now().Before(deadline) || errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("persistence refusal outlived its watchdog or returned a deadline: context=%v err=%v", ctx.Err(), err)
			}
			if mode == "explicit-zero" {
				var count zeroAttemptCount
				if readErr := readJSON(e.c.Root, "zero-attempts.json", &count); readErr != nil || count.Attempts != 1 || calls != 1 || !errors.Is(err, startFailure) || len(e.b.Cases) != 1 || len(e.r.Manifest.Owned) != 1 {
					t.Fatalf("explicit-zero control failed or refunded Start: %+v calls=%d err=%v read=%v", count, calls, err, readErr)
				}
				return
			}
			if err == nil || calls != 0 || len(e.b.Cases) != 0 || len(e.r.Manifest.Owned) != 0 {
				t.Fatalf("persistence refusal reset the budget: calls=%d err=%v", calls, err)
			}
			if (mode == "omitted" || mode == "null") && err.Error() != "cumulative zero-turn attempt count requires an explicit integer" {
				t.Fatalf("absent accounting refused for another reason: %v", err)
			}
			if mode == "missing" {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatal("missing attempt ledger was recreated")
				}
			} else if mode == "unreadable" {
				if st, err := os.Stat(path); err != nil || !st.IsDir() {
					t.Fatal("unreadable attempt ledger was replaced")
				}
			} else if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
				t.Fatal("invalid attempt ledger was reset")
			}
		})
	}
}
