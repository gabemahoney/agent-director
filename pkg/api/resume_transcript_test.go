package api_test

// resume_transcript_test.go covers how resume finds the transcript it resumes
// (SR-8.7; b.1ba, b.v2c, b.5jm, b.nje), through the real store (whose read
// keeps the current-id entry, so the rule is pkg/api's): the persisted path,
// the CLAUDE_CONFIG_DIR-aware current-session fallback, and refusals that
// never select older history (SR-6.8.9). b.erq: Codex resumes the current
// session by ID even when its nonempty recorded path is gone; it never
// composes a path from its cwd and session id. Which CLAUDE_CONFIG_DIR
// values are usable is internal/spawn's TestConfigDirUsable.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/gabemahoney/agent-director/internal/spawn"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/codexfix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// histCurrent is the session id every histEnv row is seeded with.
const histCurrent = "sess-current"

// histBase anchors seeded recorded_at values; a larger histEntry.age is older.
var histBase = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// histEntry is one history entry; onDisk plants its recorded path (noPath: none), recomputedOnDisk its recomputed one.
type histEntry struct {
	id                               string
	life                             int64
	age                              int
	onDisk, recomputedOnDisk, noPath bool
}

// histRow is the seeded row (ended by default): persisted is "" (NULL),
// "rotted", "present" or "empty"; cfg is "" (none), "dir" (a per-test directory) or a
// literal value; current plants the session's transcript at its fallback path
// (the one a Claude row composes, which a codex row never looks at).
type histRow struct {
	life                  int64
	persisted, cfg, state string
	current               bool
	entries               []histEntry
	agent                 string // "" (claude) or "codex": its transcripts' paths are rollout paths
	args                  string // the row's raw agent_args text; "" leaves the fixture's
}

// histEnv is one seeded row on env.socket with its own cwd, config dir ("" if unusable) and recorded-path dir.
type histEnv struct {
	t                       *testing.T
	env                     *resumeEnv
	cwd, cfgDir, recDir, id string
	codex                   bool
}

func newHistEnv(t *testing.T, row histRow) *histEnv {
	t.Helper()
	e := &histEnv{t: t, env: newResumeEnv(t), cwd: t.TempDir(), recDir: t.TempDir(), codex: row.agent == "codex"}
	var opts []apitest.SpawnOption
	if row.agent != "" {
		opts = agentRowOpts(row.agent)
	}
	opts = append(opts, apitest.WithTmuxSocket(e.env.socket), apitest.WithLifeNumber(row.life))
	if row.args != "" {
		opts = append(opts, apitest.WithRawAgentArgs(row.args))
	}
	switch row.cfg {
	case "":
	case "dir":
		e.cfgDir = t.TempDir()
		opts = append(opts, apitest.WithExtraEnv(map[string]string{"CLAUDE_CONFIG_DIR": e.cfgDir}))
	default:
		opts = append(opts, apitest.WithExtraEnv(map[string]string{"CLAUDE_CONFIG_DIR": row.cfg}))
	}
	switch row.persisted {
	case "present", "empty":
		plantJsonl(t, e.persistedPath())
		if row.persisted == "empty" {
			if err := os.Truncate(e.persistedPath(), 0); err != nil {
				t.Fatal(err)
			}
		}
		opts = append(opts, apitest.WithJsonlPath(e.persistedPath()))
	case "blocked":
		if err := os.WriteFile(filepath.Dir(e.persistedPath()), []byte("not a directory"), 0o600); err != nil {
			t.Fatal(err)
		}
		opts = append(opts, apitest.WithJsonlPath(e.persistedPath()))
	case "rotted":
		opts = append(opts, apitest.WithJsonlPath(e.persistedPath()))
	}
	if row.current {
		plantJsonl(t, e.recomputed(histCurrent))
	}
	for _, h := range row.entries {
		path := e.recorded(h.id)
		if h.noPath {
			path = ""
		}
		if h.onDisk {
			plantJsonl(t, path)
		}
		if h.recomputedOnDisk {
			plantJsonl(t, e.recomputed(h.id))
		}
		opts = append(opts, apitest.WithSessionHistory(apitest.SessionHistorySeed{SessionID: h.id, JSONLPath: path,
			Life: h.life, RecordedAt: histBase.Add(-time.Duration(h.age) * time.Minute)}))
	}
	state := row.state
	if state == "" {
		state = store.StateEnded
	}
	id, err := apitest.SeedSpawn(e.env.dbPath, "", state, e.cwd, "", histCurrent, false, opts...)
	if err != nil {
		t.Fatalf("SeedSpawn: %v", err)
	}
	e.id = id
	return e
}

