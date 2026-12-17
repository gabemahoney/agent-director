package installsh_test

// J47: a literal follow of the upgrade skill,
// skills/upgrade-agent-director/SKILL.md (SR-2.11's maintenance boundary and
// SR-2.14's one-run rule, put into practice), from a genuine v0.17.3 install
// (crossingCase) whose store holds an ended row and, in most rows, a live row
// whose agent is gone. upgradeFollow reads each step's commands from the
// skill with docSection and types them into one opsShell, filling only the
// skill's placeholders; an operator stand-in answers the skill's questions.
// The agents' tmux server is one this test starts, which the follower's shell
// reaches through TMUX_TMPDIR, so the place checks see live pane processes.
// The family cases also follow step 6, with a sleeping Claude stand-in and
// saved sessions and transcripts so the stopped rows can resume.
//
// Nothing here is t.Parallel, as in operator_actions_follow_test.go.

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/gabemahoney/agent-director/internal/probe"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
	"github.com/google/uuid"
)

// upgradeSkill is the upgrade skill, from the repo root.
const upgradeSkill = "skills/upgrade-agent-director/SKILL.md"

// upgradeSweepPause stands in for step 2's "about 5 s" between sweeps.
const upgradeSweepPause = 100 * time.Millisecond

// upgradeInstallWait bounds step 3's install, a whole crossing upgrade.
const upgradeInstallWait = 5 * time.Minute

// b.5i3: the installer and binaries must come from the same release.
func upgradeNetworkInstall(t *testing.T, command string) string {
	t.Helper()
	command = strings.TrimPrefix(command, "bash -o pipefail -c '")
	m := regexp.MustCompile(`^curl -fsSL https://raw\.githubusercontent\.com/gabemahoney/agent-director/([^/\s]+)/skills/install-agent-director/install\.sh \| bash -s -- --from-release (\S+)(?: |$)`).FindStringSubmatch(command)
	if m == nil {
		t.Fatalf("step 3 must fetch a release's installer and name its --from-release tag: %q", command)
	}
	if m[1] != m[2] || !regexp.MustCompile(`^(<tag>|v[0-9]+\.[0-9]+\.[0-9]+([-+][0-9A-Za-z.-]+)?)$`).MatchString(m[1]) {
		t.Fatalf("step 3 installer ref %q and --from-release %q must name the same release tag, never main", m[1], m[2])
	}
	return m[0]
}

func TestUpgradeSkillReleaseInstaller(t *testing.T) {
	s := docSection(t, upgradeSkill, "3. Install")
	upgradeNetworkInstall(t, s.Block("install.sh | bash -s --"))
}

// b.7nr: reading the schema must leave idle and live WAL stores untouched.
func TestUpgradeSkillReadSchemaWAL(t *testing.T) {
	for _, row := range []struct {
		name     string
		readOnly bool
		live     bool
	}{
		{name: "idle"},
		{name: "read-only folder", readOnly: true},
		{name: "live WAL", live: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := newMoveHome(t)
			store := filepath.Join(h.New, "state.db")
			if err := os.MkdirAll(h.New, 0o755); err != nil {
				t.Fatal(err)
			}
			h.Sqlite(store, "PRAGMA journal_mode=WAL; CREATE TABLE t(x); PRAGMA user_version=21;")
			entries, err := os.ReadDir(h.New)
			if err != nil || len(entries) != 1 || entries[0].Name() != "state.db" {
				t.Fatalf("idle store entries %v: %v; want only state.db", entries, err)
			}
			want := "21\n"
			if row.live {
				h.HoldSQLite(store, "PRAGMA wal_autocheckpoint=0; PRAGMA user_version=22;")
				want = "22\n"
				if got := h.Sqlite("file:"+store+"?immutable=1", "PRAGMA user_version;"); got != "21\n" {
					t.Fatalf("main file version %q; want 21, with 22 only in the WAL", got)
				}
			}
			if row.readOnly {
				if err := os.Chmod(h.New, 0o555); err != nil {
					t.Fatal(err)
				}
				h.OnRelease(func() { _ = os.Chmod(h.New, 0o755) })
			}
			s := docSection(t, upgradeSkill, "Read the store schema")
			sh := newOpsShell(h)
			before := h.PhysicalSnapshot()
			res := sh.Run(s.Fill(s.Block("PRAGMA user_version;"), "<store>", moveQuote(store)))
			if res.Code != 0 || res.Stdout != want || res.Stderr != "" {
				t.Errorf("schema read: exit %d, stdout %q, stderr %q; want exit 0 and %q", res.Code, res.Stdout, res.Stderr, want)
			}
			if d := moveDiff(before, h.PhysicalSnapshot()); d != "" {
				t.Errorf("schema read changed the store folder:\n%s", d)
			}
		})
	}
}

// upgradeNoRows is list's output with no row, as step 1 and step 2 quote it.
const upgradeNoRows = `{"spawns":[]}`

// The questions the skill has the follower ask the operator.
const (
	askStillRuns = "No live row's tmux session is there: does any of those agents still run?"                                     // step 1
	askStop      = "Will you stop whatever starts agents, every serve and every caller, and may each live row listed be stopped?" // step 1
	askWindow    = `Do steps 1 and 2 of "Upgrading the native-input journal" hold?`                                               // crossing maintenance window
	askVerify    = "May the filled-in migrate-journal verification run?"                                                          // step 4
	askRestart   = "Will you restart whatever starts agents, every serve and every caller?"                                       // step 6
)

// step1Next is where step 1 leads.
type step1Next int

const (
	stopHere step1Next = iota // the skill's "stop here"
	toStep2
	toStep3 // no live row
	again   // a place check failed: step 1 again, from the agents' environment
)

// j47Tmux is the agents' tmux server. Its TMUX_TMPDIR is short, for the
// socket path's limit, and outside h.Tmp, which install.sh must leave empty.
type j47Tmux struct {
	h   *moveHome
	dir string
}

func newJ47Tmux(t *testing.T, h *moveHome) *j47Tmux {
	t.Helper()
	dir, err := os.MkdirTemp("", "j47-tmux-")
	if err != nil {
		t.Fatal(err)
	}
	x := &j47Tmux{h: h, dir: dir}
	t.Cleanup(func() {
		_ = x.command("kill-server").Run()
		_ = os.RemoveAll(dir)
	})
	return x
}

func (x *j47Tmux) command(args ...string) *exec.Cmd {
	cmd := exec.Command(x.h.RealTool("tmux"), args...)
	cmd.Dir = x.h.Root
	cmd.Env = []string{"HOME=" + x.h.Home, "PATH=" + x.h.S.Toolbox, "TMPDIR=" + x.dir, "TMUX_TMPDIR=" + x.dir}
	return cmd
}

// agent starts session name with one pane running sleep, an agent stand-in
// that lasts until its pane is killed, and returns the pane's id and pid and
// the pid's start time as a row records it (/proc's stat field 22).
func (x *j47Tmux) agent(t *testing.T, name string) (paneID string, pid int, start string) {
	t.Helper()
	if out, err := x.command("new-session", "-d", "-s", name, "-c", x.h.Root, "sleep 600").CombinedOutput(); err != nil {
		t.Fatalf("tmux new-session %s: %v: %s", name, err, out)
	}
	out, err := x.command("list-panes", "-s", "-t", "="+name, "-F", "#{pane_id} #{pane_pid}").CombinedOutput()
	f := strings.Fields(string(out))
	if err != nil || len(f) != 2 {
		t.Fatalf("tmux list-panes %s: %v: %q", name, err, out)
	}
	if pid, err = strconv.Atoi(f[1]); err != nil {
		t.Fatal(err)
	}
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		t.Fatal(err)
	}
	i := strings.LastIndexByte(string(stat), ')')
	fields := strings.Fields(string(stat)[i+1:])
	if i < 0 || len(fields) < 20 {
		t.Fatalf("/proc/%d/stat: %q", pid, stat)
	}
	return f[0], pid, fields[19]
}

// liveAgent starts row id's agent in session ad-<id> and adds its row in
// state working.
func (x *j47Tmux) liveAgent(t *testing.T, c *crossingCase, id string) {
	t.Helper()
	pane, pid, start := x.agent(t, "ad-"+id)
	version, err := strconv.Atoi(moveUserVersion(t, c.h, c.db))
	if err != nil {
		t.Fatal(err)
	}
	if version >= 21 {
		// Current stores bind every row to a published conversation and Launch.
		// Reuse the canonical writer; legacy stores below still get raw rows
		// so the candidate's actual migration supplies their bindings.
		_, err := apitest.SeedSpawn(c.db, id, "working", "/tmp", "off", "", false,
			apitest.WithTmuxSessionName("ad-"+id), apitest.WithPID(pid), apitest.WithProcStarttime(start),
			apitest.WithLaunchIdentity(store.LaunchIdentity{PaneID: pane, PanePID: pid, PaneStarttime: start}))
		if err != nil {
			t.Fatal(err)
		}
		return
	}
	c.h.Sqlite(c.db, j47LiveAgentSQL(id, "working", pane, pid, start))
}

// j47LiveAgentSQL adds crossingLiveRowSQL's row id in state, with the agent in
// pane paneID (pid, start) as its SessionStart and pane identity, so
// v0.17.3's find-missing leaves it live and its kill ends that pane.
func j47LiveAgentSQL(id, state, paneID string, pid int, start string) string {
	return crossingLiveRowSQL(id, state) + fmt.Sprintf("UPDATE spawns SET pid = %d, proc_starttime = '%s', pane_id = '%s', pane_pid = %d, pane_starttime = '%s' WHERE instance_id = '%s';\n",
		pid, start, paneID, pid, start, id)
}

// upgradeRow is a list row, as the follower reads it.
type upgradeRow struct {
	ID     string `json:"instance_id"`
	OldID  string `json:"claude_instance_id"`
	Parent string `json:"parent_id"`
	State  string `json:"state"`
}

// upgradeResumeAttempt keeps a step 6 command and its outcome, failures included.
type upgradeResumeAttempt struct {
	ID, Command string
	Result      moveResult
}

