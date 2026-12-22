//go:build linux || darwin

package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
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
	"github.com/gabemahoney/agent-director/internal/testsupport/faketmuxfix"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

func TestResumeDelegationRejectsOldCapabilityContract(t *testing.T) {
	// Serial: scratch HOME; reuse the selector's no-launch/custody observers.
	// b.kii PM1: the old v21 tag alone cannot authorize a covering runtime.
	e := newDelegateEnv(t)
	e.ready(t, "pre-capability", 1, []string{"claude", "codex"}, "45bbc95a6429e2f483f3ab4bc1cc0b8d12d40f607e06b6bf4416d87fff1cb7f7", true)
	e.ready(t, "intermediate-capability", 2, []string{"claude", "codex"}, "1d3840eb6589d5cd258eecec4f9f7514a225881e96b95ba0896c6abceaae061c", true)
	e.run(t, func(resumedelegate.Request) ([]byte, bool, error) {
		t.Fatal("delegated to an incompatible capability contract")
		return nil, false, nil
	})
	check := e.untouched(t)
	_, err := e.c.Resume(api.ResumeParams{InstanceID: e.row.ID})
	assertOneName(t, err, "ErrSpawnNotResumable")
	want := api.NotResumableDetails{Cause: "covering_version_unavailable", Provider: "codex"}
	if !reflect.DeepEqual(api.ErrDetails(err), want) || len(e.calls) != 0 {
		t.Fatalf("resume = %v / %+v, calls=%d; want %+v without a launch", err, api.ErrDetails(err), len(e.calls), want)
	}
	check()
}

func TestResumeDelegationRetainedBeforeFloorGrowth(t *testing.T) {
	// Serial: scratch HOME; one selector fixture for retained-ready versus
	// newly refused candidates, not a second publication-validation matrix.
	e := newDelegateEnv(t)
	core, digest := store.BusySendCoreContractIdentity()
	publish := func(stamp string, agents []string, hooks installversion.Hooks) error {
		facts := installversion.Facts{FormatVersion: 1, Version: stamp, Commit: stamp, CoveredAgents: agents, CoreVersion: core, CoreDeclarationsSHA256: digest}
		b, _ := json.Marshal(facts)
		dir := t.TempDir()
		for _, name := range []string{layout.BinaryName, layout.AdminBinaryName} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\nprintf '%s\\n' '"+string(b)+"'\n"), 0700); err != nil {
				t.Fatal(err)
			}
		}
		_, err := (installversion.Engine{Root: e.root, Hooks: hooks}).Publish(context.Background(), filepath.Join(dir, layout.BinaryName), filepath.Join(dir, layout.AdminBinaryName), facts)
		return err
	}
	base := []string{"claude", "codex"}
	if err := publish("base", base, installversion.Hooks{}); err != nil {
		t.Fatal(err)
	}
	// Richer seq2 is ready but has no publication intent yet. Seq3 is then
	// legitimately validated under the old floor, before seq2 is published.
	stopped := false
	err := publish("richer", []string{"claude", "codex", "droid"}, installversion.Hooks{Observe: func(point, path string) error {
		if point == "after:ready.parent-sync" {
			stopped = true
			return errors.New("stop before publication")
		}
		return nil
	}})
	if err == nil || !stopped {
		t.Fatalf("ready barrier not reached: %v", err)
	}
	if err := publish("retained", base, installversion.Hooks{}); err != nil {
		t.Fatal(err)
	}
	if err := publish("richer", []string{"claude", "codex", "droid"}, installversion.Hooks{}); err != nil {
		t.Fatal(err)
	}
	err = publish("new-refused", base, installversion.Hooks{})
	var refused *installversion.Refusal
	if !errors.As(err, &refused) || refused.Reason != "coverage_regression" {
		t.Fatalf("new candidate: %v", err)
	}
	installed, err := installversion.ListInstalled(e.root)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range installed {
		if v.Version == "new-refused" {
			t.Fatal("refused candidate became ready")
		}
	}
	want := filepath.Join(layout.VersionDir(e.root, "retained"), layout.BinaryName)
	e.run(t, func(resumedelegate.Request) ([]byte, bool, error) { return delegateResult(e.row.ID), true, nil })
	check := e.untouched(t)
	if _, err := e.c.Resume(api.ResumeParams{InstanceID: e.row.ID}); err != nil {
		t.Fatal(err)
	}
	if len(e.paths) != 1 || e.paths[0] != want {
		t.Fatalf("selector reapplied the floor or followed current: %v; want %s", e.paths, want)
	}
	check()
}