func plantJsonl(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", p, err)
	}
	if err := os.WriteFile(p, []byte("{}\n"), 0o600); err != nil {
		t.Fatalf("write %s: %v", p, err)
	}
}

// persistedPath is the row's jsonl_path; it differs from every recorded path.
func (e *histEnv) persistedPath() string {
	if e.codex {
		return codexfix.RolloutPath(e.t, filepath.Join(e.recDir, "persisted"), histCurrent, false)
	}
	return filepath.Join(e.recDir, "persisted", histCurrent+".jsonl")
}

// recorded is the recorded path seeded on sid's history entry.
func (e *histEnv) recorded(sid string) string {
	if e.codex {
		return codexfix.RolloutPath(e.t, e.recDir, sid, false)
	}
	return filepath.Join(e.recDir, sid+".jsonl")
}

// recomputed is sid's path under the row's cwd and config directory, or ~/.claude.
func (e *histEnv) recomputed(sid string) string {
	p, err := spawn.JsonlPath(e.cwd, sid)
	if e.cfgDir != "" {
		p, err = spawn.JsonlPathIn(e.cfgDir, e.cwd, sid)
	}
	if err != nil {
		e.t.Fatalf("transcript path of %s: %v", sid, err)
	}
	return p
}

// errHistory is the history read's failure historyErrStore injects.
var errHistory = errors.New("history read boom")

// historyErrStore fails resume's history read with errHistory.
type historyErrStore struct{ *hookedResumeStore }

func (historyErrStore) ListSessionHistory(string, int64) ([]api.SessionHistoryEntry, error) {
	return nil, errHistory
}

// TestResumeTranscript: the session relaunched (the move keeps the row's
// session id, which ad.resume.moved_to_pending names, AC6), or the refusal
// naming the paths tried in order, with no tmux call and the row unchanged.
func TestResumeTranscript(t *testing.T) {
	t.Parallel()
	cases := []histCase{
		// b.nnp PM-01: empty-file refusal belongs only to Resume From.
		{name: "empty persisted current still resumes", row: histRow{persisted: "empty"}, want: histCurrent},
		{name: "persisted current wins over older transcript", allow: []string{"Read(/notes/persisted)"}, row: histRow{persisted: "present", entries: []histEntry{{id: "sess-older", onDisk: true}}}, want: histCurrent},
		{name: "NULL path heals via config dir", allow: []string{"Read(/notes/fallback)"}, row: histRow{cfg: "dir", current: true}, want: histCurrent},
		{name: "non-ENOENT persisted stat failure heals via config dir", row: histRow{persisted: "blocked", cfg: "dir", current: true}, want: histCurrent},
		{name: "rotted path heals via config dir", row: histRow{persisted: "rotted", cfg: "dir", current: true}, want: histCurrent},
		{name: "rotted path heals via default folder", row: histRow{persisted: "rotted", current: true}, want: histCurrent},
		{name: "relative config dir uses default folder", row: histRow{cfg: "rel/dir", current: true}, want: histCurrent},
		{name: "NULL path only current-id history is never written", row: histRow{entries: []histEntry{{id: histCurrent, onDisk: true}}}, wantErr: api.ErrJsonlNeverWritten},
		{name: "NULL path only earlier-life history is never written", row: histRow{life: 1, entries: []histEntry{{id: "sess-older", onDisk: true}}}, wantErr: api.ErrJsonlNeverWritten},
		{name: "rotation refuses older on-disk sessions", row: histRow{persisted: "present", state: store.StateWaiting}, hooks: true, wantErr: api.ErrJsonlMissing},
		// b.erq P35: a missing rollout is not a refusal or a fresh conversation.
		{name: "codex missing rollout without history resumes missing row", row: histRow{agent: "codex", persisted: "rotted", state: store.StateMissing}, want: histCurrent},
		{name: "cursor missing protected transcript still refuses", row: histRow{agent: "cursor", persisted: "rotted"}, wantErr: api.ErrJsonlMissing},
		{name: "codex current wins over older rollout", row: histRow{agent: "codex", persisted: "present", entries: []histEntry{{id: "sess-older", onDisk: true}}}, want: histCurrent},
		{name: "codex replays unrelated stored arguments", row: histRow{agent: "codex", persisted: "present", args: `["--remote","ws://x","--model","gpt"]`}, want: histCurrent, wantPass: []string{"--remote", "ws://x", "--model", "gpt"}},
		{name: "codex NULL path never written", row: histRow{agent: "codex", current: true}, wantErr: api.ErrJsonlNeverWritten},
		{name: "codex only current-id history never written", row: histRow{agent: "codex", entries: []histEntry{{id: histCurrent, onDisk: true}}}, wantErr: api.ErrJsonlNeverWritten},
		{name: "history read fails", historyErr: true, wantErr: errHistory},
	}
	for _, agent := range []string{"claude", "codex"} {
		for _, allow := range [][]string{nil, {}} {
			cases = append(cases, histCase{name: fmt.Sprintf("%s compatible allow %v", agent, allow != nil),
				row: histRow{agent: agent, persisted: "present"}, allow: allow, want: histCurrent})
		}

		for _, persisted := range []string{"", "rotted"} {
			tc := histCase{name: agent + " missing current " + persisted + " never opens older history after folder change",
				row:     histRow{agent: agent, persisted: persisted, cfg: "dir", current: agent == "codex", entries: []histEntry{{id: "sess-newer", age: 1, recomputedOnDisk: true}, {id: "sess-older", age: 2, onDisk: true}}},
				wantErr: api.ErrJsonlMissing}
			if agent == "codex" && persisted != "" {
				// b.erq: retain the row and latest ID; Codex locates its own rollout.
				tc.want, tc.wantErr = histCurrent, nil
			}
			cases = append(cases, tc)
		}
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runHistCase(t, tc)
		})
	}
}

