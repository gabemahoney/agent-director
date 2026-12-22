package api_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/installversion"
	"github.com/gabemahoney/agent-director/internal/layout"
	"github.com/gabemahoney/agent-director/internal/resumedelegate"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/storefix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// delegateEnv adds only a scratch retained layout and transport observer to
// resumeEnv; rows, clock, store and no-input recorder remain its shared fixtures.
// Future delegation tests must reuse this assembly and its methods, including
// assertDescription for errors with fixture-owned identities and secrets.
// Callers are serial because the effective HOME is part of the public contract.
type delegateEnv struct {
	*resumeEnv
	home, root string
	row        resumableRow
	source     resumableRow
	probeLog   string
	calls      []resumedelegate.Request
	paths      []string
}

func newDelegateEnv(t *testing.T) *delegateEnv {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	e := &delegateEnv{resumeEnv: newResumeEnv(t), home: home, root: layout.Dir(home), probeLog: filepath.Join(t.TempDir(), "probes")}
	e.row = e.seedResumable(t, store.StateEnded, apitest.WithAgent("codex"))
	if err := apitest.SeedBusySendCoverage(e.dbPath, e.row.ID, store.BusySendCovered, store.BusySendCovered); err != nil {
		t.Fatal(err)
	}
	return e
}

// adoption seeds both custodians and guards even same-value Source writes.
// Delegation tests must reuse it for the two-row refusal and handoff checks.
func (e *delegateEnv) adoption(t *testing.T) api.ResumeParams {
	t.Helper()
	target, err := e.st.GetSpawn(e.row.ID)
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"SOURCE_ONLY": "source-private"}
	if dir, ok := target.ExtraEnv["CLAUDE_CONFIG_DIR"]; ok {
		env["CLAUDE_CONFIG_DIR"] = dir // a Target's named folder (withNamedFolder) is the Source's too
	}
	e.source = e.seedSource(t, e.row, apitest.WithExtraEnv(env))
	seedBusyCoveredConversation(t, e.dbPath, e.source.ID)
	// Notes is created lazily. Seed it before the Source guard installs its triggers.
	if err := e.st.SetNotes(e.source.ID, "source notes"); err != nil {
		t.Fatal(err)
	}
	for _, row := range []resumableRow{e.row, e.source} {
		storefix.SeedBusySendResult(t, e.dbPath, storefix.BusySendResultSeed{InstanceID: row.ID, Pair: busyPair(row.ID),
			Class: store.BusySendClassHeld, Reason: "turn_running", Wait: &store.BusySendWait{Reason: store.BusySendWaitTurnRunning, SinceMillis: e.clock.Now().UnixMilli()}})
	}
	protectResumeSourceWrites(t, e.dbPath, e.source.ID)
	return api.ResumeParams{InstanceID: e.row.ID, ResumeFrom: e.source.ID}
}

const acceptsAdoption = `printf '%s\n' '["resume_from"]'`

func delegateQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// probeScript and assertProbes are the shared opt-in observer for ready.
// Future capability probe tests must reuse this observer pair.
// Record only the executable and framing verdict, never a leaked value.
func (e *delegateEnv) probeScript(body string) []byte {
	return []byte(`#!/bin/sh
log=` + delegateQuote(e.probeLog) + `
if [ "$#" != 2 ] || [ "$1" != --resume-delegation-job ] || [ "$2" != --accepted-features ] ||
   [ -n "${HOME+x}${AGENT_DIRECTOR_INSTANCE_ID+x}${RESUME_FIXTURE+x}${SOURCE_ONLY+x}${PROBE_SECRET+x}" ] ||
   [ "$(/usr/bin/wc -c)" -ne 0 ]; then
    echo invalid >> "$log"
    exit 92
fi
printf '%s\n' "$0" >> "$log" || exit 93
` + body + "\n")
}

func (e *delegateEnv) assertProbes(t *testing.T, paths ...string) {
	t.Helper()
	b, err := os.ReadFile(e.probeLog)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if want := strings.Join(append(paths, ""), "\n"); string(b) != want {
		t.Fatalf("probe invocations = %q, want %q", b, want)
	}
}