// upgradeFollow follows the skill's steps in one shell.
type upgradeFollow struct {
	t  *testing.T
	c  *crossingCase
	h  *moveHome
	sh *opsShell
	// operator answers each question the skill asks (an ask constant);
	// asked records them.
	operator func(question string) bool
	asked    []string
	// move, when set, moves the shell into the agents' tmux environment:
	// until then it is on another tmux server.
	move func()
	// afterStop and afterSweep, when set, each run once: after step 1 has
	// stopped the rows, and after step 2's sweep has left no live row. Each
	// is an agent a caller started late.
	afterStop, afterSweep func()
	stopped               map[string]string // the rows step 1 stopped and their recorded parents
	sessions              map[string]string // each live row's tmux session name from Full Rows
	sessionCommands       []string          // step 1's get-many and fallback get commands
	oldDirectory          bool              // installed 0.3.0–0.11.1 uses the old path and ID spelling
	marked                [][]string        // each find-missing's ids, sorted, in order
	installs              []moveResult      // each step 3 install
	installCommands       []string          // commands submitted to the shell
	holderChecks          []moveResult      // read-only checks, before stops and install
	holderCommands        []string          // commands submitted for those checks
	fetches               int               // candidate installer downloads attempted
	failFetch             int               // download to fail with exit 22 and no script
	releaseTag            string            // selected tag; empty uses the current fixture build
	journalArgs           string            // identical flags for both checks and install
	earlySchema           bool              // the skill reads the schema in step 1
	journalVerifications  int               // step 4 migrate-journal runs
	crossing              bool              // schema read before the install
	store                 string            // store located from the skill and config
	backup                string            // the last install's --journal-backup
	steps1                int               // how many times step 1 started
	resumed               []string          // successful step 6 resumes, in order
	notices               []string          // step 6 advice handed to the operator

	resumeAttempts []upgradeResumeAttempt // all step 6 attempts, in order
}

// newUpgradeFollow is the follower in c's home, as the agents' user. With
// inTmux its shell is in the agents' tmux environment (TMUX_TMPDIR) from the
// start; without, step 1's move puts it there.
func newUpgradeFollow(t *testing.T, c *crossingCase, x *j47Tmux, inTmux bool, operator func(string) bool) *upgradeFollow {
	t.Helper()
	f := &upgradeFollow{t: t, c: c, h: c.h, sh: newOpsShell(c.h), operator: operator, stopped: map[string]string{}, sessions: map[string]string{}}
	f.move = func() { f.must("export TMUX_TMPDIR=" + moveQuote(x.dir)) }
	if inTmux {
		f.move()
		f.move = nil
	}
	return f
}

func (f *upgradeFollow) must(command string) moveResult {
	f.t.Helper()
	res := f.sh.Run(command)
	if res.Code != 0 {
		f.t.Fatalf("%s: exit %d\nstdout: %s\nstderr: %s", command, res.Code, res.Stdout, res.Stderr)
	}
	return res
}

func (f *upgradeFollow) ask(question string) bool {
	f.asked = append(f.asked, question)
	return f.operator(question)
}

// installedCommand applies the skill's old-directory instruction for steps 1–2.
func (f *upgradeFollow) installedCommand(command string) string {
	if f.oldDirectory {
		return strings.ReplaceAll(command, "~/.config/agent-director", "~/.agent-director")
	}
	return command
}

// list runs a list command and returns its rows, and whether it printed the
// skill's no-row output.
func (f *upgradeFollow) list(command string) ([]upgradeRow, bool) {
	f.t.Helper()
	res := f.must(f.installedCommand(command))
	var out struct {
		Spawns []upgradeRow `json:"spawns"`
	}
	if err := json.Unmarshal([]byte(res.Stdout), &out); err != nil {
		f.t.Fatalf("%s: %v: %q", command, err, res.Stdout)
	}
	none := strings.TrimSpace(res.Stdout) == upgradeNoRows
	if none != (len(out.Spawns) == 0) {
		f.t.Fatalf("%s printed %q: no row, but not %s", command, res.Stdout, upgradeNoRows)
	}
	if f.oldDirectory {
		for i := range out.Spawns {
			out.Spawns[i].ID = out.Spawns[i].OldID
		}
	}
	return out.Spawns, none
}

// readSessions follows step 1's Full Row reads on the IDs list selected.
func (f *upgradeFollow) readSessions(s *opsSection, rows []upgradeRow) {
	f.t.Helper()
	var config struct {
		GetMany struct {
			IDCap int `toml:"id_cap"`
		} `toml:"get_many"`
	}
	directory := f.h.New
	if f.oldDirectory {
		directory = f.h.Old
	}
	if _, err := toml.DecodeFile(filepath.Join(directory, "config.toml"), &config); err != nil && !os.IsNotExist(err) {
		f.t.Fatal(err)
	}
	cap := config.GetMany.IDCap
	if cap == 0 {
		cap = 20
	}
	var fallback bool
	for start := 0; start < len(rows); start += cap {
		batch := rows[start:min(start+cap, len(rows))]
		var ids []string
		for _, row := range batch {
			ids = append(ids, moveQuote(row.ID))
		}
		type fullRow struct {
			upgradeRow
			Session string `json:"tmux_session_name"`
		}
		var full struct {
			Spawns []fullRow `json:"spawns"`
		}
		if !fallback {
			command := f.installedCommand(s.Fill(s.Block("agent-director get-many"), "<ids>", strings.Join(ids, " ")))
			f.sessionCommands = append(f.sessionCommands, command)
			res := f.sh.Run(command)
			if res.Code != 0 {
				var failure struct {
					Name string `json:"err_name"`
				}
				if err := json.Unmarshal([]byte(res.Stderr), &failure); err != nil || failure.Name != "ErrUnknownVerb" {
					f.t.Fatalf("%s: exit %d, stdout %q, stderr %q", command, res.Code, res.Stdout, res.Stderr)
				}
				fallback = true
			} else if err := json.Unmarshal([]byte(res.Stdout), &full); err != nil || len(full.Spawns) != len(batch) {
				f.t.Fatalf("%s: %v: %q; want %d Full Rows", command, err, res.Stdout, len(batch))
			}
		}
		if fallback {
			for _, row := range batch {
				command := s.Block("agent-director get --instance-id")
				if f.oldDirectory {
					command = strings.Replace(command, "get --instance-id <id>", s.Inline("get --claude-instance-id"), 1)
				}
				command = f.installedCommand(s.Fill(command, "<id>", moveQuote(row.ID)))
				f.sessionCommands = append(f.sessionCommands, command)
				res := f.must(command)
				var got fullRow
				if err := json.Unmarshal([]byte(res.Stdout), &got); err != nil {
					f.t.Fatalf("%s: %v: %q", command, err, res.Stdout)
				}
				if f.oldDirectory {
					got.ID = got.OldID
				}
				if got.ID != row.ID {
					f.t.Fatalf("%s: Full Row id %q; want %q", command, got.ID, row.ID)
				}
				f.sessions[got.ID] = got.Session
			}
		} else {
			for _, row := range full.Spawns {
				f.sessions[row.ID] = row.Session
			}
		}
	}
}

// sweep runs a find-missing command and returns the ids it marked.
func (f *upgradeFollow) sweep(command string) []string {
	f.t.Helper()
	res := f.must(command)
	var found struct {
		IDs []string `json:"ids"`
	}
	if err := json.Unmarshal([]byte(res.Stdout), &found); err != nil {
		f.t.Fatalf("%s: %v: %q", command, err, res.Stdout)
	}
	ids := append([]string{}, found.IDs...)
	sort.Strings(ids)
	f.marked = append(f.marked, ids)
	return found.IDs
}

// listSessions runs step 1's tmux list-sessions and returns its output, ""
// when no tmux server answers this shell's socket.
func (f *upgradeFollow) listSessions(one *opsSection) string {
	f.t.Helper()
	command := one.Inline("tmux list-sessions")
	res := f.sh.Run(command)
	if res.Code != 0 && res.Stdout == "" && (strings.HasPrefix(res.Stderr, "no server running on ") || strings.HasPrefix(res.Stderr, "error connecting to ")) {
		return ""
	}
	if res.Code != 0 {
		f.t.Fatalf("%s: exit %d: %s", command, res.Code, res.Stderr)
	}
	return res.Stdout
}

// agentRuns is step 1's pane check for row id: its session's pane pid, from
// the tmux list-panes command, answers the ps -p command.
func (f *upgradeFollow) agentRuns(one *opsSection, id string) bool {
	f.t.Helper()
	panes := f.sh.Run(one.Inline("tmux list-panes"))
	if panes.Code != 0 {
		return false
	}
	for _, line := range strings.Split(panes.Stdout, "\n") {
		if name, pid, ok := strings.Cut(line, " "); ok && name == f.sessions[id] {
			ps := f.sh.Run(one.Fill(one.Inline("ps -p"), "<pid>", pid))
			for _, l := range strings.Split(ps.Stdout, "\n") {
				if fs := strings.Fields(l); ps.Code == 0 && len(fs) > 0 && fs[0] == pid {
					return true
				}
			}
			return false
		}
	}
	return false
}

func (f *upgradeFollow) stepOne() *opsSection {
	f.t.Helper()
	s := docSection(f.t, upgradeSkill, "1. Stop the agents")
	s.Pin("The upgrade runs only from a shell or agent that agent-director did not start. agent-director sets",
		"for every Claude, Codex and Cursor agent it starts:",
		"If it prints `started by agent-director`, stop here and hand the upgrade to the user or to a session agent-director did not start, saying why: schema upgrades refuse live rows, and your own hooks would run the new binary mid-upgrade. Do the same if this session has agent-director's MCP tools: their `agent-director serve` must stop too.",
		"For an exempt schema v16–v20 upgrade with no directory move due, the refusal is `ErrUpgradeRefused`, reason `agents_live` or `agent_rows_unreadable`. Pre-flight changes nothing. File-only upgrades follow the earlier branch and require no agent stops.",
		"List the live rows:",
		"Keep each live row's id and `parent_id` from this output for step 6, before stopping any row. An empty `parent_id` means no parent.",
		"If it prints `"+upgradeNoRows+"`, skip the reads and checks below and ask the operator. Otherwise read each live row's `tmux_session_name` from `get-many`, replacing `<ids>` with those IDs in calls of at most `[get_many] id_cap` IDs (default 20):",
		"If the installed binary refuses `get-many` with `ErrUnknownVerb`, read each ID with `get` instead:",
		"For 0.3.0–0.11.1, use `get --claude-instance-id <id>` with the old directory `~/.agent-director`, and read `claude_instance_id` as the id.",
		"For 0.3.0–0.11.1, `get`, `pause` and `kill` take `--claude-instance-id` instead of `--instance-id`; `list` in steps 1–2 names the id `claude_instance_id`.",
		"While the agents still run, check that this shell is in their environment. Each must hold:",
		"- `id -un` prints the owner that `ls -ld ~/.config/agent-director` shows, and not `root`.",
		"- `tmux list-sessions` shows the `tmux_session_name` of each live row whose agent still runs. A live row whose session is not there is one for step 2's sweep to clear, not a failed check. If no live row's session is there, ask the operator whether any of those agents still runs: if one does, this check fails.",
		"- For a live row whose session is there, `tmux list-panes -a -F '#{session_name} #{pane_pid}'` gives its pid, and `ps -p <pid>` prints that process.",
		"If one fails, this shell is another user's, root's, or on another container, tmux server or PID namespace, where a sweep can mark running agents `missing`",
		"Move to the agents' own shell and tmux environment and start step 1 again.",
		"Ask the operator to stop whatever starts agents (a scheduler, a loop, a caller), every `agent-director serve` (each session with agent-director's MCP tools) and every caller, as",
		"says, and to confirm that you may stop each live row listed. If they say no, stop here and change nothing. Once they confirm, check that no `serve` runs: this prints nothing.",
		"With no live row, go to step 3. Otherwise stop each one: `pause` a `waiting` row; `kill` any other live row, or one `pause` refuses.")
	return s
}