// histCase is one TestResumeTranscript case: the row, and the relaunch or refusal expected.
type histCase struct {
	name       string
	row        histRow
	allow      []string
	hooks      bool // the agent restarts and its SessionEnd ends the row first
	historyErr bool // the history read fails
	want       string
	wantErr    error // when want is ""
	// wantPass is the pass-through arguments a Codex relaunch carries before any `--`; nil skips the check.
	wantPass []string
}

// resumedSession is the session id the create's command resumes, as Claude's
// only resume selector (apitest.ResumeSelectors) or `codex resume <id>` gives it.
func resumedSession(t *testing.T, cmd []string, codex bool) (string, bool) {
	t.Helper()
	if codex {
		l := codexfix.Split(t, cmd)
		it, ok := l.Resume()
		return it.SessionID, ok && l.Program == codexProgram
	}
	selectors := apitest.ResumeSelectors(cmd)
	if len(selectors) != 1 {
		return "", false
	}
	return selectors[0], true
}

// runHistCase seeds tc's row, resumes it and checks the outcome tc names.
func runHistCase(t *testing.T, tc histCase) {
	t.Helper()
	e := newHistEnv(t, tc.row)
	if tc.hooks {
		if got := apitest.ApplyAgentHook(t, e.env.dbPath, e.id, "SessionStart", "sess-restarted",
			apitest.HookTranscript(e.recorded("sess-restarted"), false)); !got.Applied {
			t.Fatalf("SessionStart = %+v; want applied", got)
		}
		if got := apitest.ApplyAgentHook(t, e.env.dbPath, e.id, "SessionEnd", ""); !got.Applied {
			t.Fatalf("SessionEnd = %+v; want applied", got)
		}
	}
	before := e.env.columns(t, e.id)
	history, err := apitest.ReadSessionHistoryAllLives(e.env.dbPath, e.id)
	if err != nil {
		t.Fatal(err)
	}
	e.env.store.afterMove(func() {
		if row := e.env.columns(t, e.id); row.State != store.StatePending || row.SessionID != before.SessionID {
			t.Fatalf("guarded move lost the current session: %+v", row)
		}
		if len(e.env.rec.SocketCallsOf(tmux.CallCreate)) != 0 {
			t.Fatal("create preceded the guarded pending move")
		}
	})
	var trustBefore []byte
	if e.cfgDir != "" {
		trustBefore, _ = os.ReadFile(filepath.Join(e.cfgDir, ".claude.json"))
	}
	var s api.ResumeStore = e.env.store
	if tc.historyErr {
		s = historyErrStore{e.env.store}
	}
	mark := trailMark(t)

	res, err := api.Resume(s, e.env.rec, e.env.pc, e.env.cfg, e.env.storeID, e.env.clock.Now, e.env.lg,
		api.ResumeParams{InstanceID: e.id, Allow: tc.allow, Delivery: ordinaryDelivery(tc.row.agent)})

	if got, readErr := apitest.ReadSessionHistoryAllLives(e.env.dbPath, e.id); readErr != nil || !reflect.DeepEqual(got, history) {
		t.Fatalf("resume changed saved history: %+v, %v; want %+v", got, readErr, history)
	}
	if tc.want != "" {
		if err != nil {
			t.Fatalf("Resume: %v; want relaunch of %s", err, tc.want)
		}
		if res.InstanceID != e.id {
			t.Errorf("resumed instance = %q; want saved row %q", res.InstanceID, e.id)
		}
		// One create, on the row's recorded socket, resumes the chosen session.
		c := e.env.rec.SocketCallsOf(tmux.CallCreate)
		if len(c) != 1 || c[0].Socket != e.env.socket {
			t.Fatalf("creates = %+v; want one on %s", c, e.env.socket)
		}
		if c[0].Token == "" || c[0].Token != e.env.store.moveToken {
			t.Fatal("create did not use the guarded move's new launch token")
		}
		if sid, ok := resumedSession(t, c[0].Command, e.codex); !ok || sid != tc.want {
			t.Errorf("create runs %q; want %s resuming %s", c[0].Command, map[bool]string{false: "claude --resume", true: "codex resume"}[e.codex], tc.want)
		}
		if !e.codex {
			var settings struct{ Permissions struct{ Allow []string } }
			if err := json.Unmarshal([]byte(c[0].Command[4]), &settings); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(settings.Permissions.Allow, tc.allow) {
				t.Errorf("allow = %q; want %q", settings.Permissions.Allow, tc.allow)
			}
		}
		if tc.wantPass != nil {
			if got := codexfix.Split(t, c[0].Command).PassThrough(); !reflect.DeepEqual(got, tc.wantPass) {
				t.Errorf("replayed pass-through arguments = %q; want %q", got, tc.wantPass)
			}
		}
		if c := e.env.columns(t, e.id); c.State != store.StatePending || c.SessionID != before.SessionID {
			t.Errorf("row {state %v, session %v}; want pending, %v kept", c.State, c.SessionID, before.SessionID)
		}
		after := e.env.columns(t, e.id)
		if !reflect.DeepEqual([]any{after.CWD, after.Agent, after.AgentArgs, after.ExtraEnv, after.JSONLPath, after.LifeNumber},
			[]any{before.CWD, before.Agent, before.AgentArgs, before.ExtraEnv, before.JSONLPath, before.LifeNumber}) {
			t.Errorf("resume changed saved intent or life: before %+v; after %+v", before, after)
		}
		assertResumeEvents(t, mark, e.id, "ad.resume.moved_to_pending")
		if l := pendTrail(t, "ad.resume.moved_to_pending", e.id); len(l) == 1 {
			assertAPITrailStr(t, l[0], "session_id", before.SessionID.(string))
		}
		return
	}
	if !errors.Is(err, tc.wantErr) {
		t.Fatalf("err = %v; want %v", err, tc.wantErr)
	}
	if errors.Is(err, api.ErrJsonlMissing) && errors.Is(err, api.ErrJsonlNeverWritten) {
		t.Errorf("err %v matches both ErrJsonlMissing and ErrJsonlNeverWritten", err)
	}
	// b.erq: shared description cases retain full-string refusal equality.
	if errors.Is(err, api.ErrJsonlMissing) || errors.Is(err, api.ErrJsonlNeverWritten) {
		desc := apitest.DescResumeCursorTranscriptMissing()
		if tc.row.agent != "cursor" {
			var attempts []apitest.TranscriptAttempt
			persisted, _ := before.JSONLPath.(string)
			for _, candidate := range []struct{ source, path string }{
				{"persisted", persisted},
				{"fallback", e.recomputed(before.SessionID.(string))},
			} {
				if candidate.path == "" || (candidate.source == "fallback" && e.codex) {
					continue
				}
				_, statErr := os.Stat(candidate.path)
				attempts = append(attempts, apitest.TranscriptAttempt{Source: candidate.source, Path: candidate.path, Err: statErr})
			}
			desc = apitest.DescResumeTranscriptMissing(attempts...)
			if errors.Is(err, api.ErrJsonlNeverWritten) {
				desc = apitest.DescResumeTranscriptNeverWritten(e.id, before.SessionID.(string), attempts...)
			}
		}
		token, _ := before.LaunchToken.(string)
		forbid := []string{token, e.env.storeID}
		for _, h := range tc.row.entries {
			if h.id != before.SessionID {
				forbid = append(forbid, h.id)
			}
		}
		apitest.AssertDescription(t, err.Error(), desc, forbid...)
	}
	if n, s := len(e.env.rec.Calls()), len(e.env.rec.SocketCalls()); n != 0 || s != 0 {
		t.Errorf("tmux calls = %d name-based, %d socket; want none on refusal", n, s)
	}
	if e.cfgDir != "" {
		trustAfter, _ := os.ReadFile(filepath.Join(e.cfgDir, ".claude.json"))
		if !reflect.DeepEqual(trustBefore, trustAfter) {
			t.Error("refused resume changed trust file")
		}
	}
	if after := e.env.columns(t, e.id); !reflect.DeepEqual(before, after) {
		t.Errorf("row changed on refusal:\nbefore %+v\nafter  %+v", before, after)
	}
}

