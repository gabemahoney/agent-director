package api_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/layout"
	"github.com/gabemahoney/agent-director/internal/store"
	"github.com/gabemahoney/agent-director/internal/testsupport/cwdfix"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
	"github.com/gabemahoney/agent-director/pkg/api/errnames"
)

// b.6pa: invocation views retain the shared close state, including nested
// views, without turning a static help/version Client into a store opener.
func TestOperationalContextSharesOwner(t *testing.T) {
	// Serial: newTestClient sets HOME.
	c, _ := newTestClient(t)
	a := c.WithOperationalContext(context.Background(), "cli", "get")
	b := a.WithOperationalContext(context.Background(), "mcp", "status")
	got, err := b.GetMany([]string{"missing-operational-context"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Spawns) != 0 || !reflect.DeepEqual(got.NotFound, []string{"missing-operational-context"}) {
		t.Fatalf("open view get-many = %+v; want no spawns and the missing id", got)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	for _, view := range []*api.Client{c, a, b} {
		if _, err := view.GetMany(nil); !errors.Is(err, api.ErrClientClosed) {
			t.Fatalf("closed view: %v", err)
		}
		if err := view.Close(); err != nil {
			t.Fatal(err)
		}
	}
	static := new(api.Client)
	if static.WithOperationalContext(context.Background(), "mcp", "version") != static {
		t.Fatal("static client acquired a diagnostic view")
	}
}

// b.maz: a malformed launch selector retains its ConfigError and HOME cause
// through New, without adding the public StoreOpen sentinel. b.j8z also
// checks that this HOME-related config refusal retains its public error name.
func TestBmazNewLaunchTildeKeepsConfigError(t *testing.T) {
	// Serial: this table changes process HOME and cwd.
	for _, home := range []string{"unset", "", "relative-home"} {
		t.Run(home, func(t *testing.T) {
			cwd := cwdfix.Temp(t)
			dir := t.TempDir()
			cfg, db := filepath.Join(dir, "config.toml"), filepath.Join(dir, "state.db")
			writeConfig(t, cfg, "[launch]\nclaude_path = '~/bin/claude'\n")
			before, cwdBefore := snapTree(t, dir), snapTree(t, cwd)
			bmazResumeBadHome(t, home)
			c, err := api.New(api.Options{ConfigPath: cfg, StorePath: db, CreateIfMissing: true})
			if c != nil {
				_ = c.Close()
				t.Fatal("malformed launch selector returned a client")
			}
			for _, wrapped := range []error{err, fmt.Errorf("caller: %w", err)} {
				if name, _ := errnames.Classify(wrapped); name != "ErrConfigMalformed" {
					t.Errorf("malformed launch selector classified as %q; want ErrConfigMalformed", name)
				}
				var ce *config.ConfigError
				if !errors.As(wrapped, &ce) || ce.Path != cfg || !errors.Is(wrapped, layout.ErrNoHome) || errors.Is(wrapped, store.ErrStoreOpen) {
					t.Errorf("New lost ConfigError or its HOME cause, or added ErrStoreOpen: %v", wrapped)
				}
				if got := jsonOf(t, api.ErrDetails(wrapped)); got != `{"reason":"no_home"}` {
					t.Errorf("details = %s; want exactly no_home", got)
				}
			}
			if !reflect.DeepEqual(snapTree(t, dir), before) || !reflect.DeepEqual(snapTree(t, cwd), cwdBefore) {
				t.Error("malformed launch selector wrote files")
			}
		})
	}
}

// b.n81 D1: explicit absolute ConfigPath/StorePath work without usable HOME.
func TestN81NewAbsolutePathsControl(t *testing.T) {
	// Serial: it changes process HOME and cwd.
	for _, home := range []string{"unset", "", "rel"} {
		t.Run(home, func(t *testing.T) {
			cwd := cwdfix.Temp(t)
			t.Setenv("HOME", home)
			if home == "unset" {
				unsetenvIfSet(t, "HOME")
			}
			dir := t.TempDir()
			db := filepath.Join(dir, "state.db")
			apitest.SeedStore(t, db)
			cfg := filepath.Join(dir, "config.toml")
			writeConfig(t, cfg, "")
			before := snapTree(t, cwd)
			c, err := api.New(api.Options{ConfigPath: cfg, StorePath: db})
			if err != nil || c == nil {
				t.Errorf("New with absolute paths = %v; want success", err)
			}
			if c != nil {
				_ = c.Close()
			}
			if after := snapTree(t, cwd); !reflect.DeepEqual(after, before) {
				t.Errorf("absolute-path New changed cwd (%d entries -> %d)", len(before), len(after))
			}
		})
	}
}

// b.n81: all HOME-dependent constructor failures carry StoreOpen/no_home,
// including config fields in absolute files and errors wrapped by callers.
func TestN81NewHomeFailureContract(t *testing.T) {
	// Serial: it changes process HOME and cwd.
	for _, home := range []string{"unset", "", "rel"} {
		for _, source := range []string{"default-config", "store-tilde", "db-relative", "log-relative"} {
			t.Run(home+"/"+source, func(t *testing.T) {
				cwd := cwdfix.Temp(t)
				t.Setenv("HOME", home)
				if home == "unset" {
					unsetenvIfSet(t, "HOME")
				}
				dir := t.TempDir()
				cfg, db := filepath.Join(dir, "config.toml"), filepath.Join(dir, "state.db")
				body := fmt.Sprintf("[store]\ndb_path = %q\n[log]\nerror_log_path = %q\n", db, filepath.Join(dir, "errors.log"))
				switch source {
				case "db-relative":
					body = fmt.Sprintf("[store]\ndb_path = 'relative.db'\n[log]\nerror_log_path = %q\n", filepath.Join(dir, "errors.log"))
				case "log-relative":
					body = fmt.Sprintf("[store]\ndb_path = %q\n[log]\nerror_log_path = 'relative.log'\n", db)
				}
				writeConfig(t, cfg, body)
				opts := api.Options{ConfigPath: cfg, StorePath: db, CreateIfMissing: true}
				if source == "default-config" {
					opts.ConfigPath = ""
				}
				if source == "store-tilde" {
					opts.StorePath = "~/state.db"
				}
				before, outside := snapTree(t, cwd), snapTree(t, dir)
				c, err := api.New(opts)
				if c != nil {
					_ = c.Close()
					t.Error("New returned a client with unusable HOME")
				}
				for _, wrapped := range []error{err, fmt.Errorf("caller: %w", err)} {
					if name, _ := errnames.Classify(wrapped); name != "ErrStoreOpen" {
						t.Errorf("error name = %s (%v); want ErrStoreOpen", name, wrapped)
					}
					if got := jsonOf(t, api.ErrDetails(wrapped)); got != `{"reason":"no_home"}` {
						t.Errorf("ErrDetails = %s; want no_home reason only", got)
					}
				}
				// An existing detailed error retains its own shape rather than
				// being replaced by the shared no_home fallback.
				if err != nil {
					detailed := &api.DetailedError{Err: err, Details: api.TooManyIdsDetails{IdCap: 7}}
					if got := jsonOf(t, api.ErrDetails(fmt.Errorf("caller: %w", detailed))); got != `{"id_cap":7}` {
						t.Errorf("existing detailed error = %s; want id_cap preserved", got)
					}
				}
				if after := snapTree(t, cwd); !reflect.DeepEqual(after, before) {
					t.Errorf("refused New changed cwd (%d entries -> %d)", len(before), len(after))
				}
				if after := snapTree(t, dir); !reflect.DeepEqual(after, outside) {
					t.Errorf("refused New changed absolute bait tree (%d entries -> %d)", len(outside), len(after))
				}
			})
		}
	}
}

// writeConfig writes TOML content to path, creating parent dirs as needed.
func writeConfig(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("writeConfig MkdirAll: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("writeConfig WriteFile: %v", err)
	}
}

// TestNewDefaultPaths pins api.New under HOME: with no store at
// ~/.config/agent-director/state.db it is ErrStoreNotInitialized and creates
// nothing (H1) unless CreateIfMissing; an existing store opens; "~/" paths
// expand against $HOME; concurrent Closes all return nil (SR-1.2).
func TestNewDefaultPaths(t *testing.T) {
	// Serial: it sets HOME with t.Setenv.
	def := filepath.Join(".config", "agent-director", "state.db")
	cases := []struct {
		name    string
		seed    string // the store seeded under HOME first; "" none
		opts    api.Options
		wantErr error
	}{
		{"missing store", "", api.Options{}, store.ErrStoreNotInitialized},
		{"missing store, CreateIfMissing", "", api.Options{CreateIfMissing: true}, nil},
		{"existing store", def, api.Options{}, nil},
		{"tilde StorePath and ConfigPath", "tilde.db", api.Options{StorePath: "~/tilde.db", ConfigPath: "~/tilde.toml"}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			if tc.seed != "" {
				apitest.SeedStore(t, filepath.Join(home, tc.seed))
			}
			writeConfig(t, filepath.Join(home, "tilde.toml"), "")
			c, err := api.New(tc.opts)
			if !errors.Is(err, tc.wantErr) || (c == nil) != (err != nil) {
				t.Fatalf("New = %v, %v; want error %v", c, err, tc.wantErr)
			}
			if _, statErr := os.Stat(filepath.Join(home, def)); (statErr == nil) != (tc.seed == def || tc.opts.CreateIfMissing) {
				t.Errorf("default store: stat %v; want it present only when seeded or created", statErr)
			}
			if c == nil {
				return
			}
			var wg sync.WaitGroup
			for i := 0; i < 8; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					if err := c.Close(); err != nil {
						t.Errorf("concurrent Close: %v", err)
					}
				}()
			}
			wg.Wait()
		})
	}
}