// stepOneStops is step 1's stop block: its pause line, then its kill line.
func (f *upgradeFollow) stepOneStops(s *opsSection) (pause, kill string) {
	f.t.Helper()
	stops := strings.Split(s.Block("pause --instance-id"), "\n")
	if len(stops) != 2 || !strings.HasSuffix(stops[0], " pause --instance-id <id>") || !strings.HasSuffix(stops[1], " kill --instance-id <id>") {
		f.t.Fatalf("step 1's stop block is no longer pause, then kill: %q", stops)
	}
	return stops[0], stops[1]
}

// step1 follows "1. Stop the agents".
func (f *upgradeFollow) step1() step1Next {
	t := f.t
	t.Helper()
	f.steps1++
	s := f.stepOne()
	switch got := f.sh.Run(s.Block("AGENT_DIRECTOR_INSTANCE_ID")); {
	case got.Code != 0 || got.Stderr != "":
		t.Fatalf("step 1's check: exit %d, %q", got.Code, got.Stderr)
	case got.Stdout == "started by agent-director\n":
		return stopHere
	case got.Stdout != "":
		t.Fatalf("step 1's check printed %q", got.Stdout)
	}
	// This shell has no MCP tools.
	f.earlySchema = strings.Contains(s.text, "### Read the store schema")
	if f.earlySchema {
		docSection(t, upgradeSkill, "Choose the release").Pin("Choose a layout-aware release tag once for this upgrade and reuse it for every re-run.",
			"If curl fails or its URL does not end in `/releases/tag/<tag>`, stop and hand the operator the output unless they provide a release tag.")
		s.Pin("Only when the schema read above says this upgrade crosses the cutover, before stopping any row, first confirm with the operator that steps 1 and 2 of",
			"For a crossing upgrade, append `--journal-maintenance-window --journal-roots-complete --journal-backup <new-absolute-directory>` and add `--journal-legacy-root <dir>` for each additional input root.",
			"Keep exactly these journal flags for the second holder check and step 3's install.",
			"With no crossing, skip this confirmation and both holder checks, and pass no journal flags.")
		f.readSchema()
	}
	rows, none := f.list(s.Block("agent-director list --state"))
	if !none {
		f.readSessions(s, rows)
		user := strings.TrimSpace(f.must(s.Inline("id -un")).Stdout)
		owner := strings.Fields(f.must(s.Inline("ls -ld ~/.config/agent-director")).Stdout)
		if user == "" || user == "root" || len(owner) < 3 || owner[2] != user {
			t.Fatalf("id -un %q, ls -ld %q: not the store's owner, or root", user, owner)
		}
		sessions, shown, failed := "\n"+f.listSessions(s), 0, false
		for _, r := range rows {
			if !strings.Contains(sessions, "\n"+f.sessions[r.ID]+":") {
				continue // for step 2's sweep
			}
			shown++
			failed = failed || !f.agentRuns(s, r.ID)
		}
		if shown == 0 && f.ask(askStillRuns) {
			failed = true
		}
		if failed {
			if f.move == nil {
				t.Fatalf("step 1's place checks fail in the agents' own tmux environment; rows %+v, sessions:%s", rows, sessions)
			}
			f.move()
			f.move = nil
			return again
		}
	}
	if !f.ask(askStop) {
		return stopHere
	}
	serve := s.Block("ps -A")
	if got := f.sh.Run(serve); got.Stderr != "" {
		t.Fatalf("%s: %q", serve, got.Stderr)
	} else if got.Stdout != "" {
		f.notices = append(f.notices, got.Stdout)
		return stopHere
	}
	if f.earlySchema && f.crossing {
		if !f.ask(askWindow) {
			return stopHere
		}
		f.prepareJournal(s)
		if !f.checkHolders(s) {
			return stopHere
		}
	}
	if none {
		return toStep3
	}
	pause, kill := f.stepOneStops(s)
	for _, r := range rows {
		if r.State == "waiting" && f.sh.Run(s.Fill(pause, "<id>", r.ID)).Code == 0 {
			f.stopped[r.ID] = r.Parent
			continue
		}
		f.must(s.Fill(kill, "<id>", r.ID))
		f.stopped[r.ID] = r.Parent
	}
	if f.afterStop != nil {
		f.afterStop()
		f.afterStop = nil
	}
	return toStep2
}

// step2Lines is step 2's block: find-missing, then list.
func (f *upgradeFollow) step2Lines() (findMissing, list string) {
	t := f.t
	t.Helper()
	s := docSection(t, upgradeSkill, "2. Sweep")
	s.Pin("For an old-directory store still at schema 1 or 2, stop this skill and have the operator run the chosen release's installer and follow its printed",
		"including the backup and v0.11.1 bridge. That installer runs only on Linux/x86_64 and Darwin/arm64 and requires `claude` on PATH even with `--no-hooks`. On any other host, leave the install refused. Do not loop on the guarded sweep.",
		"Resume this step after the operator finishes the bridge, keeping step 1's original schema result and recorded parents and all agents and callers stopped.",
		"From the same shell, run the installed release's `find-missing`, then list again:",
		"`find-missing`'s `ids` names the rows it marked `missing`; a row `kill` ended stays live until then. Repeat both about 5 s apart, at most three times, until `list` prints `"+upgradeNoRows+"`. Go to step 3 only then.",
		"A row still live goes back to step 1: either its agent still runs (step 1 stops it, the operator confirming), or the sweep ran in the wrong place (step 1's checks find it; then sweep from the agents' environment). Never mark, delete or edit rows by hand.")
	lines := strings.Split(s.Block("find-missing"), "\n")
	if len(lines) != 2 || !strings.HasSuffix(lines[0], " find-missing") || !strings.Contains(lines[1], " list --state ") {
		t.Fatalf("step 2's block is no longer find-missing, then list: %q", lines)
	}
	return lines[0], lines[1]
}

// step2 follows "2. Sweep": true leads to step 3, false back to step 1.
func (f *upgradeFollow) step2() bool {
	f.t.Helper()
	findMissing, list := f.step2Lines()
	for try := 1; try <= 3; try++ {
		f.sweep(findMissing)
		if _, none := f.list(list); none {
			return true
		}
		if try < 3 {
			time.Sleep(upgradeSweepPause)
		}
	}
	return false
}

// readSchema follows the read-only check before step 3. Keep the decision
// for step 4, after the installer has changed a crossing store's version.
func (f *upgradeFollow) readSchema() {
	t := f.t
	t.Helper()
	s := docSection(t, upgradeSkill, "Read the store schema")
	s.Pin("Before step 3, resolve `[store] db_path` from the installed `config.toml` as",
		"[Which database install.sh checks](https://github.com/gabemahoney/agent-director/blob/main/skills/install-agent-director/SKILL.md#which-database-installsh-checks)",
		"specifies: an unset or empty value uses `~/.config/agent-director/state.db` (`~/.agent-director/state.db` for 0.3.0–0.11.1); `~/` expands against `HOME`; an absolute path stays as written; every other value is relative to the install directory (`~/.config/agent-director`, or `~/.agent-director` for 0.3.0–0.11.1), never the shell's working directory. Do not expand `$VAR`.",
		"Resolve to an absolute path before checking whether the store file exists. If there is no store file, record 0. Otherwise replace `<store>` with that resolved absolute path, quoted, and read a private copy to leave the store folder unchanged:",
		"If the command fails or does not print one nonnegative integer, stop and hand the operator the output. Versions 1–15 cross the native-input journal cutover; 0 and versions 16 or above do not. Keep this result for steps 3 and 4, even after the install changes the schema version.")
	defaultStore := strings.ReplaceAll(s.Inline("~/.config/agent-director/state.db"), "~/", f.h.Home+"/")
	var config struct {
		Store struct {
			DBPath string `toml:"db_path"`
		} `toml:"store"`
	}
	if _, err := toml.DecodeFile(filepath.Join(filepath.Dir(defaultStore), "config.toml"), &config); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	f.store = config.Store.DBPath
	if f.store == "" {
		f.store = defaultStore
	}
	if strings.HasPrefix(f.store, "~/") {
		f.store = filepath.Join(f.h.Home, strings.TrimPrefix(f.store, "~/"))
	} else if !filepath.IsAbs(f.store) {
		f.store = filepath.Join(filepath.Dir(defaultStore), f.store)
	}
	if _, err := os.Stat(f.store); os.IsNotExist(err) {
		f.crossing = false
		return
	} else if err != nil {
		t.Fatal(err)
	}
	before := f.h.PhysicalSnapshot()
	res := f.must(s.Fill(s.Block("PRAGMA user_version;"), "<store>", moveQuote(f.store)))
	if d := moveDiff(before, f.h.PhysicalSnapshot()); d != "" {
		t.Errorf("schema read changed the store folder:\n%s", d)
	}
	version, err := strconv.Atoi(strings.TrimSpace(res.Stdout))
	if err != nil || version < 0 {
		t.Fatalf("unreadable schema version %q: %v", res.Stdout, err)
	}
	f.crossing = version > 0 && version < 16
}

// step3 follows "3. Install" and returns the install's result.
func (f *upgradeFollow) step3() moveResult {
	t := f.t
	t.Helper()
	s := docSection(t, upgradeSkill, "3. Install")
	if !f.earlySchema {
		s.Pin("Only when the schema read above says this upgrade crosses the cutover, the journal flags assert the operator's maintenance window: first confirm with the operator that steps 1 and 2 of",
			"hold. For every upgrade, from this shell:",
			"For a crossing upgrade, append `--journal-maintenance-window --journal-roots-complete --journal-backup <new-absolute-directory>` and add `--journal-legacy-root <dir>` for each additional input root. Otherwise skip that confirmation and pass no journal flags.")
		if f.crossing {
			if !f.ask(askWindow) {
				t.Fatal("no case here has the operator deny the maintenance window")
			}
			f.prepareJournal(s)
		}
	}
	s.Pin(
		"Add the original install's other",
		"Exit 0: step 4. Exit 5 or 6: step 5.")
	command := f.releaseCommand(s, false)
	f.installCommands = append(f.installCommands, command)
	res := f.sh.RunWithin(command, upgradeInstallWait)
	f.installs = append(f.installs, res)
	return res
}

func (f *upgradeFollow) prepareJournal(s *opsSection) {
	f.t.Helper()
	f.backup = f.c.newBackup()
	f.journalArgs = s.Fill(s.Inline("--journal-maintenance-window"), "<new-absolute-directory>", moveQuote(f.backup))
}