func TestResumeRuntimeIndependentOfInstallLock(t *testing.T) {
	// Serial: effective HOME; external advisory-lock holder.
	e := newDelegateEnv(t)
	e.covering(t)
	stop := holdBusyResource(t, "install", filepath.Join(e.root, layout.InstallLock))
	defer stop()
	// Neither a usable current link nor initialization metadata is needed.
	if err := os.WriteFile(filepath.Join(e.root, layout.CurrentVersion), []byte("unusable current"), 0600); err != nil {
		t.Fatal(err)
	}
	before := delegateFiles(t, e.home)
	finished := make(chan error, 1)
	go func() {
		c, err := api.New(api.Options{StorePath: e.dbPath, ConfigPath: filepath.Join(filepath.Dir(e.dbPath), "config.toml"), TmuxClient: e.rec})
		if err != nil {
			finished <- err
			return
		}
		defer c.Close()
		_, err = c.GetDelivery(api.GetDeliveryParams{CallerUUID: busyCaller, DeliveryRequestID: "unknown"})
		if err != nil {
			finished <- err
			return
		}
		api.SetResumeDelegateRunnerForTest(c, func(_ context.Context, path string, req resumedelegate.Request, _ time.Duration) ([]byte, bool, error) {
			if path != filepath.Join(layout.VersionDir(e.root, "covering"), layout.BinaryName) {
				return nil, false, errors.New("wrong selected executable")
			}
			return delegateResult(e.row.ID), true, nil
		})
		_, err = c.Resume(api.ResumeParams{InstanceID: e.row.ID})
		finished <- err
	}()
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		stop()
		<-finished
		t.Fatal("runtime waited for installation lock")
	}
	if !reflect.DeepEqual(before, delegateFiles(t, e.home)) {
		t.Fatal("runtime initialized/repaired an installation")
	}
	for path := range delegateFiles(t, e.home) {
		if strings.Contains(filepath.Base(path), "migration") {
			t.Fatalf("runtime created migration marker %s", path)
		}
	}
}

// The current build covers Claude locally, so force only the sender's entry
// into delegation. The selected binary runs both the probe and Client.Resume.
func TestResumeDelegationRealAdoption(t *testing.T) {
	// Serial: scratch HOME, TMUX_TMPDIR and fake-tmux's process-wide log.
	binary, err := os.ReadFile(buildBusyOldRuntime(t))
	if err != nil {
		t.Fatal(err)
	}
	tmux := faketmuxfix.Binary(t)
	e := newDelegateEnv(t)
	e.socket = filepath.Join(userSocketDir(useOwnTmuxTmpdir(t)), "default")
	// seedBusyCoveredConversation leaves both rows' Launches uncovered;
	// adoption gives the Source this Target's folder.
	e.row = e.seedResumable(t, store.StateEnded, apitest.WithNoPreTrust(), apitest.WithNoPID(), withNamedFolder(t.TempDir()))
	seedBusyCoveredConversation(t, e.dbPath, e.row.ID)
	p := e.adoption(t)
	p.Delivery = ptr("busy_send")
	e.ready(t, "dj-old-runtime", 1, []string{"claude"}, "", true, binary)
	logPath := filepath.Join(t.TempDir(), "fake-tmux.log")
	t.Setenv(faketmuxfix.EnvLog, logPath)
	c, err := api.New(api.Options{StorePath: e.dbPath, ConfigPath: filepath.Join(filepath.Dir(e.dbPath), "config.toml"), TmuxCommand: tmux})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	parent := pendParent(t, e.resumeEnv)
	t.Setenv("AGENT_DIRECTOR_INSTANCE_ID", parent)
	checkSource := e.unchangedRow(t, p.ResumeFrom)
	resume := api.CapturedResumeDelegateForTest(c, time.Now().Add(15*time.Second))
	t.Setenv("AGENT_DIRECTOR_INSTANCE_ID", "changed-parent")
	res, err := resume(p, "claude")
	if err != nil || res.InstanceID != p.InstanceID || res.PreTrust != "skipped" {
		t.Fatalf("real adoption = %+v, %v", res, err)
	}
	checkSource()
	row := e.columns(t, p.InstanceID)
	if row.State != store.StatePending || row.SessionID != e.source.SessionID || row.JSONLPath != e.source.JSONLPath || row.ParentID != parent {
		t.Fatalf("Target did not adopt Source under the original caller: %+v", row)
	}
	argvs := rlSocketArgvs(t, logPath)
	if len(argvs) != 3 || !isLookupOn(argvs[0], e.socket) || !isLookupOn(argvs[1], e.socket) {
		t.Fatalf("want two lookups and one create: %q", argvs)
	}
	create := argvs[2]
	// tmux can insert a shell wrapper to clear inherited account settings.
	// Check the receiver's complete Claude command prefix inside that argv.
	if !containsRun(create, []string{"-S", e.socket, "new-session"}) || !containsRun(create, []string{"-s", e.row.Name}) ||
		!containsRun(create, []string{"claude", "--resume", e.source.SessionID, "--settings"}) ||
		!slices.Equal(apitest.ResumeSelectors(create), []string{e.source.SessionID}) ||
		!containsRun(create, []string{"-e", "AGENT_DIRECTOR_INSTANCE_ID=" + p.InstanceID}) ||
		!containsRun(create, []string{"-e", "RESUME_FIXTURE=on"}) || rlEnvEntries(create, "SOURCE_ONLY=") != 0 {
		t.Error("wrong Target identity or adopted command (values withheld: the argv names the Account Folder)")
	}
}