// TestNewDefaultConfigPath pins the default ConfigPath: an empty one reads
// <HOME>/.config/agent-director/config.toml (its [store] db_path names the
// store opened, the default store is never created), and with HOME unset the
// default config path is refused, while explicit paths still open.
func TestNewDefaultConfigPath(t *testing.T) {
	// Serial: it sets HOME with t.Setenv.
	t.Run("read from the new directory", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		apitest.SeedStore(t, filepath.Join(home, "named.db"))
		writeConfig(t, filepath.Join(adConfigDir(home), "config.toml"), "[store]\ndb_path = \"~/named.db\"\n")
		c, err := api.New(api.Options{})
		if err != nil {
			t.Fatalf("New with the default ConfigPath: %v", err)
		}
		_ = c.Close()
		if _, err := os.Stat(filepath.Join(adConfigDir(home), "state.db")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("default store: stat %v; want none (the config named another)", err)
		}
	})
	t.Run("HOME unset", func(t *testing.T) {
		unsetenvIfSet(t, "HOME")
		if c, err := api.New(api.Options{CreateIfMissing: true}); err == nil || c != nil || errors.Is(err, api.ErrOldLayout) {
			t.Errorf("New with no HOME and the default ConfigPath = %v, %v; want a refusal other than ErrOldLayout", c, err)
		}
		dir := t.TempDir()
		c, err := api.New(api.Options{ConfigPath: filepath.Join(dir, "none.toml"), StorePath: filepath.Join(dir, "s.db"), CreateIfMissing: true})
		if err != nil {
			t.Fatalf("New with no HOME and explicit paths: %v", err)
		}
		_ = c.Close()
	})
}

