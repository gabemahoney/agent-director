//go:build linux

package main_test

import (
	"database/sql"
	"encoding/json"
	"maps"
	"os"
	"os/user"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/internal/adminapi"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

const repairNamespace = "pid:[4026535767]"

// forgetChild reuses the one admin child runner and its sandbox guard. Every
// call has its own HOME/trail and never inherits a real agent environment.
func forgetChild(t *testing.T, home, tmp, seam string, args ...string) (string, string, int) {
	t.Helper()
	env := append(fakeTmuxEnv(t, home), "HOME="+home, "TMPDIR="+tmp)
	return adminChild(t, seam, env, args, false, nil)
}

// forgetRecords reads all trail records, so a doubled emission also fails.
func forgetRecords(t *testing.T, home string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(home, ".config", "agent-director", "ad-trail.jsonl"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatal(err)
		}
		out = append(out, record)
	}
	return out
}

func assertForgetAudit(t *testing.T, home, outcome, reason string, matched, cleared int, ids []string, roles map[string]int) {
	t.Helper()
	records := forgetRecords(t, home)
	if len(records) != 1 {
		t.Fatalf("trail records = %v; want exactly one admitted attempt", records)
	}
	got := records[0]
	if len(got) != 15 {
		t.Errorf("audit field count = %d; want the 15 Design item 7/envelope fields: %v", len(got), got)
	}
	want := map[string]any{"event": "ad.admin.forget_pid_namespace", "source": "ad_admin",
		"pid_namespace": repairNamespace, "outcome": outcome, "reason": reason,
		"matched_rows": matched, "cleared_rows": cleared, "instance_ids": ids, "counts_by_role": roles}
	skipped := 2
	if outcome == "refused" {
		skipped = 0
	}
	want["skipped_other_users"] = skipped
	// JSON normalization compares wire types, including []/{} versus null.
	for key, value := range want {
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		var normalized any
		if err := json.Unmarshal(encoded, &normalized); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got[key], normalized) {
			t.Errorf("audit %s = %#v; want %#v", key, got[key], normalized)
		}
	}
	if got["caller_process"] != filepath.Base(os.Args[0]) {
		t.Errorf("caller_process = %v", got["caller_process"])
	}
	if pid, ok := got["pid"].(float64); !ok || pid <= 0 || pid == float64(os.Getpid()) {
		t.Errorf("audit caller pid = %v; want child process", got["pid"])
	}
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	u, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	if got["hostname"] != host || got["user"] != u.Username {
		t.Errorf("AD-collected caller identity = %v", got)
	}
	if ts, ok := got["ts"].(string); !ok || ts == "" {
		t.Error("audit lacks timestamp")
	}
}

// b.fcp: malformed flags are ErrInvalidFlags before even the own-namespace
// reader, config/store setup or audit. The child exits 95 if that reader runs.
func TestForgetPIDNamespaceCLIInvalidFlags(t *testing.T) {
	for _, tail := range [][]string{
		nil, {"--pid-namespace"}, {"--pid-namespace="}, {"--pid-namespace", "pid:[]"},
		{"--pid-namespace", "pid:[1]x"}, {"--pid-namespace", "pid:[-1]"},
		{"--pid-namespace", " pid:[1]"}, {"--pid-namespace", "pid:[1]\n"},
		{"--pid-namespace", "pid:[１]"}, {"--unknown"}, {repairNamespace},
		{"--pid-namespace", repairNamespace, "--check-only=wrong"},
		{"--pid-namespace", repairNamespace, "stray"},
	} {
		t.Run(strings.Join(tail, " "), func(t *testing.T) {
			home, tmp := poisonedHome(t), t.TempDir()
			before := dirEntries(t, home)
			out, stderr, code := forgetChild(t, home, tmp, "pidns-syntax", append([]string{"forget-pid-namespace"}, tail...)...)
			if after := dirEntries(t, home); !maps.Equal(before, after) {
				t.Error("invalid flags changed store/config/trail")
			}
			if len(forgetRecords(t, home)) != 0 {
				t.Error("invalid flags emitted audit")
			}
			assertOnlyEnvelope(t, out, stderr, code, "ErrInvalidFlags")
		})
	}
}

