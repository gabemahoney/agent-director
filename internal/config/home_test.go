package config_test

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/gabemahoney/agent-director/internal/config"
	"github.com/gabemahoney/agent-director/internal/layout"
	"github.com/gabemahoney/agent-director/internal/testsupport/cwdfix"
)

// n81Tree snapshots names, modes and contents, including planted config/template bait.
func n81Tree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		out[rel] = info.Mode().String()
		if !d.IsDir() {
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			out[rel] += ":" + string(b)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func n81Home(t *testing.T, home string) {
	t.Helper()
	t.Setenv("HOME", home)
	if home == "unset" {
		if err := os.Unsetenv("HOME"); err != nil {
			t.Fatal(err)
		}
	}
}

// b.6pa: API diagnostics use the default log with a usable HOME, while
// unavailable defaults never refuse an otherwise HOME-independent Client.
func TestClientDiagnosticLogDefault(t *testing.T) {
	home := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "errors.log")
	for _, tc := range []struct {
		name, home, config, want string
	}{
		{"default", home, "", filepath.Join(home, ".config", "agent-director", "errors.log")},
		{"unset_home", "unset", "", ""},
		{"empty_home", "", "", ""},
		{"relative_home", "rel", "", ""},
		{"explicit_empty", home, "[log]\nerror_log_path = ''\n", ""},
		{"explicit_absolute_without_home", "unset", fmt.Sprintf("[log]\nerror_log_path = %q\n", logPath), logPath},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n81Home(t, tc.home)
			cfg, err := config.LoadForClient(makeConfigFile(t, tc.config), true)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Log.ErrorLogPath != tc.want {
				t.Fatalf("diagnostic log path = %q; want %q", cfg.Log.ErrorLogPath, tc.want)
			}
		})
	}
}

// b.n81: malformed bait must not be parsed through literal ~/ or relative HOME.
func TestN81LoadDefaultConfigRefusesBeforeRead(t *testing.T) {
	for _, home := range []string{"unset", "", "rel"} {
		t.Run(home, func(t *testing.T) {
			cwd := cwdfix.Temp(t)
			n81Home(t, home)
			prefix := "~"
			if home == "rel" {
				prefix = home
			}
			dir := filepath.Join(cwd, prefix, ".config", "agent-director")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("[malformed"), 0o600); err != nil {
				t.Fatal(err)
			}
			before := n81Tree(t, cwd)
			_, homeErr := config.Load(layout.DisplayConfigPath)
			// Parse the same bait via its absolute path to distinguish HOME refusal
			// from accidentally reaching the malformed TOML (no OS text matching).
			_, parseErr := config.Load(filepath.Join(dir, "config.toml"))
			var homeConfigErr, parseConfigErr *config.ConfigError
			readBait := errors.As(homeErr, &homeConfigErr) && errors.As(parseErr, &parseConfigErr) && reflect.TypeOf(homeConfigErr.Err) == reflect.TypeOf(parseConfigErr.Err)
			if homeErr == nil || parseErr == nil || readBait {
				t.Errorf("default load = %v; absolute bait = %v; want distinct HOME refusal before parsing", homeErr, parseErr)
			}
			if after := n81Tree(t, cwd); !reflect.DeepEqual(after, before) {
				t.Errorf("config refusal changed cwd: before=%v after=%v", before, after)
			}
		})
	}
}