// TestExpandTildeHonorsHOMEEnv is the b.6k1 regression: expandTilde resolves
// "~/" with $HOME, not the passwd entry.
func TestExpandTildeHonorsHOMEEnv(t *testing.T) {
	// Serial: it sets HOME with t.Setenv.
	tmpdir := t.TempDir()
	t.Setenv("HOME", tmpdir)
	if got, err := api.ExpandTildeForTest("~/foo"); err != nil || got != filepath.Join(tmpdir, "foo") {
		t.Errorf("expandTilde = %q, %v; want %q (HOME=%q)", got, err, filepath.Join(tmpdir, "foo"), tmpdir)
	}
}

// b.3in F3: direct Go callers refuse user lookup syntax before creating a store.
func TestNewUserTildeStorePathRefused(t *testing.T) {
	// Serial: its subtests change the working directory with cwdfix.Temp and set HOME.
	for _, path := range []string{"~user", "~user/x.db"} {
		t.Run(path, func(t *testing.T) {
			cwd := cwdfix.Temp(t)
			t.Setenv("HOME", t.TempDir())
			c, err := api.New(api.Options{StorePath: path, CreateIfMissing: true})
			if c != nil {
				_ = c.Close()
				t.Error("New returned a Client for a refused path")
			}
			if !errors.Is(err, api.ErrInvalidFlags) {
				t.Errorf("New(%q) error=%v; want ErrInvalidFlags", path, err)
			}
			if entries, err := os.ReadDir(cwd); err != nil || len(entries) != 0 {
				t.Errorf("cwd=%v, %v; want empty", entries, err)
			}
		})
	}
}

