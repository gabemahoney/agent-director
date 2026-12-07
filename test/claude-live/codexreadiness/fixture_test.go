package codexreadiness

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/test/claude-live/internal/bindingfix"
	"github.com/gabemahoney/agent-director/test/claude-live/internal/kitfix"
	"github.com/gabemahoney/agent-director/test/claude-live/internal/readinessfix"
	"github.com/gabemahoney/agent-director/test/claude-live/qualification"
	"github.com/gabemahoney/agent-director/test/claude-live/runner"
)

type specimen struct {
	*readinessfix.Fixture
	b Bundle
	m runner.Manifest
}

func specimenFor(t *testing.T, phase string) *specimen {
	t.Helper()
	f := readinessfix.New(t, phase)
	return &specimen{f, readinessfix.Decode[Bundle](f, "raw/readiness.json"), readinessfix.Decode[runner.Manifest](f, "manifest.json")}
}

// Counterfactual no-enter control, never registered as a live capture. cr-e37d
// needed no zero-turn attempt: its immediate sends supplied the observed overlap.
// Reuse the real no-input Start/exit while injecting the command under test.
func zeroTurnControl(t *testing.T) *specimen {
	t.Helper()
	f := specimenFor(t, "lifecycle-fresh")
	command := *f.b.Lifecycles[0].NoSession
	f.b.Cases, f.b.Lifecycles = f.b.Cases[:1], nil
	f.b.Phase, f.m.Phase = "concurrent", "codex-readiness-concurrent"
	f.b.Attempt += "-zero-control"
	c := &f.b.Cases[0]
	c.ID, c.Role, c.Form, c.Prompt = "zero-0", "zero-turn", "no-enter", "unsubmitted readiness text"
	c.Count, c.Size = nil, nil
	command.Name, command.Stdout, command.Stderr = "zero-control", "raw/zero-control.stdout", "raw/zero-control.stderr"
	command.Argv = []string{c.Start.Argv[0], "send-keys", "--instance-id", c.After.Identity.Instance, "--text", c.Prompt, "--allow-pending", "--no-enter"}
	command.Started, command.Ended = c.Before.Ended, c.Pause.Started.Add(-time.Nanosecond)
	if !command.Started.Before(command.Ended) {
		t.Fatal("no-input capture has no pre-pause control window")
	}
	command.DurationNS, command.ExitCode = command.Ended.Sub(command.Started).Nanoseconds(), 0
	c.Sends = []runner.Command{command}
	f.Put(command.Stdout, []byte("{}\n"))
	f.Put(command.Stderr, nil)
	f.trail(c, func(events []TrailEvent) []TrailEvent {
		return append(events, TrailEvent{Event: "ad.send_keys.called", Time: command.Ended, Instance: c.After.Identity.Instance, RowState: "waiting", AllowPending: true, Outcome: "ok", PID: command.PID})
	})
	data, err := json.Marshal(command)
	if err != nil {
		t.Fatal(err)
	}
	f.Put("commands.jsonl", append(f.Read("commands.jsonl"), append(data, '\n')...))
	f.save()
	f.noSessionRows(t, c, "")
	return f
}

// The real no-prompt lifecycle took the explicit no-session branch. Keep its
// observations; semantic controls alter this copy only after loading it.
func (f *specimen) noSession(t *testing.T, keepRollout bool) {
	t.Helper()
	if len(f.b.Lifecycles) != 1 || f.b.Lifecycles[0].NoSession == nil {
		t.Fatal("capture lacks the observed no-session lifecycle")
	}
	if keepRollout {
		other := specimenFor(t, "fresh-ordinary")
		f.Put("raw/unexpected-rollout.jsonl", other.Read(other.b.Cases[0].After.RolloutRef))
	}
}

func (f *specimen) owner(t *testing.T, c Case) int {
	t.Helper()
	for i, owned := range f.m.Owned {
		if !owned.Native && owned.InstanceID == c.After.Identity.Instance && owned.LaunchToken == c.After.Identity.Launch {
			return i
		}
	}
	t.Fatalf("capture has no owner for %s", c.ID)
	return -1
}

// Rebind only the owned process used by a cleanup test to its real exact child.
// Retained state/clock observations stay intact; all identity projections agree.
func (f *specimen) bindProcess(t *testing.T, index, pid int, start string) {
	t.Helper()
	owned := &f.m.Owned[index]
	owned.PID, owned.ProcessStart = pid, start
	for n := range f.b.Cases {
		c := &f.b.Cases[n]
		bind := func(identity *Identity) {
			if identity.Instance == owned.InstanceID && identity.Launch == owned.LaunchToken {
				identity.PID, identity.ProcessStart = pid, start
			}
		}
		for _, cap := range []*Capture{c.Before, c.AfterText, &c.After, &c.Ended, c.Baseline} {
			if cap != nil {
				bind(&cap.Identity)
			}
		}
		for n := range c.Samples {
			bind(&c.Samples[n].Identity)
		}
		if c.Size != nil {
			bind(&c.Size.Identity)
		}
		if g := f.b.Goal; g != nil {
			bind(&g.RPC.Before.Identity)
			bind(&g.RPC.After.Identity)
			bind(&g.Location.Identity)
			bind(&g.Preflight.Identity)
		}
	}
	if owned.Native {
		command := f.command(t, "keeper-start")
		f.Put(command.Stdout, []byte(fmt.Sprintf("%s %d\n", owned.TmuxID, pid)))
		return
	}
	ref := "raw/final-" + owned.InstanceID + "-" + owned.LaunchToken + "-store.json"
	if _, err := os.Stat(filepath.Join(f.Root, ref)); err == nil {
		raw := readinessfix.Decode[runner.Snapshot](f.Fixture, ref)
		for _, row := range raw.Tables["spawns"] {
			row["pid"], row["proc_starttime"] = pid, start
		}
		f.JSON(ref, raw)
	}
}

