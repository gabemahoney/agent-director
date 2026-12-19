package spawn

import (
	"bytes"
	"database/sql"
	"errors"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/testsupport/codexfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/sqlitelockfix"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/google/uuid"
)

// Only the environment capability is isolated here; store and configuration
// decisions use real files. tmux and test/realtmux own transport/composition.
type goalCheckFixture struct {
	root, home, path string
	in               CodexGoalInput
	client           CodexGoalEnvironment
	configReads      []string
}

type goalCheckEnvironment struct{ err error }

func (e goalCheckEnvironment) LaunchEnvironment(_ string, _ []string, extra map[string]string, _ []string) (map[string]string, error) {
	return maps.Clone(extra), e.err
}

func newGoalCheckFixture(t *testing.T, status string) *goalCheckFixture {
	t.Helper()
	f := &goalCheckFixture{root: t.TempDir()}
	f.home = filepath.Join(f.root, "home", ".codex")
	f.in = CodexGoalInput{
		ExtraEnv: map[string]string{"HOME": filepath.Dir(f.home)},
		CWD:      filepath.Join(f.root, "work"), SessionID: uuid.NewString(),
		Socket:    filepath.Join(f.root, "launch.sock"),
		ClientEnv: []string{"HOME=/synthetic-client"},
	}
	if err := os.MkdirAll(f.in.CWD, 0700); err != nil {
		t.Fatal(err)
	}
	id := f.in.SessionID
	if status == codexfix.NoGoal {
		id, status = uuid.NewString(), "paused"
	}
	var err error
	f.path, err = codexfix.SeedGoalStore(f.home, id, status)
	if err != nil {
		t.Fatal(err)
	}
	f.in.TranscriptPath = codexfix.RolloutPath(t, f.home, f.in.SessionID, true)
	f.client = goalCheckEnvironment{}
	return f
}

func (f *goalCheckFixture) readConfig(path string) ([]byte, error) {
	f.configReads = append(f.configReads, path)
	if strings.HasPrefix(path, "/etc/codex/") {
		path = filepath.Join(f.root, "etc", "codex", filepath.Base(path))
	}
	rel, err := filepath.Rel(f.root, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, os.ErrNotExist // isolate ancestor configuration as well
	}
	return os.ReadFile(path)
}

func goalFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	seedFile(t, path, text)
}

// Corrupt a caller-owned fixture, never duplicate the provider DDL.
func goalSQL(t *testing.T, path, query string, args ...any) {
	t.Helper()
	u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=rw"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

func checkGoalResult(t *testing.T, f *goalCheckFixture, reason, cause string) {
	t.Helper()
	want := CodexGoalResult{Reason: reason, Cause: cause}
	args, env, extra := slices.Clone(f.in.Args), slices.Clone(f.in.ClientEnv), maps.Clone(f.in.ExtraEnv)
	if got := checkCodexResumeGoal(f.client, f.in, f.readConfig); got != want {
		t.Fatalf("goal check = %+v, want %+v", got, want)
	}
	if !reflect.DeepEqual(f.in.Args, args) || !reflect.DeepEqual(f.in.ClientEnv, env) || !reflect.DeepEqual(f.in.ExtraEnv, extra) {
		t.Fatal("goal check mutated its input")
	}
}

func unchangedGoal(t *testing.T, f *goalCheckFixture, reason, cause string) {
	t.Helper()
	before := mustReadFile(t, f.path)
	checkGoalResult(t, f, reason, cause)
	if !bytes.Equal(before, mustReadFile(t, f.path)) {
		t.Fatal("goal check changed the main database bytes")
	}
}

func TestCodexGoalStoreStatuses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		status, reason, cause string
		disabled              bool
	}{
		{"active", "", "goal_active", false},
		{"budget_limited", "", "goal_budget_limited", false},
		{"complete", "", "goal_complete", false},
		{"paused", "resume_goal", "goal_paused", false},
		{"blocked", "resume_goal", "goal_blocked", false},
		{"usage_limited", "resume_goal", "goal_usage_limited", false},
		{codexfix.NoGoal, "", "no_goal", false},
		{"paused", "resume_goal", "goal_paused", true},
	} {
		name := tc.status
		if tc.disabled {
			name += "_disabled"
		}
		t.Run(name, func(t *testing.T) {
			f := newGoalCheckFixture(t, tc.status)
			if tc.status != codexfix.NoGoal {
				other := "paused"
				if tc.reason != "" {
					other = "complete"
				}
				goalSQL(t, f.path, `INSERT INTO thread_goals SELECT ?, goal_id, objective,
					?, token_budget, tokens_used, time_used_seconds, created_at_ms, updated_at_ms + 1000
					FROM thread_goals WHERE thread_id = ?`, uuid.NewString(), other, f.in.SessionID)
			}
			if tc.disabled {
				f.in.Args = CodexRelaunchArgs([]string{"--disable", "goals"})
			}
			if tc.status == "budget_limited" {
				goalSQL(t, f.path, "UPDATE thread_goals SET token_budget = 100, created_at_ms = 1700000000 WHERE thread_id = ?", f.in.SessionID)
			}
			unchangedGoal(t, f, tc.reason, tc.cause)
			// A leaked WAL reader would prevent this real exclusive lock.
			sqlitelockfix.HoldExclusiveQuery(t, f.path, "SELECT count(*) FROM thread_goals")()
		})
	}
}

