package api_test

// spawn_reuse_fixture_test.go is the reuse fixture (SR-10, SR-20.2) on the
// kill fixture's resume helpers: the reusable finished row, the request and
// its Client runners, the reuse-store seam (hookedReuseStore), a pending row
// made by a real reuse, a plain spawn's held-name row, and reuse's "wrote
// nothing" snapshot. It holds no tests; reuse tests use these helpers, never
// a copy of them.

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/gabemahoney/agent-director/internal/spawn"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/droidfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/tmuxfix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// paneOnlyClient enables the named lane on the existing store/clock/tmux fixture.
func (e *killEnv) paneOnlyClient(t *testing.T, agent string) (*api.Client, *bytes.Buffer) {
	t.Helper()
	if agent == "codex" {
		return e.configClient(t, "[launch]\ncodex_path = "+strconv.Quote(codexReadinessStandIn(t))+"\n")
	}
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(droidRulesConfig(t, "", "", agent)), 0600); err != nil {
		t.Fatal(err)
	}
	c, log, err := e.clientFor(t, path)
	if err != nil {
		t.Fatal(err)
	}
	return c, log
}

// droidRulesConfig is a config body enabling the pane-only agents, with
// [launch] droid_rules_path rules and droid_path program, each when not "".
func droidRulesConfig(t *testing.T, rules, program string, agents ...string) string {
	t.Helper()
	body := "[experimental]\n"
	for _, agent := range agents {
		body += agent + " = true\n"
	}
	body += "[launch]\n"
	guarded := false
	for _, agent := range agents {
		if agent == "droid" {
			body += passingDroidGuard(t).ConfigLine()
			guarded = true
		}
	}
	if !guarded {
		body += "droid_secret_paths_file = \"/invented/absent-path-list\"\n"
	}
	if rules != "" {
		body += "droid_rules_path = " + strconv.Quote(rules) + "\n"
	}
	if program != "" {
		body += "droid_path = " + strconv.Quote(program) + "\n"
	}
	return body
}

// refusedRulesFile writes a Rule Set File agent-director refuses and returns
// its path, for launches a refused Rule Set must not reach.
func refusedRulesFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "refused-rules.json")
	if err := os.WriteFile(path, []byte("not a rules object"), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

// configClient is a Client on e's store, clock and tmux fake whose config file holds body.
func (e *killEnv) configClient(t *testing.T, body string) (*api.Client, *bytes.Buffer) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	c, log, err := e.clientFor(t, path)
	if err != nil {
		t.Fatal(err)
	}
	return c, log
}