// Normalized identities use empty strings; retained SQL rows distinguish nulls.
func (f *specimen) noSessionRows(t *testing.T, first *Case, mode string) {
	t.Helper()
	for _, cap := range []*Capture{first.Before, &first.After, &first.Ended} {
		if cap == nil {
			continue
		}
		var raw runner.Snapshot
		if err := json.Unmarshal(f.Read(cap.IdentityRef), &raw); err != nil {
			t.Fatal(err)
		}
		row := raw.Tables["spawns"][0]
		for _, field := range []string{"session_id", "jsonl_path"} {
			row[field] = nil
			if cap == &first.Ended {
				if mode == "no-session/empty-"+field {
					row[field] = ""
				} else if mode == "no-session/omitted-"+field {
					delete(row, field)
				}
			}
		}
		f.JSON(cap.IdentityRef, raw)
	}
	f.Reindex()
}

var neverLaunchedModes = []string{
	"refused", "before-registration", "no-command", "ambiguous", "later-owner", "intervening-command",
	"timeout", "wrong-error", "missing-stderr", "unreadable-stderr", "invalid-stderr", "stdout-only",
	"exit-zero", "pid-without-start", "start-without-pid", "spawn-error", "negative-exit",
	"duplicate-owner", "tied-owner", "wrong-executable", "wrong-instance", "no-owner",
}