func TestCodexGoalStoreUncertain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, sql, cause string }{
		{"missing column", "ALTER TABLE thread_goals DROP COLUMN objective", "schema_mismatch"},
		{"extra column", "ALTER TABLE thread_goals ADD COLUMN future TEXT", "schema_mismatch"},
		{"blob objective", "UPDATE thread_goals SET objective = x'736563726574'", "row_undecodable"},
		{"invalid UTF8", "UPDATE thread_goals SET goal_id = CAST(x'ff' AS TEXT)", "row_undecodable"},
		{"text budget", "UPDATE thread_goals SET token_budget = 'synthetic-private-value'", "row_undecodable"},
		{"fractional usage", "UPDATE thread_goals SET tokens_used = 1.5", "row_undecodable"},
		{"text duration", "UPDATE thread_goals SET time_used_seconds = 'bad'", "row_undecodable"},
		{"text timestamp", "UPDATE thread_goals SET updated_at_ms = 'bad'", "row_undecodable"},
		{"timestamp overflow", "UPDATE thread_goals SET created_at_ms = 9223372036854775807", "row_undecodable"},
		{"legacy timestamp overflow", "UPDATE thread_goals SET updated_at_ms = -9223372036854775808", "row_undecodable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newGoalCheckFixture(t, "active")
			goalSQL(t, f.path, tc.sql)
			unchangedGoal(t, f, "resume_goal", tc.cause)
			sqlitelockfix.HoldExclusiveQuery(t, f.path, "SELECT count(*) FROM thread_goals")()
		})
	}
	t.Run("corrupt", func(t *testing.T) {
		f := newGoalCheckFixture(t, "active")
		goalFile(t, f.path, "synthetic-private-objective: not a database")
		unchangedGoal(t, f, "resume_goal", "store_read_failed")
	})
	t.Run("missing", func(t *testing.T) {
		f := newGoalCheckFixture(t, "active")
		if err := os.Remove(f.path); err != nil {
			t.Fatal(err)
		}
		checkGoalResult(t, f, "resume_goal", "store_missing")
		if _, err := os.Stat(f.path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("missing store was created: %v", err)
		}
	})
	t.Run("unreadable", func(t *testing.T) {
		f := newGoalCheckFixture(t, "active")
		before := mustReadFile(t, f.path)
		if err := os.Chmod(f.path, 0000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(f.path, 0600) })
		if _, err := os.ReadFile(f.path); !errors.Is(err, os.ErrPermission) {
			t.Fatalf("permission test requires an unprivileged user; read error = %v", err)
		}
		checkGoalResult(t, f, "resume_goal", "store_read_failed")
		if err := os.Chmod(f.path, 0600); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(before, mustReadFile(t, f.path)) {
			t.Fatal("unreadable store changed")
		}
		sqlitelockfix.HoldExclusiveQuery(t, f.path, "SELECT count(*) FROM thread_goals")()
	})
}