// checkHolders follows only checks the skill actually prescribes. Keeping
// the old skill runnable makes the red cases expose its late refusal.
func (f *upgradeFollow) checkHolders(s *opsSection) bool {
	f.t.Helper()
	if !f.crossing || !strings.Contains(s.text, "--check-holders") {
		return true
	}
	s.Pin("Exit 5: show the operator the output, including the listed processes, and stop.",
		"On any other non-zero exit, stop and hand the operator the output.")
	if s.name == "3. Install" {
		s.Pin("For a crossing upgrade, after step 2's sweep and just before installing, repeat step 1's `--check-holders` command with the chosen tag and exactly the same journal flags.",
			"With no crossing, skip this check.")
		s = f.stepOne()
	}
	command := f.releaseCommand(s, true)
	f.holderCommands = append(f.holderCommands, command)
	res := f.sh.RunWithin(command, upgradeInstallWait)
	f.holderChecks = append(f.holderChecks, res)
	if res.Code != 0 {
		f.notices = append(f.notices, res.Stdout+res.Stderr)
		return false
	}
	return true
}

// releaseCommand substitutes the offline fixture for the release fetch,
// retaining the skill's flags for holder-only and installation runs alike.
func (f *upgradeFollow) releaseCommand(s *opsSection, check bool) string {
	t, h := f.t, f.h
	t.Helper()
	want := "install.sh | bash -s --"
	if check {
		want = "--check-holders"
	}
	block := s.Block(want)
	networkInstall := upgradeNetworkInstall(t, block)
	var pairs []string
	if f.crossing {
		block += " " + f.journalArgs
	}
	if strings.Contains(networkInstall, "<tag>") {
		tag := f.releaseTag
		if tag == "" {
			tag = "v" + moveVersion
		}
		pairs = append(pairs, "<tag>", tag)
	}
	block = s.Fill(block, pairs...)
	// Preserve the documented outer shell rather than assuming its options
	// apply to the follower's shell or to the downloaded installer.
	wrapped := strings.HasPrefix(block, "bash -o pipefail -c '")
	outerArgs := ""
	if wrapped {
		var ok bool
		block, outerArgs, ok = strings.Cut(strings.TrimPrefix(block, "bash -o pipefail -c '"), ` "$@"' upgrade-agent-director`)
		if !ok {
			t.Fatalf("release command lost its outer argument forwarding: %q", block)
		}
	}
	networkInstall = upgradeNetworkInstall(t, block)
	// The one substitution beyond the placeholders: jobs have no network, so
	// curl's fetch becomes the fixture's loose install.sh (or a failed fetch
	// emitting no script), still piped to bash -s --, and --from-release
	// becomes this tree's pair (the candidate binaries), as J43 to J45
	// install, under the test switches every h install runs with (no host
	// crontab or systemctl). h.Flags are the original install's other flags,
	// the ones the v0.17.3 install used; no extra input root needs
	// --journal-legacy-root.
	words := []string{"cat", moveQuote(h.S.Install), "|"}
	f.fetches++
	if f.fetches == f.failFetch {
		words = []string{"bash", "-c", moveQuote("echo 'injected installer download failure' >&2; exit 22"), "|"}
	}
	for _, e := range h.command().Env {
		if k, v, _ := strings.Cut(e, "="); strings.HasPrefix(k, "INSTALL_SH_TEST_") {
			words = append(words, k+"="+moveQuote(v))
		}
	}
	words = append(words, "bash", "-s", "--", "--binary", moveQuote(h.Pair.Main), "--admin-binary", moveQuote(h.Pair.Admin))
	for _, flag := range h.Flags {
		words = append(words, moveQuote(flag))
	}
	rest := strings.TrimPrefix(block, networkInstall)
	command := strings.Join(words, " ") + " " + rest
	if wrapped {
		return "bash -o pipefail -c " + moveQuote(command+` "$@"`) + " upgrade-agent-director" + outerArgs
	}
	return command
}

// step4 follows "4. Verify".
func (f *upgradeFollow) step4() {
	t := f.t
	t.Helper()
	s := docSection(t, upgradeSkill, "4. Verify")
	s.Pin("`version` shows the release just installed, and `list` exits 0. If the schema read before step 3 said this upgrade does not cross the cutover, verification is complete: go to step 6. Otherwise prepare the administrator's",
		"filled in with the store's resolved absolute path under the rules above (using the installed config after any old-directory move), a new backup directory and step 3's `--journal-legacy-root` list as `--legacy-root`:",
		"`agent-director-admin` runs only with a human's approval for that run",
		"show the operator the filled-in command, and run it only once they approve that run; otherwise they run it. It must exit 0 with `\"authority\": \"sqlite\"`. An error goes to step 5.")
	lines := strings.Split(s.Block("agent-director version"), "\n")
	if len(lines) != 2 || !strings.HasSuffix(lines[0], " version") || !strings.HasSuffix(lines[1], " list") {
		t.Fatalf("step 4's first block is no longer version, then list: %q", lines)
	}
	if got := f.must(lines[0]); !strings.Contains(got.Stdout, moveVersion) {
		t.Errorf("version %q is not the release just installed, %s", got.Stdout, moveVersion)
	}
	f.must(lines[1])
	if !f.crossing {
		return
	}
	verify := s.Fill(s.Block("migrate-journal"), "<store>", moveQuote(f.store), "<new-absolute-directory>", moveQuote(f.c.newBackup()))
	if !f.ask(askVerify) {
		t.Fatal("no case here has the operator run the verification")
	}
	f.journalVerifications++
	res := f.sh.RunWithin(verify, upgradeInstallWait)
	var answer struct {
		Authority string `json:"authority"`
	}
	if err := json.Unmarshal([]byte(res.Stdout), &answer); res.Code != 0 || err != nil || answer.Authority != "sqlite" {
		t.Fatalf("verification: exit %d, %s, %s (%v)", res.Code, res.Stdout, res.Stderr, err)
	}
}

// step5 follows "5. On a refusal" for step 3's result res (the home as in
// before it ran) and returns the step it leads to: 4 for exit 6, else 1
// (agents_live, through steps 1 and 2 to step 3).
func (f *upgradeFollow) step5(res moveResult, before moveTree) int {
	t := f.t
	t.Helper()
	s := docSection(t, upgradeSkill, "5. On a refusal")
	if res.Code == 5 && res.Last() == "install.sh: err_name=ErrVersionInstallRefused" {
		f.publicationRecovery(res)
		return 6 // original exempt settlement is complete; no generic list verification
	}
	s.Pin("`install.sh`'s last stderr line names the cause, `install.sh: err_name=<Name>`; `agent-director-admin`'s JSON envelope names it as `err_name`. The envelope gives `details.refusal.reason` and `action`. Find that reason's row in",
		"Show the operator the output (the envelope, when there is one) and that row: the operator performs its fix, up to its re-run of the install or its verification, which stay yours. Then resume at that step: step 3 to re-run the install, or step 4 for the verification, under that step's rules.",
		"For `agents_live`, instead, the row's stops are step 1's and its `find-missing` is step 2's: do those steps, with step 1's checks and the operator's confirmation, then step 3.",
		"On exit 6, the install finished but the MCP registration did not: tell the operator so, hand them its stderr to register by hand, as",
		"says, then go on with step 4 and step 6.",
		"For a row that leads to neither step, or an `err_name` or reason with no row, stop and hand the operator the output.")
	if res.Code == 6 {
		t.Logf("exit 6, handed to the operator to register by hand:\n%s", res.Stderr)
		return 4
	}
	cause := strings.TrimPrefix(res.Last(), "install.sh: err_name=")
	env := opsLastEnvelope(t, res, cause)
	if reason, _ := env.Details.Refusal["reason"].(string); res.Code != 5 || reason != "agents_live" {
		t.Fatalf("exit %d, %s, reason %q: no case here follows another reason's row", res.Code, cause, reason)
	}
	opsDocSection(t, "Upgrade refusal reasons").Pin("| `agents_live` | With no move due, the store holds rows in a live state (`pending`, `waiting`, `working`, `check_permission`, `ask_user`). The message lists each row's state and instance id, with the command that stops its agent. | No | Stop each listed agent with the command under it, clear the row of an agent you have established is gone with `find-missing` (as the agents' user), then re-run the same install command from a shell agent-director did not start")
	opsDocSection(t, "`install.sh` refuses with `ErrJournalMigrationRefused`").Pin(
		"**Live agents** (`agents_live`, with no move due). The message lists each row in a live state, and under it the command that stops its agent, run with the installed binary, which is still the previous release's:",
		"Stop whatever starts agents (a scheduler, a loop, a caller) first. A row whose agent you have established is gone stays live until `~/.config/agent-director/bin/agent-director find-missing` clears it; run it as the agents' user, in their tmux environment.")
	// The listed rows and the command under each, as the message gives them.
	var rows []liveRow
	var stops []string
	in := false
	for _, line := range strings.Split(res.Stderr, "\n") {
		switch {
		case strings.HasPrefix(line, "  Rows in a live state "):
			in = true
		case in && strings.HasPrefix(line, "      "):
			stops = append(stops, strings.TrimSpace(line))
		case in && strings.HasPrefix(line, "    "):
			state, id, _ := strings.Cut(strings.TrimSpace(line), " ")
			rows = append(rows, liveRow{id, state})
		default:
			in = false
		}
	}
	want, findMissing := f.c.assertLiveRefused(t, res, rows, before)
	if !reflect.DeepEqual(stops, want) {
		t.Fatalf("the commands under the rows %q; the refusal gives %q", stops, want)
	}
	// The row's commands are step 1's stops and step 2's find-missing, with
	// ~ expanded, so going by way of steps 1 and 2 runs them.
	home := func(command string) string { return strings.ReplaceAll(command, "~/", f.h.Home+"/") }
	pause, kill := f.stepOneStops(f.stepOne())
	for i, r := range rows {
		stop := kill
		if r.state == "waiting" {
			stop = pause
		}
		if got := home(strings.ReplaceAll(stop, "<id>", r.id)); got != stops[i] {
			t.Errorf("step 1 stops %s with %q; the row gives %q", r.id, got, stops[i])
		}
	}
	if sweep, _ := f.step2Lines(); home(sweep) != findMissing {
		t.Errorf("step 2 sweeps with %q; the row gives %q", home(sweep), findMissing)
	}
	return 1
}

