package codexreadiness

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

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
		f.JSON(ref, runner.Snapshot{
			StoreID:    i.Store,
			InstanceID: i.Instance,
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
					"session_id":      i.Session,
					"jsonl_path":      i.Transcript,
					"state":           i.State,
					"end_reported_at": i.EndReported,
				}},
			},
		})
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
	}
	var lines []byte
	for _, line := range bytes.Split(bytes.TrimSpace(f.Read("commands.jsonl")), []byte{'\n'}) {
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

func (f *specimen) rollout(cap *Capture, change func([]byte) []byte) {
	b := change(f.Read(cap.RolloutRef))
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
	for n := range f.b.Cases {
		c := &f.b.Cases[n]
		for _, capture := range []*Capture{c.Before, c.AfterText, &c.After, &c.Ended, c.Baseline} {
			if capture != nil && capture.RolloutRef != "" {
				capture.RolloutBytes = int64(len(f.Read(capture.RolloutRef)))
			}
		}
	}
	for n := range f.m.Owned {
		f.m.Owned[n].CWD = campaign.CWD
	}
}

// Attach only the shared specimen's synthetic prerequisite receipts to a
// finalized driver capture. Actual cases, commands, ownership and runtime
// problems are retained unchanged; setup itself is tested at RunSetup.
func retainDriverPrerequisites(t *testing.T, e *exercise) {
	t.Helper()
	m, err := runner.ReadManifest(e.r.Evidence.Root)
	if err != nil {
		t.Fatal(err)
	}
	f := specimenFor(t, "concurrent")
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
	for _, name := range []string{"claude-auth-status-redacted", "runtime-version", "admin-version", "claude-version", "codex-version", "codex-login-status-redacted"} {
		command := f.command(t, name)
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
