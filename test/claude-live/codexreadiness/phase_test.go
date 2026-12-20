package codexreadiness

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/gabemahoney/agent-director/internal/spawn"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/execfix"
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
	c := Campaign{Schema: Schema, CodexVersion: CodexVersion, ID: "phase-test", Home: r.Home, Root: root, CWD: root, CodexHome: filepath.Join(r.Home, ".codex"), Store: "phase-store", CodexTemplate: "live-codex", ClaudeTemplate: "live-claude"}
	if err := os.MkdirAll(c.CodexHome, 0700); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(root, "counts.json"), Counts{Schema: Schema, Campaign: c.ID}); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(root, "zero-attempts.json"), zeroAttemptCount{Schema: Schema, Campaign: c.ID}); err != nil {
		t.Fatal(err)
	}
	b := &Bundle{Schema: Schema, Campaign: c, Attempt: "A", PollMilliseconds: 250}
	return &exercise{r: r, c: c, b: b, o: Options{Attempt: "A"}, goalEnvironment: goalEnvironmentFixture{home: c.Home, codexHome: c.CodexHome, socket: r.Socket}}
}

// Repair 7: an exit proof must refresh a late agent binding on the same Start,
// without accepting a replaced Start/process or granting pane fallback.
func TestCodexReadinessLatePIDExit(t *testing.T) {
	for _, mode := range []string{"ended-late-pid", "no-pid", "launch", "life", "socket", "pid", "start", "pane-pid", "pane-start"} {
		t.Run(mode, func(t *testing.T) {
			e := phaseFixture(t)
			t.Setenv("HOME", e.c.Home)
			db := filepath.Join(e.c.Home, ".config/agent-director/state.db")
			if _, err := apitest.InitStore(db); err != nil {
				t.Fatal(err)
			}
			var err error
			e.c.Store, e.c.StoreSchema, err = storeIdentity(context.Background(), e.c.Home)
			if err != nil {
				t.Fatal(err)
			}
			pid, start, stop := bindingfix.Child(t)
			id := "live-" + e.r.Manifest.RunID + "-late-pid"
			if _, err := apitest.SeedSpawn(db, id, "pending", e.c.CWD, "off", "", false,
				apitest.WithAgent("codex"), apitest.WithNoPID(), apitest.WithLifeNumber(1),
				apitest.WithLaunchIdentity(store.LaunchIdentity{Token: "0123456789abcdef", Socket: e.r.Socket, PaneID: "%0", PanePID: pid, PaneStarttime: start})); err != nil {
				t.Fatal(err)
			}
			prior, snapshot, err := ReadIdentity(context.Background(), e.c, id)
			if err != nil {
				t.Fatal(err)
			}
			paneOptIn := strings.HasPrefix(mode, "pane-")
			e.r.Manifest.Owned = []runner.Owned{{Agent: "codex", InstanceID: id, Socket: e.r.Socket, AllowPaneExit: paneOptIn}}
			if err := e.r.BindOwned(snapshot); err != nil {
				t.Fatal(err)
			}
			if o := e.r.Manifest.Owned[0]; o.PID != 0 || o.ProcessStart != "" || prior.PID != 0 || prior.ProcessStart != "" {
				t.Fatalf("fixture failed to bind the initial NULL agent: %+v %+v", prior, o)
			}
			calls := 0
			e.r.Commands.Execute = func(context.Context, []string, []string, io.Writer, io.Writer) (int, error) {
				calls++
				return 1, errors.New("no stop authorized without a process identity")
			}
			e.r.Sleep = func(context.Context, time.Duration) error {
				return errors.New("exit check unexpectedly retried")
			}
			if mode != "no-pid" && !paneOptIn {
				if _, err := apitest.BindReadSurfaceProcess(db, id, pid); err != nil {
					t.Fatal(err)
				}
			}
			stop()
			if mode == "ended-late-pid" {
				s, err := store.Open(db)
				if err != nil {
					t.Fatal(err)
				}
				row, err := s.GetSpawn(id)
				if err != nil {
					s.Close()
					t.Fatal(err)
				}
				exit := store.ProcessExit{PID: pid, Start: start, AtMillis: e.r.Now().UnixMilli()}
				_, res, recorded, err := s.MarkPauseEndedIfSameLifeFrom(id, row.Snapshot, exit)
				s.Close()
				if err != nil || res != store.CondApplied || !recorded {
					t.Fatalf("direct fixture failed to retain real ended process: %v %v %t", err, res, recorded)
				}
			}
			current, _, err := ReadIdentity(context.Background(), e.c, id)
			if err != nil || !prior.SameStart(current) {
				t.Fatalf("late process publication changed Start: %+v %v", current, err)
			}
			c := Case{After: Capture{Identity: prior}, Ended: Capture{Identity: current}}
			wantError := ""
			switch mode {
			case "no-pid":
				wantError = ErrMissing.Error() + ": owned Start has not recorded an agent process identity"
				if err := e.pauseCase(context.Background(), &c, e.c, 0, "no-pid"); !errors.Is(err, ErrMissing) || err.Error() != wantError || calls != 0 || c.Pause.Stdout != "" {
					t.Fatalf("PID-less startup dispatched pause or lost missing cause: %v calls=%d", err, calls)
				}
			case "launch", "life", "socket":
				// The prior capture/owner names the replaced Start; the actual
				// store still supplies the complete, different current identity.
				wantError = "owned Start changed before process check"
				if mode == "launch" {
					c.Ended.Identity.Launch = "fedcba9876543210"
					e.r.Manifest.Owned[0].LaunchToken = c.Ended.Identity.Launch
				} else if mode == "life" {
					c.Ended.Identity.Life++
				} else {
					c.Ended.Identity.Socket += "-prior"
					e.r.Manifest.Owned[0].Socket = c.Ended.Identity.Socket
				}
			case "pid", "start":
				wantError = "owned agent process identity changed"
				o := &e.r.Manifest.Owned[0]
				o.PID, o.ProcessStart = pid, start
				if mode == "pid" {
					o.PID++
				} else {
					o.ProcessStart += "0"
				}
			case "pane-pid", "pane-start":
				wantError = "owned pane process identity changed"
				o := &e.r.Manifest.Owned[0]
				if mode == "pane-pid" {
					o.PanePID++
				} else {
					o.PaneStart += "0"
				}
			}
			before := e.r.Manifest.Owned[0]
			err = e.markExited(context.Background(), &c, 0)
			if wantError != "" {
				if err == nil || err.Error() != wantError || c.Exited || !c.ExitedAt.IsZero() || e.r.Manifest.Owned[0] != before || calls != 0 {
					t.Fatalf("replaced/missing identity gained exit authority: mode=%s case=%+v owner=%+v err=%v", mode, c, e.r.Manifest.Owned[0], err)
				}
				return
			}
			o := e.r.Manifest.Owned[0]
			if err != nil || !c.Exited || c.ExitedAt.IsZero() || !o.Exited || !o.StoppedAt.Equal(c.ExitedAt) || o.PID != pid || o.ProcessStart != start || o.AllowPaneExit || current.State != "ended" || calls != 0 {
				t.Fatalf("direct stale-owner exit did not rebind the ended real process: case=%+v owner=%+v err=%v", c, o, err)
			}
		})
	}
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
			// This semantic import control needs independently observed prefixes.
			for _, f := range []*specimen{a, b, codex, claude} {
				f.modeledObservations(t)
			}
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

// b.e37, t2.hm7.64.xw: fresh installs need no config or invented backup;
// cleanup restores absence only while the exact overlay remains owned.
func TestCodexReadinessAbsentConfigOverlay(t *testing.T) {
	c := phaseFixture(t).c
	c.Backup = t.TempDir()
	c.CodexPath = filepath.Join(c.Root, "bin/codex")
	path := filepath.Join(c.Home, ".config/agent-director/config.toml")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := overlayConfig(&c); err != nil {
		t.Fatalf("overlay of absent config failed: %v", err)
	}
	overlay, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if _, err := toml.Decode(string(overlay), &cfg); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	var campaign map[string]any
	if err := json.Unmarshal(raw, &campaign); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cfg, map[string]any{"launch": map[string]any{"codex_path": c.CodexPath}}) || campaign["config_absent_before"] != true || c.ConfigBefore != "" || c.ConfigOverlay != runner.Digest(overlay) {
		t.Fatalf("fresh overlay or provenance incorrect: config=%#v campaign=%s", cfg, raw)
	}
	if _, err := os.Lstat(filepath.Join(c.Backup, "config-before-codex.toml")); !os.IsNotExist(err) {
		t.Fatalf("absent config got a backup: %v", err)
	}
	var saved Campaign
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	if err := restoreConfig(saved); err != nil {
		t.Fatalf("campaign reload lost absence restoration: %v", err)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("reloaded campaign did not restore absence: %v", err)
	}
}