func TestCodexGoalStoreBusy(t *testing.T) {
	t.Parallel()
	f := newGoalCheckFixture(t, "active")
	release := sqlitelockfix.HoldExclusiveQuery(t, f.path, "SELECT count(*) FROM thread_goals")
	before := mustReadFile(t, f.path) // baseline after acquiring the lock
	done := make(chan CodexGoalResult, 1)
	go func() { done <- checkCodexResumeGoal(f.client, f.in, f.readConfig) }()
	// Deadlock guard, not a latency target: deliberately shorter than the AD
	// store's 10-second retry opener. The lock stays held until the result.
	guard := time.NewTimer(3 * time.Second)
	defer guard.Stop()
	select {
	case got := <-done:
		if got != (CodexGoalResult{Reason: "resume_goal", Cause: "store_busy"}) {
			t.Fatalf("busy result = %+v", got)
		}
	case <-guard.C:
		release()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		}
		t.Fatal("goal check waited for a held lock instead of excluding immediately")
	}
	if !bytes.Equal(before, mustReadFile(t, f.path)) {
		t.Fatal("busy read changed main bytes")
	}
	release()
	unchangedGoal(t, f, "", "goal_active")
	sqlitelockfix.HoldExclusiveQuery(t, f.path, "SELECT count(*) FROM thread_goals")()
}

func TestCodexGoalStoreCommittedWAL(t *testing.T) {
	t.Parallel()
	f := newGoalCheckFixture(t, "active")
	unchangedGoal(t, f, "", "goal_active")
	main := mustReadFile(t, f.path)
	closeWriter, err := codexfix.UpdateGoalStatusWAL(f.path, f.in.SessionID, "blocked")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := closeWriter(); err != nil {
			t.Error(err)
		}
	})
	if !bytes.Equal(main, mustReadFile(t, f.path)) {
		t.Fatal("WAL setup changed the checkpointed main file")
	}
	if info, err := os.Stat(f.path + "-wal"); err != nil || info.Size() <= 32 {
		t.Fatalf("committed WAL missing: %v", err)
	}
	unchangedGoal(t, f, "resume_goal", "goal_blocked")
	if !bytes.Equal(main, mustReadFile(t, f.path)) {
		t.Fatal("goal check checkpointed the WAL")
	}
}