// b.fcp: each boundary refusal carries details.refusal.reason, leaves the
// source bytes alone and audits once only in a real attempt.
func TestForgetPIDNamespaceCLIRefusalsAndAudit(t *testing.T) {
	for _, tc := range []struct{ seam, reason string }{
		{"pidns-own-unreadable", "own_namespace_unreadable"},
		{"pidns-own", "own_namespace"}, {"pidns-live", "namespace_live"},
		{"pidns-unreadable", "process_namespace_unreadable"}, {"pidns-inventory", "inventory_unreadable"},
	} {
		for _, check := range []bool{false, true} {
			name := tc.reason
			if check {
				name += "/check-only"
			}
			t.Run(name, func(t *testing.T) {
				home, tmp := t.TempDir(), t.TempDir()
				source := filepath.Join(t.TempDir(), "state.db")
				if err := os.WriteFile(source, []byte("unopened store"), 0o400); err != nil {
					t.Fatal(err)
				}
				before := directoryEntries(t, filepath.Dir(source))
				args := []string{"--store-path", source, "forget-pid-namespace", "--pid-namespace", repairNamespace}
				if check {
					args = append(args, "--check-only")
				}
				out, stderr, code := forgetChild(t, home, tmp, tc.seam, args...)
				if after := directoryEntries(t, filepath.Dir(source)); !maps.Equal(before, after) {
					t.Error("refusal changed store or sidecars")
				}
				assertOnlyEnvelope(t, out, stderr, code, "ErrPIDNamespaceForgetRefused")
				var envelope struct {
					Details struct {
						Refusal struct {
							Reason string `json:"reason"`
						} `json:"refusal"`
					} `json:"details"`
				}
				if err := json.Unmarshal([]byte(stderr), &envelope); err != nil || envelope.Details.Refusal.Reason != tc.reason {
					t.Errorf("refusal detail = %s (%v)", stderr, err)
				}
				if check {
					if len(forgetRecords(t, home)) != 0 {
						t.Error("check-only refusal emitted audit")
					}
				} else {
					assertForgetAudit(t, home, "refused", tc.reason, 0, 0, []string{}, map[string]int{})
				}
				if entries, err := os.ReadDir(tmp); err != nil || len(entries) != 0 {
					t.Errorf("temporary files left: %v (%v)", entries, err)
				}
			})
		}
	}
}

// b.fcp: real CLI globals select the intended store; both modes preserve the
// exact result schema and only an admitted write emits an audit.
func TestForgetPIDNamespaceCLISuccessAndGlobals(t *testing.T) {
	for _, form := range []string{"prefix", "suffix", "home", "default"} {
		for _, check := range []bool{false, true} {
			name := form
			if check {
				name += "/check-only"
			}
			t.Run(name, func(t *testing.T) {
				home, target, tmp := t.TempDir(), t.TempDir(), t.TempDir()
				if form == "default" {
					target = home
				}
				path := stateDB(target)
				id, err := apitest.SeedSpawn(path, "repair-target", store.StateEnded, t.TempDir(), "", "", true)
				if err != nil {
					t.Fatal(err)
				}
				db, err := sql.Open("sqlite", path)
				if err != nil {
					t.Fatal(err)
				}
				_, err = db.Exec(`INSERT INTO busy_send_launch_processes (launch_id,role,store_id,pid,start_time,pid_namespace,recorded_at_ms)
				    SELECT launch_id,'helper',store_id,900001,'123',?,12345 FROM busy_send_launches WHERE instance_id=?`, repairNamespace, id)
				if err != nil {
					_ = db.Close()
					t.Fatal(err)
				}
				if err := db.Close(); err != nil {
					t.Fatal(err)
				}
				before := directoryEntries(t, filepath.Dir(path))
				args := []string{"forget-pid-namespace", "--pid-namespace=" + repairNamespace}
				if check {
					args = append(args, "--check-only")
				}
				switch form {
				case "prefix":
					args = append([]string{"--store-path", path}, args...)
				case "suffix":
					args = append(args, "--store-path", path)
				case "home":
					args = append(args, "--home", target)
				}
				out, stderr, code := forgetChild(t, home, tmp, "pidns-clear", args...)
				if code != 0 || stderr != "" {
					t.Fatalf("exit=%d stdout=%q stderr=%q", code, out, stderr)
				}
				var got adminapi.ForgetPIDNamespaceResult
				if err := json.Unmarshal([]byte(out), &got); err != nil {
					t.Fatal(err)
				}
				cleared := 1
				if check {
					cleared = 0
				}
				want := adminapi.ForgetPIDNamespaceResult{PIDNamespace: repairNamespace, CheckOnly: check, MatchedRows: 1, ClearedRows: cleared,
					CountsByRole: map[string]int{"helper": 1}, InstanceIDs: []string{id}, SkippedOtherUsers: 2}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("result=%+v; want %+v", got, want)
				}
				var wire map[string]json.RawMessage
				if err := json.Unmarshal([]byte(out), &wire); err != nil || len(wire) != 7 {
					t.Errorf("result wire fields=%s (%v); want seven fields", out, err)
				}
				auditHome := home
				if form == "home" {
					auditHome = target
				}
				if check {
					if after := directoryEntries(t, filepath.Dir(path)); !maps.Equal(before, after) {
						t.Error("check-only changed source files")
					}
					if len(forgetRecords(t, auditHome)) != 0 {
						t.Error("check-only emitted audit")
					}
				} else {
					assertForgetAudit(t, auditHome, "cleared", "", 1, 1, []string{id}, map[string]int{"helper": 1})
				}
				if entries, err := os.ReadDir(tmp); err != nil || len(entries) != 0 {
					t.Errorf("leftover snapshot: %v (%v)", entries, err)
				}
			})
		}
	}
}