// ready writes a retained-record fixture, not an installer. Publication and
// record-validation matrices belong to installversion; the selector consumes
// real files and their inventories here. No shared cross-writer builder.
func (e *delegateEnv) ready(t *testing.T, stamp string, sequence uint64, agents []string, digest string, ready bool, executable ...[]byte) string {
	t.Helper()
	core, currentDigest := store.BusySendCoreContractIdentity()
	if digest == "" {
		digest = currentDigest
	}
	dir := filepath.Join(e.root, layout.VersionsDir, layout.VersionID(stamp))
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	record := installversion.VersionRecord{Facts: installversion.Facts{FormatVersion: 1, Version: stamp, Commit: "test-" + stamp,
		CoveredAgents: agents, CoreVersion: core, CoreDeclarationsSHA256: digest}, InstalledSequence: sequence}
	for _, name := range []string{layout.BinaryName, layout.AdminBinaryName} {
		data := []byte("#!/bin/sh\nexit 91\n") // an accidental real launch fails, never starts an agent
		if name == layout.BinaryName && len(executable) != 0 {
			data = executable[0]
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0700); err != nil {
			t.Fatal(err)
		}
		record.Files = append(record.Files, installversion.FileRecord{Path: name, SHA256: fmt.Sprintf("%x", sha256.Sum256(data)), Size: int64(len(data)), Mode: 0700})
	}
	b, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, layout.VersionRecord), b, 0600); err != nil {
		t.Fatal(err)
	}
	if ready {
		if err := os.WriteFile(filepath.Join(dir, layout.VersionReady), []byte(fmt.Sprintf("%x\n", sha256.Sum256(b))), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(dir, layout.BinaryName)
}

// current points the mutable link independently of the retained inventory.
func (e *delegateEnv) current(t *testing.T, selected string) {
	t.Helper()
	current := filepath.Join(e.root, layout.CurrentVersion)
	if err := os.Remove(current); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if selected != "" {
		if err := os.Symlink(filepath.Join(layout.VersionsDir, layout.VersionID(selected)), current); err != nil {
			t.Fatal(err)
		}
	}
}

// assertDescription checks delegation errors with the shared description
// policy and the identities and environment owned by this fixture.
func (e *delegateEnv) assertDescription(t *testing.T, err error, c apitest.DescCase, forbid ...string) {
	t.Helper()
	private := []string{e.storeID, e.dbPath, e.row.ID, e.source.ID, e.row.Identity.Token, e.source.Identity.Token,
		e.row.SessionID, e.source.SessionID, "resume-fixture", "RESUME_FIXTURE=on", "source-private"}
	apitest.AssertDescription(t, errText(err), c, append(private, forbid...)...)
}

// assertUnsupported pins the complete refusal and rules out a real dispatch.
func (e *delegateEnv) assertUnsupported(t *testing.T, err error, forbid ...string) {
	t.Helper()
	assertResumeFromError(t, err, "ErrSpawnNotResumable", api.NotResumableDetails{
		Cause: "covering_version_lacks_resume_from", Provider: "codex", ResumeFrom: e.source.ID})
	e.assertDescription(t, err, apitest.DescResumeFromUnsupported("codex"), append([]string{e.home}, forbid...)...)
	if len(e.calls) != 0 {
		t.Fatalf("unsupported probe: %v, dispatches %d", err, len(e.calls))
	}
}

func (e *delegateEnv) covering(t *testing.T) string {
	t.Helper()
	return e.ready(t, "covering", 1, []string{"claude", "codex"}, "", true)
}

func (e *delegateEnv) run(t *testing.T, body func(resumedelegate.Request) ([]byte, bool, error)) {
	t.Helper()
	api.SetResumeDelegateRunnerForTest(e.c, func(ctx context.Context, path string, req resumedelegate.Request, wait time.Duration) ([]byte, bool, error) {
		e.calls = append(e.calls, req)
		e.paths = append(e.paths, path)
		if deadline, ok := ctx.Deadline(); !ok || !deadline.Equal(req.Deadline) || wait != e.cfg.Tmux.EffectivePipeCloseWait() {
			t.Errorf("deadline/wait changed: %v %t / %v, request %v", deadline, ok, wait, req.Deadline)
		}
		return body(req)
	})
}

func delegateResult(id string) []byte {
	b, _ := json.Marshal(resumedelegate.Response{ResponseFormat: 1, Result: json.RawMessage(fmt.Sprintf(`{"instance_id":%q,"pre_trust":"skipped","future":false,"nullable":null}`, id))})
	return b
}

// unchangedRow checks one custodian across a delegation, including all lives.
func (e *delegateEnv) unchangedRow(t *testing.T, id string) func() {
	t.Helper()
	row := readReuseRowState(t, e.dbPath, id)
	facts := busyFacts(t, e.dbPath, id)
	mark := len(readAPITrailLines(t))
	return func() {
		t.Helper()
		assertRowStateUnchanged(t, e.dbPath, id, row)
		if after := busyFacts(t, e.dbPath, id); !reflect.DeepEqual(after, facts) {
			t.Errorf("delegator changed core: before %+v; after %+v", facts, after)
		}
		assertResumeEvents(t, mark, id)
	}
}

// E9: reuse untouched for the sender's durable state and tmux boundary.
// Public Resume From checks the Target before delegation, allowing one lookup.
func (e *delegateEnv) untouched(t *testing.T, allowed ...tmux.Call) func() {
	t.Helper()
	target := e.unchangedRow(t, e.row.ID)
	var source func()
	var before map[string][]string
	if e.source.ID != "" {
		source = e.unchangedRow(t, e.source.ID)
		before = resumeImage(t, e.dbPath)
	}
	config := filepath.Join(filepath.Dir(e.dbPath), "config.toml")
	trust := delegateFiles(t, e.home, config)
	want := append(pendCallKinds(e.rec), allowed...)
	calls := e.rec.Calls()
	return func() {
		t.Helper()
		target()
		if source != nil {
			source()
			assertResumeImage(t, e.dbPath, before)
		}
		if !slices.Equal(pendCallKinds(e.rec), want) || !reflect.DeepEqual(calls, e.rec.Calls()) {
			t.Errorf("unexpected tmux calls: %+v / %+v; want %v", e.rec.SocketCalls(), e.rec.Calls(), want)
		}
		if got := delegateFiles(t, e.home, config); !reflect.DeepEqual(got, trust) {
			t.Error("delegator changed trust, transcript, install or config files")
		}
	}
}

func delegateFiles(t *testing.T, root string, extra ...string) map[string]string {
	t.Helper()
	out := map[string]string{}
	visit := func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || entry.Name() == layout.TrailFile || entry.Name() == layout.ErrorLogFile {
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			out[path], err = os.Readlink(path)
		} else {
			var b []byte
			b, err = os.ReadFile(path)
			out[path] = string(b)
		}
		return err
	}
	for _, path := range append([]string{root}, extra...) {
		if err := filepath.WalkDir(path, visit); err != nil {
			t.Fatal(err)
		}
	}
	return out
}