// E4/E9: preference and fallback belong to X, while a missing outgoing
// Target transcript has no bearing on adoption. b.nnp PM-01: empty Sources
// refuse at either resolved path, before any claim or launch.
func TestResumeFromTranscript(t *testing.T) {
	t.Parallel()
	for _, scene := range []string{"persisted", "fallback", "absent_path", "missing", "never_written", "empty_persisted", "empty_fallback"} {
		t.Run(scene, func(t *testing.T) {
			e := newResumeEnv(t)
			folder := t.TempDir()
			a := e.seedResumable(t, store.StateEnded, apitest.WithNoPreTrust(), apitest.WithExtraEnv(map[string]string{"CLAUDE_CONFIG_DIR": folder}))
			b := e.seedSource(t, a)
			if err := os.Remove(a.JSONLPath); err != nil {
				t.Fatal(err)
			}
			fallback := apitest.SeedJsonlUnder(t, folder, a.CWD, b.SessionID)
			want := b.JSONLPath
			if scene != "persisted" && scene != "empty_persisted" {
				if err := os.Remove(b.JSONLPath); err != nil {
					t.Fatal(err)
				}
				want = fallback
			}
			if scene == "absent_path" || scene == "never_written" {
				opts := []apitest.SpawnOption{apitest.WithTmuxSocket(e.socket), apitest.WithJsonlPath(""), apitest.WithExtraEnv(map[string]string{"CLAUDE_CONFIG_DIR": folder}), apitest.WithNoPreTrust()}
				// Use SeedSpawn directly when no history is wanted; seedSource always
				// includes the realistic earlier conversation used by the other cases.
				id := "from-transcript-" + uuid.NewString()
				session := "x-" + uuid.NewString()
				if _, err := apitest.SeedSpawn(e.dbPath, id, store.StateEnded, a.CWD, "off", session, false, opts...); err != nil {
					t.Fatal(err)
				}
				b.ID, b.SessionID = id, session
				if scene == "absent_path" {
					want = apitest.SeedJsonlUnder(t, folder, a.CWD, session)
				}
			}
			if scene == "missing" {
				if err := os.Remove(fallback); err != nil {
					t.Fatal(err)
				}
			}
			empty := scene == "empty_persisted" || scene == "empty_fallback"
			if empty {
				if err := os.Truncate(want, 0); err != nil {
					t.Fatal(err)
				}
			}
			before := resumeImage(t, e.dbPath)
			_, err := e.resume(a.ID, api.ResumeParams{ResumeFrom: b.ID, Delivery: ptr("busy_send")})
			if scene == "missing" || scene == "never_written" || empty {
				name := "ErrJsonlMissing"
				if scene == "never_written" {
					name = "ErrJsonlNeverWritten"
				}
				details := api.ResumeFromDetails{ResumeFrom: b.ID}
				if empty {
					details.Cause = "transcript_empty"
				}
				assertResumeFromError(t, err, name, details)
				if empty {
					apitest.AssertDescription(t, err.Error(), apitest.DescResumeFromTranscriptEmpty())
				}
				assertResumeImage(t, e.dbPath, before)
				if e.store.moveToken != "" || len(e.rec.SocketCallsOf(tmux.CallCreate)) != 0 {
					t.Error("transcript refusal reached claim/create")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got := e.columns(t, a.ID)
			if got.SessionID != b.SessionID || got.JSONLPath != want {
				t.Errorf("selected transcript=%v/%v; want %s/%s", got.SessionID, got.JSONLPath, b.SessionID, want)
			}
			if c := rstOneCreate(t, e); !slices.Equal(apitest.ResumeSelectors(c.Command), []string{b.SessionID}) {
				t.Errorf("launched wrong session: %+v", c)
			}
		})
	}
}