// step6 follows "6. Resume the agents" for the resumable family cases.
func (f *upgradeFollow) step6() {
	f.t.Helper()
	s := docSection(f.t, upgradeSkill, "6. Resume the agents")
	const missing = "`<id>`'s parent `<parent>` no longer has a row; it will resume with no parent."
	const stopped = "`<id>`'s parent `<parent>` is not running; its parent link was restored."
	const failedParent = "`<id>`'s parent `<parent>` resume failed; its parent link was restored."
	s.Pin("Ask the operator to restart whatever starts agents, every `serve` and every caller",
		"then bring back each agent stopped in step 1, parents before children. If a row's recorded parent was also stopped in step 1, attempt that parent's resume first.",
		"Before resuming each stopped row, read that row's own agent and busy-send coverage, including rows from before this release with no Template on record:",
		"For a Claude row (agent `claude`, or an empty legacy agent), append `--delivery busy_send` to its applicable resume command below when its own `get` shows `busy_send: covered`, or `--delivery typed` when it shows `busy_send: not_covered`. This explicitly preserves its delivery even without a recorded Template; do not choose from its parent's coverage or its Template.",
		"If the row's agent or coverage cannot be determined, stop and hand the operator the output. For every non-Claude agent, keep the resume command unchanged, with no `--delivery`.",
		"With no recorded parent, use the first resume command below. With a recorded parent, check its row first:",
		"If `get` exits 0, use the second resume command, with that recorded parent, whatever its state. If it returns `ErrSpawnNotFound`, tell the operator:",
		missing, "Use the first command. On any other error, stop and hand the operator the output.",
		"Set the variable for that command only; never export it, so the shell still passes step 1's guard and later resumes use their own recorded parent.",
		"Keep failed resume commands and their output; continue to their children.",
		"If a parent's resume failed, use the second command and tell the operator:", failedParent,
		"Include that command, its output and the parent's state from `get`. Otherwise, only if the parent's `get` shows `ended` or `missing`, tell the operator:", stopped,
		"After a create timeout (`ErrTmuxUnresponsive`), do not retry `resume` until `get` shows the row `ended` or `missing`.")
	if !f.ask(askRestart) {
		f.t.Fatal("no case here has the operator refuse to restart callers")
	}
	commands := strings.Split(s.Block("resume --instance-id"), "\n")
	if len(commands) != 2 || !strings.HasPrefix(commands[0], "~/.config/") || !strings.HasPrefix(commands[1], "AGENT_DIRECTOR_INSTANCE_ID=<parent> ") {
		f.t.Fatalf("step 6's resume block is no longer bare, then per-command parent: %q", commands)
	}
	var ids []string
	for id := range f.stopped {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	tell := func(advice, id, parent, details string) {
		notice := strings.ReplaceAll(s.Fill(advice, "<id>", id, "<parent>", parent), "`", "")
		notice += details
		f.notices = append(f.notices, notice)
		f.t.Log(notice)
	}
	attempted := map[string]bool{}
	failures := map[string]upgradeResumeAttempt{}
	var resume func(string)
	resume = func(id string) {
		if attempted[id] {
			return
		}
		attempted[id] = true
		parent := f.stopped[id]
		if _, alsoStopped := f.stopped[parent]; alsoStopped {
			resume(parent)
		}
		getOwn := s.Fill(s.Block("get --instance-id <id>"), "<id>", id)
		own := f.sh.Run(getOwn)
		var facts struct {
			Agent    *string `json:"agent"`
			BusySend string  `json:"busy_send"`
		}
		if err := json.Unmarshal([]byte(own.Stdout), &facts); own.Code != 0 || err != nil || facts.Agent == nil || (facts.BusySend != "covered" && facts.BusySend != "not_covered") {
			f.t.Fatalf("cannot determine row's own agent/coverage; hand operator output: %+v (%v)", own, err)
		}
		delivery := ""
		switch *facts.Agent {
		case "", "claude":
			delivery = " --delivery typed"
			if facts.BusySend == "covered" {
				delivery = " --delivery busy_send"
			}
		case "codex", "cursor", "droid", "opencode":
		default:
			f.t.Fatalf("cannot determine row's agent; hand operator output: %+v", own)
		}
		command := s.Fill(commands[0], "<id>", id)
		advice, details := "", ""
		if parent != "" {
			get := s.Fill(s.Block("get --instance-id <parent>"), "<parent>", parent)
			res := f.sh.Run(get)
			if res.Code == 0 {
				var row upgradeRow
				if err := json.Unmarshal([]byte(res.Stdout), &row); err != nil {
					f.t.Fatalf("%s: %v: %q", get, err, res.Stdout)
				}
				command = s.Fill(commands[1], "<id>", id, "<parent>", parent)
				if failure, failed := failures[parent]; failed {
					advice = failedParent
					details = fmt.Sprintf("\ncommand: %s\nexit: %d\nstdout: %s\nstderr: %s\nparent state from get: %s",
						failure.Command, failure.Result.Code, failure.Result.Stdout, failure.Result.Stderr, row.State)
				} else if row.State == "ended" || row.State == "missing" {
					advice = stopped
				}
			} else {
				var failure struct {
					Name string `json:"err_name"`
				}
				if err := json.Unmarshal([]byte(res.Stdout+res.Stderr), &failure); err != nil || failure.Name != "ErrSpawnNotFound" {
					f.t.Fatalf("%s: exit %d, stdout %q, stderr %q", get, res.Code, res.Stdout, res.Stderr)
				}
				tell(missing, id, parent, "")
			}
		}
		command += delivery
		res := f.sh.Run(command)
		attempt := upgradeResumeAttempt{ID: id, Command: command, Result: res}
		f.resumeAttempts = append(f.resumeAttempts, attempt)
		if res.Code != 0 {
			failures[id] = attempt
			f.t.Logf("%s: exit %d\nstdout: %s\nstderr: %s", command, res.Code, res.Stdout, res.Stderr)
			return
		}
		f.resumed = append(f.resumed, id)
		if advice != "" {
			tell(advice, id, parent, details)
		}
	}
	for _, id := range ids {
		resume(id)
	}
}

// run follows the skill from step 1 to step 4, or to a "stop here" (false).
func (f *upgradeFollow) run() bool {
	t := f.t
	t.Helper()
	for pass := 0; pass < 4; pass++ {
		switch f.step1() {
		case stopHere:
			return false
		case again:
			continue
		case toStep2:
			if !f.step2() {
				continue
			}
			if f.afterSweep != nil {
				f.afterSweep()
				f.afterSweep = nil
			}
		}
		if !f.earlySchema {
			f.readSchema()
		}
		if !f.checkHolders(docSection(t, upgradeSkill, "3. Install")) {
			return false
		}
		// The refusal's no-touch assertion covers the installer.
		before := f.h.PhysicalSnapshot()
		switch res := f.step3(); res.Code {
		case 0:
			f.step4()
			return true
		case 5, 6:
			switch f.step5(res, before) {
			case 4:
				f.step4()
				return true
			case 6:
				return true
			}
		default:
			t.Fatalf("install: exit %d, which no case here follows\nstdout:\n%s\nstderr:\n%s", res.Code, res.Stdout, res.Stderr)
		}
	}
	t.Fatal("four passes through step 1 did not finish the upgrade")
	return false
}

// TestAdviceFollow_J47_UpgradeSkill: the upgrade skill followed step by
// step from a genuine v0.17.3 install. A crashed agent's row, its session
// gone, is stopped, swept missing by v0.17.3's find-missing, and the install
// and its verification pass. With no live row, the follow goes straight to
// the install. A shell on another tmux server fails step 1's place check,
// moves to the agents' server and passes. An agent a caller starts after
// the stops stays live through the sweep, so step 2 sends the follow back to
// step 1, which stops it. One started after the sweep makes the install
// refuse with agents_live; step 5 sends the follow through steps 1 and 2 to a
// passing install. An operator who says no, and a shell agent-director
// started, stop the follow with nothing changed.
func TestAdviceFollow_J47_UpgradeSkill(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and installs v0.17.3")
	}
	// setup is a v0.17.3 home whose store holds row-ended and, with dead set,
	// row-dead: live, its recorded agent gone and its session with it.
	setup := func(t *testing.T, dead bool) (*crossingCase, *j47Tmux) {
		t.Helper()
		c := newCrossingCase(t)
		x := newJ47Tmux(t, c.h)
		rows := crossingLiveRowSQL("row-ended", "ended")
		if dead {
			rows += crossingLiveRowSQL("row-dead", "working")
		}
		c.h.Sqlite(c.db, rows)
		return c, x
	}
	rowStates := func(c *crossingCase) string {
		return c.h.Sqlite(c.db, "SELECT instance_id, state FROM spawns ORDER BY instance_id;", "-readonly")
	}
	// yes is an operator who confirms, and knows of no agent still running.
	yes := func(q string) bool { return q != askStillRuns }
	// CR-HH-1: follow the documented directory, flag and field spellings
	// against the shared v0.11.1 build, before the one-time directory move.
	t.Run("old directory get fallback", func(t *testing.T) {
		h := newMoveHome(t)
		// b.ort: only setup uses the Host Shim.
		r := genuineRelease(t, "v0.11.1")
		setup, old := *h, *h.S
		old.Install = r.Install
		setup.S, setup.Pair, setup.Flags = &old, r.Pair, opsOriginalFlags(h.Flags)
		if res := moveRunReleaseSetup(t, h, setup.command(), movePair{}); res.Code != 0 {
			t.Fatalf("old install setup: exit %d: %s", res.Code, res.Stderr)
		}
		c := &crossingCase{h: h, db: filepath.Join(h.Old, "state.db")}
		x := newJ47Tmux(t, h)
		f := newUpgradeFollow(t, c, x, true, yes)
		f.oldDirectory = true
		s := f.stepOne()
		f.list(s.Block("agent-director list --state")) // create the old release's own store
		pane, pid, start := x.agent(t, "ad-live-working")
		h.Sqlite(c.db, moveLiveRow("working")+fmt.Sprintf("UPDATE spawns SET pid=%d, proc_starttime='%s', pane_id='%s', pane_pid=%d, pane_starttime='%s' WHERE claude_instance_id='live-working';", pid, start, pane, pid, start))
		rows, none := f.list(s.Block("agent-director list --state"))
		if none || len(rows) != 1 || rows[0].ID != "live-working" {
			t.Fatalf("old list ids %+v; want live-working from claude_instance_id", rows)
		}
		f.readSessions(s, rows)
		want := map[string]string{"live-working": "ad-live-working"}
		if !reflect.DeepEqual(f.sessions, want) || !f.agentRuns(s, "live-working") {
			t.Fatalf("old Full Row session names %v; want %v with its agent running", f.sessions, want)
		}
		wantCommands := []string{
			"~/.agent-director/bin/agent-director get-many 'live-working'",
			"~/.agent-director/bin/agent-director get --claude-instance-id 'live-working'",
		}
		if !reflect.DeepEqual(f.sessionCommands, wantCommands) {
			t.Errorf("old Full Row commands %q; want %q", f.sessionCommands, wantCommands)
		}
		t.Logf("v0.11.1 get fallback: live-working tmux_session_name=%s", f.sessions["live-working"])
	})
	// b.5pb r2: launch environment in a tmux server's argv is not a
	// running serve. A real executable named agent-director still stops us.
	for _, tc := range []struct {
		name                string
		realServe, darwinPS bool
	}{
		{name: "serve mention in tmux argv"},
		{name: "serve executable", realServe: true},
		{name: "serve darwin argv0 spoof", darwinPS: true},
		{name: "serve darwin renamed argv0", realServe: true, darwinPS: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, x := setup(t, false)
			var process *moveProc
			program, argv0 := "cat", "agent-director"
			if tc.realServe {
				binary := filepath.Join(t.TempDir(), "program path", "agent-director")
				c.h.Copy(c.h.S.OldBinary, binary, 0o700)
				command := exec.Command(binary, "serve")
				program, argv0 = "agent-director", binary
				if tc.darwinPS {
					argv0 = "server-alias"
					command.Args[0] = argv0
				}
				process = c.h.startProc(command, "", "ready")
			} else if tc.darwinPS {
				// b.5pb r3: the real image is cat, with argv exactly
				// [agent-director, serve]. The file serves as its stdin.
				c.h.Link("/dev/stdin", filepath.Join(c.h.Root, "serve"))
				command := exec.Command("/bin/cat", "serve")
				command.Args[0], command.Dir = argv0, c.h.Root
				process = c.h.startProc(command, "ready\n", "ready")
			} else {
				process = c.h.startProc(exec.Command(c.h.S.Bash, "-c",
					`echo ready; IFS= read -r done`,
					"tmux: server AGENT_DIRECTOR_INSTANCE_ID=worker AGENT_DIRECTOR_AGENT=codex agent-director serve"), "", "ready")
			}
			start, alive, known := probe.NewProcChecker().StartTime(process.Pid)
			if !alive || !known {
				t.Fatal("process identity unavailable after readiness")
			}
			f := newUpgradeFollow(t, c, x, true, yes)
			if tc.darwinPS {
				// Model Apple's comm=argv[0] and ucomm=p_comm. Other
				// ps operations still run the real Linux ps. This tests
				// field selection, not native Darwin's implementation.
				c.h.WrapTool("ps", fmt.Sprintf(`case "$*" in
  '-A -o pid= -o comm=') printf '%%s %%s\n' %d %s; exit 0 ;;
  '-p %d -o args=') printf '%%s serve\n' %s; exit 0 ;;
  '-A -o pid= -o ucomm= -o args='|'-Aww -o pid= -o ucomm= -o args=') printf '%%s %%s %%s serve\n' %d %s %s; exit 0 ;;
esac`, process.Pid, moveQuote(argv0), process.Pid, moveQuote(argv0),
					process.Pid, moveQuote(program), moveQuote(argv0)))
				f.must("export PATH=" + moveQuote(c.h.Tools+":"+c.h.S.Toolbox))
			}
			next := f.step1()
			want := toStep3 // setup has no live row
			if tc.realServe {
				want = stopHere
			}
			if next != want {
				t.Errorf("step 1 reached %v; want %v (notices %q)", next, want, f.notices)
			}
			if len(f.stopped) != 0 || len(f.installs) != 0 {
				t.Error("step 1 stopped rows or installed")
			}
			if tc.realServe && len(f.holderChecks) != 0 {
				t.Errorf("serve guard missed the real server; reached %d holder checks", len(f.holderChecks))
			}
			if !tc.realServe && f.earlySchema && len(f.holderChecks) != 1 {
				t.Errorf("argv-only process prevented holder check: %v", f.notices)
			}
			if got, alive, known := probe.NewProcChecker().StartTime(process.Pid); !alive || !known || got != start {
				t.Error("step 1 stopped or replaced the process")
			}
		})
	}
	// b.5pb review r1: an empty failed download must not become an empty
	// successful Bash script, at either holder-check boundary.
	for _, failedAt := range []int{1, 2} {
		t.Run(fmt.Sprintf("failed fetch at check %d", failedAt), func(t *testing.T) {
			c, x := setup(t, false)
			if failedAt == 1 {
				x.liveAgent(t, c, "row-live")
			}
			f := newUpgradeFollow(t, c, x, true, yes)
			f.failFetch = failedAt
			rows := rowStates(c)
			f.list(f.stepOne().Block("agent-director list --state"))
			before := c.h.PhysicalSnapshot()
			if f.run() {
				t.Error("upgrade continued after an empty failed installer download")
			}
			if len(f.stopped) != 0 || len(f.installs) != 0 || len(f.installCommands) != 0 {
				t.Errorf("failed fetch stopped rows %v and ran %d installs; want neither", f.stopped, len(f.installs))
			}
			if failedAt == 1 {
				if err := x.command("has-session", "-t", "=ad-row-live").Run(); err != nil {
					t.Errorf("failed first fetch ended the live agent: %v", err)
				}
			}
			assertRefusedUnchanged(t, c.h, before, ".config/agent-director")
			if got := rowStates(c); got != rows {
				t.Errorf("failed fetch changed rows from %q to %q", rows, got)
			}
			if len(f.holderChecks) != failedAt || f.fetches != failedAt {
				t.Errorf("ran %d checks and %d fetches; want %d before stopping", len(f.holderChecks), f.fetches, failedAt)
			}
			if len(f.holderChecks) < failedAt {
				t.Fatal("the failing holder-check download was not attempted")
			}
			res := f.holderChecks[failedAt-1]
			if res.Code != 22 || res.Stdout != "" || res.Stderr != "injected installer download failure\n" {
				t.Errorf("failed fetch result %+v; want exit 22, no stdout and the fetch error", res)
			}
			if !reflect.DeepEqual(f.notices, []string{res.Stdout + res.Stderr}) {
				t.Errorf("fetch error was not relayed to the operator: %q", f.notices)
			}
		})
	}
	// b.5pb: holders must refuse before the first stop and again after the
	// sweep, before installation. The holder is an ordinary process, not a
	// serve, so step 1's existing ps check cannot find it.
	for _, late := range []bool{false, true} {
		name := "holder before stops"
		if late {
			name = "holder after sweep"
		}
		t.Run(name, func(t *testing.T) {
			c, x := setup(t, false)
			x.liveAgent(t, c, "row-live")
			f := newUpgradeFollow(t, c, x, true, yes)
			if late {
				if next := f.step1(); next != toStep2 || !f.step2() {
					t.Fatalf("clear step 1 and sweep did not reach step 3: %v", next)
				}
			}
			// Keep the schema result for the install's cutover decision.
			f.readSchema()
			holder := c.h.startProc(exec.Command(c.h.S.Bash, "-c",
				`exec 3<"$1" || exit 1; echo ready; IFS= read -r done`, "holder", c.db), "", "ready")
			start, alive, known := probe.NewProcChecker().StartTime(holder.Pid)
			if !alive || !known {
				t.Fatal("holder identity unavailable after readiness")
			}
			rows := rowStates(c)
			// Close the installed list's writable SQLite connection before
			// snapshotting, so its later list leaves no sidecars in the snapshot.
			f.list(f.stepOne().Block("agent-director list --state"))
			before := c.h.PhysicalSnapshot()
			if late {
				if f.checkHolders(docSection(t, upgradeSkill, "3. Install")) {
					t.Error("step 3 allowed installation with a store holder started after step 1")
				}
			} else {
				if next := f.step1(); next != stopHere {
					t.Errorf("step 1 went to %v with a store holder; want stop before any row is stopped", next)
				}
				if len(f.stopped) != 0 {
					t.Errorf("step 1 stopped rows %v before finding the store holder", f.stopped)
				}
				if err := x.command("has-session", "-t", "=ad-row-live").Run(); err != nil {
					t.Errorf("step 1 ended row-live's session: %v", err)
				}
			}
			if len(f.installs) != 0 || len(f.installCommands) != 0 {
				t.Error("holder refusal reached installation")
			}
			if late {
				assertRefusedUnchanged(t, c.h, before)
			} else {
				// Step 1's mandated list creates and removes SQLite
				// sidecars, changing only the install directory's metadata.
				// All files (DB and sidecars included) still compare exactly.
				assertRefusedUnchanged(t, c.h, before, ".config/agent-director")
			}
			if got := rowStates(c); got != rows {
				t.Errorf("holder refusal changed rows from %q to %q", rows, got)
			}
			if got, alive, known := probe.NewProcChecker().StartTime(holder.Pid); !alive || !known || got != start {
				t.Error("holder check stopped or replaced the holder")
			}
			wantChecks := 1
			if late {
				wantChecks = 2
			}
			if len(f.holderChecks) != wantChecks {
				t.Fatalf("ran --check-holders %d times; want %d", len(f.holderChecks), wantChecks)
			}
			res := f.holderChecks[wantChecks-1]
			if res.Code != 5 {
				t.Fatalf("holder check exit %d; want 5:\n%s\n%s", res.Code, res.Stdout, res.Stderr)
			}
			env := opsLastEnvelope(t, res, "ErrJournalMigrationRefused")
			if env.Details.Refusal["reason"] != "old_or_unverified_mutators" {
				t.Errorf("holder refusal: %+v", env.Details.Refusal)
			}
			processes, _ := env.Details.Refusal["processes"].([]any)
			found := false
			for _, p := range processes {
				process, _ := p.(map[string]any)
				found = found || process["pid"] == float64(holder.Pid)
			}
			if !found {
				t.Errorf("refusal did not name holder pid %d: %+v", holder.Pid, processes)
			}
			if !reflect.DeepEqual(f.notices, []string{res.Stdout + res.Stderr}) {
				t.Errorf("operator was not shown the complete refusal: %q", f.notices)
			}
			if late && f.holderChecks[0].Code != 0 {
				t.Errorf("step 1 refused before the holder started: %+v", f.holderChecks[0])
			}
		})
	}
	// b.3k7: execute the skill's resume commands rather than assuming that
	// bringing back each row also brings back its recorded family.
	for _, name := range []string{"two-level family survives", "publication recovery restarts family", "missing parent", "ended parent", "parent resume fails"} {
		t.Run(name, func(t *testing.T) {
			c, x := setup(t, false)
			parent, child := "z-parent-"+uuid.NewString(), "a-child-"+uuid.NewString()
			wholeFamily := name == "two-level family survives" || name == "publication recovery restarts family"
			if wholeFamily || name == "parent resume fails" {
				x.liveAgent(t, c, parent)
			} else {
				c.h.Sqlite(c.db, crossingLiveRowSQL(parent, "ended"))
			}
			x.liveAgent(t, c, child)
			c.h.Sqlite(c.db, "UPDATE spawns SET parent_id = '"+parent+"' WHERE instance_id = '"+child+"';")
			for _, id := range []string{parent, child} {
				c.h.Sqlite(c.db, "UPDATE spawns SET session_id = 'sess-"+id+"' WHERE instance_id = '"+id+"';")
				c.h.Write(filepath.Join(c.h.Home, ".claude", "projects", "-tmp", "sess-"+id+".jsonl"),
					`{"type":"summary","sessionId":"sess-`+id+`"}`+"\n", 0o600)
			}
			var publication *cutoverFixture
			if name == "publication recovery restarts family" {
				publication = newOutcomeFixture(t, c.h, "publish-version")
				c.h.Write(publication.After, "printf '{lost-publication-result' >"+moveQuote(publication.Output)+"\nrm -- "+moveQuote(publication.After)+"\n", 0600)
			}
			f := newUpgradeFollow(t, c, x, true, yes)
			if publication != nil {
				f.must("export SCHED_TEST_DELEGATE=" + moveQuote(c.h.Env["SCHED_TEST_DELEGATE"]) + " SCHED_TEST_DELEGATE_EXEC=1")
			}
			if !f.run() {
				t.Fatal("the follow stopped before verification")
			}
			if publication != nil && (len(f.installs) != 1 || f.installs[0].Code != 5 || f.journalVerifications != 1 || !f.crossing) {
				t.Fatalf("publication recovery lost original exempt context: installs=%+v verification=%d crossing=%v", f.installs, f.journalVerifications, f.crossing)
			}
			// The installer uses the toolbox's Claude for its version and MCP
			// probes. Only the resume launches need the sleeping stand-in.
			claude := c.h.WriteTool("claude", "if [ \"${1:-}\" = --version ]; then echo '"+launchClaudeVersion+"'; exit 0; fi\nexec sleep 600")
			c.h.Write(filepath.Join(c.h.New, "config.toml"), "[launch]\nclaude_path = "+strconv.Quote(claude)+"\n", 0o600)
			if name == "missing parent" {
				// Fixture change: the recorded parent disappears after step 4.
				c.h.Sqlite(c.db, "DELETE FROM spawns WHERE instance_id = '"+parent+"';")
			}
			if name == "parent resume fails" {
				// b.3k7 review round 1: lose the parent's recorded transcript
				// after both rows stop, so its resume fails before launch.
				transcript := filepath.Join(c.h.Home, ".claude", "projects", "-tmp", "sess-"+parent+".jsonl")
				c.h.Sqlite(c.db, "UPDATE spawns SET jsonl_path = '"+transcript+"' WHERE instance_id = '"+parent+"';")
				if err := os.Remove(transcript); err != nil {
					t.Fatal(err)
				}
			}
			f.step6()
			wantParent := parent
			if name == "missing parent" {
				wantParent = ""
			}
			if got := c.h.Sqlite(c.db, "SELECT state, COALESCE(parent_id, '') FROM spawns WHERE instance_id = '"+child+"';", "-readonly"); got != "pending|"+wantParent+"\n" {
				t.Errorf("child state|parent_id = %q; want %q", got, "pending|"+wantParent+"\n")
			}
			wantOrder := []string{child}
			if wholeFamily {
				wantOrder = []string{parent, child}
				if got := c.h.Sqlite(c.db, "SELECT state, COALESCE(parent_id, '') FROM spawns WHERE instance_id = '"+parent+"';", "-readonly"); got != "pending|\n" {
					t.Errorf("root state|parent_id = %q; want pending with no parent", got)
				}
			}
			if !reflect.DeepEqual(f.resumed, wantOrder) {
				t.Errorf("resume order = %q; want %q", f.resumed, wantOrder)
			}
			if name == "parent resume fails" {
				var attempts []string
				for _, attempt := range f.resumeAttempts {
					attempts = append(attempts, attempt.ID)
				}
				if want := []string{parent, child}; !reflect.DeepEqual(attempts, want) {
					t.Fatalf("resume attempts = %q; want %q (no parent retry)", attempts, want)
				}
				failure := f.resumeAttempts[0]
				var envelope struct {
					Name string `json:"err_name"`
				}
				if err := json.Unmarshal([]byte(failure.Result.Stdout+failure.Result.Stderr), &envelope); failure.Result.Code == 0 || err != nil || envelope.Name != "ErrJsonlMissing" {
					t.Fatalf("parent resume: %+v; want ErrJsonlMissing before launch (%v)", failure.Result, err)
				}
				if got := c.h.Sqlite(c.db, "SELECT state, COALESCE(parent_id, '') FROM spawns WHERE instance_id = '"+parent+"';", "-readonly"); got != "missing|\n" {
					t.Errorf("failed parent state|parent_id = %q; want missing with no parent", got)
				}
				if err := x.command("has-session", "-t", "=ad-"+parent).Run(); err == nil {
					t.Error("the failed parent resume launched a session")
				}
			}
			if !wholeFamily {
				want := child + "'s parent " + parent + " is not running; its parent link was restored."
				if name == "missing parent" {
					want = child + "'s parent " + parent + " no longer has a row; it will resume with no parent."
				}
				if name == "parent resume fails" {
					failure := f.resumeAttempts[0]
					want = fmt.Sprintf("%s's parent %s resume failed; its parent link was restored.\ncommand: %s\nexit: %d\nstdout: %s\nstderr: %s\nparent state from get: missing",
						child, parent, failure.Command, failure.Result.Code, failure.Result.Stdout, failure.Result.Stderr)
				}
				if !reflect.DeepEqual(f.notices, []string{want}) {
					t.Errorf("operator advice %q; want %q", f.notices, []string{want})
				}
			} else if len(f.notices) != 0 {
				t.Errorf("live family produced operator advice %q", f.notices)
			}
			// Per-command parent context must leave the operator's shell bare.
			if got := f.must(f.stepOne().Block("AGENT_DIRECTOR_INSTANCE_ID")).Stdout; got != "" {
				t.Errorf("step 1's guard after the resumes: %q", got)
			}
		})
	}
	// Pre-release-shaped rows: the shared seeder deliberately omits
	// template_name. This is a resume fixture, not a migration claim;
	// TestMigrationExemptCoreHop owns actual upgrade-to-NULL evidence.
	t.Run("legacy coverage resumes", func(t *testing.T) {
		h := newMoveHome(t)
		moveMustInstall(t, h)
		c := &crossingCase{h: h, db: filepath.Join(h.New, "state.db")}
		x := newJ47Tmux(t, h)
		standin := "if [ \"${1:-}\" = --version ]; then echo '" + launchClaudeVersion + "'; exit 0; fi\nexec sleep 600"
		claude := h.WriteTool("claude", standin)
		codex := h.WriteTool("codex", standin)
		h.Write(filepath.Join(h.New, "config.toml"), "[launch]\nclaude_path = "+strconv.Quote(claude)+"\ncodex_path = "+strconv.Quote(codex)+"\n", 0o600)
		parent := "z-typed-" + uuid.NewString()
		rows := []struct {
			id, agent, coverage, parent, flag string
		}{
			{parent, "claude", "not_covered", "", " --delivery typed"},
			{"a-covered-" + uuid.NewString(), "claude", "covered", parent, " --delivery busy_send"},
			{"b-codex-" + uuid.NewString(), "codex", "not_covered", parent, ""},
		}
		f := newUpgradeFollow(t, c, x, true, yes)
		for _, row := range rows {
			transcript := filepath.Join(h.Home, "transcripts", row.id+".jsonl")
			h.Write(transcript, "{}\n", 0o600)
			_, err := apitest.SeedSpawn(c.db, row.id, "ended", h.Root, "off", "sess-"+row.id, false,
				apitest.WithAgent(row.agent), apitest.WithJsonlPath(transcript),
				apitest.WithTmuxSessionName("ad-"+row.id),
				apitest.WithTmuxSocket(filepath.Join(x.dir, fmt.Sprintf("tmux-%d", os.Getuid()), "default")))
			if err != nil {
				t.Fatal(err)
			}
			if row.coverage == "not_covered" {
				if err := apitest.SeedBusySendCoverage(c.db, row.id, store.BusySendNotCovered, store.BusySendNotCovered); err != nil {
					t.Fatal(err)
				}
			}
			if row.parent != "" {
				if err := apitest.SeedParentChild(c.db, row.parent, row.id); err != nil {
					t.Fatal(err)
				}
			}
			f.stopped[row.id] = row.parent
		}
		if got := h.Sqlite(c.db, "SELECT count(*) FROM spawns WHERE template_name IS NOT NULL;", "-readonly"); got != "0\n" {
			t.Fatalf("legacy fixtures unexpectedly record Templates: %q", got)
		}
		f.step6()
		wantOrder := []string{rows[0].id, rows[1].id, rows[2].id}
		if !reflect.DeepEqual(f.resumed, wantOrder) || len(f.resumeAttempts) != len(rows) {
			t.Fatalf("resumes = %q, attempts %+v; want %q", f.resumed, f.resumeAttempts, wantOrder)
		}
		s := docSection(t, upgradeSkill, "6. Resume the agents")
		commands := strings.Split(s.Block("resume --instance-id"), "\n")
		for i, row := range rows {
			command := s.Fill(commands[0], "<id>", row.id)
			if row.parent != "" {
				command = s.Fill(commands[1], "<id>", row.id, "<parent>", row.parent)
			}
			if got := f.resumeAttempts[i].Command; got != command+row.flag {
				t.Errorf("resume command = %q; want %q", got, command+row.flag)
			}
			out := f.must(s.Fill(s.Block("get --instance-id <id>"), "<id>", row.id))
			var got struct {
				Coverage string `json:"busy_send"`
			}
			if err := json.Unmarshal([]byte(out.Stdout), &got); err != nil || got.Coverage != row.coverage {
				t.Errorf("resume switched coverage: %+v (%v), want %s", out, err, row.coverage)
			}
			// A real labelled session and live pane process confirm launch;
			// neither absence of a refusal nor an empty input journal suffices.
			panes, err := x.command("list-panes", "-t", "=ad-"+row.id, "-F", "#{pane_pid}").Output()
			if err != nil || len(strings.Fields(string(panes))) != 1 {
				t.Fatalf("resumed pane for %s: %q (%v)", row.id, panes, err)
			}
			f.must("ps -p " + strings.TrimSpace(string(panes)))
		}
		if got := f.must(f.stepOne().Block("AGENT_DIRECTOR_INSTANCE_ID")).Stdout; got != "" {
			t.Errorf("step 6 exported a parent into the operator shell: %q", got)
		}
	})
	// passed checks a follow that ended with one passing install.
	passed := func(t *testing.T, c *crossingCase, f *upgradeFollow, ok bool, installs int, asked []string, marked [][]string, rows string) {
		t.Helper()
		if !ok {
			t.Fatal("the follow stopped before the install")
		}
		if !reflect.DeepEqual(f.asked, asked) {
			t.Errorf("operator asked %q; want %q", f.asked, asked)
		}
		if !reflect.DeepEqual(f.marked, marked) {
			t.Errorf("find-missing marked %q; want %q", f.marked, marked)
		}
		if len(f.installs) != installs {
			t.Fatalf("%d installs; want %d", len(f.installs), installs)
		}
		if f.journalVerifications != 1 {
			t.Errorf("crossing follow ran migrate-journal %d times; want once", f.journalVerifications)
		}
		if f.earlySchema {
			if len(f.holderChecks) < 2 {
				t.Fatalf("crossing upgrade ran %d holder checks; want checks before stops and install", len(f.holderChecks))
			}
			for _, command := range append(f.holderCommands[len(f.holderCommands)-2:], f.installCommands[len(f.installCommands)-1]) {
				if _, flags, ok := strings.Cut(command, "--journal-maintenance-window"); !ok || "--journal-maintenance-window"+flags != f.journalArgs {
					t.Errorf("check/install did not reuse journal flags %q: %s", f.journalArgs, command)
				}
			}
		}
		c.assertCrossed(t, f.installs[len(f.installs)-1], f.backup)
		if got := rowStates(c); got != rows {
			t.Errorf("rows after the upgrade:\n%s\nwant:\n%s", got, rows)
		}
	}

	// b.2m7: a store already past the cutover needs no journal work.
	t.Run("already past cutover", func(t *testing.T) {
		h := newMoveHome(t)
		if res := h.Install(); res.Code != 0 {
			t.Fatalf("fresh install: exit %d: %s", res.Code, res.Stderr)
		}
		c := &crossingCase{h: h, db: filepath.Join(h.New, "state.db")}
		before := moveUserVersion(t, h, c.db)
		if version, err := strconv.Atoi(before); err != nil || version < 16 {
			t.Fatalf("fresh store version %q is not past the cutover: %v", before, err)
		}
		f := newUpgradeFollow(t, c, newJ47Tmux(t, h), true, yes)
		if !f.run() {
			t.Fatal("the follow stopped before the install")
		}
		if want := []string{askStop}; !reflect.DeepEqual(f.asked, want) {
			t.Errorf("non-crossing operator asked %q; want %q", f.asked, want)
		}
		if len(f.installs) != 1 || f.installs[0].Code != 0 {
			t.Fatalf("non-crossing installs: %+v; want one successful install", f.installs)
		}
		for _, command := range f.installCommands {
			if strings.Contains(command, "--journal-") {
				t.Errorf("non-crossing install passed journal flags: %s", command)
			}
		}
		if f.journalVerifications != 0 {
			t.Errorf("non-crossing follow ran migrate-journal %d times; want none", f.journalVerifications)
		}
		if len(f.holderChecks) != 0 || len(f.holderCommands) != 0 {
			t.Errorf("non-crossing upgrade ran --check-holders: %q", f.holderCommands)
		}
		if backups, err := filepath.Glob(filepath.Join(h.Root, "backup-*")); err != nil || len(backups) != 0 {
			t.Errorf("non-crossing follow made backup directories %q: %v", backups, err)
		}
		if after := moveUserVersion(t, h, c.db); after != before {
			t.Errorf("store version changed from %s to %s", before, after)
		}
		// b.qzj: this build supports get-many. Follow the new blocks on
		// live rows, splitting at the installed config's cap.
		x := newJ47Tmux(t, h)
		want := map[string]string{"row-one": "ad-row-one", "row-two": "ad-row-two"}
		for id := range want {
			x.liveAgent(t, c, id)
		}
		h.Write(filepath.Join(h.New, "config.toml"), "[get_many]\nid_cap = 1\n", 0o600)
		live := newUpgradeFollow(t, c, x, true, yes)
		s := live.stepOne()
		rows, none := live.list(s.Block("agent-director list --state"))
		if none || len(rows) != len(want) {
			t.Fatalf("live list rows %+v; want %d", rows, len(want))
		}
		live.readSessions(s, rows)
		if !reflect.DeepEqual(live.sessions, want) {
			t.Fatalf("Full Row session names %v; want %v", live.sessions, want)
		}
		if len(live.sessionCommands) != len(want) {
			t.Fatalf("Full Row commands %q; want one get-many per ID (id_cap = 1)", live.sessionCommands)
		}
		for i, row := range rows {
			command := s.Fill(s.Block("agent-director get-many"), "<ids>", moveQuote(row.ID))
			if live.sessionCommands[i] != command || !live.agentRuns(s, row.ID) {
				t.Errorf("row %s: command %q; want %q and a running agent", row.ID, live.sessionCommands[i], command)
			}
			t.Logf("get-many: %s tmux_session_name=%s", row.ID, live.sessions[row.ID])
		}
	})

	// b.2m7 review round 1: follow configured paths from outside the install
	// directory, including relative, HOME-relative and empty values.
	t.Run("configured store", func(t *testing.T) {
		for _, tc := range []struct{ name, value string }{
			{"relative", "custom.db"},
			{"home relative", "~/.config/agent-director/custom.db"},
			{"empty", ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				c, x := setup(t, false)
				if tc.value != "" {
					custom := filepath.Join(c.h.New, "custom.db")
					c.h.Sqlite(c.db, ".backup "+moveQuote(custom))
					c.db = custom
				}
				c.h.Write(filepath.Join(c.h.New, "config.toml"), "[store]\ndb_path = "+strconv.Quote(tc.value)+"\n", 0o600)
				f := newUpgradeFollow(t, c, x, true, yes)
				if cwd := strings.TrimSpace(f.must("pwd").Stdout); cwd == c.h.New {
					t.Fatal("the follower must run outside the install directory")
				}
				f.readSchema()
				if !f.crossing || f.store != c.db {
					t.Fatalf("configured store %q resolved to %q, crossing=%t; want %q and crossing=true", tc.value, f.store, f.crossing, c.db)
				}
				passed(t, c, f, f.run(), 1, []string{askStop, askWindow, askVerify}, nil, "row-ended|ended\n")
			})
		}
	})

	t.Run("gone agent swept", func(t *testing.T) {
		c, x := setup(t, true)
		f := newUpgradeFollow(t, c, x, true, yes)
		passed(t, c, f, f.run(), 1, []string{askStillRuns, askStop, askWindow, askVerify},
			[][]string{{"row-dead"}}, "row-dead|missing\nrow-ended|ended\n")
	})

	t.Run("no live row", func(t *testing.T) {
		c, x := setup(t, false)
		f := newUpgradeFollow(t, c, x, true, yes)
		passed(t, c, f, f.run(), 1, []string{askStop, askWindow, askVerify}, nil, "row-ended|ended\n")
	})

	t.Run("another tmux server", func(t *testing.T) {
		c, x := setup(t, true)
		x.liveAgent(t, c, "row-live")
		// The operator knows row-live's agent runs.
		f := newUpgradeFollow(t, c, x, false, func(string) bool { return true })
		passed(t, c, f, f.run(), 1, []string{askStillRuns, askStop, askWindow, askVerify},
			[][]string{{"row-dead", "row-live"}}, "row-dead|missing\nrow-ended|ended\nrow-live|missing\n")
		if got := f.sessions["row-live"]; got != "ad-row-live" {
			t.Errorf("fallback get session %q; want ad-row-live", got)
		}
		var fallbackReads int
		for _, command := range f.sessionCommands {
			if strings.Contains(command, " get --instance-id ") {
				fallbackReads++
			}
		}
		if fallbackReads == 0 {
			t.Errorf("v0.17.3 follow never used get fallback: %q", f.sessionCommands)
		}
		if f.steps1 != 2 {
			t.Errorf("step 1 ran %d times; want the failed check, then step 1 again", f.steps1)
		}
		if err := x.command("has-session", "-t", "=ad-row-live").Run(); err == nil {
			t.Error("row-live's session is still there after its kill")
		}
	})

	t.Run("agent still running after the stops", func(t *testing.T) {
		c, x := setup(t, true)
		f := newUpgradeFollow(t, c, x, true, yes)
		f.afterStop = func() { x.liveAgent(t, c, "row-live") }
		// Three sweeps leave row-live live, so step 1 again sees its session
		// and stops it, and the next sweep marks it.
		ok := f.run()
		asked := []string{askStillRuns, askStop, askStop, askWindow, askVerify}
		if f.earlySchema {
			asked = []string{askStillRuns, askStop, askWindow, askStop, askWindow, askVerify}
		}
		passed(t, c, f, ok, 1, asked,
			[][]string{{"row-dead"}, {}, {}, {"row-live"}}, "row-dead|missing\nrow-ended|ended\nrow-live|missing\n")
		if err := x.command("has-session", "-t", "=ad-row-live").Run(); err == nil {
			t.Error("row-live's session is still there after its kill")
		}
	})

	t.Run("agent started after the sweep", func(t *testing.T) {
		c, x := setup(t, true)
		f := newUpgradeFollow(t, c, x, true, yes)
		f.afterSweep = func() { x.liveAgent(t, c, "row-live") }
		passed(t, c, f, f.run(), 2, []string{askStillRuns, askStop, askWindow, askStop, askWindow, askVerify},
			[][]string{{"row-dead"}, {"row-live"}}, "row-dead|missing\nrow-ended|ended\nrow-live|missing\n")
		if f.installs[0].Code != 5 || f.steps1 != 2 {
			t.Errorf("the first install exit %d, step 1 run %d times; want the refusal, then step 1 again", f.installs[0].Code, f.steps1)
		}
		if err := x.command("has-session", "-t", "=ad-row-live").Run(); err == nil {
			t.Error("row-live's session is still there after its kill")
		}
	})

	t.Run("operator says no", func(t *testing.T) {
		c, x := setup(t, true)
		before, rows := c.h.Snapshot(), rowStates(c)
		f := newUpgradeFollow(t, c, x, true, func(string) bool { return false })
		if f.run() {
			t.Fatal("the follow went on after the operator said no")
		}
		if want := []string{askStillRuns, askStop}; !reflect.DeepEqual(f.asked, want) || len(f.marked) != 0 || len(f.installs) != 0 {
			t.Errorf("asked %q, %d sweeps, %d installs; want %q and nothing run after it", f.asked, len(f.marked), len(f.installs), want)
		}
		if d := moveDiff(before, c.h.Snapshot()); d != "" {
			t.Errorf("the home changed:\n%s", d)
		}
		if got := rowStates(c); got != rows {
			t.Errorf("rows %q; want %q", got, rows)
		}
	})

	t.Run("started by agent-director", func(t *testing.T) {
		c, x := setup(t, true)
		before := c.h.PhysicalSnapshot()
		f := newUpgradeFollow(t, c, x, true, yes)
		f.must("export AGENT_DIRECTOR_INSTANCE_ID=parent-agent")
		if f.run() {
			t.Fatal("a shell agent-director started went on with the upgrade")
		}
		// The two exports and step 1's check, and nothing after it.
		if f.sh.n != 3 || len(f.asked) != 0 {
			t.Errorf("%d shell commands, operator asked %q; want only step 1's check", f.sh.n, f.asked)
		}
		if d := moveDiff(before, c.h.PhysicalSnapshot()); d != "" {
			t.Errorf("the home changed:\n%s", d)
		}
	})
}
