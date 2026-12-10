package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/clisetup"
	"github.com/gabemahoney/agent-director/internal/config"
	pkgapi "github.com/gabemahoney/agent-director/pkg/api"
)

// TestNewSignalCtxCancels proves the signal-aware ctx wired into `serve
// --stdio` cancels on SIGTERM and SIGINT, so the store's deferred Close (the
// SQLite WAL checkpoint) runs instead of the process dying outright.
func TestNewSignalCtxCancels(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT} {
		t.Run(sig.String(), func(t *testing.T) {
			ctx, stop := newSignalCtx()
			defer stop()
			if err := syscall.Kill(syscall.Getpid(), sig); err != nil {
				t.Fatalf("send %v to self: %v", sig, err)
			}
			select {
			case <-ctx.Done():
			case <-time.After(2 * time.Second):
				t.Fatalf("ctx not canceled within 2s of %v", sig)
			}
		})
	}
}

// b.n81: a successful first setup must not hide a second-client HOME failure
// whose err_details used to be dropped by serveHandlerWith.
func TestN81ServeSecondClientNoHomeDetails(t *testing.T) {
	cwd, home := t.TempDir(), t.TempDir()
	t.Chdir(cwd)
	t.Setenv("HOME", home)
	first, err := pkgapi.New(pkgapi.Options{ConfigPath: filepath.Join(home, "config.toml"), StorePath: filepath.Join(home, "state.db"), CreateIfMissing: true})
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	t.Setenv("HOME", "")
	_, cause := pkgapi.New(mcpClientOptions(clisetup.Overrides{}))
	if cause == nil {
		t.Fatal("missing HOME did not refuse second client")
	}
	called := false
	env := captureEnvelope(t, func() error {
		return serveHandlerWith(config.Config{}, clisetup.Overrides{}, func(pkgapi.Options) (*pkgapi.Client, error) { called = true; return nil, cause }, []string{"--stdio"})
	})
	if !called || env.ErrName != "ErrStoreOpen" {
		t.Errorf("called=%v envelope=%+v", called, env)
	}
	b, err := json.Marshal(env.ErrDetails)
	if err != nil || string(b) != `{"reason":"no_home"}` {
		t.Errorf("err_details=%s (%v); want reason=no_home", b, err)
	}
	entries, err := os.ReadDir(cwd)
	if err != nil || len(entries) != 0 {
		t.Errorf("second setup changed cwd: %v (%v)", entries, err)
	}
}

// TestMCPClientOptions: serve's MCP Client opens with runOrdinary()'s --store-path and
// --tmux-command overrides, creates a missing store unless --create-if-missing
// false (b.78b) and has no logger (b.wb7, Pin H4).
func TestMCPClientOptions(t *testing.T) {
	for _, tc := range []struct {
		o      clisetup.Overrides
		create bool
	}{
		{clisetup.Overrides{}, true},
		{clisetup.Overrides{StorePath: "/stores/s.db", TmuxCommand: "/opt/bin/other-tmux"}, true},
		{clisetup.Overrides{StorePath: "/stores/s.db", CreateIfMissingSet: true}, false},
	} {
		want := pkgapi.Options{ConfigPath: clisetup.ConfigPath, CreateIfMissing: tc.create,
			StorePath: tc.o.StorePath, TmuxCommand: tc.o.TmuxCommand}
		if got := mcpClientOptions(tc.o); got != want {
			t.Errorf("mcpClientOptions(%+v) = %+v; want %+v", tc.o, got, want)
		}
	}
}

// TestServeMCPClientOpenErrorName: a failed open of serve's MCP Client is named as
// setupClient's is, a schema refusal by its schema name (b.uii) and an
// old-layout refusal as ErrOldLayout; serial, as captureStdio is.
func TestServeMCPClientOpenErrorName(t *testing.T) {
	for _, tc := range []struct {
		name  string
		cause error
	}{
		{"ErrSchemaMismatch", fmt.Errorf("api: open store: %w: found user_version=99, want 7", pkgapi.ErrSchemaMismatch)},
		{"ErrSchemaMigrationRequired", fmt.Errorf("api: open store: %w: state.db is schema v1", pkgapi.ErrSchemaMigrationRequired)},
		{"ErrOldLayout", fmt.Errorf("api: %w", pkgapi.ErrOldLayout)},
		{"ErrStoreOpen", errors.New("api: open store: unable to open database file")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failingNew := func(pkgapi.Options) (*pkgapi.Client, error) { return nil, tc.cause }
			env := captureEnvelope(t, func() error {
				return serveHandlerWith(config.Config{}, clisetup.Overrides{}, failingNew, []string{"--stdio"})
			})
			if want := (errorEnvelope{ErrName: tc.name, ErrDescription: tc.cause.Error()}); env != want {
				t.Errorf("envelope = %+v; want %+v", env, want)
			}
		})
	}
}