// E9: the original budget must end a stalled probe. An exited probe whose
// descendant holds stdout must instead hit the shorter pipe-cleanup bound.
func TestResumeDelegationProbeCleanup(t *testing.T) {
	// Serial: delegateEnv owns HOME and the shared trail.
	for _, kind := range []string{"resume-probe-stalled", "resume-probe-pipes"} {
		t.Run(kind, func(t *testing.T) {
			e := newDelegateEnv(t)
			p := e.adoption(t)
			self, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			dir, err := os.MkdirTemp("", "probe-")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(dir)
			socket := filepath.Join(dir, "control")
			listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			// The probe receives no environment. Supply only the isolated
			// test runner's setup after probeScript checks that boundary.
			body := fmt.Sprintf("TMPDIR=%s AGENT_DIRECTOR_TEST_SANDBOX=1 AD_DJ_HOLDER_KIND=%s AD_DJ_HOLDER_PATH=%s GORACE=atexit_sleep_ms=0 exec %s -test.run='^TestBusySendResourceHolderProcess$'",
				delegateQuote(dir), kind, delegateQuote(socket), delegateQuote(self))
			path := e.ready(t, "probe", 1, []string{"codex"}, "", true, e.probeScript(body))
			e.run(t, func(resumedelegate.Request) ([]byte, bool, error) { return delegateResult(p.InstanceID), true, nil })
			check := e.untouched(t)
			budget, cause := time.Second, context.DeadlineExceeded
			if kind == "resume-probe-pipes" {
				budget, cause = 10*time.Second, exec.ErrWaitDelay
			}
			start := time.Now()
			deadline := start.Add(budget)
			_, err = api.CapturedResumeDelegateForTest(e.c, deadline)(p, "codex")
			elapsed := time.Since(start)
			check()
			e.assertProbes(t, path)
			assertOneName(t, err, "ErrInternal")
			e.assertDescription(t, err, apitest.DescResumeNoDelegateStarted(), e.home, path, socket, self, `["resume_from"]`)
			if !errors.Is(err, cause) || api.ErrDetails(err) != nil || len(e.calls) != 0 || elapsed > 3*time.Second ||
				(kind == "resume-probe-stalled" && elapsed < budget) {
				t.Errorf("probe %s returned %v after %v, calls %v", kind, err, elapsed, e.paths)
			}
			// The fixture queues its identity before blocking. Read through
			// EOF without sending release: a surviving holder keeps it open.
			readExit := func(want string, parent int) int {
				t.Helper()
				limit := time.Now().Add(time.Second)
				if err := listener.SetDeadline(limit); err != nil {
					t.Fatal(err)
				}
				conn, err := listener.AcceptUnix()
				if err != nil {
					t.Fatalf("%s did not report in: %v", want, err)
				}
				defer conn.Close()
				if err := conn.SetReadDeadline(limit); err != nil {
					t.Fatal(err)
				}
				b, err := io.ReadAll(conn)
				var event resumeTransportEvent
				if err != nil || json.Unmarshal(b, &event) != nil || event.Kind != want || event.ParentPID != parent || event.PID <= 0 {
					t.Fatalf("missing exit of %s under %d: %q / %v", want, parent, b, err)
				}
				return event.PID
			}
			pid := readExit(kind, os.Getpid())
			if kind == "resume-probe-pipes" {
				readExit("resume-pipe-holder", pid)
			}
		})
	}
}