// TestNewStorePath pins H2: [store] db_path names the store when StorePath is
// empty; StorePath wins over it, leaving it untouched; a store of another
// schema version is ErrSchemaMismatch.
func TestNewStorePath(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfgPath, fromCfg, override := filepath.Join(dir, "cfg.toml"), filepath.Join(dir, "cfg.db"), filepath.Join(dir, "override.db")
	writeConfig(t, cfgPath, fmt.Sprintf("[store]\ndb_path = %q\n", fromCfg))
	open := func(opts api.Options) error {
		c, err := api.New(opts)
		if err == nil {
			err = c.Close()
		}
		return err
	}
	apitest.SeedStore(t, override)
	if err := open(api.Options{StorePath: override, ConfigPath: cfgPath}); err != nil {
		t.Fatalf("New with StorePath: %v", err)
	}
	if _, err := os.Stat(fromCfg); !os.IsNotExist(err) {
		t.Errorf("config's db_path %s: stat %v; want it never created when StorePath overrides it", fromCfg, err)
	}
	apitest.SeedStore(t, fromCfg)
	if err := open(api.Options{ConfigPath: cfgPath}); err != nil {
		t.Fatalf("New with the config's db_path: %v", err)
	}
	db, err := sql.Open("sqlite", fromCfg)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	if _, err := db.Exec("PRAGMA user_version = 99"); err != nil {
		t.Fatalf("stamp user_version: %v", err)
	}
	_ = db.Close()
	if err := open(api.Options{ConfigPath: cfgPath}); !errors.Is(err, store.ErrSchemaMismatch) {
		t.Errorf("New on a user_version 99 store: %v; want ErrSchemaMismatch", err)
	}
}

