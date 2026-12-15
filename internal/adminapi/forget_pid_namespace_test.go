//go:build linux

package adminapi

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

const forgottenNamespace = "pid:[4026535767]"

// b.fcp: syntax precedes namespace probes and all filesystem work.
func TestForgetPIDNamespaceInvalidSyntax(t *testing.T) {
	// Serial: replaces the namespace readers and HOME.
	for _, namespace := range []string{"", "pid:[]", "pid:[-1]", "pid:[+1]", "pid:[1]x", " pid:[1]", "pid:[1]\n", "PID:[1]", "pid:[1.0]", "pid:[１２]", "4026535767"} {
		t.Run(fmt.Sprintf("%q", namespace), func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			before := treeState(t, home)
			t.Cleanup(SetPIDNamespaceReadersForTest(func() (string, bool) {
				t.Error("invalid syntax read own namespace")
				return "", false
			}, func(context.Context, string) (PIDNamespaceScan, error) {
				t.Error("invalid syntax inventoried processes")
				return PIDNamespaceScan{}, nil
			}))
			_, err := ForgetPIDNamespace(context.Background(), filepath.Join(home, "absent", "state.db"), ForgetPIDNamespaceOptions{PIDNamespace: namespace})
			if err == nil {
				t.Error("malformed namespace succeeded; want ErrInvalidFlags")
			}
			if after := treeState(t, home); !maps.Equal(before, after) {
				t.Error("malformed namespace changed HOME/store/trail")
			}
		})
	}
}

// b.fcp: the grammar permits digits without imposing a PID integer range.
// A live-holder refusal proves these inputs reached inventory as valid syntax.
func TestForgetPIDNamespaceDigitSyntax(t *testing.T) {
	// Serial: replaces namespace readers and HOME.
	t.Setenv("HOME", t.TempDir())
	for _, namespace := range []string{"pid:[0]", "pid:[0001]", "pid:[9999999999999999999999999999999999999999]"} {
		t.Run(namespace, func(t *testing.T) {
			t.Cleanup(SetPIDNamespaceReadersForTest(func() (string, bool) { return "pid:[99]", true },
				func(_ context.Context, got string) (PIDNamespaceScan, error) {
					if got != namespace {
						t.Errorf("inventory namespace = %q; want %q", got, namespace)
					}
					return PIDNamespaceScan{LivePIDs: []int{41}}, nil
				}))
			_, err := ForgetPIDNamespace(context.Background(), filepath.Join(t.TempDir(), "state.db"), ForgetPIDNamespaceOptions{PIDNamespace: namespace, CheckOnly: true})
			var refusal *PIDNamespaceForgetRefusal
			if !errors.As(err, &refusal) || refusal.Reason != "namespace_live" {
				t.Errorf("valid digit syntax = %v; want namespace_live", err)
			}
		})
	}
}