// b.e37 round 11: model keeper/provisional-owner variants around the copied
// no-session seed/refusal, including a status that completes before resume.
func (f *specimen) neverLaunched(t *testing.T, mode string) {
	t.Helper()
	f.noSession(t, false)
	seed := f.m.Owned[f.owner(t, f.b.Cases[0])]
	later := f.m.Owned[f.owner(t, f.b.Cases[1])]
	f.b.Phase, f.m.Phase = "lifecycle-resume", "codex-readiness-lifecycle-resume"
	f.b.Cases, f.m.Owned = f.b.Cases[:1], []runner.Owned{seed}
	f.b.Cases[0].ID, f.b.Cases[0].Role = "seed-codex-fresh-none", "seed-codex"
	f.b.Lifecycles[0].Start = f.b.Cases[0].ID
	f.b.Lifecycles[0].Kind, f.b.Lifecycles[0].Reuse = "resume", ""
	f.b.Cleanup = false
	at := seed.StoppedAt.Add(time.Millisecond)
	owner := runner.Owned{Agent: "codex", InstanceID: seed.InstanceID, Socket: seed.Socket, CWD: seed.CWD, Started: at}
	resume := *f.b.Lifecycles[0].NoSession
	resume.Name, resume.Started, resume.Ended = "refused-resume", at.Add(time.Millisecond), at.Add(4*time.Millisecond)
	resume.DurationNS = resume.Ended.Sub(resume.Started).Nanoseconds()
	poll := runner.Command{Name: "interleaved-status", Sequence: 901, Argv: []string{resume.Argv[0], "status", "--instance-id", seed.InstanceID}, Started: at.Add(2 * time.Millisecond), Ended: at.Add(3 * time.Millisecond), DurationNS: int64(time.Millisecond), Stdout: "raw/history-poll.stdout", Stderr: "raw/history-poll.stderr"}
	f.JSON(poll.Stdout, map[string]string{"state": "ended"})
	f.Put(poll.Stderr, nil)
	pid, start, stop := bindingfix.Child(t)
	stop()
	keeper := runner.Owned{Native: true, Agent: "fixture", InstanceID: "live-" + f.m.RunID + "-keeper", LaunchToken: f.m.RunID, TmuxID: "$0", Socket: seed.Socket, CWD: seed.CWD, PID: pid, ProcessStart: start, Exited: true, Started: f.m.Started, StoppedAt: f.m.Finished}
	keeperCommand := runner.Command{Name: "keeper-start", Sequence: 900, Argv: []string{"tmux", "-S", keeper.Socket, "new-session", "-s", keeper.InstanceID, "-c", keeper.CWD}, Started: f.m.Started, Ended: f.m.Started.Add(time.Millisecond), DurationNS: int64(time.Millisecond), Stdout: "raw/history-keeper.stdout", Stderr: "raw/history-keeper.stderr"}
	f.Put(keeperCommand.Stdout, []byte(fmt.Sprintf("$0 %d\n", pid)))
	f.Put(keeperCommand.Stderr, nil)
	f.m.Owned = append([]runner.Owned{keeper}, f.m.Owned...)
	var extra []runner.Command
	switch mode {
	case "refused", "no-command", "no-owner", "missing-stderr", "unreadable-stderr":
	case "before-registration":
		// Valid refusal after seed exit, but fully before this owner's registration.
		resume.Started, resume.Ended = at.Add(-200*time.Microsecond), at.Add(-100*time.Microsecond)
		resume.DurationNS = resume.Ended.Sub(resume.Started).Nanoseconds()
	case "ambiguous":
		other := resume
		other.Started, other.Ended = at.Add(1500*time.Microsecond), at.Add(5*time.Millisecond)
		other.DurationNS = other.Ended.Sub(other.Started).Nanoseconds()
		other.Stdout, other.Stderr, other.ExitCode = "raw/ambiguous.stdout", "raw/ambiguous.stderr", 0
		f.Put(other.Stdout, nil)
		f.JSON(other.Stderr, map[string]string{"err_name": "ErrNoSessionId"})
		extra = append(extra, other)
	case "later-owner":
		later.Started = at.Add(500 * time.Microsecond)
		f.JSON("raw/final-"+later.InstanceID+"-"+later.LaunchToken+"-store.json", runner.Snapshot{StoreID: f.b.Campaign.Store, InstanceID: later.InstanceID, Tables: map[string][]runner.Row{"spawns": {{"instance_id": later.InstanceID, "launch_token": later.LaunchToken, "tmux_socket": later.Socket, "pid": later.PID, "proc_starttime": later.ProcessStart}}}})
	case "intervening-command":
		poll.Started = at.Add(500 * time.Microsecond)
		poll.DurationNS = poll.Ended.Sub(poll.Started).Nanoseconds()
	case "timeout":
		resume.Timeout = true
	case "wrong-error":
		f.JSON(resume.Stderr, map[string]string{"err_name": "ErrTmuxUnresponsive"})
	case "invalid-stderr":
		f.Put(resume.Stderr, []byte(`{"err_name":"ErrNoSessionId"`))
	case "stdout-only":
		f.Put(resume.Stdout, f.Read(resume.Stderr))
		f.Put(resume.Stderr, nil)
	case "exit-zero":
		resume.ExitCode = 0
	case "pid-without-start":
		owner.PID = seed.PID
	case "start-without-pid":
		owner.ProcessStart = seed.ProcessStart
	case "spawn-error":
		resume.SpawnError = "controlled spawn failure"
	case "negative-exit":
		resume.ExitCode = -1
	case "duplicate-owner", "tied-owner":
	case "wrong-executable":
		resume.Argv[0] = filepath.Join(f.b.Campaign.Home, "another-ad")
	case "wrong-instance":
		resume.Argv[3] = seed.InstanceID + "-other"
	default:
		t.Fatalf("unknown never-launched mode %q", mode)
	}
	if mode != "no-owner" {
		f.m.Owned = append(f.m.Owned, owner)
	}
	if mode == "later-owner" {
		f.m.Owned = append(f.m.Owned, later)
	}
	if mode == "duplicate-owner" || mode == "tied-owner" {
		if mode == "tied-owner" {
			owner.LaunchID = "another-registration"
		}
		f.m.Owned = append(f.m.Owned, owner)
	}
	var commands []runner.Command
	for _, line := range bytes.Split(bytes.TrimSpace(f.Read("commands.jsonl")), []byte{'\n'}) {
		var cmd runner.Command
		if err := json.Unmarshal(line, &cmd); err != nil {
			t.Fatal(err)
		}
		if cmd.Ended.Before(at) {
			commands = append(commands, cmd)
		}
	}
	commands = append([]runner.Command{keeperCommand}, commands...)
	if mode != "before-registration" {
		commands = append(commands, poll) // completion order is intentionally reversed
	}
	f.b.Lifecycles[0].NoSession = nil
	if mode != "no-command" {
		commands = append(commands, resume)
		f.b.Lifecycles[0].NoSession = &resume
	}
	if mode == "before-registration" {
		commands = append(commands, poll) // this refusal completes before the status
	}
	commands = append(commands, extra...)
	var log []byte
	for _, cmd := range commands {
		b, err := json.Marshal(cmd)
		if err != nil {
			t.Fatal(err)
		}
		log = append(log, append(b, '\n')...)
	}
	f.Put("commands.jsonl", log)
	f.save()
	f.noSessionRows(t, &f.b.Cases[0], "")
	if mode == "missing-stderr" || mode == "unreadable-stderr" {
		path := filepath.Join(f.Root, resume.Stderr)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if mode == "unreadable-stderr" {
			// An indexed directory is unreadable regardless of the test user's UID.
			if err := os.Mkdir(path, 0700); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func (f *specimen) command(t *testing.T, name string) runner.Command {
	t.Helper()
	for _, line := range bytes.Split(bytes.TrimSpace(f.Read("commands.jsonl")), []byte{'\n'}) {
		var cmd runner.Command
		if err := json.Unmarshal(line, &cmd); err != nil {
			t.Fatal(err)
		}
		if cmd.Name == name {
			return cmd
		}
	}
	t.Fatalf("specimen lacks command %q", name)
	return runner.Command{}
}

func (f *specimen) save() {
	// Update duplicated command/identity projections and their hashes, so a
	// semantic mutation cannot pass its test through generic integrity rejection.
	commands := map[string]runner.Command{}
	identity := func(ref string, i Identity) {
		if ref == "" {
			return
		}
		if _, err := os.Stat(filepath.Join(f.Root, ref)); err != nil {
			return
		}
		prior := readinessfix.Decode[runner.Snapshot](f.Fixture, ref)
		// Normalized empty strings must not overwrite an observed SQL null.
		// No-session evidence requires explicit nulls, not empty strings.
		nullable := func(field, value string) any {
			if len(prior.Tables["spawns"]) == 1 {
				if raw, ok := prior.Tables["spawns"][0][field]; ok && raw == nil && value == "" {
					return nil
				}
			}
			return value
		}
		projection := runner.Snapshot{
			StoreID:       i.Store,
			InstanceID:    i.Instance,
			Observed:      prior.Observed,
			ReadCompleted: prior.ReadCompleted,
			Tables: map[string][]runner.Row{
				"spawns": {{
					"instance_id":     i.Instance,
					"life_number":     i.Life,
					"launch_token":    i.Launch,
					"agent":           i.Agent,
					"tmux_socket":     i.Socket,
					"pane_id":         i.Pane,
					"pid":             i.PID,
					"proc_starttime":  i.ProcessStart,
					"session_id":      nullable("session_id", i.Session),
					"jsonl_path":      nullable("jsonl_path", i.Transcript),
					"state":           i.State,
					"end_reported_at": i.EndReported,
				}},
			},
		}
		if len(prior.Tables["spawns"]) == 1 {
			row, old := projection.Tables["spawns"][0], prior.Tables["spawns"][0]
			for _, field := range []string{"cwd", "pane_pid", "pane_starttime", "turn_starts", "launch_started_at"} {
				if value, exists := old[field]; exists {
					row[field] = value
				}
			}
			if value, exists := old["pid"]; exists && value == nil && i.PID == 0 {
				row["pid"] = nil
			}
			if value, exists := old["proc_starttime"]; exists && value == nil && i.ProcessStart == "" {
				row["proc_starttime"] = nil
			}
		}
		f.JSON(ref, projection)
	}
	for _, c := range f.b.Cases {
		for _, cmd := range append([]runner.Command{c.Start, c.Pause}, c.Sends...) {
			commands[cmd.Stdout] = cmd
		}
		for _, s := range c.Samples {
			commands[s.Command.Stdout] = s.Command
			identity(s.BeforeIdentityRef, s.Identity)
			identity(s.AfterIdentityRef, s.Identity)
			f.JSON(s.Command.Stdout, map[string]any{"state": s.State, "readiness_unavailable": s.Unavailable, "confirmations": map[string]any{"state": map[string]any{"source": s.EvidenceSource}}})
		}
		for _, cap := range []*Capture{c.Before, c.AfterText, &c.After, &c.Ended, c.Baseline} {
			if cap != nil {
				identity(cap.IdentityRef, cap.Identity)
			}
		}
		if c.Size != nil {
			f.JSON(c.Size.Ref, c.Size)
		}
		if c.Startup != nil {
			s := c.Startup
			if s.Auth != nil {
				commands[s.Auth.Stdout] = *s.Auth
			}
			for _, cmd := range s.Reads {
				commands[cmd.Stdout] = cmd
			}
			for _, person := range s.People {
				commands[person.Pane.Stdout], commands[person.Send.Stdout] = person.Pane, person.Send
				identity(person.Before.IdentityRef, person.Before.Identity)
			}
			for _, person := range s.Reobserves {
				commands[person.Pane.Stdout] = person.Pane
				identity(person.Before.IdentityRef, person.Before.Identity)
			}
		}
	}
	if g := f.b.Goal; g != nil {
		commands[g.RPC.Command.Stdout] = g.RPC.Command
		identity(g.RPC.Before.IdentityRef, g.RPC.Before.Identity)
		identity(g.RPC.After.IdentityRef, g.RPC.After.Identity)
		if g.RPC.Ref != "" {
			f.JSON(g.RPC.Ref, g.RPC)
		}
		if g.Location.Ref != "" {
			f.JSON(g.Location.Ref, g.Location)
		}
		if g.Preflight.Ref != "" {
			f.JSON(g.Preflight.Ref, g.Preflight)
		}
	}
	for _, life := range f.b.Lifecycles {
		if life.NoSession != nil {
			commands[life.NoSession.Stdout] = *life.NoSession
		}
	}
	var lines []byte
	for _, line := range bytes.Split(bytes.TrimSpace(f.Read("commands.jsonl")), []byte{'\n'}) {
		if len(line) == 0 {
			continue
		}
		var cmd runner.Command
		if json.Unmarshal(line, &cmd) != nil {
			panic("invalid specimen command")
		}
		if changed, ok := commands[cmd.Stdout]; ok {
			cmd = changed
		}
		b, _ := json.Marshal(cmd)
		lines = append(lines, append(b, '\n')...)
	}
	f.Put("commands.jsonl", lines)
	f.JSON("raw/readiness.json", f.b)
	f.JSON("manifest.json", f.m)
	f.Reindex()
}

// Reload every controlled specimen through the production integrity loader;
// assertions below this boundary concern semantic rules, never stale hashes.
func (f *specimen) loaded(t *testing.T) Loaded {
	t.Helper()
	f.save()
	l, err := Load(f.Root)
	if err != nil {
		f.observationDiffs(t)
		t.Fatalf("controlled specimen broke integrity: %v", err)
	}
	return l
}

// Tests needing synthetic rollout observations MUST explicitly reuse
// modeledObservations on temporary specimen copies, never live captures.
// Raw additive JSON keeps the same behavioral assertions compilable on
// a6cc2053, which ignores this extension.
// Registered in docs/architecture.md, "Codex readiness specimens".
func (f *specimen) modeledObservations(t *testing.T) {
	t.Helper()
	f.save()
	visit := func(cap *Capture) {
		if cap == nil || cap.IdentityRef == "" {
			return
		}
		var owner *Case
		for n := range f.b.Cases {
			if f.b.Cases[n].After.Identity.SameStart(cap.Identity) {
				owner = &f.b.Cases[n]
				break
			}
		}
		if owner == nil {
			return // A deliberately missing or contradictory binding stays so.
		}
		home, cwd := f.b.Campaign.CodexHome, f.b.Campaign.CWD
		if owner.Startup != nil {
			home, cwd = owner.Startup.CodexHome, owner.Startup.CWD
		}
		file := func(mode int) map[string]any {
			return map[string]any{"owner": os.Geteuid(), "mode": mode, "device": 1, "inode": 1, "bytes": 0, "modified_ns": 0, "changed_ns": 0}
		}
		snapshot := func(from, at time.Time) map[string]any {
			var dates []string
			var roots []map[string]any
			for _, path := range []string{".", "sessions", "archived_sessions"} {
				roots = append(roots, map[string]any{"path": path, "file": file(0040700)})
			}
			for day := from.UTC().Add(-12 * time.Hour).Truncate(24 * time.Hour); !day.After(at.UTC().Add(14 * time.Hour)); day = day.Add(24 * time.Hour) {
				date := day.Format("2006/01/02")
				dates = append(dates, date)
				roots = append(roots, map[string]any{"path": "sessions/" + date, "file": file(0040700)})
			}
			return map[string]any{"started": at, "ended": at, "from": from, "until": at, "dates": dates, "local_offsets": []int{-43200, 50400}, "roots": roots, "entries": 0, "header_bytes": 0, "excluded": 0, "complete": true}
		}
		before := owner.Start.Started.Add(-time.Nanosecond)
		prior := snapshot(before, before)
		current := snapshot(before, cap.Started)
		baseline := map[string]any{"version": 1, "store": cap.Identity.Store, "instance": cap.Identity.Instance, "socket": cap.Identity.Socket, "cwd": cwd, "home": home, "selector": "CODEX_HOME", "owner": os.Geteuid(), "snapshot": prior}
		candidate := func(c Capture, resume bool) map[string]any {
			path, err := filepath.Rel(home, c.Identity.Transcript)
			if err != nil {
				t.Fatal(err)
			}
			created := owner.Start.Started
			if resume {
				created = before.Add(-time.Hour)
			}
			return map[string]any{"path": path, "file": file(0100600), "session": c.Identity.Session, "cwd": cwd, "version": "0.166.0", "created": created, "resume": resume}
		}
		if owner.Baseline != nil && owner.Baseline.RolloutRef != "" {
			var saved map[string]any
			raw, err := json.Marshal(owner.Baseline)
			if err != nil {
				t.Fatal(err)
			}
			if err = json.Unmarshal(raw, &saved); err != nil {
				t.Fatal(err)
			}
			delete(saved, "rollout_observation")
			delete(saved, "rollout_observation_ref")
			baseline["resume"], baseline["resume_prefix_sha256"] = saved, runner.Digest(f.Read(owner.Baseline.RolloutRef))
			prior["candidates"] = []any{candidate(*owner.Baseline, true)}
		}
		if cap.RolloutRef != "" && cap.Identity.Transcript != "" {
			current["candidates"] = []any{candidate(*cap, owner.Baseline != nil)}
		}
		ref := cap.IdentityRef + ".modeled-rollouts.json"
		baseRef := cap.IdentityRef + ".modeled-baseline.json"
		observation := map[string]any{"version": 1, "identity": cap.Identity, "start": owner.Start, "baseline_ref": baseRef, "baseline": baseline, "snapshot": current}
		f.JSON(baseRef, baseline)
		f.JSON(ref, observation)
		replaceObservation(t, cap, observation, ref)
		row := readinessfix.Decode[runner.Snapshot](f.Fixture, cap.IdentityRef)
		row.Tables["spawns"][0]["cwd"] = cwd
		f.JSON(cap.IdentityRef, row)
	}
	for n := range f.b.Cases {
		c := &f.b.Cases[n]
		for _, cap := range []*Capture{c.Before, c.AfterText, c.BeforeAgent, &c.After, &c.Ended, c.Baseline} {
			visit(cap)
		}
		if c.Startup != nil {
			for n := range c.Startup.People {
				visit(&c.Startup.People[n].Before)
				f.personPublication(t, c.Startup.People[n])
			}
			for n := range c.Startup.Reobserves {
				visit(&c.Startup.Reobserves[n].Before)
				f.personPublication(t, c.Startup.Reobserves[n])
			}
		}
	}
	if f.b.Goal != nil {
		visit(&f.b.Goal.RPC.Before)
		visit(&f.b.Goal.RPC.After)
	}
	f.save()
}

func (f *specimen) alterObservation(t *testing.T, cap *Capture, change func(map[string]any)) {
	t.Helper()
	ref := cap.IdentityRef + ".modeled-rollouts.json"
	o := readinessfix.Decode[map[string]any](f.Fixture, ref)
	change(o)
	f.JSON(ref, o)
	if o != nil {
		f.JSON(o["baseline_ref"].(string), o["baseline"])
	}
	replaceObservation(t, cap, o, ref)
}

// Replace, rather than merge, optional observation fields. The JSON seam also
// lets these behavioral controls compile against the pre-observation baseline.
func replaceObservation(t *testing.T, cap *Capture, observation any, ref string) {
	t.Helper()
	raw, err := json.Marshal(cap)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err = json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if fields["rollout_observation"], err = json.Marshal(observation); err != nil {
		t.Fatal(err)
	}
	if fields["rollout_observation_ref"], err = json.Marshal(ref); err != nil {
		t.Fatal(err)
	}
	raw, err = json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	var replaced Capture
	if err = json.Unmarshal(raw, &replaced); err != nil {
		t.Fatal(err)
	}
	*cap = replaced
}

// On a failed prerequisite, show the exact differing inline/artifact fields,
// including embedded saved baselines. Reflection keeps the baseline compatible.
func (f *specimen) observationDiffs(t *testing.T) {
	t.Helper()
	var diff func(string, reflect.Value, reflect.Value)
	diff = func(path string, inline, artifact reflect.Value) {
		if reflect.DeepEqual(inline.Interface(), artifact.Interface()) {
			return
		}
		switch inline.Kind() {
		case reflect.Pointer:
			if !inline.IsNil() && !artifact.IsNil() {
				diff(path, inline.Elem(), artifact.Elem())
				return
			}
		case reflect.Struct:
			if inline.Type() != reflect.TypeOf(time.Time{}) {
				for n := 0; n < inline.NumField(); n++ {
					diff(path+"."+inline.Type().Field(n).Name, inline.Field(n), artifact.Field(n))
				}
				return
			}
		case reflect.Slice:
			if inline.Len() == artifact.Len() && inline.IsNil() == artifact.IsNil() {
				for n := 0; n < inline.Len(); n++ {
					diff(fmt.Sprintf("%s[%d]", path, n), inline.Index(n), artifact.Index(n))
				}
				return
			}
		}
		t.Logf("%s: inline=%#v artifact=%#v", path, inline.Interface(), artifact.Interface())
	}
	var walk func(string, reflect.Value)
	walk = func(path string, value reflect.Value) {
		if value.Kind() == reflect.Pointer {
			if value.IsNil() {
				return
			}
			value = value.Elem()
		}
		switch value.Kind() {
		case reflect.Struct:
			for _, name := range []string{"RolloutObservation", "Baseline"} {
				field, ref := value.FieldByName(name), value.FieldByName(name+"Ref")
				if !field.IsValid() || !ref.IsValid() || ref.Kind() != reflect.String || ref.String() == "" {
					continue
				}
				raw, err := os.ReadFile(filepath.Join(f.Root, ref.String()))
				artifact := reflect.New(field.Type())
				if err == nil {
					err = json.Unmarshal(raw, artifact.Interface())
				}
				if err != nil {
					t.Logf("%s.%s artifact %s: %v", path, name, ref.String(), err)
					continue
				}
				diff(path+"."+name+" ["+ref.String()+"]", field, artifact.Elem())
			}
			for n := 0; n < value.NumField(); n++ {
				if value.Field(n).CanInterface() {
					walk(path+"."+value.Type().Field(n).Name, value.Field(n))
				}
			}
		case reflect.Slice:
			for n := 0; n < value.Len(); n++ {
				walk(fmt.Sprintf("%s[%d]", path, n), value.Index(n))
			}
		}
	}
	walk("Bundle", reflect.ValueOf(f.b))
}

func (f *specimen) receipt(name string, at time.Time, argv []string, value any) runner.Command {
	cmd := runner.Command{Name: name, Started: at, Ended: at.Add(time.Millisecond), DurationNS: int64(time.Millisecond),
		Argv: argv, Stdout: "raw/" + name + ".stdout", Stderr: "raw/" + name + ".stderr"}
	f.JSON(cmd.Stdout, value)
	f.Put(cmd.Stderr, nil)
	raw, err := json.Marshal(cmd)
	if err != nil {
		panic(err)
	}
	f.Put("commands.jsonl", append(f.Read("commands.jsonl"), append(raw, '\n')...))
	return cmd
}

func (f *specimen) keepCommands(t *testing.T, keep func(runner.Command) bool) {
	t.Helper()
	var commands []byte
	for _, line := range bytes.Split(bytes.TrimSpace(f.Read("commands.jsonl")), []byte{'\n'}) {
		var command runner.Command
		if err := json.Unmarshal(line, &command); err != nil {
			t.Fatal(err)
		}
		if keep(command) {
			commands = append(commands, append(line, '\n')...)
		}
	}
	f.Put("commands.jsonl", commands)
}

func (f *specimen) rollout(cap *Capture, change func([]byte) []byte) {
	var raw []byte
	if cap.RolloutRef == "" {
		// An explicit negative may introduce a rollout where absence was observed.
		cap.RolloutRef = cap.IdentityRef + ".unexpected-rollout.jsonl"
		cap.RolloutAbsent = false
		header, err := json.Marshal(map[string]any{"type": "session_meta", "payload": map[string]string{"id": cap.Identity.Session, "cwd": f.b.Campaign.CWD, "cli_version": "0.166.0"}})
		if err != nil {
			panic(err)
		}
		raw = append(header, '\n')
	} else {
		raw = f.Read(cap.RolloutRef)
	}
	b := change(raw)
	f.Put(cap.RolloutRef, b)
	cap.RolloutBytes = int64(len(b))
}

func (f *specimen) trail(c *Case, change func([]TrailEvent) []TrailEvent) {
	var events []TrailEvent
	for _, line := range bytes.Split(bytes.TrimSpace(f.Read(c.After.TrailRef)), []byte{'\n'}) {
		var event TrailEvent
		if json.Unmarshal(line, &event) != nil {
			panic("invalid specimen trail")
		}
		events = append(events, event)
	}
	var data []byte
	for _, event := range change(events) {
		b, _ := json.Marshal(event)
		data = append(data, append(b, '\n')...)
	}
	f.Put(c.After.TrailRef, data)
}

// Rebase retained fixture identities for composition with a temporary driver
// campaign. This changes neither case observations nor their expected verdict.
func (f *specimen) inCampaign(t *testing.T, campaign Campaign) {
	t.Helper()
	old := f.b.Campaign
	manifest, err := json.Marshal(f.m)
	if err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]string{{old.CWD, campaign.CWD}, {old.Home, campaign.Home}, {old.Store, campaign.Store}} {
		manifest = bytes.ReplaceAll(manifest, []byte(pair[0]), []byte(pair[1]))
	}
	if err := json.Unmarshal(manifest, &f.m); err != nil {
		t.Fatal(err)
	}
	for name := range f.m.Artifacts {
		data := f.Read(name)
		for _, pair := range [][2]string{{old.CWD, campaign.CWD}, {old.Home, campaign.Home}, {old.Store, campaign.Store}} {
			data = bytes.ReplaceAll(data, []byte(pair[0]), []byte(pair[1]))
		}
		f.Put(name, data)
	}
	if err := json.Unmarshal(f.Read("raw/readiness.json"), &f.b); err != nil {
		t.Fatal(err)
	}
	f.b.Campaign, f.b.Counts.Campaign = campaign, campaign.ID
	// Path rebasing changes retained rollout bytes as well as identities.
	// Keep every boundary's size projection coherent before semantic analysis.
	resize := func(capture *Capture) {
		if capture != nil && capture.RolloutRef != "" {
			capture.RolloutBytes = int64(len(f.Read(capture.RolloutRef)))
		}
	}
	for n := range f.b.Cases {
		c := &f.b.Cases[n]
		for _, capture := range []*Capture{c.Before, c.AfterText, c.BeforeAgent, &c.After, &c.Ended, c.Baseline} {
			resize(capture)
		}
	}
	if g := f.b.Goal; g != nil {
		resize(&g.RPC.Before)
		resize(&g.RPC.After)
	}
	for n := range f.m.Owned {
		f.m.Owned[n].CWD = campaign.CWD
	}
}

// Attach only the real capture's redacted prerequisite receipts to a
// finalized driver capture. Actual cases, commands, ownership and runtime
// problems are retained unchanged; setup itself is tested at RunSetup.
func retainDriverPrerequisites(t *testing.T, e *exercise) {
	t.Helper()
	m, err := runner.ReadManifest(e.r.Evidence.Root)
	if err != nil {
		t.Fatal(err)
	}
	f := specimenFor(t, "fresh-ordinary")
	f.inCampaign(t, e.c)
	var proof runner.CandidateEvidence
	if err := json.Unmarshal(f.Read("raw/candidate-installed.json"), &proof); err != nil {
		t.Fatal(err)
	}
	proof.RunID = e.r.Manifest.RunID
	refs := map[string]string{}
	commands, err := runner.Read(e.r.Evidence.Root, "commands.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"claude-auth-status-redacted", "verify-agent-director", "verify-agent-director-admin", "claude-version", "codex-version", "codex-login-status-redacted"} {
		command := f.command(t, name)
		if name == "codex-version" || name == "codex-login-status-redacted" {
			if len(command.Argv) == 0 || !filepath.IsAbs(command.Argv[0]) {
				t.Fatalf("copied Codex prerequisite lacks its native executable: %+v", command)
			}
			command.Argv = append([]string(nil), command.Argv...)
			command.Argv[0] = e.c.CodexPath
		}
		for _, ref := range []*string{&command.Stdout, &command.Stderr} {
			if *ref == "" {
				continue
			}
			old := *ref
			if old != "raw/auth-status.json" {
				*ref = "raw/prerequisites/" + strings.TrimPrefix(old, "raw/")
			}
			refs[old] = *ref
			if err := e.r.Evidence.Put(*ref, f.Read(old)); err != nil {
				t.Fatal(err)
			}
		}
		data, err := json.Marshal(command)
		if err != nil {
			t.Fatal(err)
		}
		commands = append(commands, append(data, '\n')...)
	}
	proof.RuntimeCommand, proof.AdminCommand, proof.ProviderCommand = refs[proof.RuntimeCommand], refs[proof.AdminCommand], refs[proof.ProviderCommand]
	putTestFile(t, filepath.Join(e.r.Evidence.Root, "commands.jsonl"), commands)
	if err := e.r.Evidence.JSON("raw/candidate-installed.json", proof); err != nil {
		t.Fatal(err)
	}
	m.KitSHA256 = f.m.KitSHA256
	m.Artifacts, err = e.r.Evidence.Index()
	if err != nil {
		t.Fatal(err)
	}
	putTestJSON(t, filepath.Join(e.r.Evidence.Root, "manifest.json"), m)
}

func result(t *testing.T, r Report, id, status string) runner.Result {
	t.Helper()
	for _, row := range r.Verdict.Results {
		if row.SignalID == id {
			if row.Status != status || row.Expected == nil || status != "pass" && row.Reason == "" {
				t.Fatalf("%s: got %+v; want %s", id, row, status)
			}
			return row
		}
	}
	t.Fatalf("missing %s in %+v", id, r.Verdict.Results)
	return runner.Result{}
}

func caseSignal(phase, id, suffix string) string {
	if id == phase || strings.HasPrefix(id, phase+"/") {
		return id + "/" + suffix
	}
	return phase + "/" + id + "/" + suffix
}

func requireStatus(t *testing.T, r Report, status string) {
	t.Helper()
	if r.Verdict.Status != status {
		var bad []runner.Result
		for _, row := range r.Verdict.Results {
			if row.Status != "pass" {
				bad = append(bad, row)
			}
		}
		t.Fatalf("status = %s, want %s: %+v", r.Verdict.Status, status, bad)
	}
}

func repair(t *testing.T, phase string) *specimen {
	t.Helper()
	f := specimenFor(t, phase)
	// Selected repairs extend the complete captured run's ledger. Inserting
	// repairs into an earlier partial ledger would fork later imported history.
	f.b.Counts = specimenFor(t, "cleanup").b.Counts
	f.b.Attempt = phase + "-B"
	for n := range f.b.Cases {
		c := &f.b.Cases[n]
		if c.Count == nil {
			continue
		}
		charge := *c.Count
		charge.ID += "-repair"
		charge.Attempt, charge.Share = f.b.Attempt, "repair"
		c.Count = &charge
		f.b.Counts.Charges = append(f.b.Counts.Charges, charge)
		f.b.Counts.Repair++
		f.b.Counts.Codex++
		if c.Size != nil {
			c.Size.Charge = charge.ID
		}
	}
	f.save()
	return f
}

func putTestJSON(t *testing.T, path string, value any) {
	t.Helper()
	b, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	putTestFile(t, path, append(b, '\n'))
}

// Extend the same stamped kit used by runner tests with real profile bytes and
// explicitly synthetic product provenance. No provider executable is invoked.
func readinessKit(t *testing.T) string {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	source := filepath.Clean(filepath.Join(filepath.Dir(file), "../../.."))
	extra := map[string][]byte{}
	product := qualification.ProductSource{
		Schema: qualification.Schema, Algorithm: qualification.ProductAlgorithm, Toolchain: "synthetic-test-build",
		Platform: runtime.GOOS + "/" + runtime.GOARCH, Snapshot: strings.Repeat("2", 40),
		SourceArchive: runner.Digest([]byte("synthetic source")), InventorySHA256: runner.Digest([]byte("synthetic inventory")),
		Files: map[string]string{},
	}
	for name := range contractInputs {
		b, err := os.ReadFile(filepath.Join(source, name))
		if err != nil {
			t.Fatal(err)
		}
		extra["readiness/"+name] = b
		if strings.HasPrefix(name, "pkg/") {
			product.Files[name] = runner.Digest(b)
		}
	}
	for _, name := range []string{"go.mod", "go.sum"} {
		b, err := os.ReadFile(filepath.Join(source, name))
		if err != nil {
			t.Fatal(err)
		}
		product.Files[name] = runner.Digest(b)
	}
	var err error
	product.Product, err = qualification.ProductDigest(product)
	if err != nil {
		t.Fatal(err)
	}
	extra["qualification/source.json"], err = json.Marshal(product)
	if err != nil {
		t.Fatal(err)
	}
	return kitfix.New(t, extra)
}