// b.e37, t2.hm7.64.xw: exercise cleanup independently of overlay setup,
// including the persisted additive flag understood only by the repaired tree.
func TestCodexReadinessAbsentConfigRestoration(t *testing.T) {
	for _, mode := range []string{"remove-overlay", "already-absent", "changed"} {
		t.Run(mode, func(t *testing.T) {
			c := phaseFixture(t).c
			c.Backup = t.TempDir()
			path := filepath.Join(c.Home, ".config/agent-director/config.toml")
			overlay := []byte("[launch]\ncodex_path = \"owned-overlay\"\n")
			putTestFile(t, path, overlay)
			c.ConfigOverlay = runner.Digest(overlay)
			raw, err := json.Marshal(c)
			if err != nil {
				t.Fatal(err)
			}
			var campaign map[string]any
			if err := json.Unmarshal(raw, &campaign); err != nil {
				t.Fatal(err)
			}
			campaign["config_absent_before"] = true
			raw, err = json.Marshal(campaign)
			if err != nil {
				t.Fatal(err)
			}
			var saved Campaign
			if err := json.Unmarshal(raw, &saved); err != nil {
				t.Fatal(err)
			}
			if mode == "already-absent" {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "changed" {
				overlay = append(overlay, []byte("# operator edit\n")...)
				putTestFile(t, path, overlay)
			}
			err = restoreConfig(saved)
			if mode == "changed" {
				got, readErr := os.ReadFile(path)
				if err == nil || err.Error() != "configuration changed during run; operator inspection required; no removal" || readErr != nil || !bytes.Equal(got, overlay) {
					t.Fatalf("changed config was not preserved: %q %v %v", got, err, readErr)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				if _, err := os.Lstat(path); !os.IsNotExist(err) {
					t.Fatalf("cleanup did not restore absence: %v", err)
				}
			}
		})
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

// b.e37, t2.hm7.64.2t: cr-e37q's unsigned attempt stopped before Start;
// its keeper-only exit proof must permit restoration without excusing a launch.
func TestCodexReadinessCloseCampaignNeverStartedCase(t *testing.T) {
	for _, mode := range []string{"restore", "start-argv", "start-partial", "start-time-only", "logged-spawn", "logged-resume", "after-launch", "after-instance", "other-start-exact", "other-start-near-match"} {
		t.Run(mode, func(t *testing.T) {
			scope := t.TempDir()
			f := specimenFor(t, "fresh-ordinary")
			c := f.b.Campaign
			c.Home, c.Root, c.Backup = filepath.Join(scope, "home"), filepath.Join(scope, "campaign"), filepath.Join(scope, "backup")
			c.CodexHome = filepath.Join(c.Home, ".codex")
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
			f.inCampaign(t, c)
			other := f.b.Cases[0]
			start := other.Start
			otherOwner := f.owner(t, other)
			keepOther := strings.HasPrefix(mode, "other-start-")
			f.b.Phase, f.m.Phase = "not-signed-in", "codex-readiness-not-signed-in"
			f.b.Cases = []Case{{ID: "not-signed-in", Kind: "fresh", Form: "none", Role: "startup", Problem: "unsigned fixture has inherited system/project configuration; no launch"}}
			if keepOther {
				f.b.Cases = append(f.b.Cases, other)
			}
			owners := f.m.Owned[:0]
			for i, owned := range f.m.Owned {
				if owned.Native || keepOther && i == otherOwner {
					owners = append(owners, owned)
				}
			}
			f.m.Owned = owners
			for i := range f.m.Owned {
				pid, processStart, stop := bindingfix.Child(t)
				stop()
				f.bindProcess(t, i, pid, processStart)
			}
			// Retain prerequisite/keeper receipts and, for mixed Cases, the
			// other Case's exact Start and its supporting managed observations.
			var commands []byte
			for _, line := range bytes.Split(bytes.TrimSpace(f.Read("commands.jsonl")), []byte{'\n'}) {
				var command runner.Command
				if err := json.Unmarshal(line, &command); err != nil {
					t.Fatal(err)
				}
				if len(command.Argv) > 1 && command.Argv[0] == start.Argv[0] && command.Argv[1] != "version" {
					if !keepOther || (command.Argv[1] == "spawn" || command.Argv[1] == "resume") && !reflect.DeepEqual(command, start) {
						continue
					}
				}
				commands = append(commands, append(line, '\n')...)
			}
			var nearMatch runner.Command
			switch mode {
			case "start-argv":
				f.b.Cases[0].Start = start
			case "start-partial":
				f.b.Cases[0].Start.Name = "start-not-recorded"
			case "start-time-only":
				f.b.Cases[0].Start.Started = start.Started
			case "logged-spawn", "logged-resume":
				start.Argv[1] = strings.TrimPrefix(mode, "logged-")
				data, err := json.Marshal(start)
				if err != nil {
					t.Fatal(err)
				}
				commands = append(commands, append(data, '\n')...)
			case "after-launch":
				f.b.Cases[0].After.Identity.Launch = "retained-launch"
			case "after-instance":
				f.b.Cases[0].After.Identity.Instance = argValue(start.Argv, "--instance-id")
			case "other-start-near-match":
				// Preserve the exact Start above; add a distinct, valid log
				// record with the same argv, rather than corrupting that Start.
				nearMatch = start
				nearMatch.Name += "-unattributed"
				nearMatch.Stdout, nearMatch.Stderr = "raw/near-match.stdout", "raw/near-match.stderr"
				f.Put(nearMatch.Stdout, f.Read(start.Stdout))
				f.Put(nearMatch.Stderr, f.Read(start.Stderr))
				data, err := json.Marshal(nearMatch)
				if err != nil {
					t.Fatal(err)
				}
				commands = append(commands, append(data, '\n')...)
			}
			f.Put("commands.jsonl", commands)
			f.save()
			// Partial captures may be missing, but corruption or a command
			// mismatch must not supply any control's ownership refusal.
			loaded, loadErr := loadForHome(f.Root, c.Home)
			if !loaded.Attributable || loadErr != nil && !isMissing(loadErr) {
				t.Fatalf("control refused before ownership validation: %v", loadErr)
			}
			if mode == "other-start-near-match" {
				if err := checkCommandEvidence(loaded, nearMatch); err != nil {
					t.Fatalf("separately indexed near-match launch is invalid: %v", err)
				}
			}
			receipt := Receipt{Schema: Schema, Campaign: c.ID, Attempt: f.b.Attempt, Evidence: f.Root}
			putTestJSON(t, filepath.Join(c.Root, "attempts", receipt.Attempt+"-started.json"), receipt)
			receipt.Finished, receipt.Exited = true, true
			putTestJSON(t, filepath.Join(c.Root, "attempts", receipt.Attempt+"-finished.json"), receipt)
			e := &exercise{c: c, o: Options{Attempt: "cleanup", testRoot: scope}}
			closeErr := e.closeCampaign(context.Background())
			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "restore" || mode == "other-start-exact" {
				if closeErr != nil || !bytes.Equal(got, original) {
					t.Fatalf("never-started Case prevented restoration: config=%q error=%v", got, closeErr)
				}
				var closed struct {
					Campaign string `json:"campaign"`
				}
				if err := readJSON(c.Root, "closed.json", &closed); err != nil || closed.Campaign != c.ID {
					t.Fatalf("missing campaign closure receipt: %+v %v", closed, err)
				}
			} else {
				const refusal = "prior phase has unresolved owned processes; configuration retained\nprior Start has no retained owned process"
				if closeErr == nil || closeErr.Error() != refusal {
					t.Fatalf("partial launch lost ownership refusal: got %v, want %q", closeErr, refusal)
				}
				if !bytes.Equal(got, overlay) {
					t.Fatalf("refused cleanup changed overlay: %q", got)
				}
				if _, err := os.Stat(filepath.Join(c.Root, "closed.json")); !os.IsNotExist(err) {
					t.Fatalf("refused cleanup wrote closure receipt: %v", err)
				}
			}
		})
	}
}

// CR-4/TR-3: restoration is reachable through the caller despite a missing-only
// behavioral gap, but a later invalid attempt must prevent any restoration.
func TestCodexReadinessCloseCampaignRestoresAfterAllAttempts(t *testing.T) {
	modes := []string{"restore", "corrupt-later", "unowned-later", "false-receipt", "never-launched/live-seed"}
	modes = append(modes, "pane-restore", "pane-alive", "pane-mismatch", "pane-inconsistent", "pane-store", "pane-socket", "pane-token", "pane-cause")
	modes = append(modes, "goal-pane-restore", "goal-pane-alive", "goal-pane-mismatch", "goal-pane-inconsistent", "goal-pane-missing", "goal-pane-cause")
	for _, mode := range neverLaunchedModes {
		modes = append(modes, "never-launched/"+mode)
	}
	for _, mode := range modes {
		t.Run(mode, func(t *testing.T) {
			scope := t.TempDir()
			goalClose := strings.HasPrefix(mode, "goal-pane-")
			if goalClose {
				mode = strings.TrimPrefix(mode, "goal-")
			}
			first := specimenFor(t, "fresh-ordinary")
			paneClose := strings.HasPrefix(mode, "pane-")
			if goalClose {
				first = goalSpecimen(t, "paused-goal")
				first.save() // inCampaign reloads the serialized bundle.
			} else if paneClose {
				first = startupSpecimen(t, "pre-trust-off")
				// The real pre-trust capture supplies one startup and its keeper.
				identity := first.b.Cases[0].After.Identity
				owners := first.m.Owned[:0]
				for _, owned := range first.m.Owned {
					if owned.Native || owned.InstanceID == identity.Instance && owned.LaunchToken == identity.Launch {
						owners = append(owners, owned)
					}
				}
				first.m.Owned = owners
				first.save()
			}
			variant, neverLaunched := strings.CutPrefix(mode, "never-launched/")
			if neverLaunched {
				first = specimenFor(t, "lifecycle-fresh")
			}
			second := specimenFor(t, "fresh-separate-enter")
			if paneClose {
				// Keep both private cleanup controls on the real cr-e37i
				// product/profile when the first is a new startup/goal capture.
				second = specimenFor(t, "cr-e37i-fresh-separate-enter-1")
			}
			c := first.b.Campaign
			c.Home, c.Root, c.Backup = filepath.Join(scope, "home"), filepath.Join(scope, "campaign"), filepath.Join(scope, "backup")
			c.CodexHome = filepath.Join(c.Home, ".codex")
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
			var paneStop func()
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
				if paneClose && n == 0 {
					item := &f.b.Cases[0]
					if goalClose {
						item = &f.b.Cases[1]
					}
					caseIndex := f.owner(t, *item)
					pid, start, stop := bindingfix.Child(t)
					paneStop = stop
					if mode != "pane-alive" {
						stop()
					}
					if mode == "pane-mismatch" {
						pid, start, _ = bindingfix.Child(t)
						start = "1" // a live numeric PID with a different start is not proof
					}
					f.bindProcess(t, caseIndex, 0, "")
					o := &f.m.Owned[caseIndex]
					o.Exited, o.StoppedAt = false, time.Time{}
					o.AllowPaneExit, o.PanePID, o.PaneStart, o.EndCause = false, 0, "", ""
					o.CWD = filepath.Join(c.Root, "untrusted-"+f.b.Attempt)
					if goalClose {
						o.CWD = c.CWD
					}
					item.Exited, item.ExitedAt = false, time.Time{}
					if item.Startup != nil {
						item.Startup.CWD, item.Startup.TrustRestored = o.CWD, false
					}
					if goalClose {
						// Match paused-goal-1: no behavioral argv was ever captured.
						item.LaunchArgvRef = ""
						item.Problem = ErrMissing.Error() + ": owned Start has not recorded an agent process identity"
					}
					for _, cap := range []*Capture{item.Before, &item.After, &item.Ended} {
						if cap == nil || cap.IdentityRef == "" {
							continue
						}
						var snapshot runner.Snapshot
						if err := json.Unmarshal(f.Read(cap.IdentityRef), &snapshot); err != nil {
							t.Fatal(err)
						}
						row := snapshot.Tables["spawns"][0]
						row["pid"], row["proc_starttime"], row["pane_pid"], row["pane_starttime"] = nil, nil, pid, start
						if mode == "pane-missing" {
							delete(row, "pane_pid")
							delete(row, "pane_starttime")
						}
						f.JSON(cap.IdentityRef, snapshot)
					}
					corruptPaneSample := false
					for j := range item.Samples {
						sample := &item.Samples[j]
						for _, ref := range []string{sample.BeforeIdentityRef, sample.AfterIdentityRef} {
							if ref == "" {
								continue
							}
							var snapshot runner.Snapshot
							if err := json.Unmarshal(f.Read(ref), &snapshot); err != nil {
								t.Fatal(err)
							}
							row := snapshot.Tables["spawns"][0]
							row["pid"], row["proc_starttime"], row["pane_pid"], row["pane_starttime"] = nil, nil, pid, start
							if mode == "pane-missing" {
								delete(row, "pane_pid")
								delete(row, "pane_starttime")
							}
							if mode == "pane-inconsistent" && !corruptPaneSample && runner.Text(row, "launch_token") == o.LaunchToken {
								row["pane_starttime"] = "123"
								corruptPaneSample = true
							}
							f.JSON(ref, snapshot)
						}
					}
					if mode == "pane-inconsistent" && !corruptPaneSample {
						t.Fatal("no matching launched pane sample to alter")
					}
					// Old full cleanup snapshots had launch facts but no pane columns.
					final := runner.Snapshot{InstanceID: o.InstanceID, Tables: map[string][]runner.Row{
						"spawns":   {{"instance_id": o.InstanceID, "launch_token": o.LaunchToken, "tmux_socket": o.Socket, "pid": nil, "proc_starttime": nil}},
						"launches": {{"store_id": c.Store, "instance_id": o.InstanceID, "launch_token": o.LaunchToken, "provider": "codex", "end_cause": "process_exited", "ended_at_ms": f.m.Finished.UnixMilli()}},
					}}
					switch mode {
					case "pane-store":
						final.Tables["launches"][0]["store_id"] = "foreign"
					case "pane-socket":
						final.Tables["spawns"][0]["tmux_socket"] = "foreign"
					case "pane-token":
						final.Tables["launches"][0]["launch_token"] = "foreign"
					case "pane-cause":
						final.Tables["launches"][0]["end_cause"] = "unknown"
					}
					f.JSON("raw/final-"+o.InstanceID+"-"+o.LaunchToken+"-store.json", final)
					f.b.Cleanup = false
					if !goalClose {
						putTestFile(t, filepath.Join(c.CodexHome, "config.toml"), []byte("# preserve\n[projects.'"+o.CWD+"']\ntrust_level = 'trusted'\n"))
					}
					putTestFile(t, filepath.Join(c.Root, "claude-live-runtime-arbitrary/keep"), []byte("retain"))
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
				if n == 0 && (neverLaunched || mode == "false-receipt" || paneClose) {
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
				if paneClose {
					for ref := range f.m.Artifacts {
						history[filepath.Join(f.Root, ref)] = f.Read(ref)
					}
				}
			}
			e := &exercise{c: c, o: Options{Attempt: "cleanup", testRoot: scope}}
			if paneClose {
				_, authorityErr := loadCleanupForHome(first.Root, c, first.b.Attempt, c.Home)
				validAuthority := mode == "pane-restore" || mode == "pane-alive" || mode == "pane-mismatch"
				if (authorityErr == nil) != validAuthority {
					t.Fatalf("retained pane authority, before process proof: %v", authorityErr)
				}
				if validAuthority {
					report := analyzeForHome([]string{first.Root}, false, c.Home)
					found := false
					for _, row := range report.Attempts {
						found = found || row.Result.SignalID == "cleanup/"+first.b.Attempt && row.Result.Status == "not_completed"
					}
					if !found {
						t.Fatal("retained cleanup authority alone discharged the old obligation")
					}
				}
			}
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
			if mode == "restore" || mode == "never-launched/refused" || mode == "pane-restore" {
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
				if paneClose && !goalClose {
					got, err := os.ReadFile(filepath.Join(c.CodexHome, "config.toml"))
					if err != nil || string(got) != "# preserve\n" {
						t.Fatalf("campaign close did not retry exact owned trust cleanup: %q %v", got, err)
					}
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
			if paneClose {
				if got, err := os.ReadFile(filepath.Join(c.Root, "claude-live-runtime-arbitrary/keep")); err != nil || string(got) != "retain" {
					t.Fatal("campaign close broadly removed a retained runtime")
				}
				if mode == "pane-alive" {
					paneStop()
					if err := e.closeCampaign(context.Background()); err != nil {
						t.Fatalf("later close could not discharge exact reaped pane: %v", err)
					}
				}
				if mode == "pane-restore" || mode == "pane-alive" {
					closed := specimenFor(t, "cr-e37i-cleanup-1")
					closed.inCampaign(t, c)
					closed.b.Attempt = "closed-after-pane"
					closed.b.Counts = first.b.Counts
					closed.save()
					report := analyzeForHome([]string{first.Root, closed.Root}, false, c.Home)
					found := false
					for _, row := range report.Attempts {
						found = found || row.Attempt == closed.b.Attempt && row.Result.SignalID == "cleanup/"+first.b.Attempt && row.Result.Status == "pass"
					}
					if !found {
						t.Fatal("later successful close did not resolve the old cleanup obligation")
					}
					if goalClose {
						behaviorIncomplete := false
						for _, row := range report.Attempts {
							if row.Attempt == first.b.Attempt && row.Result.SignalID == "paused-goal/resume" {
								if row.Result.Status == "pass" {
									t.Fatal("cleanup recheck retroactively supplied missing goal behavior")
								}
								behaviorIncomplete = true
							}
						}
						if !behaviorIncomplete {
							t.Fatal("cleanup recheck erased the old goal behavioral result")
						}
					}
				}
				for path, want := range history {
					got, err := os.ReadFile(path)
					if err != nil || !bytes.Equal(got, want) {
						t.Fatalf("later pane close changed original evidence/receipt: %s: %v", path, err)
					}
				}
			}
		})
	}
}

// Drive only command returns and clock barriers. Store rows, process identities,
// launch files, captures, counting and cleanup use the existing shared engines.
type readinessCall struct {
	ctx     context.Context
	parent  context.Context
	argv    []string
	out     io.Writer
	errout  io.Writer
	done    chan error
	sleep   bool
	delay   time.Duration
	elapsed *time.Duration
	cleanup bool
	timing  *readinessTiming
}

type readinessTiming struct {
	label                  string
	started, queued, ended time.Time
	handler                time.Duration
}

func driveReadiness(t *testing.T, e *exercise, run func(context.Context) error, command func(readinessCall) error, onSleep ...func(readinessCall) (time.Duration, bool, error)) error {
	t.Helper()
	// b.3az: these bounds detect hangs, not readiness performance. The history
	// includes load-sensitive real child, SQLite and evidence work between waits.
	// Cleanup has a separate production context, but stays within outerBound.
	const historyBound, callBound, outerBound = 180 * time.Second, 20 * time.Second, 225 * time.Second
	historyCause, callCause, outerCause := errors.New("history context expired"), errors.New("call context expired"), errors.New("outer context expired")
	historyStarted := time.Now()
	barriers, stopBarriers := context.WithTimeoutCause(context.Background(), outerBound, outerCause)
	defer stopBarriers()
	ctx, cancel := context.WithTimeoutCause(barriers, historyBound, historyCause)
	defer cancel()
	// Command limits shorten deadlines; only independent cleanup lacks this mark.
	type historyContextKey struct{}
	ctx = context.WithValue(ctx, historyContextKey{}, true)
	calls := make(chan readinessCall)
	barrierFailures := make(chan error, 1)
	var timingMu sync.Mutex
	var timings []*readinessTiming
	var handlerTotal, sleepHookTotal time.Duration
	breakdown := func() string {
		timingMu.Lock()
		defer timingMu.Unlock()
		at := time.Now()
		var records strings.Builder
		for id, timing := range timings {
			end := timing.ended
			if end.IsZero() {
				end = at
			}
			queued, stage := timing.queued, "acknowledgement"
			if queued.IsZero() || queued.After(end) {
				queued, stage = end, "queue"
			}
			fmt.Fprintf(&records, "{id=%d %s stage=%s complete=%t queue=%s handler=%s ack=%s} ", id+1, timing.label, stage, !timing.ended.IsZero(), queued.Sub(timing.started), timing.handler, end.Sub(queued))
		}
		wall := at.Sub(historyStarted)
		// Acknowledgement waits overlap handler work and other actors' waits.
		// Only the serial callbacks are disjoint shares of the history wall time.
		return fmt.Sprintf("history elapsed=%s/%s; handler_total=%s sleep_hook_total=%s other_wall=%s (between-call work and coordination; ack overlaps handler; waits overlap across calls); per_call=[%s]", wall, historyBound, handlerTotal, sleepHookTotal, wall-handlerTotal-sleepHookTotal, records.String())
	}
	invoke := func(parent context.Context, argv []string, out, errout io.Writer, sleep bool, delay time.Duration) error {
		callStarted := time.Now()
		shutdown, stopShutdown := context.WithCancelCause(parent)
		defer stopShutdown(nil)
		callCtx, stop := context.WithTimeoutCause(shutdown, callBound, callCause)
		defer stop()
		stopOnShutdown := context.AfterFunc(barriers, func() { stopShutdown(outerCause) })
		defer stopOnShutdown()
		// The command owns a private buffer. A timed-out acknowledgement may
		// return without racing Commands' read of its retained output buffer.
		var output, errorOutput bytes.Buffer
		elapsed := 10 * time.Millisecond
		c := readinessCall{ctx: callCtx, parent: parent, argv: argv, out: &output, errout: &errorOutput, done: make(chan error, 1), sleep: sleep, delay: delay, elapsed: &elapsed, cleanup: parent.Value(historyContextKey{}) == nil}
		label := fmt.Sprintf("command %v", argv)
		if sleep {
			label = fmt.Sprintf("sleep %s (cleanup=%t)", delay, c.cleanup)
		}
		c.timing = &readinessTiming{label: label, started: callStarted}
		timingMu.Lock()
		timings = append(timings, c.timing)
		timingMu.Unlock()
		defer func() {
			timingMu.Lock()
			c.timing.ended = time.Now()
			timingMu.Unlock()
		}()
		failed := func(stage string) error {
			cause := context.Cause(callCtx)
			var kind string
			switch cause {
			case callCause:
				kind = "driver command acknowledgement timeout"
				if sleep {
					kind = "missed causal barrier"
				}
			case historyCause:
				kind = "driver history budget timeout"
			case outerCause:
				kind = "driver outer budget timeout"
			default:
				// A phase's own cancellation/deadline is not a driver failure.
				return callCtx.Err()
			}
			err := fmt.Errorf("%s: stage=%s for %s: %w (cause=%v; call elapsed=%s/%s; contexts: call=%v, history=%v, outer=%v)", kind, stage, label, callCtx.Err(), cause, time.Since(callStarted), callBound, callCtx.Err(), ctx.Err(), barriers.Err())
			select {
			case barrierFailures <- err:
			default:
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
			if errors.Is(callCtx.Err(), context.DeadlineExceeded) || context.Cause(callCtx) == outerCause {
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
	now := func() time.Time {
		clock.Advance(time.Nanosecond)
		return clock.Now()
	}
	e.r.Now, e.r.Commands.Now = now, now
	finished := make(chan error, 1)
	go func() { finished <- run(ctx) }()
	var waiting []readinessCall
	pairedAdvance := PollInterval
	var lastCommand []string
	watchdog, timedOut := ctx.Done(), false
	for {
		select {
		case err := <-finished:
			select {
			case failure := <-barrierFailures:
				t.Fatalf("%v; %s; last command=%v, problems=%+v", failure, breakdown(), lastCommand, e.r.Manifest.Problems)
			default:
			}
			if timedOut || errors.Is(ctx.Err(), context.DeadlineExceeded) {
				kind := "driver history budget timeout"
				if context.Cause(ctx) == outerCause {
					kind = "driver outer budget timeout"
				}
				t.Fatalf("%s: cause=%v; %s; last command=%v, problems=%+v", kind, context.Cause(ctx), breakdown(), lastCommand, e.r.Manifest.Problems)
			}
			return err
		case <-barriers.Done():
			cancel()
			var firstFailure error
			select {
			case firstFailure = <-barrierFailures:
			default:
			}
			t.Fatalf("driver outer budget timeout: limit=%s cause=%v first_failure=%v; %s; last command=%v, pending sleeps=%d", outerBound, context.Cause(barriers), firstFailure, breakdown(), lastCommand, len(waiting))
		case <-watchdog:
			// Allow only the remainder of outerBound for cleanup to drain.
			watchdog, timedOut = nil, true
			cancel()
		case c := <-calls:
			timingMu.Lock()
			c.timing.queued = time.Now()
			timingMu.Unlock()
			if err := c.ctx.Err(); err != nil {
				c.done <- err
				continue
			}
			if c.sleep {
				// Caller histories can publish a person answer at the actual file
				// wait, or release a stop grace after its poller has stopped.
				if len(onSleep) != 0 {
					started := time.Now()
					advance, handled, err := onSleep[0](c)
					timingMu.Lock()
					c.timing.handler = time.Since(started)
					sleepHookTotal += c.timing.handler
					timingMu.Unlock()
					if handled {
						clock.Advance(advance)
						c.done <- err
						continue
					}
					if advance > pairedAdvance {
						// Advance only once both actors have reached their waits.
						// Neither the foreground nor poller can race ahead alone.
						pairedAdvance = advance
					}
				}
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
					clock.Advance(pairedAdvance)
					pairedAdvance = PollInterval
					for _, w := range waiting {
						w.done <- nil
					}
					waiting = nil
				}
			} else {
				lastCommand = append([]string(nil), c.argv...)
				started := time.Now()
				err := command(c)
				timingMu.Lock()
				c.timing.handler = time.Since(started)
				handlerTotal += c.timing.handler
				timingMu.Unlock()
				clock.Advance(*c.elapsed)
				c.done <- err
			}
		}
	}
}

func checkGoalFinalStores(t *testing.T, r *runner.Run, l Loaded) {
	t.Helper()
	tokens, refs := map[string]bool{}, map[string]bool{}
	for _, c := range l.Bundle.Cases[1:] {
		found := false
		for _, owner := range l.Manifest.Owned {
			if owner.InstanceID != c.After.Identity.Instance || owner.LaunchToken != c.After.Identity.Launch {
				continue
			}
			found = true
			if owner.LaunchToken == "" || tokens[owner.LaunchToken] {
				t.Fatalf("goal no-input owner lost its distinct launch token: %+v", owner)
			}
			tokens[owner.LaunchToken] = true
			prefix := r.OwnedPrefix(owner)
			ref := "raw/final-" + prefix + "-store.json"
			if !strings.HasSuffix(prefix, "-"+owner.LaunchToken) || refs[ref] {
				t.Fatalf("goal final store lost launch separation: owner=%+v ref=%s", owner, ref)
			}
			refs[ref] = true
			raw, err := l.read(ref)
			if err != nil {
				t.Fatalf("goal final store missing from indexed evidence: %s: %v", ref, err)
			}
			var snapshot runner.Snapshot
			if err := json.Unmarshal(raw, &snapshot); err != nil || snapshot.InstanceID != owner.InstanceID || len(snapshot.Tables["spawns"]) != 1 || runner.Text(snapshot.Tables["spawns"][0], "launch_token") != owner.LaunchToken {
				t.Fatalf("goal final store belongs to another launch: %s: %+v %v", ref, snapshot, err)
			}
		}
		if !found {
			t.Fatalf("goal no-input Start lacks an owner: %+v", c)
		}
	}
	if len(tokens) != 3 || len(refs) != 3 {
		t.Fatalf("completed goal final stores: tokens=%v refs=%v", tokens, refs)
	}
}

func TestCodexReadinessDriverHistories(t *testing.T) {
	kit := readinessKit(t)
	for _, mode := range []string{
		"pair", "separate", "uncertain-text", "uncertain-send-stderr", "uncertain-send-stdout", "submitted-text", "claude-reuse", "lifecycle",
		"lifecycle-resume-no-session", "lifecycle-resume-unexpected-success",
		"lifecycle-fresh-unexpected-success", "lifecycle-resume-error", "lifecycle-resume-cancel",
		"lifecycle-resume-unavailable", "lifecycle-resume-malformed", "lifecycle-resume-stdout",
		"zero-submitted", "zero-limit", "zero-last", "budget", "deadline", "planned-waiting", "ended-turn", "waiting-ended-user", "pause-error", "zero-pause-error",
		"goal-kill", "goal-resume-error", "goal-resume-cancel", "goal-kill-failed",
		"goal-delayed-pid", "goal-missing-pid", "goal-completed-readiness-pid", "startup-prompt-delayed-pid",
		"goal-paused-agent-before-argv", "goal-paused-agent-after-argv", "goal-completed-readiness-before-argv", "goal-completed-readiness-after-argv",
		"startup-trust-stable", "startup-trust-reobserve", "startup-trust-same", "startup-trust-stale-copy",
		"startup-trust-sent-unconfirmed",
		"startup-trust-cap", "startup-trust-cap-answer", "startup-trust-deadline-draw", "startup-trust-deadline-answer", "startup-trust-deadline-reobserve", "startup-trust-waiting-reobserve",
		"person-valid", "person-stale", "person-expired", "person-changed-launch", "person-abandoned",
		"person-empty-drawn", "person-waiting-draw", "person-waiting-answer", "person-empty-cancel", "person-row-changed",
		"startup-trust-repair", "startup-unsigned-repair", "startup-unsigned-ancestor", "startup-unsigned-cwd", "startup-trust-existing", "startup-trust-ancestor", "startup-trust-retain", "startup-trust-existing-folder",
	} {
		t.Run(mode, func(t *testing.T) {
			// TR-2q-1: exercise the callers which install/consume the guards.
			goalCaller := strings.HasPrefix(mode, "goal-")
			lateGoal := strings.HasPrefix(mode, "goal-paused-agent-") || mode == "goal-completed-readiness-before-argv" || mode == "goal-completed-readiness-after-argv"
			completedGoal := strings.HasPrefix(mode, "goal-completed-")
			paneGoal := mode == "goal-missing-pid" || completedGoal || lateGoal
			startupCaller := strings.HasPrefix(mode, "startup-")
			startupPrompt := mode == "startup-prompt-delayed-pid"
			goalPIDHistory := mode == "goal-delayed-pid" || mode == "goal-missing-pid"
			reobserveHistory := mode == "startup-trust-stable" || mode == "startup-trust-reobserve" || mode == "startup-trust-same" || mode == "startup-trust-stale-copy" || strings.HasPrefix(mode, "startup-trust-cap") || strings.HasPrefix(mode, "startup-trust-deadline-") || mode == "startup-trust-waiting-reobserve" || mode == "startup-trust-sent-unconfirmed"
			personCaller := strings.HasPrefix(mode, "person-") || strings.HasPrefix(mode, "startup-trust-")
			caller := goalCaller || personCaller || startupCaller
			nullAgent := personCaller && mode != "person-row-changed" || startupCaller && !startupPrompt
			zeroCompletion := mode == "zero-limit" || mode == "zero-last"
			pauseFailure := mode == "pause-error" || mode == "zero-pause-error"
			endedFault := mode == "ended-turn" || mode == "waiting-ended-user"
			uncertainSend := mode == "uncertain-send-stderr" || mode == "uncertain-send-stdout"
			uncertainty := `{"err_name":"ErrSubmissionUnconfirmed","err_details":{"keys_sent":true,"submission_confirmed":false}}`
			resumeLifecycle := strings.HasPrefix(mode, "lifecycle-resume-")
			lifecycleHistory := resumeLifecycle || mode == "lifecycle-fresh-unexpected-success" || mode == "lifecycle"
			noSessionSeed := lifecycleHistory
			kind := "fresh"
			if resumeLifecycle {
				kind = "resume"
			}
			resumeOutcome := strings.TrimPrefix(mode, "lifecycle-"+kind+"-")
			if mode == "lifecycle" {
				resumeOutcome = "no-session"
			}
			unexpectedResume := noSessionSeed && resumeOutcome != "no-session"
			unresolvedResume := resumeOutcome == "unavailable"
			var e *exercise
			var prerequisites func(context.Context, []string, []string, io.Writer, io.Writer) (int, error)
			if noSessionSeed {
				// CR-7: retain the real RunPhase finalizer, receipt and runtime.
				f := setupReadinessFixture(t, kit, "valid")
				tmuxPath, err := exec.LookPath("tmux")
				if err != nil {
					t.Fatal(err)
				}
				putTestFile(t, tmuxPath, []byte("#!/bin/sh\ncase \" $* \" in\n*' show-options '*) printf 'update-environment[0] HOME\\nupdate-environment[1] CODEX_HOME\\n';;\n*' show-environment '*) printf 'unset HOME;\\nunset CODEX_HOME;\\n';;\n*) exit 99;;\nesac\n"))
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
			if caller {
				// Reuse the real private-runtime constructor for unresolved-owner
				// retention, rather than manufacturing an exited cleanup result.
				r, err := runner.NewRunForTest(e.c.Root, e.c.Home, "", filepath.Join(e.c.Root, "caller-evidence"), "caller-history", 0)
				if err != nil {
					t.Fatal(err)
				}
				r.LaunchArtifacts = true // Match RunPhase before any caller work.
				e.r = r
				e.o.Phase = "pre-trust-off"
				if goalCaller {
					e.o.Phase = "paused-goal"
					if completedGoal {
						e.o.Phase = "completed-goal"
					}
					e.goalEnvironment = goalEnvironmentFixture{home: e.c.Home, codexHome: e.c.CodexHome, socket: r.Socket}
					e.resumeArgv = func(i Identity) ([]byte, error) {
						return []byte(e.c.CodexPath + "\x00resume\x00" + i.Session + "\x00"), nil
					}
					if paneGoal {
						e.c.CodexPath = filepath.Join(t.TempDir(), "codex")
						e.resumeArgv = nil // read the actual pane-root procfs argv
					} else {
						e.c.CodexPath = filepath.Join(e.c.Root, "bin", "codex")
					}
				}
				if startupCaller {
					r.Commands.Environment = []string{"HOME=" + e.c.Home, "TMUX=" + r.Socket + ",0,0"}
					e.o.Attempt, e.o.Repair = "repair-fresh", true
					if strings.HasPrefix(mode, "startup-unsigned-") {
						e.o.Phase = "not-signed-in"
						if mode != "startup-unsigned-repair" {
							e.c.CWD = filepath.Join(e.c.Root, "unsigned-cwd")
							if err := os.Mkdir(e.c.CWD, 0700); err != nil {
								t.Fatal(err)
							}
							base := e.c.Root
							if mode == "startup-unsigned-cwd" {
								base = e.c.CWD
							}
							putTestFile(t, filepath.Join(base, ".codex/config.toml"), []byte("# unrelated configuration; never read or changed\n"))
						}

					} else if startupPrompt {
						e.o.Phase = "startup-prompt"
						e.o.Repair = false // First base-share send; no original attempt exists.
						raw, err := os.ReadFile("startup-states-050aee2d.txt")
						if err != nil {
							t.Fatal(err)
						}
						r.Kit = filepath.Join(e.c.Root, "oracle-kit")
						putTestFile(t, filepath.Join(r.Kit, "readiness/base-050aee2d/usage.md"), raw)
					}
					config := []byte("[launch]\ncodex_path = '/synthetic/pinned-codex'\n")
					if e.o.Phase == "not-signed-in" {
						e.c.CodexPath = filepath.Join(e.c.Root, "bin/codex")
						config = []byte("[launch]\ncodex_path = '" + e.c.CodexPath + "'\n")
					}
					putTestFile(t, filepath.Join(e.c.Home, ".config/agent-director/config.toml"), config)
					e.c.ConfigOverlay = runner.Digest(config)
					putTestFile(t, filepath.Join(e.c.Root, "bin/.keep"), nil)
					// An old incomplete attempt and arbitrary retained runtime cannot
					// license input, block this fresh attempt, or be broadly deleted.
					putTestJSON(t, filepath.Join(e.c.Root, "attempts/old-started.json"), Receipt{Schema: Schema, Campaign: e.c.ID, Attempt: "old", Evidence: "retained-old"})
					putTestJSON(t, filepath.Join(e.c.Root, "attempts/old-finished.json"), Receipt{Schema: Schema, Campaign: e.c.ID, Attempt: "old", Evidence: "retained-old", Finished: true})
					putTestFile(t, filepath.Join(e.c.Root, "claude-live-runtime-retained/keep"), []byte("retained runtime"))
					cwd := filepath.Join(e.c.Root, "untrusted-"+e.o.Attempt)
					if mode == "startup-trust-existing-folder" {
						putTestFile(t, filepath.Join(cwd, startupTrustMarker), []byte("pre-existing marker"))
					}
					if mode == "startup-trust-existing" || mode == "startup-trust-ancestor" {
						key := cwd
						value := ""
						if mode == "startup-trust-ancestor" {
							key, value = e.c.Root, "trust_level = 'untrusted'\n"
						}
						putTestFile(t, filepath.Join(e.c.CodexHome, "config.toml"), []byte("[projects.'"+key+"']\n"+value))
					}
				}
				if r.NoPaneStops || len(r.KeylessInstances) != 0 {
					t.Fatal("caller fixture must start unarmed")
				}
				e.b.RunID, e.b.Phase = r.Manifest.RunID, e.o.Phase
				e.b.Attempt = e.o.Attempt
				e.b.Kit, e.b.Product = e.c.Kit, e.c.Product
				r.Manifest.Phase = "codex-readiness-" + e.o.Phase
				r.Manifest.Candidate = e.c.Kit.BaseCommit + "/" + e.c.Kit.SnapshotTree
				r.Manifest.ProviderVersion = e.c.ClaudeVersion
			}
			e.goalEnvironment = goalEnvironmentFixture{home: e.c.Home, codexHome: e.c.CodexHome, socket: e.r.Socket}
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
			if zeroCompletion || mode == "lifecycle" || endedFault {
				switch {
				case zeroCompletion:
					e.o.Phase = "concurrent"
				case mode == "lifecycle":
					e.o.Phase = "lifecycle-fresh"
				case mode == "waiting-ended-user":
					e.o.Phase = "waiting-path"
				}
				e.b.RunID, e.b.Phase = e.r.Manifest.RunID, e.o.Phase
				e.b.Attempt = e.o.Attempt
				e.b.Kit, e.b.Product = e.c.Kit, e.c.Product
				e.r.Manifest.Phase = "codex-readiness-" + e.o.Phase
				e.r.Manifest.Candidate = e.c.Kit.BaseCommit + "/" + e.c.Kit.SnapshotTree
				e.r.Manifest.ProviderVersion = e.c.ClaudeVersion
			}
			if mode == "planned-waiting" || mode == "waiting-ended-user" {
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
					f.modeledObservations(t)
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
			var goalFile string
			var states []string
			countsBefore, err := os.ReadFile(filepath.Join(e.c.Root, "counts.json"))
			if err != nil {
				t.Fatal(err)
			}
			paneReads := 0
			var drawDigest string
			var drawSince, drawEnded, originalPersonDeadline time.Time
			stableStage := 0
			var stageSince time.Time
			var requests []PersonStep
			var personPollerContext context.Context
			initialPaneReads, freshPaneReads := 0, 0
			staleDigestRefused := false
			excludedBoundAdvanced := false
			initialNullBound, latePIDPublished := false, false
			argvReads := 0
			if goalPIDHistory && !paneGoal {
				e.resumeArgv = func(i Identity) ([]byte, error) {
					argvReads++
					o := e.r.Manifest.Owned[len(e.r.Manifest.Owned)-1]
					if !initialNullBound || !latePIDPublished || i.PID != resumePID || i.ProcessStart != resumeStart || o.PID != resumePID || o.ProcessStart != resumeStart {
						return nil, fmt.Errorf("argv read preceded exact late agent binding: identity=%+v owner=%+v", i, o)
					}
					return []byte(e.c.CodexPath + "\x00resume\x00" + i.Session + "\x00"), nil
				}
			}
			starts, sends, pauses, kills := 0, 0, 0, 0
			readinessBound := map[string]bool{}
			makeWaiting := func() error {
				s, err := store.Open(dbPath)
				if err != nil {
					return err
				}
				defer s.Close()
				row, err := s.GetSpawn(instance)
				if err != nil {
					return err
				}
				if completedGoal && starts > 1 && (row.Snapshot.PID != 0 || row.Snapshot.ProcStarttime != "" || row.Identity.PanePID != processPID || row.Identity.PaneStarttime != processStart) {
					return errors.New("completed goal was not NULL before its real Readiness Move")
				}
				moved, err := s.MarkCodexReadySample(store.CodexReadinessSample{
					InstanceID:         instance,
					Snapshot:           row.Snapshot,
					Identity:           row.Identity,
					LifeNumber:         lifeNumber,
					ObservationVersion: row.ObservationVersion,
					PermissionEpoch:    row.PermissionEpoch,
				}, 0)
				if err != nil || !moved {
					return errors.Join(err, errors.New("fixture readiness move refused"))
				}
				if completedGoal && starts > 1 {
					after, err := s.GetSpawn(instance)
					if err != nil || after.Snapshot.PID != processPID || after.Snapshot.ProcStarttime != processStart || after.Identity != row.Identity {
						return errors.Join(err, errors.New("Readiness Move lost its real recorded agent identity"))
					}
					readinessBound[row.Identity.Token] = true
				}
				states = []string{"waiting"}
				return nil
			}
			const callerThread = "30000000-0000-4000-8000-000000000001"
			goalStatus := "paused"
			if completedGoal {
				goalStatus = "complete"
			}
			if goalCaller {
				// b.xdb: the product preflight executes the shared app-server fixture.
				raw, readErr := os.ReadFile("../../driver/stand-in-codex/codex")
				if readErr != nil {
					t.Fatal(readErr)
				}
				if err := os.MkdirAll(filepath.Dir(e.c.CodexPath), 0700); err != nil {
					t.Fatal(err)
				}
				writeErr := execfix.WriteFile(e.c.CodexPath, raw, 0700)
				if writeErr != nil {
					t.Fatal(writeErr)
				}
				goalFile = filepath.Join(e.c.CodexHome, "ad-stand-in-goal.json")
				putTestJSON(t, goalFile, map[string]any{"threadId": callerThread, "goal": map[string]string{"threadId": callerThread, "status": "complete"}})
			}
			var lateBinding *goalLateBinding
			if lateGoal {
				lateBinding = &goalLateBinding{c: e.c, root: e.r.Evidence.Root, before: strings.HasSuffix(mode, "before-argv"), readiness: completedGoal, starts: map[string]*goalLateStart{}}
			}
			var answer PersonStep
			answerPublished, personWaitObserved, resumeDispatched, outerCleanup := false, false, false, false
			var phaseCancel context.CancelFunc
			goalKillFailure := errors.New("controlled paused-goal kill failure")
			var helperPID int
			var helperStart string
			var helperRequests bytes.Buffer
			var callerCommands [][]string
			resumeFailure := errors.New("controlled resume failure")
			var lifecycleVerbs []string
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
				if caller {
					callerCommands = append(callerCommands, append([]string(nil), call.argv...))
					if call.cleanup {
						outerCleanup = true
					}
					// Accept the old shape only to let the portable regression reach
					// its literal assertions on the pre-y3 baseline.
					if startupCaller && e.o.Phase == "not-signed-in" && (reflect.DeepEqual(call.argv, []string{e.c.CodexPath, "-c", "project_root_markers=[]", "login", "status"}) || reflect.DeepEqual(call.argv, []string{e.c.CodexPath, "login", "status"})) {
						_, err := io.WriteString(call.out, "Not logged in")
						return errors.Join(err, exec.CommandContext(call.ctx, "/bin/sh", "-c", "exit 1").Run())
					}
					if reflect.DeepEqual(call.argv, []string{e.c.CodexPath, "app-server"}) && goalCaller {
						pid, start, reap := bindingfix.Child(t)
						helperPID, helperStart = pid, start
						runner.RecordCommandPID(call.ctx, pid)
						defer reap()
						var responses bytes.Buffer
						responses.WriteString("{\"id\":1,\"result\":{\"userAgent\":\"codex/0.166.0\"}}\n")
						for _, id := range []int{2, 3} {
							response := map[string]any{"id": id, "result": map[string]any{"goal": map[string]string{"threadId": session, "status": goalStatus, "objective": "Readiness fixture " + e.r.Manifest.RunID}}}
							if err := json.NewEncoder(&responses).Encode(response); err != nil {
								return err
							}
						}
						if err := runner.DialogueForCommand(call.ctx)(&responses, &helperRequests); err != nil {
							return err
						}
						var methods []string
						for _, line := range bytes.Split(bytes.TrimSpace(helperRequests.Bytes()), []byte{'\n'}) {
							var request struct {
								Method string            `json:"method"`
								Params map[string]string `json:"params"`
							}
							// initialize has structured params; inspect those separately
							// from the two string-valued goal requests.
							var envelope struct {
								Method string `json:"method"`
							}
							if err := json.Unmarshal(line, &envelope); err != nil {
								return err
							}
							methods = append(methods, envelope.Method)
							if envelope.Method != "thread/goal/set" && envelope.Method != "thread/goal/get" {
								continue
							}
							if err := json.Unmarshal(line, &request); err != nil {
								return err
							}
							if request.Params["threadId"] != session || request.Params["origin"] != "" {
								return errors.New("goal caller sent another thread or origin")
							}
							if request.Method == "thread/goal/set" {
								if request.Params["status"] != goalStatus || request.Params["objective"] != "Readiness fixture "+e.r.Manifest.RunID {
									return errors.New("goal caller sent another status/objective")
								}
								putTestJSON(t, goalFile, map[string]any{"threadId": session, "goal": map[string]string{"threadId": session, "status": goalStatus}})
							}
						}
						if !reflect.DeepEqual(methods, []string{"initialize", "initialized", "thread/goal/set", "thread/goal/get"}) {
							return fmt.Errorf("unexpected goal helper methods %v", methods)
						}
						return nil
					}
					program := filepath.Join(e.c.Home, ".config/agent-director/bin/agent-director")
					if len(call.argv) < 2 || call.argv[0] != program {
						return fmt.Errorf("caller escaped its private program: %v", call.argv)
					}
					verb := call.argv[1]
					if (verb == "kill" || verb == "get" || verb == "status") && !reflect.DeepEqual(call.argv, []string{program, verb, "--instance-id", "live-" + e.r.Manifest.RunID + "-" + e.o.Phase}) && goalCaller {
						return fmt.Errorf("goal caller changed its exact owned command: %v", call.argv)
					}
					if verb == "sweep" && !reflect.DeepEqual(call.argv, []string{program, "sweep"}) {
						return fmt.Errorf("caller broadened sweep: %v", call.argv)
					}
					if goalCaller && !completedGoal && resumeDispatched && (call.argv[1] == "spawn" || call.argv[1] == "pause" || call.argv[1] == "send-keys" || call.argv[1] == "read-pane") {
						return fmt.Errorf("paused launch received forbidden operation %v", call.argv)
					}
				}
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
						if unexpectedResume && resumePID > 0 {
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
				case "make-template":
					if !startupCaller {
						return errors.New("unexpected template creation")
					}
					var args []string
					extra := map[string]string{}
					for _, arg := range call.argv {
						if value, ok := strings.CutPrefix(arg, "--agent-args="); ok {
							args = append(args, value)
						}
					}
					for n, arg := range call.argv {
						if arg == "--extra-env" && n+1 < len(call.argv) {
							key, value, _ := strings.Cut(call.argv[n+1], "=")
							extra[key] = value
						}
					}
					wantArgs := startupFixtureArgs(e.o.Phase)
					if startupPrompt {
						if len(args) != len(wantArgs)+1 {
							return errors.New("Startup Prompt template lacks exactly one prompt")
						}
						pendingText = args[len(args)-1]
						words := strings.Fields(pendingText)
						if len(words) != 8 || !strings.HasPrefix(words[3], "word") || pendingText != "Reply with only "+words[3]+" Do not use tools." {
							return errors.New("Startup Prompt template changed its unique prompt")
						}
						nonce = strings.TrimSuffix(words[3], ".")
						wantArgs = append(wantArgs, pendingText)
					}
					if !reflect.DeepEqual(args, wantArgs) {
						return errors.New("startup template changed safe arguments or added a prompt")
					}
					name, cwd := argValue(call.argv, "--name"), argValue(call.argv, "--cwd")
					putTestFile(t, filepath.Join(e.c.Home, ".config/agent-director/templates", name+".toml"), []byte(apitest.TemplateBody(apitest.TemplateFields{Agent: "codex", CWD: cwd, AgentArgs: args, ExtraEnv: extra})))
					return nil
				case "spawn", "resume":
					if startupCaller && e.o.Phase == "pre-trust-off" {
						cwd := filepath.Join(e.c.Root, "untrusted-"+e.o.Attempt)
						marker, err := os.ReadFile(filepath.Join(cwd, startupTrustMarker))
						retained, retainedErr := runner.Read(e.r.Evidence.Root, "raw/pre-trust-root-marker")
						if err != nil || retainedErr != nil || string(marker) != startupTrustMarkerBytes || !bytes.Equal(marker, retained) || !hasArg(call.argv, "--no-pre-trust") {
							return errors.Join(err, retainedErr, errors.New("startup launch lacks its exclusive retained trust marker/no-pre-trust"))
						}
					}
					if caller && !completedGoal && (starts > 0 && verb == "spawn" || resumeDispatched && verb == "resume") {
						return errors.New("caller attempted a replacement launch")
					}
					if goalCaller && verb == "resume" {
						if !e.r.NoPaneStops || !completedGoal && !e.r.KeylessInstances[instance] || argValue(call.argv, "--instance-id") != instance {
							return errors.New("goals caller dispatched resume before installing keyless guards")
						}
					}
					if paneGoal && starts > 0 {
						owner := e.r.Manifest.Owned[len(e.r.Manifest.Owned)-1]
						if !owner.AllowPaneExit || owner.PID != 0 || owner.ProcessStart != "" || owner.PanePID != 0 || owner.PaneStart != "" {
							return fmt.Errorf("goal owner was not opted in before its first bind: %+v", owner)
						}
					}
					if goalCaller && verb == "resume" {
						resumeDispatched = true
					}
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
					if verb != "resume" {
						session, transcript = "", ""
						// A fresh no-input Start has no provider conversation. A
						// Startup Prompt and the covered Claude seed create theirs now.
						if startupPrompt || agent == "claude" {
							session = fmt.Sprintf("30000000-0000-4000-8000-%012d", starts)
							transcript = filepath.Join(e.c.CodexHome, "sessions", e.r.Now().Format("2006/01/02"), session+".jsonl")
							meta, _ := json.Marshal(map[string]any{"type": "session_meta", "timestamp": e.r.Now(), "payload": map[string]any{"id": session, "cwd": e.c.CWD, "cli_version": "0.166.0"}})
							putTestFile(t, transcript, append(meta, '\n'))
						}
					}
					pid, start, end := bindingfix.Child(t)
					if paneGoal && starts > 1 {
						end()
						args := []string{"resume", session}
						if verb != "resume" {
							args = nil
						}
						pid, start, end = goalArgvChild(t, e.c.CodexPath, args...)
					}
					processPID, processStart, stop = pid, start, end
					if directResume || goalCaller && verb == "resume" {
						resumePID, resumeStart = pid, start
					}
					token := fmt.Sprintf("%016x", starts)
					opts := []apitest.SpawnOption{
						apitest.WithAgent(agent), apitest.WithPID(pid), apitest.WithProcStarttime(start),
						apitest.WithLifeNumber(lifeNumber), apitest.WithLaunchIdentity(store.LaunchIdentity{Token: token, Socket: e.r.Socket, PaneID: "%0", PanePID: pid, PaneStarttime: start}),
					}
					if nullAgent || startupPrompt || goalPIDHistory && verb == "resume" || paneGoal && starts > 1 {
						opts = append(opts, apitest.WithNoPID())
					}
					if transcript != "" {
						opts = append(opts, apitest.WithJsonlPath(transcript))
					}
					var err error
					rowState := "waiting"
					if personCaller || startupCaller || goalCaller && (verb == "resume" || completedGoal && starts > 1) {
						rowState = "pending"
					}
					if !directResume || !unresolvedResume {
						cwd := e.c.CWD
						if startupCaller && e.o.Phase == "pre-trust-off" {
							cwd = filepath.Join(e.c.Root, "untrusted-"+e.o.Attempt)
						}
						if _, err := apitest.SeedSpawn(dbPath, instance, rowState, cwd, "off", session, false, opts...); err != nil {
							return err
						}
					}
					launchDir, err = spawn.LaunchDirectory(e.c.Store, token)
					if err != nil {
						return err
					}
					readiness := spawn.CodexReadinessRecord{Watched: true}
					if goalCaller && !completedGoal && verb == "resume" {
						// Excluded Starts are unwatched. Publish the final record
						// before acknowledging resume and releasing its collector.
						readiness = spawn.CodexReadinessRecord{Reason: "resume_goal"}
					}
					if !startupPrompt {
						putTestJSON(t, filepath.Join(launchDir, "codex-readiness.json"), readiness)
						putTestFile(t, filepath.Join(launchDir, "codex-log/codex-tui.log"), []byte(e.r.Now().Format(time.RFC3339Nano)+" INFO tui startup initial frame scheduled\n"))
						putTestFile(t, filepath.Join(launchDir, "codex-log/state.db"), []byte("1234567"))
					}
					states = []string{"waiting"}
					if goalCaller && !completedGoal && verb == "resume" {
						states = []string{"pending"}
						if mode == "goal-resume-error" || mode == "goal-resume-cancel" {
							return resumeFailure
						}
					}
					if personCaller {
						putTestFile(t, filepath.Join(launchDir, "codex-log/codex-tui.log"), nil)
						states = []string{"pending"}
						if mode == "person-waiting-draw" {
							if err := makeWaiting(); err != nil {
								return err
							}
						}
					}
					if startupCaller && !personCaller {
						states = []string{"pending"}
					}
					if startupPrompt {
						states = []string{"pending", "pending", "working", "working", "waiting"}
					}
					if mode == "lifecycle" || goalCaller && (!completedGoal && verb == "spawn" || completedGoal) {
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
					if lateGoal && starts > 1 {
						label := "paused-goal"
						if completedGoal {
							label = fmt.Sprintf("case-%02d", starts)
						}
						lateBinding.arm(instance, token, session, label, pid, start)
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
					if (startupPrompt && state == "working" || goalPIDHistory && resumeDispatched) && initialNullBound && !latePIDPublished && !paneGoal {
						// The foreground has acknowledged its initial NULL binding.
						// Publish through the shared real-store process fixture without
						// changing a paused goal's pending state or owned Start.
						prior, _, err := ReadIdentity(call.ctx, e.c, instance)
						if err != nil || prior.PID != 0 || prior.ProcessStart != "" {
							return errors.Join(err, errors.New("late PID row was not initially NULL"))
						}
						bound, err := apitest.BindReadSurfaceProcess(dbPath, instance, processPID)
						if err != nil || bound.PaneStarttime != processStart {
							return errors.Join(err, errors.New("late PID process fixture changed its child"))
						}
						current, _, err := ReadIdentity(call.ctx, e.c, instance)
						if err != nil || !prior.SameStart(current) || current.PID != processPID || current.ProcessStart != processStart || current.Session != session {
							return errors.Join(err, errors.New("late PID publication changed the owned Start/thread"))
						}
						latePIDPublished = true
					}
					if startupPrompt && (state == "working" || state == "waiting") {
						if !latePIDPublished {
							return errors.New("Startup Prompt advanced before the NULL binding barrier")
						}
						event := "UserPromptSubmit"
						if state == "waiting" {
							event = "Stop"
							if !readinessMoved {
								b, err := os.ReadFile(transcript)
								if err != nil {
									return err
								}
								for _, payload := range []map[string]string{{"type": "user_message", "message": pendingText}, {"type": "task_complete", "last_agent_message": nonce}} {
									row, err := json.Marshal(map[string]any{"type": "event_msg", "payload": payload})
									if err != nil {
										return err
									}
									b = append(b, append(row, '\n')...)
								}
								putTestFile(t, transcript, b)
								readinessMoved = true
							}
						}
						if applied := apitest.ApplyAgentHook(t, dbPath, instance, event, session, storefix.HookAgent("codex")); !applied.Applied {
							return errors.New("Startup Prompt hook transition refused")
						}
					}
					if goalCaller && !completedGoal && resumeDispatched {
						_, err := io.WriteString(call.out, `{"state":"pending","readiness_unavailable":"resume_goal"}`)
						return err
					}
					if reobserveHistory && state == "waiting" {
						_, err := io.WriteString(call.out, `{"state":"waiting","confirmations":{"state":{"source":"agent_log"}}}`)
						return err
					}
					if (mode == "lifecycle" || goalCaller && (!resumeDispatched || completedGoal)) && state == "waiting" {
						if !readinessMoved {
							if completedGoal && starts > 1 {
								if err := makeWaiting(); err != nil {
									return err
								}
							}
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
					if personCaller {
						want := []string{call.argv[0], "send-keys", "--instance-id", instance, "--allow-pending", "--expect-pane-sha256", answer.Digest, "--n-lines", "80", "--text", answer.Text}
						if !reobserveHistory && mode != "person-valid" && mode != "person-empty-drawn" && mode != "startup-trust-repair" && mode != "startup-trust-retain" || !answerPublished || !reflect.DeepEqual(call.argv, want) {
							return fmt.Errorf("person caller dispatched invalid or unguarded answer: %v", call.argv)
						}
						markerAt := e.r.Now()
						if mode == "startup-trust-sent-unconfirmed" {
							markerAt = markerAt.Add(650 * time.Millisecond)
						}
						putTestFile(t, filepath.Join(launchDir, "codex-log/codex-tui.log"), []byte(markerAt.Format(time.RFC3339Nano)+" INFO tui startup initial frame scheduled\n"))
						states = []string{"waiting"}
						if err := makeWaiting(); err != nil {
							return err
						}
						if reobserveHistory {
							moveAt := e.r.Now().Add(time.Nanosecond)
							if mode == "startup-trust-sent-unconfirmed" {
								moveAt = markerAt
							}
							event, err := json.Marshal(TrailEvent{Event: "ad.spawn.state_transition", Time: moveAt, Instance: instance, Trigger: "codex_ready", Cause: "codex_tui_readiness_marker", Prior: "pending", New: "waiting"})
							if err != nil {
								return err
							}
							putTestFile(t, trailPath, append(event, '\n'))
						}
						if startupCaller {
							cwd := filepath.Join(e.c.Root, "untrusted-"+e.o.Attempt)
							putTestFile(t, filepath.Join(e.c.CodexHome, "config.toml"), []byte("# keep\nmodel = 'synthetic'\n[projects.'"+cwd+"']\ntrust_level = 'trusted'\n"))
						}
						if mode == "startup-trust-sent-unconfirmed" {
							*call.elapsed = 20 * time.Second
							_, err := io.WriteString(call.errout, personSentUnconfirmedJSON)
							return errors.Join(errors.New("controlled person sent-unconfirmed reply"), err)
						}
						_, err := io.WriteString(call.out, "{}")
						return err
					}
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
					if goalCaller {
						// Retain the real modeled readiness move before input. The
						// send event occurs inside, not at the start of, its command.
						event, _ = json.Marshal(map[string]any{"ts": e.r.Now().Add(time.Nanosecond).UTC(), "event": "ad.send_keys.called", "instance_id": instance, "caller_pid": os.Getpid(), "row_state": "waiting", "allow_pending": false, "outcome": outcome})
						prior, err := os.ReadFile(trailPath)
						if err != nil {
							return err
						}
						event = append(prior, event...)
					}
					putTestFile(t, trailPath, append(event, '\n'))
					if !hasArg(call.argv, "--no-enter") || mode == "submitted-text" || mode == "zero-submitted" {
						if transcript == "" {
							session = fmt.Sprintf("30000000-0000-4000-8000-%012d", starts)
							if caller {
								session = callerThread
							}
							transcript = filepath.Join(e.c.CodexHome, "sessions", e.r.Now().Format("2006/01/02"), session+".jsonl")
							meta, _ := json.Marshal(map[string]any{"type": "session_meta", "timestamp": e.r.Now(), "payload": map[string]any{"id": session, "cwd": e.c.CWD, "cli_version": "0.166.0"}})
							putTestFile(t, transcript, append(meta, '\n'))
							if applied := apitest.ApplyAgentHook(t, dbPath, instance, "SessionStart", session, storefix.HookAgent("codex"), storefix.HookTranscript(transcript, true)); !applied.Applied {
								return errors.New("submitted provider conversation was not bound")
							}
						}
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
					if startupPrompt || mode == "goal-delayed-pid" && resumeDispatched {
						o := e.r.Manifest.Owned[len(e.r.Manifest.Owned)-1]
						if !initialNullBound || !latePIDPublished || o.PID != processPID || o.ProcessStart != processStart {
							return fmt.Errorf("stop dispatched before binding the exact late agent: %+v", o)
						}
					}
					if paneGoal && starts > 1 {
						o := e.r.Manifest.Owned[len(e.r.Manifest.Owned)-1]
						wantPID, wantStart := 0, ""
						if completedGoal || lateGoal && lateBinding.before {
							wantPID, wantStart = processPID, processStart
						}
						if !o.AllowPaneExit || o.PID != wantPID || o.ProcessStart != wantStart || o.PanePID != processPID || o.PaneStart != processStart {
							return fmt.Errorf("goal stop preceded its NULL-agent pane rebind: %+v", o)
						}
						if lateGoal {
							if err := lateBinding.stopBoundary(); err != nil {
								return err
							}
						}
					}
					if verb == "pause" {
						pauses++
						if endedFault && pauses == 1 {
							// CR-3: After was already collected and checked. Only the
							// provider's through-exit bytes now contradict that input.
							raw, err := os.ReadFile(transcript)
							if err != nil {
								return err
							}
							payloads := []map[string]string{{"type": "task_started"}, {"type": "task_complete"}}
							if mode == "waiting-ended-user" {
								payloads = []map[string]string{{"type": "user_message", "message": pendingText}}
							}
							for _, payload := range payloads {
								row, err := json.Marshal(map[string]any{"type": "event_msg", "payload": payload})
								if err != nil {
									return err
								}
								raw = append(raw, append(row, '\n')...)
							}
							putTestFile(t, transcript, raw)
						}
						if mode == "startup-trust-retain" {
							return goalKillFailure
						}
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
								if path == "" {
									continue
								}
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
						if mode == "goal-kill-failed" || mode == "startup-trust-retain" {
							index := len(e.r.Manifest.Owned) - 1
							if index < 0 || e.r.Manifest.Owned[index].Exited {
								return errors.New("failed kill lost its unresolved owner")
							}
							return goalKillFailure
						}
						if err := beforeCleanupStop(); err != nil {
							return err
						}
						if unresolvedResume && resumePID > 0 {
							// The readable row is still the exited seed. Its kill is a
							// no-op and cannot prove the unseen resumed child exited.
							_, err := io.WriteString(call.out, "{}")
							return err
						}
						// Before any resume launch, stop still owns the fresh child.
						if noSessionSeed && resumePID > 0 {
							gone, err := runner.ProcessGone(resumePID, resumeStart)
							if err != nil || gone {
								return fmt.Errorf("resumed process not live before cleanup: gone=%t: %v", gone, err)
							}
						}
						if pauseFailure {
							wantLate := 3
							if mode == "zero-pause-error" {
								wantLate = 2
							}
							if len(lateCaptures) != wantLate || len(earlyCaptures) < 4 {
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
					// Caller histories also model recovery's terminal row after kill,
					// using only the exact child's observed exit.
					if (verb == "pause" || caller) && row.State != "ended" {
						gone, err := runner.ProcessGone(processPID, processStart)
						if err != nil || !gone {
							return fmt.Errorf("pause child exit unverified: gone=%t: %v", gone, err)
						}
						exit := store.ProcessExit{PID: processPID, Start: processStart, AtMillis: e.r.Now().UnixMilli()}
						if nullAgent || paneGoal && starts > 1 {
							if _, err := s.EndBusySendLaunch(instance, row.Identity.Token); err != nil {
								return err
							}
						}
						var res store.CondResult
						var recorded bool
						if caller && verb == "kill" {
							_, res, recorded, err = s.RecoveryWrites(row).MarkMissingIfSameLifeFrom(instance, row.Snapshot, store.EvidenceProcess, exit)
						} else if row.EndReportedAtMillis <= 0 {
							// b.e37: a no-session pause has no SessionEnd. Use the
							// deliberate-pause writer after the exact child's exit.
							_, res, recorded, err = s.MarkPauseEndedIfSameLifeFrom(instance, row.Snapshot, exit)
						} else {
							_, res, recorded, err = s.RecoveryWrites(row).MarkEndedIfSameLifeFrom(instance, row.Snapshot, exit)
						}
						if err != nil {
							return err
						}
						if res != store.CondApplied || !recorded && !nullAgent {
							return fmt.Errorf("pause terminal update rejected: result=%v recorded=%t", res, recorded)
						}
					}
					if verb == "pause" && pauseFailure {
						// A completed failure needs its recorded public reply. Later
						// exit evidence cannot erase the measured pause result.
						_, replyErr := io.WriteString(call.errout, "{\"err_name\":\"ErrPauseTimeout\"}\n")
						return errors.Join(stopReason, replyErr)
					}
				case "read-pane":
					if personCaller {
						pane := "Synthetic folder trust selection"
						paneReads++
						if reobserveHistory {
							if len(requests) == 0 {
								initialPaneReads++
								if mode == "startup-trust-stable" {
									switch {
									case paneReads <= 2:
										pane = " \t\n"
									case stableStage == 0:
										pane = "Synthetic loading A"
										if stageSince.IsZero() {
											stageSince = e.r.Now()
										} else if e.r.Now().Sub(stageSince) >= 800*time.Millisecond {
											pane, stableStage, stageSince = "Synthetic loading B", 1, e.r.Now()
										}
									case stableStage == 1 && e.r.Now().Sub(stageSince) >= 400*time.Millisecond:
										pane, stableStage = " \n", 2
									default:
										pane = "Synthetic loading B"
									}
								}
								if mode == "startup-trust-deadline-draw" {
									pane = fmt.Sprintf("Synthetic changing draw %d", paneReads)
								}
							} else {
								freshPaneReads++
								if sends != 0 {
									return errors.New("re-observation sent input before its fresh draw")
								}
								if mode != "startup-trust-same" {
									pane = fmt.Sprintf("Synthetic fresh selection C%d", freshPaneReads)
								}
							}
							digest := runner.Digest([]byte(pane))
							drawEnded = e.r.Now().Add(10 * time.Millisecond)
							if strings.TrimSpace(pane) == "" {
								drawDigest, drawSince = "", time.Time{}
							} else if digest != drawDigest {
								drawDigest, drawSince = digest, drawEnded
							}
						}
						if mode == "person-empty-drawn" && paneReads <= 2 || mode == "person-empty-cancel" {
							pane = " \t\n"
						}
						_, err := fmt.Fprintf(call.out, `{"pane":%q,"pane_sha256":%q}`, pane, runner.Digest([]byte(pane)))
						return err
					}
					if goalCaller {
						return errors.New("goals caller read a pane")
					}
				case "sweep":
					if !goalCaller && !startupCaller {
						return fmt.Errorf("unexpected non-goal sweep %v", call.argv)
					}
				case "get", "list", "get-many":
					if startupCaller {
						if verb == "list" {
							_, err := fmt.Fprintf(call.out, `{"spawns":[{"instance_id":%q,"state":"pending"}]}`, instance)
							return err
						}
						reason := ""
						_, err := fmt.Fprintf(call.out, `{"instance_id":%q,"state":"pending","readiness_unavailable":%q}`, instance, reason)
						return err
					}
					if verb != "get" {
						return fmt.Errorf("unexpected read surface %v", call.argv)
					}
				default:
					return fmt.Errorf("unexpected driver command %v", call.argv)
				}
				_, err := io.WriteString(call.out, "{}")
				return err
			}
			run := func(ctx context.Context) error {
				if startupCaller {
					if e.o.Phase == "not-signed-in" {
						execute := e.r.Commands.Execute
						e.r.Commands.Execute = func(ctx context.Context, argv, environment []string, out, errout io.Writer) (int, error) {
							if len(argv) > 0 && argv[0] == e.c.CodexPath {
								values := map[string]string{}
								for _, entry := range environment {
									key, value, _ := strings.Cut(entry, "=")
									values[key] = value
								}
								home := filepath.Join(e.c.Root, "unsigned-"+e.o.Attempt)
								entries, err := os.ReadDir(home)
								if err != nil || len(entries) != 0 || values["CODEX_HOME"] != home || values["PWD"] != e.c.CWD {
									return 1, errors.New("unsigned login did not use its empty private home and exact CWD")
								}
								for _, key := range []string{"CODEX_SQLITE_HOME", "OPENAI_API_KEY", "CODEX_API_KEY", "OPENAI_BASE_URL", "CODEX_AUTH_TOKEN"} {
									if value, ok := values[key]; !ok || value != "" {
										return 1, fmt.Errorf("unsigned login did not clear %s", key)
									}
								}
							}
							return execute(ctx, argv, environment, out, errout)
						}
					}
					return e.startup(ctx)
				}
				if goalCaller {
					if lateGoal {
						now := e.r.Now
						e.r.Now = func() time.Time {
							at := now()
							lateBinding.clockBoundary()
							return at
						}
						defer func() { e.r.Now = now }()
					}
					return e.goals(ctx)
				}
				if personCaller {
					id := "live-" + e.r.Manifest.RunID + "-person"
					c := Case{ID: "pre-trust-off", Role: "startup", Kind: "fresh", Form: "none", Startup: &StartupEvidence{GraceNS: int64(60 * time.Second)}}
					e.r.Manifest.Owned = append(e.r.Manifest.Owned, runner.Owned{Agent: "codex", InstanceID: id, Socket: e.r.Socket, CWD: e.c.CWD, Started: e.r.Now().UTC(), AllowPaneExit: true})
					p := startPoller(ctx, e.r, e.c, id, "person-startup")
					var personErr error
					defer func() {
						c.Samples = p.stop()
						inspection, done := e.r.InspectionContext(ctx)
						defer done()
						if i, _, err := ReadIdentity(inspection, e.c, id); err == nil {
							c.After = Collect(inspection, e.r, e.c, i, "person-partial", c.Start.Started)
						}
						if personErr != nil {
							c.Problem = personErr.Error()
						}
						e.b.Cases = append(e.b.Cases, c)
					}()
					c.Start, _, personErr = e.r.AD(ctx, "person-start", "spawn", "--instance-id", id, "--agent", "codex", "--template", e.c.CodexTemplate, "--no-pre-trust")
					if personErr != nil {
						return personErr
					}
					i, snapshot, err := ReadIdentity(ctx, e.c, id)
					if err != nil {
						personErr = err
						return err
					}
					if personErr = e.r.BindOwned(snapshot); personErr != nil {
						return personErr
					}
					personErr = e.personStartup(ctx, &c, p, i, e.c)
					return personErr
				}
				switch mode {
				case "pair", "claude-reuse", "budget", "pause-error", "ended-turn":
					return e.dispatch(ctx)
				case "planned-waiting", "waiting-ended-user":
					return e.waitingPath(ctx)
				case "lifecycle":
					return e.lifecycle(ctx, "fresh")
				case "lifecycle-resume-no-session", "lifecycle-resume-unexpected-success":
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
			onSleep := func(call readinessCall) (time.Duration, bool, error) {
				if reobserveHistory && !call.cleanup {
					// Before the first paired advance, the poller's 250ms period
					// has 10ms command costs subtracted (220..240ms here), while
					// person AwaitEvidence waits 200ms. Bind that first poller
					// context once; later poller waits can themselves be 200ms.
					if personPollerContext == nil && call.delay > 200*time.Millisecond && call.delay < PollInterval {
						personPollerContext = call.parent
					}
					if call.parent == personPollerContext {
						return 0, false, nil
					}
				}
				if !initialNullBound && !call.cleanup && (startupPrompt && call.delay == PollInterval || goalPIDHistory && resumeDispatched && call.delay == 200*time.Millisecond) {
					// awaitSamples waits a full PollInterval; the poller subtracts
					// its command time. AwaitEvidence uses 200ms for paused goals.
					// These foreground barriers follow the real initial BindOwned.
					o := e.r.Manifest.Owned[len(e.r.Manifest.Owned)-1]
					if o.PID != 0 || o.ProcessStart != "" || o.LaunchToken == "" || startupPrompt && o.AllowPaneExit || goalCaller && !o.AllowPaneExit {
						return 0, true, fmt.Errorf("initial NULL owner has the wrong pane opt-in: %+v", o)
					}
					initialNullBound = true
				}
				if startupCaller && !startupPrompt && !personCaller && !excludedBoundAdvanced && !call.cleanup && call.delay == 200*time.Millisecond {
					excludedBoundAdvanced = true
					// The source must still observe a real bound pending sample
					// after its grace interval. Release both waiting actors there,
					// rather than spend the watchdog on hundreds of routine reads.
					grace := (&StartupEvidence{}).Tmux.EffectivePendingGrace()
					return grace + 2*PollInterval, false, nil
				}
				if reobserveHistory && !call.cleanup && call.delay == 200*time.Millisecond {
					base := "person-" + e.o.Attempt + "-0"
					var request PersonStep
					if err := readJSON(e.c.Root, base+"-request.json", &request); os.IsNotExist(err) {
						if sends != 0 || answerPublished {
							return 0, true, errors.New("stable wait issued input")
						}
						if mode == "startup-trust-deadline-draw" {
							return personLimit + PollInterval, false, nil
						}
						if drawDigest != "" && !drawEnded.Before(drawSince.Add(time.Second)) {
							return 0, true, errors.New("stable draw was not published")
						}
						return 0, false, nil
					} else if err != nil {
						return 0, true, err
					}
					if personPollerContext == nil || request.Step != 0 || request.Republish != len(requests) || request.DrawRef == "" || request.DrawRef != request.Before.IdentityRef || sends != 0 {
						return 0, true, errors.New("re-observation advanced its logical step, skipped a revision or sent input")
					}
					if len(requests) == 0 {
						initialPaneReads = paneReads
						originalPersonDeadline = request.Deadline
						if request.Republish != 0 || request.Pane.Ended.Before(drawSince.Add(time.Second)) || mode == "startup-trust-stable" && (stableStage != 2 || request.Digest != runner.Digest([]byte("Synthetic loading B"))) {
							return 0, true, errors.New("request preceded a full stable interval including digest/blank resets")
						}
					} else {
						previous := requests[len(requests)-1]
						if !request.Deadline.Equal(originalPersonDeadline) || request.DrawRef == previous.DrawRef || request.Pane.Stdout == previous.Pane.Stdout || request.Before.IdentityRef == previous.Before.IdentityRef || !request.Identity.SameStart(previous.Identity) {
							return 0, true, errors.New("republish reused authority, changed Start or extended deadline")
						}
						if mode == "startup-trust-same" && request.Digest != previous.Digest || mode != "startup-trust-same" && request.Digest == previous.Digest {
							return 0, true, errors.New("republish did not retain the actual fresh pane digest")
						}
					}
					version := personVersionBase(e.o.Attempt, 0, request.Republish)
					var immutable PersonStep
					if err := readJSON(e.r.Evidence.Root, "raw/"+version+"-request.json", &immutable); err != nil || !reflect.DeepEqual(request, immutable) {
						return 0, true, errors.Join(err, errors.New("latest request appeared before its immutable receipt"))
					}
					if _, err := runner.Read(e.r.Evidence.Root, request.DrawRef); err != nil {
						return 0, true, err
					}
					var view struct {
						Pane   string `json:"pane"`
						Digest string `json:"pane_sha256"`
					}
					if err := readJSON(e.r.Evidence.Root, request.Pane.Stdout, &view); err != nil || request.Digest != runner.Digest([]byte(view.Pane)) || request.Digest != view.Digest {
						return 0, true, errors.Join(err, errors.New("request lost its real latest pane bytes"))
					}
					if request.Republish > 0 {
						var accepted PersonStep
						old := personVersionBase(e.o.Attempt, 0, request.Republish-1)
						if err := readJSON(e.r.Evidence.Root, "raw/"+old+"-answer.json", &accepted); err != nil || accepted.Action != "observe-again" || accepted.Text != "" || !reflect.DeepEqual(accepted.Send, runner.Command{}) || accepted.ActionAt.IsZero() {
							return 0, true, errors.Join(err, errors.New("fresh request preceded its accepted no-input selection"))
						}
					}
					requests = append(requests, request)
					personWaitObserved = true
					if mode == "startup-trust-deadline-answer" || mode == "startup-trust-deadline-reobserve" && request.Republish == 1 {
						return request.Deadline.Sub(e.r.Now()), false, nil
					}
					if mode == "startup-trust-waiting-reobserve" && request.Republish == 1 {
						return 0, false, makeWaiting()
					}
					answer = request
					answer.Action, answer.Text = "trust-folder", "1"
					if request.Republish > 0 {
						stale := answer
						stale.Republish, stale.DrawRef = 0, requests[0].DrawRef
						if err := validatePerson(request, stale, e.r.Now()); err == nil {
							return 0, true, errors.New("old publication retained answer authority")
						}
						if mode != "startup-trust-same" {
							stale = answer
							stale.Digest = requests[0].Digest
							if err := validatePerson(request, stale, e.r.Now()); err == nil {
								return 0, true, errors.New("old digest retained answer authority")
							}
							if _, err := os.Stat(filepath.Join(e.c.Root, version+"-answer.json")); !os.IsNotExist(err) {
								return 0, true, errors.New("stale selection created a fresh answer file")
							}
							staleDigestRefused = true
						}
					}
					wantReobserves := 1
					if mode == "startup-trust-stable" || mode == "startup-trust-sent-unconfirmed" {
						wantReobserves = 0
					} else if strings.HasPrefix(mode, "startup-trust-cap") {
						wantReobserves = 8
					}
					if request.Republish < wantReobserves || mode == "startup-trust-cap" {
						answer.Action, answer.Text = "observe-again", ""
					}
					if mode == "startup-trust-stale-copy" && request.Republish == 1 {
						answer = requests[0]
						answer.Action, answer.Text = "trust-folder", "1"
					}
					if err := writeJSON(filepath.Join(e.c.Root, version+"-answer.json"), answer); err != nil {
						return 0, true, err
					}
					answerPublished = answer.Action == "trust-folder"
					return 0, false, nil
				}
				if personCaller && !personWaitObserved && !call.cleanup && call.delay == 200*time.Millisecond {
					base := "person-" + e.o.Attempt + "-0"
					if mode == "person-empty-drawn" && paneReads <= 2 || mode == "person-empty-cancel" {
						if _, err := os.Stat(filepath.Join(e.c.Root, base+"-request.json")); !os.IsNotExist(err) {
							return 0, true, errors.New("person request published before a pane was drawn")
						}
						if mode == "person-empty-cancel" {
							personWaitObserved = true
							return 60 * time.Second, true, context.DeadlineExceeded
						}
						return call.delay, true, nil
					}
					if err := readJSON(e.c.Root, base+"-request.json", &answer); os.IsNotExist(err) {
						// Initial nonempty draws must remain stable for one second.
						return 0, false, nil
					} else if err != nil {
						return 0, true, err
					}
					personWaitObserved = true
					var retained PersonStep
					if err := readJSON(e.r.Evidence.Root, "raw/"+base+"-request.json", &retained); err != nil || !reflect.DeepEqual(answer, retained) {
						return 0, true, errors.Join(err, errors.New("person request was not retained before awaiting its answer"))
					}
					if mode == "person-abandoned" {
						return 60 * time.Second, true, context.DeadlineExceeded
					}
					if mode == "person-waiting-answer" {
						return call.delay, true, makeWaiting()
					}
					if mode == "person-row-changed" {
						stop()
						s, err := store.Open(dbPath)
						if err != nil {
							return 0, true, err
						}
						defer s.Close()
						row, err := s.GetSpawn(instance)
						if err != nil {
							return 0, true, err
						}
						exit := store.ProcessExit{PID: processPID, Start: processStart, AtMillis: e.r.Now().UnixMilli()}
						if _, res, recorded, err := s.RecoveryWrites(row).MarkMissingIfSameLifeFrom(instance, row.Snapshot, store.EvidenceProcess, exit); err != nil || res != store.CondApplied || !recorded {
							return 0, true, errors.Join(err, errors.New("changed-launch fixture exit refused"))
						}
						row, err = s.GetSpawn(instance)
						if err != nil {
							return 0, true, err
						}
						res, _, err := s.MoveToPendingWithExit(instance, row.Snapshot, e.r.Now().UnixMilli(), "ffffffffffffffff", e.r.Socket, "", store.LaunchOwner{}, store.BusySendDefaultsChoice{}, storefix.ExitEvidence(t, s, instance))
						if err != nil || res != store.CondApplied {
							return 0, true, errors.Join(err, errors.New("changed-launch fixture transition refused"))
						}
						return call.delay, true, nil
					}
					answer.Action, answer.Text = "trust-folder", "1"
					switch mode {
					case "person-stale":
						answer.Digest = strings.Repeat("b", 64)
					case "person-changed-launch":
						answer.Identity.Launch = "ffffffffffffffff"
					}
					if err := writeJSON(filepath.Join(e.c.Root, base+"-answer.json"), answer); err != nil {
						return 0, true, err
					}
					answerPublished = true
					if mode == "person-expired" {
						return 61 * time.Second, true, nil
					}
					return call.delay, true, nil
				}
				if (goalCaller || startupCaller) && call.delay > PollInterval {
					// killCase stops its sampler before the documented grace wait.
					return call.delay, true, nil
				}
				return 0, false, nil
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
					if zeroCompletion || resumeLifecycle || mode == "lifecycle" || caller || endedFault {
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
				phaseCtx, cancel := context.WithCancel(ctx)
				defer cancel()
				phaseCancel = cancel
				if mode == "goal-resume-cancel" {
					// Cancel after acknowledgement so the command receipt survives.
					execute := e.r.Commands.Execute
					e.r.Commands.Execute = func(ctx context.Context, argv, env []string, out, errout io.Writer) (int, error) {
						exit, err := execute(ctx, argv, env, out, errout)
						if len(argv) > 1 && argv[1] == "resume" {
							phaseCancel()
						}
						return exit, err
					}
				}
				_, err := e.r.ExecutePhase(phaseCtx, func(ctx context.Context, _ *runner.Run) error {
					phaseErr = run(ctx)
					return phaseErr
				}, nil)
				return err
			}, command, onSleep)
			if err != nil {
				t.Fatalf("phase finalization: %v", err)
			}
			if reobserveHistory {
				retainDriverPrerequisites(t, e)
			}
			manifest, err := runner.ReadManifest(e.r.Evidence.Root)
			if err != nil || manifest.Artifacts["raw/readiness.json"].SHA256 == "" {
				t.Fatalf("phase lost retained evidence: %v", err)
			}
			if caller {
				var retained Bundle
				var verdict runner.Verdict
				if err := readJSON(e.r.Evidence.Root, "raw/readiness.json", &retained); err != nil {
					t.Fatal(err)
				}
				if err := readJSON(e.r.Evidence.Root, "verdict.json", &verdict); err != nil {
					t.Fatal(err)
				}
				if retained.Attempt != e.o.Attempt {
					t.Fatalf("caller fixture retained the wrong attempt: got %q want %q", retained.Attempt, e.o.Attempt)
				}
				loaded := Loaded{Root: e.r.Evidence.Root, Bundle: retained, Manifest: manifest}
				log, err := loaded.read("commands.jsonl")
				if err != nil {
					t.Fatal(err)
				}
				var commandLines [][]byte
				if trimmed := bytes.TrimSpace(log); len(trimmed) != 0 {
					commandLines = bytes.Split(trimmed, []byte{'\n'})
				}
				// Commands.Finish legitimately seals an empty pre-launch log.
				for _, line := range commandLines {
					var command runner.Command
					if err := json.Unmarshal(line, &command); err != nil {
						t.Fatal(err)
					}
					loaded.Commands = append(loaded.Commands, command)
				}
				for _, command := range loaded.Commands {
					if err := checkCommandEvidence(loaded, command); err != nil {
						t.Fatalf("caller command receipt not retained: %+v: %v", command, err)
					}
				}
				if reobserveHistory {
					failed := mode == "startup-trust-cap" || mode == "startup-trust-stale-copy" || strings.HasPrefix(mode, "startup-trust-deadline-") || mode == "startup-trust-waiting-reobserve"
					wantSends, wantPauses := 1, 1
					if failed {
						wantSends, wantPauses = 0, 0
					}
					if len(retained.Cases) != 1 || starts != 1 || sends != wantSends || pauses != wantPauses || (phaseErr != nil) != failed || (verdict.Status == "pass") == failed || !retained.Cleanup || outerCleanup != failed || len(manifest.Owned) != 1 || !manifest.Owned[0].Exited {
						t.Fatalf("person revisions bypassed caller/owned cleanup: err=%v sends=%d pauses=%d outer=%t case=%+v", phaseErr, sends, pauses, outerCleanup, retained.Cases)
					}
					c := retained.Cases[0]
					if mode == "startup-trust-sent-unconfirmed" {
						if len(c.Startup.People) != 1 {
							t.Fatal("sent-unconfirmed person control was not retained exactly once")
						}
						send := c.Startup.People[0].Send
						raw, err := readNoFollow(filepath.Join(loaded.Root, send.Stderr), 16384)
						if err != nil || string(raw) != personSentUnconfirmedJSON || send.ExitCode != 1 || send.Timeout || send.DurationNS < int64(20*time.Second) || c.After.Marker == nil || c.After.Marker.Sub(send.Started) < 650*time.Millisecond || c.After.Marker.Sub(send.Started) >= time.Second {
							t.Fatalf("sent-unconfirmed live shape/timing lost: command=%+v marker=%v err=%v", send, c.After.Marker, err)
						}
						pending, waiting := false, false
						for _, sample := range c.Samples {
							if sample.Error != "" || !sample.Identity.SameStart(c.After.Identity) {
								continue
							}
							pending = pending || sample.State == "pending" && sample.Command.Ended.Before(send.Started)
							waiting = waiting || sample.State == "waiting" && !sample.Command.Started.Before(send.Ended)
						}
						for _, cap := range []Capture{c.After, c.Ended} {
							var snapshot runner.Snapshot
							if err := readJSON(loaded.Root, cap.IdentityRef, &snapshot); err != nil || len(snapshot.Tables["spawns"]) != 1 {
								t.Fatalf("person control started a model turn: %+v %v", snapshot, err)
							}
							turns, present := snapshot.Tables["spawns"][0]["turn_starts"]
							if !present || turns == nil || runner.Number(snapshot.Tables["spawns"][0], "turn_starts") != 0 {
								t.Fatalf("person control lacks a recorded zero turn-start count: %+v", snapshot)
							}
						}
						events, err := trailEvents(loaded, c.After.TrailRef)
						if err != nil || !pending || !waiting {
							t.Fatalf("sent-unconfirmed lacked later machine confirmation: pending=%t waiting=%t %v", pending, waiting, err)
						}
						for _, event := range events {
							if event.Trigger == "UserPromptSubmit" {
								t.Fatal("person control submitted a model prompt")
							}
						}
					}
					if len(c.Startup.People) != wantSends || len(c.Sends) != 0 || c.Count != nil || c.Prompt != "" || c.Exited == failed || failed && c.Problem != phaseErr.Error() {
						t.Fatalf("re-observation invented an answer/turn/case exit: %+v", c)
					}
					wantReads := 1
					if mode == "startup-trust-stable" || mode == "startup-trust-sent-unconfirmed" || mode == "startup-trust-deadline-draw" || mode == "startup-trust-deadline-answer" {
						wantReads = 0
					} else if strings.HasPrefix(mode, "startup-trust-cap") {
						wantReads = 8
					}
					if freshPaneReads != wantReads || len(c.Startup.Reobserves) != wantReads || paneReads != initialPaneReads+freshPaneReads {
						t.Fatalf("person cap/read accounting changed: initial=%d fresh=%d total=%d selections=%d", initialPaneReads, freshPaneReads, paneReads, len(c.Startup.Reobserves))
					}
					if mode == "startup-trust-cap" {
						var attempted PersonStep
						if !errors.Is(phaseErr, ErrMissing) || phaseErr.Error() != ErrMissing.Error()+": person re-observation cap exhausted" || len(requests) != 9 || readJSON(e.r.Evidence.Root, "raw/"+personVersionBase(e.o.Attempt, 0, 8)+"-answer.json", &attempted) != nil || attempted.Republish != 8 || attempted.Action != "observe-again" || attempted.Text != "" || !reflect.DeepEqual(attempted.Send, runner.Command{}) {
							t.Fatalf("cap exhaustion lost its ninth attempted selection: %+v err=%v", attempted, phaseErr)
						}
					}
					if mode == "startup-trust-cap-answer" && (len(requests) != 9 || c.Startup.People[0].Republish != 8) {
						t.Fatal("revision 8 lost valid answer authority")
					}
					if mode == "startup-trust-stale-copy" && (phaseErr.Error() != "person answer is stale or belongs to another handoff" || !staleDigestRefused) {
						t.Fatalf("copied r0 selection answered r1: %v", phaseErr)
					}
					if strings.HasPrefix(mode, "startup-trust-deadline-") {
						if !errors.Is(phaseErr, ErrMissing) || !strings.Contains(phaseErr.Error(), "person deadline exhausted") {
							t.Fatalf("deadline lost its named incomplete cause: %v", phaseErr)
						}
						if mode == "startup-trust-deadline-draw" {
							if len(requests) != 0 {
								t.Fatal("changing pane published a late request")
							}
						} else if len(requests) == 0 || e.r.Now().Before(originalPersonDeadline) {
							t.Fatal("deadline case did not reach its original bound")
						}
					}
					if mode == "startup-trust-waiting-reobserve" && (c.Startup.PersonOutcome != "trust-screen-not-shown" || !errors.Is(phaseErr, ErrMissing)) {
						t.Fatalf("re-observing counted as a trust answer: %+v %v", c.Startup, phaseErr)
					}
					if raw, err := os.ReadFile(filepath.Join(e.c.Root, "counts.json")); err != nil || !bytes.Equal(raw, countsBefore) {
						t.Fatal("re-observation changed persisted counts/shares")
					}
					if _, err := os.Stat(filepath.Dir(e.r.Socket)); !os.IsNotExist(err) {
						t.Fatalf("resolved person cleanup retained its private runtime: %v", err)
					}
					loaded, err = loadForHome(e.r.Evidence.Root, e.c.Home)
					if !failed && err != nil || failed && err != nil && !isMissing(err) {
						t.Fatalf("revision history lost indexed semantic evidence: %v", err)
					}
					status := "pass"
					if failed {
						status = "not_completed"
					}
					report := analyzeForHome([]string{e.r.Evidence.Root}, false, e.c.Home)
					result(t, report, "pre-trust-off/startup", status)
					if mode == "startup-trust-waiting-reobserve" {
						result(t, report, "pre-trust-off/trust-screen", "not_completed")
					}
					if mode == "startup-trust-reobserve" {
						checkPersonRevisionMutations(t, loaded)
					}
					return
				}
				if startupCaller {
					countsAfter, err := os.ReadFile(filepath.Join(e.c.Root, "counts.json"))
					if err != nil || !startupPrompt && !bytes.Equal(countsBefore, countsAfter) {
						t.Fatalf("zero-prompt --repair changed persisted Counts/Charges: %v", err)
					}
					if got, err := os.ReadFile(filepath.Join(e.c.Root, "claude-live-runtime-retained/keep")); err != nil || string(got) != "retained runtime" {
						t.Fatalf("fresh repair deleted an earlier retained runtime: %v", err)
					}
					if len(retained.Cases) != 1 || e.o.Attempt != "repair-fresh" || e.o.Repair == startupPrompt {
						t.Fatalf("startup did not retain its fresh named case/expected repair flag: %+v", retained)
					}
					c := retained.Cases[0]
					if strings.HasPrefix(mode, "startup-unsigned-") {
						if mode != "startup-unsigned-repair" {
							base := e.c.Root
							if mode == "startup-unsigned-cwd" {
								base = e.c.CWD
							}
							raw, err := os.ReadFile(filepath.Join(base, ".codex/config.toml"))
							if err != nil || string(raw) != "# unrelated configuration; never read or changed\n" {
								t.Fatalf("unsigned guard changed unrelated configuration: %q %v", raw, err)
							}
						}
						if mode == "startup-unsigned-cwd" {
							if phaseErr == nil || c.Startup.Auth != nil || starts != 0 || len(callerCommands) != 0 || len(manifest.Owned) != 0 || len(c.Sends) != 0 || c.Count != nil || c.Prompt != "" || !errors.Is(checkStartup(loaded, c), ErrMissing) {
								t.Fatalf("CWD configuration did not refuse before login/Start without input: err=%v case=%+v commands=%v", phaseErr, c, callerCommands)
							}
							return
						}
						if phaseErr != nil || starts != 1 || c.Startup.Auth == nil {
							t.Fatalf("unsigned fixture must proceed through negative login and Start despite unrelated ancestor config: starts=%d err=%v", starts, phaseErr)
						}
						auth := c.Startup.Auth
						if want := []string{e.c.CodexPath, "-c", "project_root_markers=[]", "login", "status"}; !reflect.DeepEqual(auth.Argv, want) {
							t.Errorf("unsigned login argv = %q, want literal bounded pinned argv %q", auth.Argv, want)
						}
						var template struct {
							Agent    string            `toml:"agent"`
							CWD      string            `toml:"cwd"`
							Args     []string          `toml:"agent_args"`
							ExtraEnv map[string]string `toml:"extra_env"`
						}
						raw, err := loaded.read(c.Startup.TemplateRef)
						if err != nil {
							t.Fatal(err)
						}
						if _, err := toml.Decode(string(raw), &template); err != nil {
							t.Fatal(err)
						}
						wantArgs := []string{"--model", "gpt-6.1-sol", "-c", `model_reasoning_effort="low"`, "--sandbox", "read-only", "--ask-for-approval", "never", "-c", "project_root_markers=[]"}
						if !reflect.DeepEqual(template.Args, wantArgs) {
							t.Errorf("unsigned template argv = %q, want literal bounded safe argv %q", template.Args, wantArgs)
						}
						wantEnv := map[string]string{"CODEX_HOME": c.Startup.CodexHome, "CODEX_SQLITE_HOME": "", "OPENAI_API_KEY": "", "CODEX_API_KEY": "", "OPENAI_BASE_URL": "", "CODEX_AUTH_TOKEN": ""}
						var receipt map[string]any
						authRaw, err := loaded.read(auth.Stdout)
						if err != nil || json.Unmarshal(authRaw, &receipt) != nil {
							t.Fatalf("negative login receipt: %v", err)
						}
						wantReceipt := map[string]any{"redacted": true, "accepted": true, "codex_home": c.Startup.CodexHome, "cwd": e.c.CWD, "codex_sqlite_home_empty": true, "stdout_bytes": float64(len("Not logged in")), "stdout_sha256": runner.Digest([]byte("Not logged in")), "stderr_bytes": float64(0), "stderr_sha256": runner.Digest(nil)}
						if template.Agent != "codex" || template.CWD != e.c.CWD || !reflect.DeepEqual(template.ExtraEnv, wantEnv) || !reflect.DeepEqual(receipt, wantReceipt) || auth.ExitCode != 1 || !auth.Ended.Before(c.Start.Started) || argValue(c.Start.Argv, "--template") != c.Startup.Template || hasArg(c.Start.Argv, "--") || !c.Startup.EmptyHome || !c.Startup.EnvironmentChecked || !c.Startup.ConfigClear {
							t.Fatalf("unsigned login/template lost private environment, exact CWD, sanitized receipt or receipt-before-Start ordering: template=%+v receipt=%+v startup=%+v", template, receipt, c.Startup)
						}
					}
					if startupPrompt {
						o := manifest.Owned
						if phaseErr != nil || verdict.Status != "pass" || !retained.Cleanup || !initialNullBound || !latePIDPublished || starts != 1 || sends != 0 || pauses != 1 || kills != 0 || outerCleanup || len(o) != 1 || o[0].AllowPaneExit || !o[0].Exited || o[0].PID != processPID || o[0].ProcessStart != processStart || !c.Exited || c.Ended.Identity.PID != processPID || c.Ended.Identity.ProcessStart != processStart {
							t.Fatalf("Startup Prompt failed its late agent exit proof: err=%v case=%+v owners=%+v", phaseErr, c, o)
						}
						if err := checkStartup(loaded, c); err != nil {
							t.Fatalf("delayed-PID Startup Prompt evidence does not pass: %v", err)
						}
						if got := retained.Counts; got.Startup != 1 || got.Codex != 1 || len(got.Charges) != 1 || c.Count == nil || c.Prompt != pendingText || c.Nonce != nonce {
							t.Fatalf("Startup Prompt lost its single exact counted prompt: %+v", got)
						}
						return
					}
					if mode == "startup-trust-existing-folder" {
						got, err := os.ReadFile(filepath.Join(c.Startup.CWD, startupTrustMarker))
						if err != nil || string(got) != "pre-existing marker" || phaseErr == nil || starts != 0 || len(manifest.Owned) != 0 || len(loaded.Commands) != 0 || len(callerCommands) != 0 || c.Startup.TrustRestored {
							t.Fatalf("startup reclaimed a pre-existing fixture folder: %q err=%v", got, err)
						}
						return
					}
					if mode == "startup-trust-existing" || mode == "startup-trust-ancestor" {
						key, value := filepath.Join(e.c.Root, "untrusted-"+e.o.Attempt), ""
						if mode == "startup-trust-ancestor" {
							key, value = e.c.Root, "trust_level = 'untrusted'\n"
						}
						got, err := os.ReadFile(filepath.Join(e.c.CodexHome, "config.toml"))
						if err != nil || string(got) != "[projects.'"+key+"']\n"+value || starts != 0 || len(manifest.Owned) != 0 || len(loaded.Commands) != 0 || len(callerCommands) != 0 || phaseErr == nil || c.Startup.TrustRestored {
							t.Fatalf("saved trust refusal armed cleanup/changed config: starts=%d owned=%+v case=%+v err=%v", starts, manifest.Owned, c, phaseErr)
						}
						return
					}
					unresolved := mode == "startup-trust-retain"
					wantPauses := 0
					if personCaller {
						wantPauses = 1
					}
					if starts != 1 || pauses != wantPauses || len(manifest.Owned) != 1 || (phaseErr != nil) != unresolved || (verdict.Status == "pass") == unresolved || c.Exited == unresolved || retained.Cleanup == unresolved {
						t.Fatalf("startup repair/exit result mismatch: err=%v verdict=%+v case=%+v owner=%+v", phaseErr, verdict, c, manifest.Owned)
					}
					o := manifest.Owned[0]
					if !o.AllowPaneExit || o.PanePID != processPID || o.PaneStart != processStart || o.Exited == unresolved {
						t.Fatalf("startup omitted exact opt-in pane binding: %+v", o)
					}
					if gone, err := runner.OwnedProcessGone(o); gone == unresolved || err != nil {
						t.Fatalf("startup did not verify its actual process: gone=%t err=%v owner=%+v", gone, err, o)
					}
					if personCaller {
						got, err := os.ReadFile(filepath.Join(e.c.CodexHome, "config.toml"))
						want := "# keep\nmodel = 'synthetic'\n"
						if unresolved {
							want += "[projects.'" + c.Startup.CWD + "']\ntrust_level = 'trusted'\n"
						}
						if err != nil || string(got) != want || c.Startup.TrustRestored == unresolved || sends != 1 || !hasArg(c.Start.Argv, "--no-pre-trust") {
							t.Fatalf("trust finalization preceded exit or changed unrelated config: %q case=%+v err=%v", got, c.Startup, err)
						}
						_, folderErr := os.Stat(c.Startup.CWD)
						if unresolved && folderErr != nil || !unresolved && !os.IsNotExist(folderErr) {
							t.Fatalf("owned trust folder retention disagrees with exit: %v", folderErr)
						}
					} else if sends != 0 || len(c.Sends) != 0 || c.Count != nil || c.Prompt != "" {
						t.Fatal("excluded startup issued input or charged a prompt")
					}
					if !unresolved {
						ref := "raw/final-" + e.r.OwnedPrefix(o) + "-store.json"
						if _, err := loaded.read(ref); err != nil {
							t.Fatalf("markExited lost its final store proof: %v", err)
						}
						if nullAgent && !personCaller && (o.PID != 0 || o.ProcessStart != "" || o.EndCause != "process_exited") {
							t.Fatalf("no-hook startup fabricated an agent PID: %+v", o)
						}
					}
					if !personCaller {
						eligible := false
						for _, sample := range c.Samples {
							if sample.Error == "" && sample.Identity.SameStart(c.After.Identity) && sample.State == "pending" && !sample.Command.Started.Before(c.Startup.Until) {
								eligible = true
							}
						}
						if !excludedBoundAdvanced || !eligible {
							t.Fatal("excluded startup skipped the actual post-bound observation")
						}
					}
					return
				}
				if lateGoal {
					wantStarts, wantPauses, wantKills := 2, 1, 1
					if completedGoal {
						wantStarts, wantPauses, wantKills = 4, 4, 0
					}
					if phaseErr != nil || verdict.Status != "pass" || !retained.Cleanup || outerCleanup || starts != wantStarts || sends != 1 || pauses != wantPauses || kills != wantKills || len(retained.Cases) != wantStarts || len(manifest.Owned) != wantStarts || lateBinding.err != nil || len(lateBinding.starts) != wantStarts-1 || completedGoal && len(readinessBound) != 3 {
						t.Fatalf("late agent binding lost caller/cleanup/no-input boundaries: err=%v hook=%v verdict=%+v starts=%d sends=%d pauses=%d kills=%d", phaseErr, lateBinding.err, verdict, starts, sends, pauses, kills)
					}
					if _, err := os.Stat(filepath.Dir(e.r.Socket)); !os.IsNotExist(err) {
						t.Fatalf("settled goal hook history retained its private runtime: %v", err)
					}
					retainDriverPrerequisites(t, e)
					full, err := loadForHome(e.r.Evidence.Root, e.c.Home)
					if err != nil {
						t.Fatalf("late-agent caller final evidence load: %v", err)
					}
					if completedGoal {
						checkGoalFinalStores(t, e.r, full)
					}
					checkLateGoalEvidence(t, full, lateBinding)
					for _, row := range checkGoals(full) {
						if row.Status != "pass" {
							t.Fatalf("late-agent goal analyzer: %+v", row)
						}
					}
					if report := analyzeForHome([]string{e.r.Evidence.Root}, false, e.c.Home); report.Verdict.Status != "pass" {
						t.Fatalf("late-agent goal whole phase did not pass: %+v", report.Verdict)
					}
					return
				}
				if completedGoal {
					if phaseErr != nil || verdict.Status != "pass" || !retained.Cleanup || outerCleanup || starts != 4 || sends != 1 || pauses != 4 || kills != 0 || len(retained.Cases) != 4 || len(manifest.Owned) != 4 || len(readinessBound) != 3 || retained.Counts.Codex != 1 || len(retained.Counts.Charges) != 1 {
						t.Fatalf("completed goal lost real readiness binding/cleanup/no-input history: err=%v verdict=%+v starts=%d sends=%d pauses=%d kills=%d moves=%v", phaseErr, verdict, starts, sends, pauses, kills, readinessBound)
					}
					for _, c := range retained.Cases[1:] {
						if !readinessBound[c.After.Identity.Launch] {
							t.Fatalf("completed goal skipped its real Readiness Move: %+v", c)
						}
					}
					if _, err := os.Stat(filepath.Dir(e.r.Socket)); !os.IsNotExist(err) {
						t.Fatalf("settled completed goal retained its private runtime: %v", err)
					}
					retainDriverPrerequisites(t, e)
					full, err := loadForHome(e.r.Evidence.Root, e.c.Home)
					if err != nil {
						t.Fatalf("readiness-recorded goal final evidence load: %v", err)
					}
					checkGoalFinalStores(t, e.r, full)
					for _, c := range full.Bundle.Cases[1:] {
						checkRecordedGoalAgent(t, full, c)
					}
					for _, row := range checkGoals(full) {
						if row.Status != "pass" {
							t.Fatalf("readiness-recorded completed goal analyzer: %+v", row)
						}
					}
					if report := analyzeForHome([]string{e.r.Evidence.Root}, false, e.c.Home); report.Verdict.Status != "pass" {
						t.Fatalf("readiness-recorded goal whole phase did not pass: %+v", report.Verdict)
					}
					return
				}
				if paneGoal {
					wantStarts, wantPauses, wantKills := 2, 1, 1
					if phaseErr != nil || verdict.Status != "pass" || !retained.Cleanup || outerCleanup || starts != wantStarts || sends != 1 || pauses != wantPauses || kills != wantKills || len(retained.Cases) != wantStarts || len(manifest.Owned) != wantStarts {
						t.Fatalf("NULL-agent goal did not pass actual caller/cleanup: err=%v verdict=%+v starts=%d sends=%d pauses=%d kills=%d cases=%+v owners=%+v", phaseErr, verdict, starts, sends, pauses, kills, retained.Cases, manifest.Owned)
					}
					for n, c := range retained.Cases[1:] {
						o := manifest.Owned[n+1]
						if !o.AllowPaneExit || !o.Exited || o.EndCause != "process_exited" || o.PID != 0 || o.ProcessStart != "" || o.PanePID <= 0 || o.PaneStart == "" || c.After.Identity.PID != 0 || c.After.Identity.ProcessStart != "" || !c.Exited || len(c.Sends) != 0 || c.Count != nil || c.Problem != "" {
							t.Fatalf("no-input goal manufactured agent/turn/exit: case=%+v owner=%+v", c, o)
						}
						if gone, err := runner.OwnedProcessGone(o); err != nil || !gone {
							t.Fatalf("goal pane root not reaped: %+v %v", o, err)
						}
						for _, cap := range []Capture{c.After, c.Ended} {
							var snapshot runner.Snapshot
							if err := readJSON(e.r.Evidence.Root, cap.IdentityRef, &snapshot); err != nil || len(snapshot.Tables["spawns"]) != 1 {
								t.Fatalf("goal raw identity absent: %v", err)
							}
							r := snapshot.Tables["spawns"][0]
							_, hasTurns := r["turn_starts"]
							if r["pid"] != nil || r["proc_starttime"] != nil || runner.Number(r, "pane_pid") != int64(o.PanePID) || runner.Text(r, "pane_starttime") != o.PaneStart || !hasTurns || r["turn_starts"] == nil || runner.Number(r, "turn_starts") != 0 || o.ObservedTurns != 0 {
								t.Fatalf("goal raw NULL identity was replaced: %+v", r)
							}
						}
						if c.Kind == "resume" {
							if err := checkResumeArgv(loaded, c, callerThread); err != nil {
								t.Fatal(err)
							}
						}
						if !completedGoal {
							eligible := false
							for _, sample := range c.Samples {
								if sample.Error == "" && sample.Identity.SameStart(c.After.Identity) {
									if sample.State != "pending" || sample.Unavailable != "resume_goal" || sample.Identity.PID != 0 || sample.Identity.ProcessStart != "" {
										t.Fatalf("paused goal changed its no-input observation: %+v", sample)
									}
									eligible = eligible || !sample.Command.Started.Before(retained.Goal.Until)
								}
							}
							if !eligible {
								t.Fatal("paused goal skipped its complete observation bound")
							}
						}
					}
					if latePIDPublished || argvReads != 0 {
						t.Fatal("NULL-agent goal used the agent argv seam or fabricated a hook PID")
					}
					if _, err := os.Stat(filepath.Dir(e.r.Socket)); !os.IsNotExist(err) {
						t.Fatalf("settled goal retained its runtime: %v", err)
					}
					retainDriverPrerequisites(t, e)
					full, err := loadForHome(e.r.Evidence.Root, e.c.Home)
					if err != nil {
						t.Fatalf("NULL-agent goal final evidence load: %v", err)
					}
					for _, row := range checkGoals(full) {
						if row.Status != "pass" {
							t.Fatalf("NULL-agent goal analyzer rejected separately bound proof: %+v", row)
						}
					}
					for _, c := range full.Bundle.Cases[1:] {
						if err := checkStart(full, c); err != nil {
							t.Fatalf("no-agent goal Start rejected its separate process proof: %s: %v", c.ID, err)
						}
						if c.Kind == "resume" {
							checkGoalStartProcessMutations(t, full, c)
						}
					}
					report := analyzeForHome([]string{e.r.Evidence.Root}, false, e.c.Home)
					if report.Verdict.Status != "pass" {
						t.Fatalf("NULL-agent goal whole phase did not pass: %+v", report.Verdict)
					}
					return
				}
				if mode == "person-row-changed" {
					if phaseErr == nil || !strings.Contains(phaseErr.Error(), "person handoff lost its owned launch before answer") || verdict.Status == "pass" || sends != 0 || kills != 0 || answerPublished || retained.Cleanup || len(manifest.Owned) != 1 || manifest.Owned[0].Exited {
						t.Fatalf("changed launch retained answer/cleanup authority: err=%v sends=%d kills=%d owned=%+v", phaseErr, sends, kills, manifest.Owned)
					}
					if gone, err := runner.ProcessGone(processPID, processStart); !gone || err != nil {
						t.Fatalf("changed-launch fixture left old child alive: %v", err)
					}
					if _, err := os.Stat(filepath.Dir(e.r.Socket)); err != nil {
						t.Fatal("changed-launch cleanup removed unresolved runtime")
					}
					return
				}
				inspections := 0
				for ref := range manifest.Artifacts {
					if strings.HasSuffix(ref, "-inspection.json") {
						if _, err := loaded.read(ref); err != nil {
							t.Fatal(err)
						}
						inspections++
					}
				}
				if inspections == 0 {
					t.Fatal("caller cleanup lost its pre-kill inspection evidence")
				}
				failed := mode != "goal-kill" && mode != "goal-delayed-pid" && mode != "person-valid" && mode != "person-empty-drawn"
				unresolved := mode == "goal-kill-failed"
				if (phaseErr != nil) != failed || (verdict.Status == "pass") == failed || retained.Cleanup == unresolved {
					t.Fatalf("caller failure/completion mismatch: err=%v verdict=%+v cleanup=%t", phaseErr, verdict, retained.Cleanup)
				}
				problems := map[string]runner.Result{}
				for _, problem := range manifest.Problems {
					problems[problem.SignalID] = problem
					if problem.Status != "not_completed" || problem.SignalID != "phase" && !(unresolved && (problem.SignalID == "cleanup" || problem.SignalID == "runtime-cleanup")) {
						t.Fatalf("unexpected caller/cleanup problem: %+v", problem)
					}
				}
				if failed && problems["phase"].Reason != phaseErr.Error() {
					t.Fatalf("caller failure lost from manifest: %v %+v", phaseErr, problems)
				}
				if unresolved && (problems["cleanup"].Reason != goalKillFailure.Error() || problems["runtime-cleanup"].Reason != "owned process exit unverified; private runtime directory retained") {
					t.Fatalf("failed kill erased cleanup obligations: %+v", problems)
				}
				for j, owned := range manifest.Owned {
					gone, err := runner.OwnedProcessGone(owned)
					wantGone := !unresolved || j == 0
					if err != nil || gone != wantGone || owned.Exited != wantGone || owned.LaunchToken == "" || !nullAgent && (owned.PID <= 0 || owned.ProcessStart == "") || nullAgent && (owned.PanePID <= 0 || owned.PaneStart == "") {
						t.Fatalf("caller fabricated/lost actual owned exit: %+v gone=%t: %v", owned, gone, err)
					}
				}
				_, runtimeErr := os.Stat(filepath.Dir(e.r.Socket))
				if unresolved && runtimeErr != nil || !unresolved && !os.IsNotExist(runtimeErr) {
					t.Fatalf("private runtime retention disagrees with exit: unresolved=%t err=%v", unresolved, runtimeErr)
				}
				if retained.RunID != manifest.RunID || retained.Phase != e.o.Phase || retained.Attempt != e.o.Attempt {
					t.Fatalf("caller retained another run/phase/attempt: %+v", retained)
				}
				for _, argv := range callerCommands {
					if reflect.DeepEqual(argv, []string{e.c.CodexPath, "app-server"}) && goalCaller {
						continue // the sole local goal helper is checked above
					}
					if argv[1] != "sweep" && argValue(argv, "--instance-id") != instance {
						t.Fatalf("caller command escaped its owned instance: %v", argv)
					}
				}
				if goalCaller {
					if !resumeDispatched || starts != 2 || sends != 1 || pauses != 1 || len(retained.Cases) != 2 || len(manifest.Owned) != 2 {
						t.Fatalf("goals caller did not reach exactly one protected resume: starts=%d sends=%d pauses=%d cases=%+v owned=%+v err=%v", starts, sends, pauses, retained.Cases, manifest.Owned, phaseErr)
					}
					g := retained.Goal
					if g == nil || g.Location.Result.Cause != "goal_complete" || g.Preflight.Result.Cause != "goal_paused" || g.Preflight.Result.Reason != "resume_goal" || !g.RPC.Exited || g.RPC.Problem != "" || g.RPC.Command.PID != helperPID || g.Thread != callerThread || g.Later != "" || g.Reused != "" {
						t.Fatalf("goals caller bypassed real fixture/RPC/preflight: %+v", g)
					}
					if gone, err := runner.ProcessGone(helperPID, helperStart); err != nil || !gone || helperPID == resumePID || helperPID == manifest.Owned[0].PID {
						t.Fatalf("goal helper child not distinct and reaped: gone=%t err=%v", gone, err)
					}
					fixture, resumed := retained.Cases[0], retained.Cases[1]
					if mode == "goal-delayed-pid" {
						if !initialNullBound || !latePIDPublished || argvReads != 1 || !manifest.Owned[1].AllowPaneExit || resumePID == manifest.Owned[0].PID {
							t.Fatal("delayed goal skipped the NULL-to-distinct-child binding")
						}
						results := checkGoals(loaded)
						if len(results) != 2 || results[0].Status != "pass" || results[1].SignalID != "paused-goal/resume" || results[1].Status != "pass" {
							t.Fatalf("delayed-PID paused goal does not pass its real analyzer: %+v", results)
						}
					}
					if len(resumed.After.Errors) != 0 || resumed.After.Record == nil || *resumed.After.Record != (spawn.CodexReadinessRecord{Reason: "resume_goal"}) {
						t.Fatalf("resumed caller lacks a decodable excluded-Start capture: %+v", resumed.After)
					}
					if err := checkGoalFixture(loaded, fixture, "paused-goal"); err != nil {
						t.Fatalf("caller did not pass its real counted fixture: %v", err)
					}
					if resumed.Start.Argv[1] != "resume" || len(resumed.Sends) != 0 || resumed.After.Identity.PID != resumePID || resumed.After.Identity.ProcessStart != resumeStart || resumed.After.Identity.Session != fixture.Ended.Identity.Session || resumed.After.Identity.Launch == fixture.Ended.Identity.Launch {
						t.Fatalf("resumed launch lost its no-input/owned binding: %+v", resumed)
					}
					if failed {
						if resumed.Problem != phaseErr.Error() || resumed.Exited || !resumed.ExitedAt.IsZero() || !outerCleanup {
							t.Fatalf("failed resumed case invented exit or skipped outer cleanup: %+v", resumed)
						}
						if mode == "goal-resume-error" || mode == "goal-resume-cancel" {
							if !errors.Is(phaseErr, resumeFailure) || resumed.Start.ExitCode != 1 || resumed.Start.Timeout != (mode == "goal-resume-cancel") || resumed.Pause.Stdout != "" || kills != 1 {
								t.Fatalf("failed/cancelled resume lost command or dispatched case kill: %+v err=%v kills=%d", resumed, phaseErr, kills)
							}
						} else if !errors.Is(phaseErr, goalKillFailure) || resumed.Pause.ExitCode != 1 || resumed.Pause.Argv[1] != "kill" || kills != 2 {
							t.Fatalf("failed kill did not remain unresolved through outer retry: %+v err=%v kills=%d", resumed, phaseErr, kills)
						}
					} else {
						if kills != 1 || outerCleanup {
							t.Fatalf("successful killCase needed unexpected outer work: kills=%d outer=%t", kills, outerCleanup)
						}
						if err := checkStopped(loaded, resumed, true); err != nil {
							t.Fatalf("successful killCase lacks actual bound exit: %v", err)
						}
					}
					seenResume := false
					for _, argv := range callerCommands {
						if argv[0] == e.c.CodexPath {
							continue
						}
						if seenResume && argv[1] != "status" && argv[1] != "get" && argv[1] != "kill" && argv[1] != "sweep" {
							t.Fatalf("paused resume received forbidden follow-up: %v", argv)
						}
						seenResume = seenResume || argv[1] == "resume"
						if argv[1] == "read-pane" {
							t.Fatal("goal path read a pane")
						}
					}
				} else {
					wantSends := 0
					if mode == "person-valid" || mode == "person-empty-drawn" {
						wantSends = 1
					}
					if personWaitObserved == (mode == "person-waiting-draw") || starts != 1 || sends != wantSends || pauses != 0 || kills != 1 || !outerCleanup || len(retained.Cases) != 1 || len(manifest.Owned) != 1 {
						t.Fatalf("person caller skipped handoff or escaped cleanup: wait=%t starts=%d sends=%d pauses=%d kills=%d outer=%t cases=%+v", personWaitObserved, starts, sends, pauses, kills, outerCleanup, retained.Cases)
					}
					c := retained.Cases[0]
					if c.Problem != "" && (!failed || c.Problem != phaseErr.Error()) || c.After.IdentityRef == "" || c.Exited || !c.ExitedAt.IsZero() || len(c.Startup.People) != wantSends {
						t.Fatalf("person caller lost partial evidence or invented case exit: %+v", c)
					}
					if failed && c.Problem == "" {
						t.Fatal("person failure was not retained")
					}
					if mode == "person-waiting-draw" || mode == "person-waiting-answer" {
						result := verdictResult("pre-trust-off/trust-screen", "drawn trust screen before answer", c.Startup.PersonOutcome, checkPersonOutcome(loaded, c), c.Startup.PersonOutcomeRef)
						wantError := ErrMissing.Error() + ": trust-screen-not-shown: waiting before a person trust answer"
						if mode == "person-waiting-answer" {
							wantError = ErrMissing.Error() + ": person continuation unavailable: " + wantError
						}
						wantReason := ErrMissing.Error() + ": trust-screen-not-shown: required folder-trust question was not exercised"
						if !errors.Is(phaseErr, ErrMissing) || phaseErr.Error() != wantError || result.Reason != wantReason || result.Status != "not_completed" || result.SignalID != "pre-trust-off/trust-screen" || answerPublished || manifest.Finished.Sub(manifest.Started) >= time.Minute {
							t.Fatalf("missing trust question did not end immediately with named retained proof: %+v err=%v", result, phaseErr)
						}
					} else if mode == "person-empty-cancel" {
						if answerPublished || !errors.Is(phaseErr, ErrMissing) || !strings.Contains(phaseErr.Error(), "stable person pane unavailable: context deadline exceeded") {
							t.Fatalf("forever-empty pane published a request/answer or lost cancellation: %v", phaseErr)
						}
						if _, err := os.Stat(filepath.Join(e.c.Root, "person-"+e.o.Attempt+"-0-request.json")); !os.IsNotExist(err) {
							t.Fatal("empty pane produced a person request")
						}
					} else if mode == "person-abandoned" {
						if answerPublished || !errors.Is(phaseErr, ErrMissing) || !strings.Contains(phaseErr.Error(), "person continuation unavailable: context deadline exceeded") {
							t.Fatalf("person abandonment was not bounded: published=%t err=%v", answerPublished, phaseErr)
						}
					} else if mode == "person-expired" {
						if !answerPublished || !errors.Is(phaseErr, ErrMissing) || !strings.Contains(phaseErr.Error(), "person deadline exhausted") || sends != 0 {
							t.Fatalf("late answer bypassed the original deadline: %v", phaseErr)
						}
					} else if !answerPublished || failed && phaseErr.Error() != "person answer is stale or belongs to another handoff" {
						t.Fatalf("invalid answer reached another boundary: published=%t err=%v", answerPublished, phaseErr)
					}
					if wantSends == 1 && (c.Startup.People[0].Send.Argv[1] != "send-keys" || !reflect.DeepEqual(c.Startup.People[0].Identity, answer.Identity) || c.Startup.People[0].Send.Started.After(answer.Deadline)) {
						t.Fatalf("valid person answer lost guarded dispatch evidence: %+v", c.Startup.People)
					}
					countsAfter, err := os.ReadFile(filepath.Join(e.c.Root, "counts.json"))
					if err != nil || !bytes.Equal(countsBefore, countsAfter) {
						t.Fatal("person startup changed persisted counts/charges")
					}
				}
				if manifest.Finished.Sub(manifest.Started) >= 10*time.Minute {
					t.Fatal("caller history exceeded bounded phase")
				}
				return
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
				if (pauseFailure && strings.HasSuffix(problem.SignalID, "/exit") || endedFault && strings.HasSuffix(problem.SignalID, "/input")) && problem.Status == "fail" {
					continue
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
			} else if pauseFailure || endedFault {
				suffix := "/exit"
				expected := "completed pause returned ErrPauseTimeout"
				if endedFault {
					suffix = "/input"
					expected = "unexpected additional model turn in a one-prompt fixture"
					if mode == "waiting-ended-user" {
						expected = "first input was duplicated, split, truncated or joined"
					}
				}
				if verdict.Status != "fail" {
					t.Fatalf("expected %s failure diagnostic %q was erased: %+v", suffix, expected, verdict)
				}
				row := result(t, Report{Verdict: verdict}, e.b.Cases[0].ID+suffix, "fail")
				if !strings.Contains(row.Reason, expected) {
					t.Fatalf("wrong %s failure diagnostic: got %q, want %q", suffix, row.Reason, expected)
				}
				result(t, Report{Verdict: verdict}, "phase", "not_completed")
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
					if life.Start != seed.ID || life.Resume != "" || life.NoSession == nil || seed.Ended.Identity.Session != "" || seed.Ended.Identity.Transcript != "" || seed.Ended.RolloutRef != "" {
						t.Fatalf("no-session seed/refusal binding lost: %+v %+v", seed, life)
					}
					loaded, err := loadForHome(e.r.Evidence.Root, e.c.Home)
					if err != nil || !loaded.Attributable {
						t.Fatalf("no-session lifecycle evidence failed loading/attribution: attributable=%t err=%v", loaded.Attributable, err)
					}
					if err := checkNoSessionEvidence(loaded, seed); err != nil {
						t.Fatalf("no-session seed lacks verified absence: %v", err)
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
			if endedFault {
				if phaseErr == nil || starts != 1 || sends != 1 || pauses != 1 || len(e.b.Cases) != 1 || len(chargesAtSend) != 1 || !manifest.Owned[0].Exited {
					t.Fatalf("ended contradiction continued or lost cleanup: starts=%d sends=%d pauses=%d counts=%+v err=%v", starts, sends, pauses, n, phaseErr)
				}
				c := e.b.Cases[0]
				if err := VerifyWholeInput(e.r.Evidence.Root, e.c, c); err != nil {
					t.Fatalf("After was not a valid completed input: %v", err)
				}
				if c.Baseline != nil || c.Problem != phaseErr.Error() || c.Count == nil || chargesAtSend[0] != n.Codex {
					t.Fatal("ended failure changed charge or baseline history")
				}
				retainDriverPrerequisites(t, e)
				if _, err := loadForHome(e.r.Evidence.Root, e.c.Home); err != nil {
					t.Fatal(err)
				}
				suffix := "item2"
				if mode == "waiting-ended-user" {
					suffix = "item3"
				}
				result(t, analyzeForHome([]string{e.r.Evidence.Root}, false, e.c.Home), caseSignal(e.o.Phase, c.ID, suffix), "fail")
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
				if c.Exited || c.Problem != phaseErr.Error() || c.Pause.ExitCode != 1 || c.Pause.Timeout || c.Pause.SpawnError != "" || len(c.Ended.Errors) != 0 || c.Ended.Identity.State != "ended" || c.Ended.IdentityRef != "raw/"+pauseLabel+"-pause-error-identity.json" || c.Ended.RecordRef != "raw/"+pauseLabel+"-pause-error-readiness.json" || c.Ended.RolloutBytes != int64(len(lateCaptures["rollout.jsonl"])) {
					t.Fatalf("diagnostic capture promoted failed pause to success or lost facts: %+v", c)
				}
				if reply, err := runner.Read(e.r.Evidence.Root, c.Pause.Stderr); err != nil || string(reply) != "{\"err_name\":\"ErrPauseTimeout\"}\n" {
					t.Fatalf("completed pause lost its original error reply: %q: %v", reply, err)
				}
				if err := checkPauseCapture(); err != nil {
					t.Fatal(err)
				}
				for _, ref := range []string{c.Pause.Stdout, c.Pause.Stderr, c.Ended.IdentityRef, c.Ended.RecordRef, c.Ended.LogRef, c.Ended.RolloutRef, c.Ended.TrailRef} {
					if ref == "" {
						continue
					}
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
				if !c.Exited || c.Ended.Identity.Launch == "" || c.After.IdentityRef == "" || !strings.Contains(c.Ended.IdentityRef, "-ended-identity.json") || c.Ended.Identity.Agent == "codex" && c.Ended.Identity.Session != "" && c.Ended.Identity.EndReported == 0 {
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
				witness.modeledObservations(t)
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
		e.r.Home = campaign.Home
		e.goalEnvironment = goalEnvironmentFixture{home: campaign.Home, codexHome: campaign.CodexHome, socket: e.r.Socket}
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