// b.fcp: no safety refusal can reach a mutating store open, in either mode.
func TestForgetPIDNamespaceSafetyRefusals(t *testing.T) {
	// Serial: replaces the namespace readers and HOME.
	for _, tc := range []struct {
		reason  string
		self    string
		known   bool
		scan    PIDNamespaceScan
		scanErr error
	}{
		{reason: "own_namespace_unreadable"},
		{reason: "own_namespace", self: forgottenNamespace, known: true},
		{reason: "namespace_live", self: "pid:[99]", known: true, scan: PIDNamespaceScan{LivePIDs: []int{41}}},
		{reason: "process_namespace_unreadable", self: "pid:[99]", known: true, scan: PIDNamespaceScan{UnverifiablePIDs: []int{42}}},
		{reason: "inventory_unreadable", self: "pid:[99]", known: true, scanErr: os.ErrPermission},
	} {
		for _, checkOnly := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/check=%t", tc.reason, checkOnly), func(t *testing.T) {
				t.Setenv("HOME", t.TempDir())
				dir := t.TempDir()
				path := filepath.Join(dir, "state.db")
				apitest.SeedStore(t, path)
				// Opening the store chmods it: include mode as well as DB/sidecar
				// bytes in the refusal's no-write oracle.
				if err := os.Chmod(path, 0o400); err != nil {
					t.Fatal(err)
				}
				before := treeState(t, dir)
				selfRead := false
				t.Cleanup(SetPIDNamespaceReadersForTest(func() (string, bool) {
					selfRead = true
					return tc.self, tc.known
				}, func(_ context.Context, namespace string) (PIDNamespaceScan, error) {
					if !selfRead || !tc.known || tc.self == forgottenNamespace {
						t.Error("inventory ran before the own-namespace safety check passed")
					}
					if namespace != forgottenNamespace {
						t.Errorf("scan namespace = %q", namespace)
					}
					return tc.scan, tc.scanErr
				}))
				_, err := ForgetPIDNamespace(context.Background(), path, ForgetPIDNamespaceOptions{PIDNamespace: forgottenNamespace, CheckOnly: checkOnly})
				var refusal *PIDNamespaceForgetRefusal
				if !errors.As(err, &refusal) || refusal.Reason != tc.reason {
					t.Errorf("error = %v; want typed refusal %q", err, tc.reason)
				}
				if after := treeState(t, dir); !maps.Equal(before, after) {
					t.Error("safety refusal changed store bytes, sidecars or mode")
				}
			})
		}
	}
}

