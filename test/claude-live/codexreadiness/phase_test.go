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
	for _, mode := range []string{"behavior-gap", "final-schema-early-unbound", "missing-owner", "missing-proof", "conflicting-final", "missing-keeper", "false-exit", "invalid-start", "corrupt", "campaign", "unfinished"} {
		t.Run(mode, func(t *testing.T) {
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
				keeperID := "live-" + f.m.RunID + "-keeper"
				f.m.Owned = append(f.m.Owned, runner.Owned{Native: true, Agent: "fixture", InstanceID: keeperID, LaunchToken: f.m.RunID, TmuxID: "$1", Socket: "/tmp/keeper", CWD: f.b.Campaign.CWD, PID: 2000000000, ProcessStart: "1", Exited: true, Started: f.m.Started, StoppedAt: f.m.Finished})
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
				o := f.m.Owned[0]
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
				if err != nil || len(l.Manifest.Owned) != 2 {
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
	f := specimenFor(t, "concurrent")
	pid, start, stop := bindingfix.Child(t)
	c := &f.b.Cases[0]
	for _, cap := range []*Capture{c.Before, &c.After, &c.Ended} {
		cap.Identity.PID, cap.Identity.ProcessStart = pid, start
	}
	for n := range c.Samples {
		c.Samples[n].Identity.PID, c.Samples[n].Identity.ProcessStart = pid, start
	}
	f.m.Owned[0].PID, f.m.Owned[0].ProcessStart = pid, start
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
	for _, mode := range []string{"restore", "corrupt-later", "unowned-later"} {
		t.Run(mode, func(t *testing.T) {
			scope := t.TempDir()
			first := specimenFor(t, "fresh-ordinary")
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
			for n, f := range []*specimen{first, second} {
				f.b.Campaign = c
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
					owned := &f.m.Owned[i]
					pid, start, stop := bindingfix.Child(t)
					stop()
					owned.PID, owned.ProcessStart = pid, start
					for j := range f.b.Cases {
						item := &f.b.Cases[j]
						bind := func(identity *Identity) {
							if identity.Launch == owned.LaunchToken {
								identity.PID, identity.ProcessStart = pid, start
							}
						}
						for _, cap := range []*Capture{item.Before, item.AfterText, &item.After, &item.Ended, item.Baseline} {
							if cap != nil {
								bind(&cap.Identity)
							}
						}
						for k := range item.Samples {
							bind(&item.Samples[k].Identity)
						}
						if item.Size != nil {
							bind(&item.Size.Identity)
						}
					}
				}
				f.b.Cases[0].After.Errors = []string{"missing behavioral observation"}
				if mode == "unowned-later" && n == 1 {
					f.m.Owned = nil
				}
				f.save()
				if mode == "corrupt-later" && n == 1 {
					f.Put("raw/readiness.json", []byte("corrupt"))
				}
				receipt := Receipt{Schema: Schema, Campaign: c.ID, Attempt: f.b.Attempt, Evidence: f.Root}
				if err := writeJSON(filepath.Join(c.Root, "attempts", receipt.Attempt+"-started.json"), receipt); err != nil {
					t.Fatal(err)
				}
				receipt.Finished, receipt.Exited = true, true
				if err := writeJSON(filepath.Join(c.Root, "attempts", receipt.Attempt+"-finished.json"), receipt); err != nil {
					t.Fatal(err)
				}
			}
			e := &exercise{c: c, o: Options{Attempt: "cleanup", testRoot: scope}}
			err = e.closeCampaign(context.Background())
			got, readErr := os.ReadFile(path)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if mode == "restore" {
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
				if err == nil || !bytes.Equal(got, overlay) {
					t.Fatalf("later invalid attempt restored config: %q %v", got, err)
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
	invoke := func(parent context.Context, argv []string, out io.Writer, sleep bool, delay time.Duration) error {
		deadline, _ := parent.Deadline()
		callCtx, stop := context.WithTimeout(parent, 3*time.Second)
		defer stop()
		stopOnShutdown := context.AfterFunc(barriers, stop)
		defer stopOnShutdown()
		// The command owns a private buffer. A timed-out acknowledgement may
		// return without racing Commands' read of its retained output buffer.
		var output bytes.Buffer
		c := readinessCall{ctx: callCtx, argv: argv, out: &output, done: make(chan error, 1), sleep: sleep, delay: delay, cleanup: deadline.After(historyDeadline)}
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
			return err
		case <-callCtx.Done():
			return failed("acknowledgement")
		}
	}
	e.r.Commands.Execute = func(ctx context.Context, argv, _ []string, out, _ io.Writer) (int, error) {
		runner.RecordCommandPID(ctx, os.Getpid())
		if err := invoke(ctx, argv, out, false, 0); err != nil {
			return 1, err
		}
		return 0, nil
	}
	e.r.Sleep = func(ctx context.Context, delay time.Duration) error { return invoke(ctx, nil, nil, true, delay) }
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
	for _, mode := range []string{"pair", "separate", "uncertain-text", "submitted-text", "claude-reuse", "lifecycle", "zero-submitted", "zero-limit", "zero-last", "budget", "deadline", "planned-waiting", "pause-error", "zero-pause-error"} {
		t.Run(mode, func(t *testing.T) {
			e := phaseFixture(t)
			zeroCompletion := mode == "zero-limit" || mode == "zero-last"
			pauseFailure := mode == "pause-error" || mode == "zero-pause-error"
			priorAttempts := 0
			if mode == "zero-last" {
				priorAttempts = 3
				putTestJSON(t, filepath.Join(e.c.Root, "zero-attempts.json"), zeroAttemptCount{Schema: Schema, Campaign: e.c.ID, Attempts: priorAttempts})
			}
			paths := e.c
			e.c = specimenFor(t, "fresh-ordinary").b.Campaign
			e.c.ID, e.c.Home, e.c.Root, e.c.CWD = paths.ID, paths.Home, paths.Root, paths.CWD
			e.o.testRoot = paths.Root
			e.c.CodexHome = filepath.Join(e.c.Home, ".codex")
			t.Setenv("HOME", e.c.Home)
			dbPath := filepath.Join(e.c.Home, ".config/agent-director/state.db")
			if _, err := apitest.InitStore(dbPath); err != nil {
				t.Fatal(err)
			}
			var err error
			e.c.Store, e.c.StoreSchema, err = storeIdentity(context.Background(), e.c.Home)
			if err != nil {
				t.Fatal(err)
			}
			e.b.Campaign = e.c
			trailPath := filepath.Join(e.c.Home, ".config/agent-director/ad-trail.jsonl")
			putTestFile(t, trailPath, nil)
			e.o.Phase = "fresh-ordinary"
			if mode == "claude-reuse" {
				e.o.Phase = "reuse-claude-ordinary"
			}
			if zeroCompletion {
				e.o.Phase = "concurrent"
				e.b.RunID, e.b.Phase = e.r.Manifest.RunID, e.o.Phase
				e.b.Kit, e.b.Product = e.c.Kit, e.c.Product
				e.r.Manifest.Phase = "codex-readiness-concurrent"
				e.r.Manifest.Candidate = e.c.Kit.BaseCommit + "/" + e.c.Kit.SnapshotTree
				e.r.Manifest.ProviderVersion = e.c.ClaudeVersion
			}
			if mode == "planned-waiting" {
				for _, phase := range []string{"fresh-immediate", "reuse-codex-immediate", "reuse-claude-immediate"} {
					f := specimenFor(t, phase)
					f.inCampaign(t, e.c)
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
			var session, transcript, launchDir, pendingText, nonce, instance string
			var stop func()
			starts, sends, pauses, kills := 0, 0, 0, 0
			var states []string
			var chargesAtSend []int
			var inventoryBeforePause Inventory
			stopReason := errors.New("controlled no-enter uncertainty")
			if pauseFailure {
				stopReason = errors.New("controlled pause timeout")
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
			command := func(call readinessCall) error {
				verb := call.argv[1]
				switch verb {
				case "spawn", "resume":
					starts++
					previousInstance := instance
					instance = argValue(call.argv, "--instance-id")
					if starts > 1 && previousInstance == instance {
						if len(e.b.Cases) == 0 || !e.b.Cases[len(e.b.Cases)-1].Exited {
							return errors.New("fixture reseed requires a verified prior exit")
						}
						s, err := store.Open(dbPath)
						if err != nil {
							return err
						}
						// The real prior child has exited. Covered Claude conversations
						// require that exit evidence even for fixture replacement.
						err = storefix.DeleteWithExit(t, s, instance)
						s.Close()
						if err != nil {
							return err
						}
					}
					agent := argValue(call.argv, "--agent")
					if agent == "" {
						agent = "codex"
					}
					if verb != "resume" {
						session = fmt.Sprintf("session-%d", starts)
						transcript = filepath.Join(e.c.CodexHome, "sessions", session+".jsonl")
						meta, _ := json.Marshal(map[string]any{"type": "session_meta", "payload": map[string]any{"id": session, "cwd": e.c.CWD, "cli_version": "0.166.0"}})
						putTestFile(t, transcript, append(meta, '\n'))
					}
					pid, start, end := bindingfix.Child(t)
					stop = end
					token := fmt.Sprintf("%016x", starts)
					_, err := apitest.SeedSpawn(dbPath, instance, "waiting", e.c.CWD, "off", session, false,
						apitest.WithAgent(agent), apitest.WithPID(pid), apitest.WithProcStarttime(start), apitest.WithJsonlPath(transcript),
						apitest.WithLifeNumber(int64(starts)), apitest.WithLaunchIdentity(store.LaunchIdentity{Token: token, Socket: e.r.Socket, PaneID: "%0", PanePID: pid, PaneStarttime: start}))
					if err != nil {
						return err
					}
					launchDir, err = spawn.LaunchDirectory(e.c.Store, token)
					if err != nil {
						return err
					}
					putTestFile(t, filepath.Join(launchDir, "codex-readiness.json"), []byte(`{"watched":true,"reason":""}`))
					putTestFile(t, filepath.Join(launchDir, "codex-log/codex-tui.log"), []byte(e.r.Now().Format(time.RFC3339Nano)+" INFO tui startup initial frame scheduled\n"))
					putTestFile(t, filepath.Join(launchDir, "codex-log/state.db"), []byte("1234567"))
					states = []string{"waiting"}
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
					event, _ := json.Marshal(map[string]any{"ts": e.r.Now().UTC(), "event": "ad.send_keys.called", "instance_id": instance, "caller_pid": os.Getpid(), "row_state": "waiting", "allow_pending": hasArg(call.argv, "--allow-pending"), "outcome": "ok"})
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
					if verb == "pause" {
						applied := storefix.ApplyAgentHook(t, s, instance, "SessionEnd", session, storefix.HookAgent(row.Agent))
						if !applied.Applied {
							return errors.New("owned SessionEnd was not recorded")
						}
						row, err = s.GetSpawn(instance)
						if err != nil {
							return err
						}
					}
					if row.State != "ended" {
						if _, _, err := s.RecoveryWrites(row).MarkEndedIfSameLife(instance, row.Snapshot); err != nil {
							return err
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
				case "zero-submitted", "zero-limit", "zero-last", "zero-pause-error":
					return e.concurrent(ctx)
				default:
					_, err := e.start(ctx, "live-"+e.r.Manifest.RunID+"-separate", "fresh", "separate-enter", "matrix", nil, "saffron")
					return err
				}
			}
			var phaseErr error
			err = driveReadiness(t, e, func(ctx context.Context) error {
				e.r.Finalize = func(context.Context) error {
					if zeroCompletion {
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
			for _, problem := range manifest.Problems {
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
			if verdict.Status != wantStatus || len(verdict.Results) != 1 || verdict.Results[0].SignalID != "phase" || verdict.Results[0].Status != wantStatus || phaseErr != nil && verdict.Results[0].Reason != phaseErr.Error() {
				t.Fatalf("retained driver verdict: want %s, got %+v", wantStatus, verdict)
			}
			n, err := LoadCounts(e.c)
			if err != nil {
				t.Fatal(err)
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