func TestCodexGoalLocation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, cause string
		change      func(*testing.T, *goalCheckFixture)
	}{
		{"sqlite environment", "sqlite_home_environment", func(t *testing.T, f *goalCheckFixture) {
			f.in.ExtraEnv["CODEX_SQLITE_HOME"] = " synthetic-private-location "
		}},
		{"config argument", "sqlite_home_argument", func(t *testing.T, f *goalCheckFixture) {
			f.in.Args = CodexRelaunchArgs([]string{"-c", `sqlite_home="synthetic-private-location"`})
		}},
		{"equals config argument", "sqlite_home_argument", func(t *testing.T, f *goalCheckFixture) {
			f.in.Args = CodexRelaunchArgs([]string{`--config=sqlite_home="private"`})
		}},
		{"profile", "profile_selected", func(t *testing.T, f *goalCheckFixture) { f.in.Args = CodexRelaunchArgs([]string{"-pprivate-profile"}) }},
		{"equals profile", "profile_selected", func(t *testing.T, f *goalCheckFixture) {
			f.in.Args = CodexRelaunchArgs([]string{"--profile=private-profile"})
		}},
		{"outside transcript", "transcript_outside_home", func(t *testing.T, f *goalCheckFixture) {
			f.in.TranscriptPath = filepath.Join(f.root, "other.jsonl")
			goalFile(t, f.in.TranscriptPath, "{}")
		}},
		{"sibling sessions", "transcript_outside_home", func(t *testing.T, f *goalCheckFixture) {
			f.in.TranscriptPath = filepath.Join(f.home, "sessions-other", "rollout.jsonl")
			goalFile(t, f.in.TranscriptPath, "{}")
		}},
		{"transcript symlink outside", "transcript_outside_home", func(t *testing.T, f *goalCheckFixture) {
			target := filepath.Join(f.root, "outside.jsonl")
			goalFile(t, target, "{}")
			link := filepath.Join(f.home, "sessions", "link.jsonl")
			if err := os.Symlink(target, link); err != nil {
				t.Fatal(err)
			}
			f.in.TranscriptPath = link
		}},
		{"unknown home", "home_unknown", func(t *testing.T, f *goalCheckFixture) {
			f.in.ExtraEnv["CODEX_HOME"] = filepath.Join(f.root, "missing")
		}},
		{"unknown cd", "folder_unknown", func(t *testing.T, f *goalCheckFixture) { f.in.Args = []string{"-C", "missing"} }},
		{"invalid thread", "thread_invalid", func(t *testing.T, f *goalCheckFixture) { f.in.SessionID = "synthetic-private-value" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newGoalCheckFixture(t, "active") // tempting passing store
			tc.change(t, f)
			unchangedGoal(t, f, "resume_goal", tc.cause)
		})
	}
	for _, location := range []string{"system", "managed", "requirements", "home", "cwd", "ancestor", "absolute cd", "relative cd"} {
		t.Run(location, func(t *testing.T) {
			f := newGoalCheckFixture(t, "active")
			var path string
			switch location {
			case "system":
				path = filepath.Join(f.root, "etc/codex/config.toml")
			case "managed":
				path = filepath.Join(f.root, "etc/codex/managed_config.toml")
			case "requirements":
				path = filepath.Join(f.root, "etc/codex/requirements.toml")
			case "home":
				path = filepath.Join(f.home, "config.toml")
			case "cwd":
				path = filepath.Join(f.in.CWD, ".codex/config.toml")
			case "ancestor":
				path = filepath.Join(f.root, ".codex/config.toml")
			case "absolute cd", "relative cd":
				project := filepath.Join(f.root, "project")
				path = filepath.Join(project, ".codex/config.toml")
				if err := os.MkdirAll(filepath.Join(project, "child"), 0700); err != nil {
					t.Fatal(err)
				}
				if location == "absolute cd" {
					f.in.Args = CodexRelaunchArgs([]string{"--cd=" + filepath.Join(project, "child")})
				} else {
					f.in.Args = CodexRelaunchArgs([]string{"-C", "../project/child"})
				}
			}
			config := "sqlite_home = 'synthetic-private-location'\n"
			if location == "requirements" {
				config = "[nested]\n" + config
			}
			goalFile(t, path, config)
			unchangedGoal(t, f, "resume_goal", "sqlite_home_configuration")
		})
	}
}

func TestCodexGoalConfigurationDecisions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, config, cause string
		unreadable          bool
	}{
		{"comment and value", "# sqlite_home = 'ignored'\nmodel = 'sqlite_home'\n", "goal_active", false},
		{"malformed readable", "model = [synthetic-private-value", "configuration_unparseable", false},
		{"unreadable", "sqlite_home = 'private'\n", "goal_active", true},
		{"absent", "", "goal_active", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newGoalCheckFixture(t, "active")
			f.in.ExtraEnv["CODEX_SQLITE_HOME"] = " \t\n"
			f.in.ExtraEnv["CODEX_HOME"] = "" // explicit empty falls back to HOME
			path := filepath.Join(f.home, "config.toml")
			if tc.config != "" {
				goalFile(t, path, tc.config)
			}
			if tc.unreadable {
				if err := os.Chmod(path, 0000); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(path, 0600) })
				if _, err := os.ReadFile(path); !errors.Is(err, os.ErrPermission) {
					t.Fatalf("need real permission denial: %v", err)
				}
			}
			reason := ""
			if tc.cause != "goal_active" {
				reason = "resume_goal"
			}
			unchangedGoal(t, f, reason, tc.cause)
		})
	}
	t.Run("saved prompt is not an option", func(t *testing.T) {
		f := newGoalCheckFixture(t, "active")
		saved := []string{"--model", "test", "--", "-p", "private", "-c", `sqlite_home="private"`, "-C", "missing"}
		before := slices.Clone(saved)
		f.in.Args = CodexRelaunchArgs(saved)
		unchangedGoal(t, f, "", "goal_active")
		if !slices.Equal(saved, before) {
			t.Fatal("resume filtering changed saved arguments")
		}
	})
}