// b.n81 D1: only fields that need HOME fail; explicit absolute paths still work.
func TestN81LoadPathFields(t *testing.T) {
	for _, home := range []string{"unset", "", "rel", "absolute"} {
		for _, field := range []string{"db", "log", "tilde", "absolute"} {
			t.Run(home+"/"+field, func(t *testing.T) {
				home := home
				cwd := cwdfix.Temp(t)
				if home == "absolute" {
					home = t.TempDir()
				}
				n81Home(t, home)
				db, log := filepath.Join(t.TempDir(), "state.db"), filepath.Join(t.TempDir(), "errors.log")
				switch field {
				case "db":
					db = "relative.db"
				case "log":
					log = "relative.log"
				case "tilde":
					db = "~/relative.db"
				}
				path := makeConfigFile(t, fmt.Sprintf("[store]\ndb_path = %q\n[log]\nerror_log_path = %q\n", db, log))
				before := n81Tree(t, cwd)
				cfg, err := config.Load(path)
				wantErr := !filepath.IsAbs(home) && field != "absolute"
				if (err != nil) != wantErr {
					t.Errorf("Load = db %q log %q, %v; want refusal=%t", cfg.Store.DbPath, cfg.Log.ErrorLogPath, err, wantErr)
				}
				if !wantErr && err == nil {
					wantDB, wantLog := db, log
					if field == "db" {
						wantDB = filepath.Join(home, ".config", "agent-director", db)
					}
					if field == "log" {
						wantLog = filepath.Join(home, ".config", "agent-director", log)
					}
					if field == "tilde" {
						wantDB = filepath.Join(home, "relative.db")
					}
					if cfg.Store.DbPath != wantDB || cfg.Log.ErrorLogPath != wantLog {
						t.Errorf("paths = %q/%q; want %q/%q", cfg.Store.DbPath, cfg.Log.ErrorLogPath, wantDB, wantLog)
					}
				}
				if after := n81Tree(t, cwd); !reflect.DeepEqual(after, before) {
					t.Errorf("Load changed cwd: %v -> %v", before, after)
				}
			})
		}
	}
}

// b.n81: fallback HOME must be absolute, while a supplied path is HOME-independent.
func TestN81EffectiveDbPath(t *testing.T) {
	t.Setenv("HOME", "rel")
	if got, err := (config.Store{}).EffectiveDbPath(); err == nil || got != "" {
		t.Errorf("fallback = %q, %v; want empty path and refusal", got, err)
	}
	path := filepath.Join(t.TempDir(), "state.db")
	if got, err := (config.Store{DbPath: path}).EffectiveDbPath(); err != nil || got != path {
		t.Errorf("explicit = %q, %v; want %q", got, err, path)
	}
}

// b.n81: template lookups must not read bait or create dirs under a bad HOME.
func TestN81TemplatesRefuseUnusableHome(t *testing.T) {
	for _, home := range []string{"unset", "", "rel"} {
		t.Run(home, func(t *testing.T) {
			cwd := cwdfix.Temp(t)
			n81Home(t, home)
			prefix := "~"
			if home == "rel" {
				prefix = home
			}
			dir := filepath.Join(cwd, prefix, ".config", "agent-director", "templates")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			writeTemplate(t, dir, "bait", "[malformed")
			before := n81Tree(t, cwd)
			if path, err := config.TemplatePath("bait"); err == nil || path != "" {
				t.Errorf("TemplatePath = %q, %v; want refusal", path, err)
			}
			if _, err := config.LoadTemplate("bait"); err == nil || errors.Is(err, config.ErrTemplateMalformed) || errors.Is(err, config.ErrTemplateNotFound) {
				t.Errorf("LoadTemplate = %v; want HOME refusal before reading bait", err)
			}
			if after := n81Tree(t, cwd); !reflect.DeepEqual(after, before) {
				t.Errorf("template read changed cwd: %v -> %v", before, after)
			}
			// Use a second fresh cwd so Ensure cannot pass through a planted parent.
			fresh := cwdfix.Temp(t)
			before = n81Tree(t, fresh)
			if dir, err := config.EnsureTemplatesDir(); err == nil || dir != "" {
				t.Errorf("EnsureTemplatesDir = %q, %v; want refusal", dir, err)
			}
			if after := n81Tree(t, fresh); !reflect.DeepEqual(after, before) {
				t.Errorf("EnsureTemplatesDir changed cwd: %v -> %v", before, after)
			}
		})
	}
}