// b.fcp: help never probes namespaces or writes an audit, even when its
// store/config are poisoned. The shared help matrix checks exact usage.
func TestForgetPIDNamespaceCLIHelpNoAudit(t *testing.T) {
	for _, flag := range []string{"-h", "--help"} {
		home := poisonedHome(t)
		before := dirEntries(t, home)
		out, stderr, code := forgetChild(t, home, t.TempDir(), "pidns-syntax", "forget-pid-namespace", flag)
		if code != 0 || stderr != "" || !strings.Contains(out, usageLines["forget-pid-namespace"]) {
			t.Errorf("help exit=%d out=%q err=%q", code, out, stderr)
		}
		if after := dirEntries(t, home); !maps.Equal(before, after) {
			t.Error("help changed source or trail")
		}
	}
}

// b.fcp: store failures retain their established name and are audited as a
// failed attempt, not reported as a namespace safety refusal.
func TestForgetPIDNamespaceCLIStoreFailureAudit(t *testing.T) {
	for _, check := range []bool{false, true} {
		home, tmp := t.TempDir(), t.TempDir()
		path := filepath.Join(t.TempDir(), "state.db")
		if err := os.WriteFile(path, []byte("not a sqlite database"), 0o600); err != nil {
			t.Fatal(err)
		}
		args := []string{"--store-path", path, "forget-pid-namespace", "--pid-namespace", repairNamespace}
		if check {
			args = append(args, "--check-only")
		}
		out, stderr, code := forgetChild(t, home, tmp, "pidns-clear", args...)
		assertOnlyEnvelope(t, out, stderr, code, "ErrStoreOpen")
		if check {
			if len(forgetRecords(t, home)) != 0 {
				t.Error("check-only store failure emitted audit")
			}
		} else {
			records := forgetRecords(t, home)
			if len(records) != 1 {
				t.Fatalf("failed attempt emitted %d records", len(records))
			}
			reason, ok := records[0]["reason"].(string)
			if !ok || reason == "" || strings.ContainsAny(reason, " /\\\n") {
				t.Errorf("failure reason must be a bounded code: %#v", records[0]["reason"])
			}
			assertForgetAudit(t, home, "failed", reason, 0, 0, []string{}, map[string]int{})
		}
		if entries, err := os.ReadDir(tmp); err != nil || len(entries) != 0 {
			t.Errorf("failed count left a snapshot: %v (%v)", entries, err)
		}
	}
}