func TestCodexGoalSelectedHome(t *testing.T) {
	t.Parallel()
	// b.erq P40: never guess a non-absolute provider home, even when that
	// guessed directory contains a valid passing store and matching rollout.
	for _, tc := range []struct {
		name, value, status, reason, cause string
	}{
		{"absolute", "", "paused", "resume_goal", "goal_paused"},
		{"relative", "../selected #?% home", "active", "resume_goal", "home_unknown"},
		{"tilde", "~/.codex", "active", "resume_goal", "home_unknown"},
		{"whitespace", " \t ", "active", "resume_goal", "home_unknown"},
		{"empty", "", "active", "", "goal_active"},
		{"unset", "", "active", "", "goal_active"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newGoalCheckFixture(t, "active")
			old := mustReadFile(t, f.path)
			if tc.name != "empty" && tc.name != "unset" {
				selected := filepath.Join(f.root, "selected #?% home")
				if tc.value != "" {
					selected = filepath.Join(f.in.CWD, tc.value)
				}
				path, err := codexfix.SeedGoalStore(selected, f.in.SessionID, tc.status)
				if err != nil {
					t.Fatal(err)
				}
				f.path = path
				f.in.ExtraEnv["CODEX_HOME"] = selected
				if tc.value != "" {
					f.in.ExtraEnv["CODEX_HOME"] = tc.value
					// Configuration precedes store reading. Refuse before either;
					// unchanged bytes alone would not detect a wrong-store read.
					t.Cleanup(func() {
						if len(f.configReads) != 0 {
							t.Errorf("non-absolute CODEX_HOME read %d configuration files; want none", len(f.configReads))
						}
					})
				}
				f.in.TranscriptPath = codexfix.RolloutPath(t, selected, f.in.SessionID, true)
			} else if tc.name == "empty" {
				f.in.ExtraEnv["CODEX_HOME"] = ""
			}
			// A different --cd cannot make a non-absolute CODEX_HOME usable.
			f.in.Args = []string{"--cd", f.root}
			unchangedGoal(t, f, tc.reason, tc.cause)
			if !bytes.Equal(old, mustReadFile(t, filepath.Join(f.home, "goals_1.sqlite"))) {
				t.Fatal("old default store changed")
			}
		})
	}
}

// b.n81 baseline green: launch-environment HOME never falls back to the
// ambient process, even when that ambient home holds a valid active goal.
func TestCodexGoalUnusableComposedHome(t *testing.T) {
	for _, home := range []string{"absent", "", "rel"} {
		t.Run(home, func(t *testing.T) {
			f := newGoalCheckFixture(t, "active")
			t.Setenv("HOME", filepath.Dir(f.home))
			if home == "absent" {
				delete(f.in.ExtraEnv, "HOME")
			} else {
				f.in.ExtraEnv["HOME"] = home
			}
			before := runtimeHomeTree(t, f.root)
			unchangedGoal(t, f, "resume_goal", "home_unknown")
			if after := runtimeHomeTree(t, f.root); !reflect.DeepEqual(after, before) {
				t.Errorf("goal refusal changed files: before=%v after=%v", before, after)
			}
		})
	}
}

func TestCodexGoalEnvironmentUnavailable(t *testing.T) {
	t.Parallel()
	for _, failure := range []tmux.Failure{tmux.FailNoServer, tmux.FailTimeout, tmux.FailUnavailable, tmux.FailUnrecognized} {
		t.Run(failure.String(), func(t *testing.T) {
			f := newGoalCheckFixture(t, "active")
			f.client = goalCheckEnvironment{err: &tmux.CallError{Call: tmux.CallEnvironment, Failure: failure, FirstLine: "synthetic-private-value"}}
			unchangedGoal(t, f, "resume_goal", "environment_unavailable")
		})
	}
}