// TestNewRefusesConfig pins SR-4.1, b.8q2, b.c7f and b.3ie at the Go surface:
// a config that parses but holds a refused [tmux], [relay], [pause], [store]
// or [state] value makes api.New return no Client and that file's *config.ConfigError
// before the store is opened, so even with CreateIfMissing nothing is created;
// the same file without the value constructs a Client. 9223372036 is the relay
// value whose guard cutoff wrapped; 9223372037 wrapped the relay and pause
// windows.
func TestNewRefusesConfig(t *testing.T) {
	t.Parallel()
	type refused struct {
		keys     apitest.ConfigKeys
		refusal  *apitest.ConfigRefusal // the description, when checked whole
		settings []apitest.TmuxSetting
		key      config.TmuxKey // the [tmux] key the description must name, when namesKey
		namesKey bool
	}
	cases := map[string]refused{
		"tmux below minimum": {settings: []apitest.TmuxSetting{apitest.TmuxInt(config.TmuxStoppingWindowSeconds, config.MinStoppingWindowSeconds-1)},
			key: config.TmuxStoppingWindowSeconds, namesKey: true},
		"tmux negative": {settings: []apitest.TmuxSetting{apitest.TmuxInt(config.TmuxQueryTimeoutMs, -1)},
			key: config.TmuxQueryTimeoutMs, namesKey: true},
		"tmux non-integer": {settings: []apitest.TmuxSetting{apitest.TmuxString(config.TmuxStartingSessionSeconds, "soon")}},
	}
	for _, v := range []int64{-1, 2147484, 9223372036, 9223372037} {
		cases[fmt.Sprintf("relay %d", v)] = refused{keys: apitest.ConfigKeys{RelayTimeoutSeconds: v},
			refusal: &apitest.ConfigRefusal{RelayTimeout: true, Value: v}}
	}
	for _, v := range []int64{-1, 9223372037} {
		cases[fmt.Sprintf("pause %d", v)] = refused{keys: apitest.ConfigKeys{PauseTimeoutSeconds: v},
			refusal: &apitest.ConfigRefusal{PauseTimeout: true, Value: v}}
	}
	for _, v := range []int64{-1, int64(config.MaxStoreBusyTimeoutMs) + 1} {
		cases[fmt.Sprintf("store busy timeout %d", v)] = refused{keys: apitest.ConfigKeys{StoreBusyTimeoutMs: v},
			refusal: &apitest.ConfigRefusal{StoreBusyTimeout: true, Value: v}}
	}
	for _, v := range []int64{-1, int64(config.MaxStateSettleMs) + 1} { // b.3ie: refused, never clamped
		cases[fmt.Sprintf("state settle time %d", v)] = refused{keys: apitest.ConfigKeys{StateSettleMs: v},
			refusal: &apitest.ConfigRefusal{StateSettle: true, Value: v}}
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			cfgPath, storeDir := filepath.Join(dir, "config.toml"), filepath.Join(dir, "store")
			opts := api.Options{ConfigPath: cfgPath, StorePath: filepath.Join(storeDir, "state.db"), CreateIfMissing: true}
			apitest.WriteKeysConfig(t, cfgPath, tc.keys, tc.settings...)
			c, err := api.New(opts)
			var ce *config.ConfigError
			if c != nil || !errors.As(err, &ce) || ce.Path != cfgPath || ce.Err == nil {
				t.Fatalf("New = %v, %v; want no Client and a *config.ConfigError for %s", c, err, cfgPath)
			}
			// b.j8z: direct and wrapped Go construction refusals retain their
			// exact constructor prefix and classify without an internal type.
			wantDescription := "api: load config: " + ce.Error()
			if err.Error() != wantDescription {
				t.Errorf("constructor error = %q; want %q", err.Error(), wantDescription)
			}
			for _, prefix := range []string{"", "caller: "} {
				wrapped := err
				if prefix != "" {
					wrapped = fmt.Errorf("caller: %w", err)
				}
				if name, description := errnames.Classify(wrapped); name != "ErrConfigMalformed" || description != prefix+wantDescription {
					t.Errorf("Classify = (%q, %q); want (%q, %q)", name, description, "ErrConfigMalformed", prefix+wantDescription)
				}
			}
			if tc.namesKey && !strings.Contains(ce.Err.Error(), tc.key.Name()) {
				t.Errorf("description %q does not name %s", ce.Err, tc.key.Name())
			}
			if tc.refusal != nil {
				apitest.AssertDescription(t, ce.Error(), apitest.DescConfigRefused(cfgPath, *tc.refusal))
			}
			if _, err := os.Stat(storeDir); !os.IsNotExist(err) {
				t.Errorf("store directory: stat %v; want nothing created", err)
			}
			apitest.WriteKeysConfig(t, cfgPath, apitest.ConfigKeys{})
			if c, err = api.New(opts); err != nil {
				t.Fatalf("New once the value is removed: %v", err)
			}
			_ = c.Close()
			if _, err := os.Stat(opts.StorePath); err != nil {
				t.Errorf("store after the fixed config: %v; want it created", err)
			}
		})
	}
}