// namespaceRepairRows seeds current, superseded and spawn-deleted records.
// SeedSpawn owns spawn/conversation setup; SQL supplies historical process
// facts for which there is no general test factory or public writer.
func namespaceRepairRows(t *testing.T, path string) {
	t.Helper()
	for i, id := range []string{"z-current", "a-deleted", "z-history"} {
		if _, err := apitest.SeedSpawn(path, id, store.StateEnded, t.TempDir(), "", "", i == 0); err != nil {
			t.Fatal(err)
		}
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	exec := func(query string, args ...any) {
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"z-current", "a-deleted", "z-history"} {
		for i, role := range []string{"helper", "app_server", "tui", "agent"} {
			exec(`INSERT INTO busy_send_launch_processes
			    (launch_id,role,store_id,pid,start_time,pid_namespace,endpoint,recorded_at_ms)
			    SELECT launch_id,?,store_id,?,?,?, ?,12345 FROM busy_send_launches WHERE instance_id=?`,
				role, 900001+i, fmt.Sprint(8000+i), forgottenNamespace, "private-"+role, id)
		}
	}
	// The history row belongs to the same instance as the current row, so the
	// result must deduplicate IDs even across superseded Launches.
	exec(`UPDATE busy_send_launches SET phase='superseded', ended_at_ms=12346, end_cause='record_deleted' WHERE instance_id IN ('a-deleted','z-history')`)
	exec(`UPDATE busy_conversations SET publication='retired', retired_at_ms=12346, retired_reason='record_deleted' WHERE instance_id IN ('a-deleted','z-history')`)
	exec(`DELETE FROM spawns WHERE instance_id IN ('a-deleted','z-history')`)
	exec(`UPDATE busy_conversations SET instance_id='z-current', generation=2 WHERE instance_id='z-history'`)
	exec(`UPDATE busy_send_launches SET instance_id='z-current' WHERE instance_id='z-history'`)
	// Keep controls in a different namespace and with an absent namespace.
	exec(`UPDATE busy_send_launch_processes SET pid_namespace='pid:[77]' WHERE role='tui' AND launch_id IN (SELECT launch_id FROM busy_send_launches WHERE instance_id='a-deleted')`)
	exec(`UPDATE busy_send_launch_processes SET pid_namespace=NULL WHERE role='agent' AND launch_id IN (SELECT launch_id FROM busy_send_launches WHERE instance_id='a-deleted')`)
}

// namespaceProcessRows observes every column, so clearing a namespace cannot
// silently rewrite a PID, start time, endpoint or record timestamp.
func namespaceProcessRows(t *testing.T, path string) map[string]string {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(`SELECT launch_id,role,store_id,pid,start_time,pid_namespace,endpoint,recorded_at_ms FROM busy_send_launch_processes`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var launch, role, sid, start string
		var namespace, endpoint sql.NullString
		var pid, at int64
		if err := rows.Scan(&launch, &role, &sid, &pid, &start, &namespace, &endpoint, &at); err != nil {
			t.Fatal(err)
		}
		out[launch+"/"+role] = fmt.Sprintf("%s|%d|%s|%v|%v|%d", sid, pid, start, namespace, endpoint, at)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// b.fcp: the repair reaches every role and historical Launch, and check-only
// counts WAL-resident rows without changing any source file or leaving a copy.
func TestForgetPIDNamespaceRowsAndCheckOnly(t *testing.T) {
	// Serial: replaces namespace readers, HOME and TMPDIR.
	t.Setenv("HOME", t.TempDir())
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Cleanup(SetPIDNamespaceReadersForTest(func() (string, bool) { return "pid:[99]", true },
		func(context.Context, string) (PIDNamespaceScan, error) {
			return PIDNamespaceScan{SkippedOtherUsers: 2}, nil
		}))
	dir := t.TempDir()
	path := filepath.Join(dir, "state.db")
	namespaceRepairRows(t, path)
	// The child checkpoints a nine-match baseline, then commits the tenth
	// match only to WAL and holds its connection until check-only finishes.
	// ReadSnapshot's caller holds no other source connection or descriptor.
	stopWriter := holdPIDNamespaceWALWriter(t, path)
	beforeRows := namespaceProcessRows(t, path)
	for _, suffix := range []string{"-wal", "-shm"} {
		if info, err := os.Stat(path + suffix); err != nil || info.Size() == 0 {
			t.Fatalf("source sidecar %s must exist and be nonempty: %v", suffix, err)
		}
	}
	beforeFiles := treeState(t, dir)
	beforeTmp := treeState(t, tmp)
	want := ForgetPIDNamespaceResult{PIDNamespace: forgottenNamespace, CheckOnly: true,
		MatchedRows: 10, CountsByRole: map[string]int{"helper": 3, "app_server": 3, "tui": 2, "agent": 2},
		InstanceIDs: []string{"a-deleted", "z-current"}, SkippedOtherUsers: 2}
	got, err := ForgetPIDNamespace(context.Background(), path, ForgetPIDNamespaceOptions{PIDNamespace: forgottenNamespace, CheckOnly: true})
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("check-only = %+v (%v); want %+v", got, err, want)
	}
	if after := treeState(t, dir); !maps.Equal(beforeFiles, after) {
		t.Error("check-only changed DB/WAL/SHM bytes or files")
	}
	if after := treeState(t, tmp); !maps.Equal(beforeTmp, after) {
		t.Error("check-only left a temporary snapshot")
	}
	if after := namespaceProcessRows(t, path); !maps.Equal(beforeRows, after) {
		t.Error("check-only changed process rows")
	}
	stopWriter()

	want.CheckOnly, want.ClearedRows = false, 10
	got, err = ForgetPIDNamespace(context.Background(), path, ForgetPIDNamespaceOptions{PIDNamespace: forgottenNamespace})
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("repair = %+v (%v); want %+v", got, err, want)
	}
	// Compute the sole permitted row delta independently of the repair.
	for key, row := range beforeRows {
		beforeRows[key] = strings.ReplaceAll(row, "{"+forgottenNamespace+" true}", "{ false}")
	}
	if after := namespaceProcessRows(t, path); !maps.Equal(beforeRows, after) {
		t.Errorf("repair changed more than the selected namespace:\nbefore %v\nafter %v", beforeRows, after)
	}
	got, err = ForgetPIDNamespace(context.Background(), path, ForgetPIDNamespaceOptions{PIDNamespace: forgottenNamespace})
	want.MatchedRows, want.ClearedRows = 0, 0
	want.CountsByRole, want.InstanceIDs = map[string]int{}, []string{}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("repeat = %+v (%v); want %+v", got, err, want)
	}
}