// seedLaneOverlay gives a seeded old launch its owned generated file.
func seedLaneOverlay(t *testing.T, storeID, token string) string {
	t.Helper()
	path := filepath.Join(os.Getenv("HOME"), ".config", "agent-director", "launch", storeID, token, "droid-settings.json")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"model":"old"}`), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func assertLaneOverlay(t *testing.T, path string, present bool) {
	t.Helper()
	_, err := os.Stat(path)
	if present && err != nil || !present && !os.IsNotExist(err) {
		t.Errorf("overlay %s: %v; want present=%v", path, err, present)
	}
}

// seedLaneResources extends the existing overlay fixture with a prior Codex
// Start's record, log/database files, and unrelated data that cleanup must keep.
func seedLaneResources(t *testing.T, agent, storeID, token string) string {
	t.Helper()
	if agent != "codex" {
		return seedLaneOverlay(t, storeID, token)
	}
	dir, err := spawn.LaunchDirectory(storeID, token)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "codex-log"), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "codex-readiness.json")
	if err := os.WriteFile(path, []byte(`{"watched":true,"reason":""}`), 0600); err != nil {
		t.Fatal(err)
	}
	seedLaneContents(t, agent, path)
	return path
}

// seedLaneContents adds output to already-prepared resources, without creating
// the directory the product promises to prepare before insert/reset/create.
func seedLaneContents(t *testing.T, agent, path string) {
	t.Helper()
	if agent != "codex" {
		return
	}
	for _, name := range []string{"codex-log/codex-tui.log", "codex-log/logs.sqlite", "codex-log/logs.sqlite-wal", "codex-log/logs.sqlite-shm", "unrelated", "native-evidence"} {
		if strings.HasPrefix(name, "codex-log/") {
			if _, err := os.Stat(filepath.Join(filepath.Dir(path), "codex-log")); os.IsNotExist(err) {
				continue // An unwatched Start has no log folder.
			}
		}
		if err := os.WriteFile(filepath.Join(filepath.Dir(path), name), []byte("private retained content"), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func assertLaneResources(t *testing.T, agent, path string, present bool, watched ...bool) {
	t.Helper()
	assertLaneOverlay(t, path, present)
	if agent != "codex" {
		return
	}
	for _, name := range []string{"codex-log", "codex-log/codex-tui.log", "codex-log/logs.sqlite", "codex-log/logs.sqlite-wal", "codex-log/logs.sqlite-shm"} {
		assertLaneOverlay(t, filepath.Join(filepath.Dir(path), name), present && (len(watched) == 0 || watched[0]))
	}
	for _, name := range []string{"unrelated", "native-evidence"} {
		if data, err := os.ReadFile(filepath.Join(filepath.Dir(path), name)); err != nil || string(data) != "private retained content" {
			t.Errorf("cleanup changed unrelated %s: %q, %v", name, data, err)
		}
	}
}

func codexReadinessStandIn(t *testing.T) string {
	t.Helper()
	path, err := filepath.Abs("../../test/driver/stand-in-codex/codex")
	if err != nil {
		t.Fatal(err)
	}
	return path
}

// Count the shared stand-in's version invocations without duplicating its
// version responses or interactive behavior. Timeout faults use droidfix.Hang.
func codexReadinessCountingWrapper(t *testing.T) (program, count string) {
	t.Helper()
	program, count = filepath.Join(t.TempDir(), "codex"), filepath.Join(t.TempDir(), "probes")
	script := "#!/bin/sh\nif [ \"$#\" -eq 1 ] && [ \"$1\" = --version ]; then printf 'probe\\n' >> \"$PROBE_COUNT\"; fi\nexec '" +
		strings.ReplaceAll(codexReadinessStandIn(t), "'", "'\\''") + "' \"$@\"\n"
	// b.xdb: exclude fork until the executable writer has closed.
	syscall.ForkLock.RLock()
	writeErr := os.WriteFile(program, []byte(script), 0700)
	syscall.ForkLock.RUnlock()
	if writeErr != nil {
		t.Fatal(writeErr)
	}
	return program, count
}

func laneResourceName(agent string) string {
	if agent == "codex" {
		return "codex-readiness.json"
	}
	return "droid-settings.json"
}

// assertReadiness checks only preparation, not a Readiness Move. All decoding
// goes through the shared reader, with this Start's store and token.
func assertReadiness(t *testing.T, storeID, token, want string) string {
	t.Helper()
	record, found, err := spawn.ReadCodexReadinessRecord(storeID, token)
	expected := spawn.CodexReadinessRecord{}
	if want == "watched" {
		expected.Watched = true
	} else if want == "unwatched" {
		expected.Reason = "version_unqualified"
	}
	if err != nil || found != (want != "absent") || record != expected {
		t.Fatalf("readiness = %+v, found=%v, err=%v; want %s (%+v)", record, found, err, want, expected)
	}
	dir, err := spawn.LaunchDirectory(storeID, token)
	if err != nil {
		t.Fatal(err)
	}
	for name, mode := range map[string]os.FileMode{".": 0700, "codex-readiness.json": 0600, "codex-log": 0700} {
		present := want != "absent"
		if name == "codex-log" {
			present = want == "watched"
		}
		path := filepath.Join(dir, name)
		info, err := os.Stat(path)
		if !present {
			if name != "." && !os.IsNotExist(err) {
				t.Errorf("unexpected readiness resource %s: %v", path, err)
			}
		} else if err != nil || info.Mode().Perm() != mode || info.IsDir() != (name != "codex-readiness.json") {
			t.Fatalf("resource %s: %v, %v; want mode %o", path, info, err, mode)
		}
	}
	return dir
}

// reuseLife is the life a reusable row is seeded in; its earlier history
// entry belongs to the life before.
const reuseLife = int64(3)

// The liveness columns and the raw request-field text a reusable row holds:
// well-formed JSON spaced as no encoder writes it, so a re-encoding shows.
const (
	reuseUnverifiedSince = "2026-09-30 11:05:00"
	reuseLivenessNote    = "probe: EACCES reading the process start time"
	reuseRawLabels       = `{"team": "reuse",  "tier":"a"}`
	reuseRawArgs         = `[ "--model",  "opus" ]`
)

// reuseEndedAt is what a reusable row holds in ended_at.
type reuseEndedAt int

const (
	endedAged        reuseEndedAt = iota // reuseRowSpec.Age before the rule's reading
	endedNull                            // NULL
	endedUnparseable                     // text that does not parse as a time (seeded raw)
)

// reuseRowSpec overrides seedReusable's defaults; Opts go last, so they win.
type reuseRowSpec struct {
	ID          string        // default "reuse-<8 hex>"
	State       string        // ended (default) or missing
	Age         time.Duration // endedAged: how long before ruleInstant (heldInstant when Held) the row ended
	Held        bool          // Age is measured from heldInstant, the rule's reading after "duplicate session"
	EndedAt     reuseEndedAt  // default endedAged
	NoSessionID bool          // no session id or transcript; with agentNotRecorded, neither pid nor session id
	NoPreTrust  bool          // the previous spawn's pre-trust opt-out (no_pre_trust 1)
	Malformed   bool          // malformed labels, agent_args and extra_env text (seeded raw)
	Bare        bool          // no parent, history or permission requests
	Child       bool          // also a finished child row whose parent_id is the row's id
	Opts        []apitest.SpawnOption
}

// reuseRow is a seeded reusable row: the resumable row (killRow, cwd,
// transcript, trust directory), its parent's and child's ids, its history
// entries as seeded and its open and decided permission requests' tokens.
type reuseRow struct {
	resumeRow
	ParentID, ChildID           string
	History                     []apitest.SessionHistorySeed
	OpenRequest, DecidedRequest string
}

// withName is r recorded under name, so seedHolder places a holder of a
// requested name.
func (r killRow) withName(name string) killRow {
	r.Name = name
	return r
}

// seedReusable seeds spec's finished row (seedOnServer), its agent in state a:
// life reuseLife, both liveness columns, raw request-field text and, unless
// Bare, a parent, history of this life and the one before, and one open and
// one decided permission request.
func (e *killEnv) seedReusable(t *testing.T, a agentState, spec reuseRowSpec) reuseRow {
	t.Helper()
	ks := killRowSpec{ID: spec.ID, State: spec.State, Agent: a, NoSession: true}
	if ks.ID == "" {
		ks.ID = "reuse-" + uuid.NewString()[:8]
	}
	if ks.State == "" {
		ks.State = store.StateEnded
	}
	if !spec.NoSessionID {
		ks.SessionID = "sess-" + uuid.NewString()[:8]
	}
	opts := []apitest.SpawnOption{apitest.WithLifeNumber(reuseLife),
		apitest.WithLivenessUnverifiedSince(reuseUnverifiedSince), apitest.WithLivenessNote(reuseLivenessNote),
		apitest.WithRawLabels(reuseRawLabels), apitest.WithRawAgentArgs(reuseRawArgs)}
	switch spec.EndedAt {
	case endedNull:
		opts = append(opts, apitest.WithNoEndedAt())
	case endedUnparseable:
		opts = append(opts, apitest.WithEndedAt("not a time"))
	default:
		instant := e.ruleInstant
		if spec.Held {
			instant = e.heldInstant
		}
		opts = append(opts, apitest.WithEndedAt(instant().Add(-spec.Age)))
	}
	if spec.NoPreTrust {
		opts = append(opts, apitest.WithNoPreTrust())
	}
	var r reuseRow
	if !spec.Bare {
		r.History = []apitest.SessionHistorySeed{
			{SessionID: "hist-" + uuid.NewString()[:8], JSONLPath: filepath.Join(t.TempDir(), "this-life.jsonl"), Life: reuseLife},
			{SessionID: "hist-" + uuid.NewString()[:8], JSONLPath: filepath.Join(t.TempDir(), "earlier.jsonl"), Life: reuseLife - 1},
		}
		for _, h := range r.History {
			opts = append(opts, apitest.WithSessionHistory(h))
		}
	}
	seed := e.seedRow
	if spec.Malformed {
		opts = append(opts, apitest.WithRawLabels(`{"team":`), apitest.WithRawAgentArgs(`["--model",`),
			apitest.WithRawExtraEnv(`not an object`))
	}
	if spec.Malformed || spec.EndedAt == endedUnparseable {
		seed = func(t *testing.T, s killRowSpec) killRow { return e.seedRawRow(t, s, nil) }
	}
	ks.Opts = append(opts, spec.Opts...)
	r.resumeRow = e.seedOnServer(t, ks, seed)
	if !spec.Bare {
		r.ParentID = e.seedRelative(t, r.ID, false)
		r.OpenRequest, r.DecidedRequest = e.seedRequest(t, r.ID), e.seedRequest(t, r.ID)
		if ok, err := e.st.DecidePermissionRequest(r.ID, r.DecidedRequest, "deny", store.DecisionReasonOperator,
			store.WriterProcessDecide); err != nil || !ok {
			t.Fatalf("DecidePermissionRequest(%s) = %v, %v; want decided", r.ID, ok, err)
		}
	}
	if spec.Child {
		r.ChildID = e.seedRelative(t, r.ID, true)
	}
	return r
}

// seedRelative seeds a finished row with no session, its agent gone, as id's
// parent (or, when child, as its child) and returns its id.
func (e *killEnv) seedRelative(t *testing.T, id string, child bool) string {
	t.Helper()
	other := e.seedRow(t, killRowSpec{State: store.StateEnded, Agent: agentGone, NoSession: true}).ID
	parent, kid := other, id
	if child {
		parent, kid = id, other
	}
	if err := apitest.SeedParentChild(e.dbPath, parent, kid); err != nil {
		t.Fatalf("SeedParentChild(%s, %s): %v", parent, kid, err)
	}
	return other
}

// seedRequest seeds an open permission request for id and returns its token.
func (e *killEnv) seedRequest(t *testing.T, id string) string {
	t.Helper()
	req, err := apitest.SeedPermissionRequest(e.dbPath, id, "Bash")
	if err != nil {
		t.Fatalf("SeedPermissionRequest(%s): %v", id, err)
	}
	return req.RequestToken
}

// ordinaryDelivery states covered intent only for a resolved Claude agent.
// Callers resolving an omitted agent through a Template pass that agent here.
func ordinaryDelivery(agent string) *string {
	if agent == "claude" || agent == "" {
		return ptr("busy_send")
	}
	return nil
}

// ordinaryResumeParams states delivery for the recorded agent, including legacy Claude.
// Explicit ResumeParams bypass this factory so inheritance/typed/omission tests stay literal.
func ordinaryResumeParams(st *store.Store, id string) api.ResumeParams {
	p := api.ResumeParams{InstanceID: id}
	if row, err := st.GetSpawn(id); err == nil && row.TemplateName == "" {
		p.Delivery = ordinaryDelivery(row.Agent)
	}
	return p
}

// reuseRequest is a reuse call's request beyond the row's id and the opt-in.
type reuseRequest struct {
	Name       string            // the requested session name; "" = the row's recorded name
	CWD        string            // "" = the row's cwd
	Args       []string          // Claude args
	Env        map[string]string // extra env added to CLAUDE_CONFIG_DIR, the row's trust directory
	Labels     map[string]string // agent-director labels
	Notes      string            // caller-owned text, never part of the agent launch
	NoPreTrust bool              // the call's pre-trust opt-out
	Parent     string            // the caller's AGENT_DIRECTOR_INSTANCE_ID ("" = none)
	Timeout    int               // the call's idle_screen timeout override (0 = none)
}

// reuseParams is q's SpawnParams for r with the opt-in; it sets the test's
// AGENT_DIRECTOR_INSTANCE_ID to q.Parent, the parent id the reuse records
// (setenvIfChanged: with no parent, as TestMain leaves it, nothing is set).
func reuseParams(t *testing.T, r reuseRow, q reuseRequest) api.SpawnParams {
	setenvIfChanged(t, "AGENT_DIRECTOR_INSTANCE_ID", q.Parent)
	p := api.SpawnParams{Delivery: ptr("busy_send"), Agent: "claude", InstanceID: r.ID, ReuseFinished: true, TmuxSessionName: q.Name, CWD: q.CWD,
		AgentArgs: q.Args, AgentDirectorLabels: q.Labels, NoPreTrust: q.NoPreTrust, ExtraEnv: r.Trust.extraEnv(),
		IdleScreenTimeoutSeconds: q.Timeout, Notes: q.Notes}
	if p.TmuxSessionName == "" {
		p.TmuxSessionName = r.Name
	}
	if p.CWD == "" {
		p.CWD = r.CWD
	}
	for k, v := range q.Env {
		p.ExtraEnv[k] = v
	}
	return p
}

// reuse runs Client.Spawn with p on a new e.client with settings (the bound
// and window as configured); logs is the Client's captured log.
func (e *killEnv) reuse(t *testing.T, p api.SpawnParams, settings ...apitest.TmuxSetting) (res api.SpawnResult, logs string, err error) {
	t.Helper()
	c, buf := e.client(t, settings...)
	res, err = c.Spawn(p)
	return res, buf.String(), err
}

// reuseWith is reuse through api.SpawnWithReuseStore, with rs as the reuse
// path's store.
func (e *killEnv) reuseWith(t *testing.T, rs api.ReuseStore, p api.SpawnParams, settings ...apitest.TmuxSetting) (res api.SpawnResult, logs string, err error) {
	t.Helper()
	c, buf := e.client(t, settings...)
	res, err = api.SpawnWithReuseStore(c, rs, p)
	return res, buf.String(), err
}

// snapshotReuse takes r's writesSnapshot for a reuse (verb spawn) whose
// request pre-trusts in r's trust directory (reuseParams); take it just
// before the call.
func (e *killEnv) snapshotReuse(t *testing.T, r reuseRow) writesSnapshot {
	t.Helper()
	return e.snapshotWrites(t, "spawn", r.ID, r.Trust, r.Socket)
}

// newReuseEnv is a killEnv in which every created session's first pane is a
// live agent, so each launch's identity write records it and its hooks pass the gate.
func newReuseEnv(t *testing.T) *killEnv {
	t.Helper()
	e := newKillEnv(t)
	e.agentOnCreate("", agentAlive)
	return e
}

// agentOnCreate puts the first pane of the session a successful create labels
// in the fake in state a: for id's first such create, or every create when id is "".
func (e *killEnv) agentOnCreate(id string, a agentState) {
	var done bool
	e.rec.AfterCall(tmux.CallCreate, func(c tmuxfix.SocketCall, err error) {
		if done || err != nil || (id != "" && c.InstanceID != id) {
			return
		}
		done = id != ""
		for _, s := range e.rec.Sessions(c.Socket) {
			if s.Label.Token == c.Token && len(s.Panes) > 0 {
				e.pc.Set(s.Panes[0].PID, a.process(apitest.LinuxProcStarttime))
			}
		}
	})
}

// reusePending seeds spec's row, its old agent gone, and reuses it with q
// (reuseLaunch), its new pane's agent in state a.
func (e *killEnv) reusePending(t *testing.T, a agentState, spec reuseRowSpec, q reuseRequest) reuseRow {
	t.Helper()
	r, _ := e.reuseLaunch(t, e.seedReusable(t, agentGone, spec), a, q)
	return r
}

// reuseLaunch reuses r with q, the new pane's agent in state a, failing unless
// that succeeds; it returns r as reused (reusedAs) and the result.
func (e *killEnv) reuseLaunch(t *testing.T, r reuseRow, a agentState, q reuseRequest) (reuseRow, api.SpawnResult) {
	t.Helper()
	e.agentOnCreate(r.ID, a)
	res, logs, err := e.reuse(t, reuseParams(t, r, q))
	if err != nil {
		t.Fatalf("reuse of %s: %v (log %q)", r.ID, err, logs)
	}
	r = e.reusedAs(t, r)
	r.CWD, r.Agent = r.Spawn.CWD, a
	e.setAgent(&r.killRow, r.Spawn.Identity.PanePID, apitest.LinuxProcStarttime)
	return r, res
}

// reusedAs is r as a reuse left it, failing unless its row is pending: Spawn,
// Name and Token as stored, and Session the one carrying the new token (zero when none).
func (e *killEnv) reusedAs(t *testing.T, r reuseRow) reuseRow {
	t.Helper()
	row, err := e.st.GetSpawn(r.ID)
	if err != nil || row.State != store.StatePending {
		t.Fatalf("GetSpawn(%s) after the reuse = %s, %v; want pending", r.ID, row.State, err)
	}
	r.Spawn, r.Name, r.Token, r.Session = row, row.TmuxSessionName, row.Identity.Token, tmuxfix.SeedSession{}
	for _, s := range e.rec.Sessions(r.Socket) {
		if s.Label.Token == r.Token {
			r.Session = s
		}
	}
	return r
}

// hookedReuseStore is api.ReuseStore over a real store: failRead makes
// ReadForReuse fail; afterRead, beforeReset and afterReset run a function
// once; reads counts ReadForReuse calls. Safe for concurrent use.
type hookedReuseStore struct {
	st *store.Store

	hookLock
	readErr                                  error
	afterReadFn, beforeResetFn, afterResetFn func()
	reads                                    int
}

// The wrapper satisfies the seam's store surface.
var _ api.ReuseStore = (*hookedReuseStore)(nil)

// failRead makes every later ReadForReuse return err (errInjectedStore when
// nil) without calling the store.
func (w *hookedReuseStore) failRead(err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.readErr = orInjected(err)
}

// afterRead runs fn once, when the next ReadForReuse returns.
func (w *hookedReuseStore) afterRead(fn func()) { w.setHook(&w.afterReadFn, fn) }

// beforeReset runs fn once, just before the next ResetForReuse.
func (w *hookedReuseStore) beforeReset(fn func()) { w.setHook(&w.beforeResetFn, fn) }

// afterReset runs fn once, when the next ResetForReuse returns (before the create).
func (w *hookedReuseStore) afterReset(fn func()) { w.setHook(&w.afterResetFn, fn) }

// setHook sets *slot to fn under the lock.
func (w *hookedReuseStore) setHook(slot *func(), fn func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	*slot = fn
}

// readCount is the number of ReadForReuse calls so far.
func (w *hookedReuseStore) readCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.reads
}

// ReadForReuse counts the call and delegates unless failRead is set, then
// runs the afterRead hook.
func (w *hookedReuseStore) ReadForReuse(instanceID string) (store.ReuseRow, bool, error) {
	w.mu.Lock()
	w.reads++
	w.mu.Unlock()
	var (
		row   store.ReuseRow
		found bool
		err   = w.injected(&w.readErr)
	)
	if err == nil {
		row, found, err = w.st.ReadForReuse(instanceID)
	}
	if fn := w.take(&w.afterReadFn); fn != nil {
		fn()
	}
	return row, found, err
}

// ResetForReuse runs the beforeReset hook, delegates, then runs the
// afterReset hook.
func (w *hookedReuseStore) ResetForReuse(instanceID string, examined api.RowSnapshot, examinedAgent string, fresh api.Spawn) (api.CondResult, string, int64, error) {
	if fn := w.take(&w.beforeResetFn); fn != nil {
		fn()
	}
	res, archived, version, err := w.st.ResetForReuse(instanceID, examined, examinedAgent, fresh)
	if fn := w.take(&w.afterResetFn); fn != nil {
		fn()
	}
	return res, archived, version, err
}

// ReadBusySendExitScope delegates, so reuse judges the exit scope the store holds.
func (w *hookedReuseStore) ReadBusySendExitScope(instanceID string) (store.BusySendExitScope, error) {
	return w.st.ReadBusySendExitScope(instanceID)
}

// RestoreAfterFailedReuse delegates.
func (w *hookedReuseStore) RestoreAfterFailedReuse(instanceID string, resetVersion int64, prior store.RawLife, failedAt time.Time) (api.CondResult, error) {
	w.mu.Lock()
	w.restores++
	w.mu.Unlock()
	return w.st.RestoreAfterFailedReuse(instanceID, resetVersion, prior, failedAt)
}

// RecordLaunchIdentity delegates.
func (w *hookedReuseStore) RecordLaunchIdentity(instanceID string, launchVersion int64, token string, id api.LaunchIdentity) (api.CondResult, error) {
	return w.st.RecordLaunchIdentity(instanceID, launchVersion, token, id)
}

// ReleaseLaunchOwner delegates, so reuse's release of its hold reaches the store (b.kdf).
func (w *hookedReuseStore) ReleaseLaunchOwner(instanceID, token string) (api.CondResult, error) {
	return w.st.ReleaseLaunchOwner(instanceID, token)
}

// finishedStates are the row states the reuse opt-in is about.
var finishedStates = []string{store.StateEnded, store.StateMissing}

// rtabAssertInternal fails unless err is ErrInternal (it wraps no catalogued
// sentinel) worded as c.
func rtabAssertInternal(t *testing.T, err error, c apitest.DescCase) {
	t.Helper()
	assertOneName(t, err, "ErrInternal")
	if err != nil {
		apitest.AssertDescription(t, err.Error(), c)
	}
}

// plainSpawnHeld runs a plain spawn of a new id whose create meets "duplicate
// session" from k's holder, placed as the scan returns when late; it returns
// the row as a reusable one, the holder as stored and the spawn's error.
func (e *killEnv) plainSpawnHeld(t *testing.T, k holderKind, late bool) (reuseRow, tmuxfix.SeedSession, error) {
	t.Helper()
	kr := killRow{ID: "reuse-" + uuid.NewString()[:8], Name: "held-" + uuid.NewString()[:8], Socket: e.defaultSocket,
		StoreID: e.storeID}
	r := reuseRow{resumeRow: resumeRow{killRow: kr, CWD: t.TempDir(), Trust: seedTrustConfig(t, t.TempDir(), trustLacksEntry)}}
	e.ensureServer(&r.killRow)
	e.seedBystander(t, r.Socket)
	e.syncServers()
	holders := e.holderSessions(t, kr, k)
	var placed []tmuxfix.SeedSession
	if !late {
		placed = e.placeHolder(t, kr, k, holders)
	}
	e.rec.AfterCall(tmux.CallLookup, func(tmuxfix.SocketCall, error) {
		if late && placed == nil {
			placed = e.placeHolder(t, kr, k, holders)
		}
	})
	t.Setenv("AGENT_DIRECTOR_INSTANCE_ID", "")
	c, _ := e.client(t)
	_, err := c.Spawn(api.SpawnParams{Delivery: ptr("busy_send"), Agent: "claude", InstanceID: r.ID, TmuxSessionName: r.Name, TmuxSessionNameSupplied: true,
		CWD: r.CWD, ExtraEnv: r.Trust.extraEnv()})
	if len(placed) == 0 {
		t.Fatalf("no holder of %q was placed on %s", r.Name, r.Socket)
	}
	r.Token, _ = e.columns(t, r.ID).LaunchToken.(string)
	return r, placed[0], err
}

// assertReused fails unless err is nil and, since calls, r's row went
// pending in the life after life through one lookup and one create on its
// socket, which made one session carrying the row's new token.
func (e *killEnv) assertReused(t *testing.T, r reuseRow, life any, calls int, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("reuse of %s: %v; want success", r.ID, err)
	}
	cols := e.columns(t, r.ID)
	prior, _ := life.(int64)
	if r.Spawn.Agent != cols.Agent {
		prior++
	}
	if cols.State != store.StatePending || cols.LifeNumber != any(prior) {
		t.Errorf("state, life after the reuse = %v, %v; want pending, %d", cols.State, cols.LifeNumber, prior)
	}
	var kinds []tmux.Call
	for _, c := range e.rec.SocketCalls()[calls:] {
		if c.Socket != r.Socket {
			t.Errorf("tmux call %v on %s; want every call on %s", c.Call, c.Socket, r.Socket)
		}
		kinds = append(kinds, c.Call)
	}
	if want := []tmux.Call{tmux.CallLookup, tmux.CallCreate}; !reflect.DeepEqual(kinds, want) {
		t.Errorf("tmux calls = %q; want %q", kinds, want)
	}
	token, _ := cols.LaunchToken.(string)
	labelled := 0
	for _, s := range e.rec.Sessions(r.Socket) {
		if s.Label == tmuxfix.Valid(token, r.ID, e.storeID) {
			labelled++
		}
	}
	if token == r.Token || labelled != 1 {
		t.Errorf("token %q (was %q), %d sessions labelled with it; want a new token on one session", token, r.Token, labelled)
	}
}

// PublishBusySendLaunch forwards successful creation without an identity reply.
func (w *hookedReuseStore) PublishBusySendLaunch(id string, version int64, token string) (api.CondResult, error) {
	if err := w.publicationError(); err != nil {
		return 0, err
	}
	return w.st.PublishBusySendLaunch(id, version, token)
}

// MarkBusySendLaunchUncertain forwards the creation outcome to the real core.
func (w *hookedReuseStore) MarkBusySendLaunchUncertain(id, token string) error {
	return w.st.MarkBusySendLaunchUncertain(id, token)
}

// passingDroidGuard supplies the shared stand-in to serial launch tests.
func passingDroidGuard(t *testing.T) *droidfix.Guard {
	t.Helper()
	g := droidfix.NewGuard(t)
	t.Cleanup(spawn.SetDroidGuardProgramForTest(func() (string, error) { return g.Path, nil }))
	return g
}

// assertDroidOverlay pins every key and its order while allowing an opaque
// command, whose execution is covered by the Guard command tests.
func assertDroidOverlay(t *testing.T, data []byte, model, rules string) string {
	t.Helper()
	var overlay struct {
		Hooks struct {
			PreToolUse []struct{ Hooks []struct{ Command string } }
		}
	}
	if err := json.Unmarshal(data, &overlay); err != nil {
		t.Fatal(err)
	}
	if len(overlay.Hooks.PreToolUse) != 1 || len(overlay.Hooks.PreToolUse[0].Hooks) != 1 {
		t.Fatalf("invalid hooks: %s", data)
	}
	command := overlay.Hooks.PreToolUse[0].Hooks[0].Command
	if command == "" {
		t.Fatal("empty guard command")
	}
	quoted, _ := json.Marshal(command)
	m, _ := json.Marshal(model)
	want := `{"model":` + string(m)
	if rules != "" {
		want += `,"permissionRules":` + rules
	}
	want += `,"hooks":{"hooksDisabled":false,"PreToolUse":[{"matcher":"*","hooks":[{"type":"command","command":` + string(quoted) + `,"timeout":60}]}]}}`
	if string(data) != want {
		t.Fatalf("overlay=%s; want %s", data, want)
	}
	return command
}
