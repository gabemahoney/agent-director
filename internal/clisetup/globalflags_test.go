package clisetup_test

import (
	"fmt"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/internal/clisetup"
	"github.com/gabemahoney/agent-director/internal/testsupport/cwdfix"
	"github.com/gabemahoney/agent-director/internal/testsupport/sandboxguard"
)

// b.n81 D2: a relative explicit --home is refused before mutating HOME.
// The binaries map Apply's error to ErrInvalidFlags (covered at their boundary).
func TestN81GlobalFlagsHome(t *testing.T) {
	for _, original := range []string{"unset", "", "rel", "/original"} {
		for _, requested := range []string{"rel", ".", "~user", "~user/x", "absolute"} {
			t.Run(original+"/"+requested, func(t *testing.T) {
				cwd := cwdfix.Temp(t)
				setHome(t, original, original == "unset")
				before, wasSet := os.LookupEnv("HOME")
				valid := requested == "absolute"
				if valid {
					requested = t.TempDir()
				}
				o, err := (clisetup.GlobalFlags{Home: requested, HomeSet: true}).Apply()
				after, isSet := os.LookupEnv("HOME")
				if valid {
					if err != nil || after != requested || !isSet {
						t.Errorf("absolute --home: HOME=%q set=%t err=%v", after, isSet, err)
					}
				} else {
					if err == nil || o != (clisetup.Overrides{}) {
						t.Errorf("Apply(%q) = %+v, %v; want refusal and no overrides", requested, o, err)
					}
					if after != before || isSet != wasSet {
						t.Errorf("refused Apply changed HOME from %q/%t to %q/%t", before, wasSet, after, isSet)
					}
				}
				if entries, err := os.ReadDir(cwd); err != nil || len(entries) != 0 {
					t.Errorf("Apply wrote cwd: %v, %v", entries, err)
				}
			})
		}
	}
}

func TestMain(m *testing.M) {
	sandboxguard.Require()
	os.Exit(m.Run())
}

// TestGlobalFlagStages covers the four global flags (b.32k, b.78b), which
// agent-director and agent-director-admin share (b.vqr): each value lands on
// its field with its Set sentinel true, in either form at a flag position,
// and the flag tokens are stripped from the argv the verb dispatch sees.
func TestGlobalFlagStages(t *testing.T) {
	cases := []struct {
		name     string
		argv     []string
		want     clisetup.GlobalFlags
		wantArgv []string
	}{
		{"empty argv", []string{}, clisetup.GlobalFlags{}, []string{}},
		{"store-path two-token form", []string{"--store-path", "/tmp/foo.db", "version"},
			clisetup.GlobalFlags{StorePath: "/tmp/foo.db", StorePathSet: true}, []string{"version"}},
		{"store-path equals form", []string{"--store-path=/tmp/foo.db", "version"},
			clisetup.GlobalFlags{StorePath: "/tmp/foo.db", StorePathSet: true}, []string{"version"}},
		{"all three, mixed forms", []string{"--store-path", "/tmp/foo.db", "--home=/tmp/h", "--tmux-command", "/usr/local/bin/tmux", "version"},
			clisetup.GlobalFlags{StorePath: "/tmp/foo.db", StorePathSet: true, Home: "/tmp/h", HomeSet: true,
				TmuxCommand: "/usr/local/bin/tmux", TmuxCommandSet: true}, []string{"version"}},
		{"after the verb and its flags", []string{"delete", "--instance-id", "x", "--home", "~/h"},
			clisetup.GlobalFlags{Home: "~/h", HomeSet: true}, []string{"delete", "--instance-id", "x"}},
		{"other tokens pass through untouched", []string{"spawn", "--cwd", "/x", "--label", "k=v", "--homer=1"},
			clisetup.GlobalFlags{}, []string{"spawn", "--cwd", "/x", "--label", "k=v", "--homer=1"}},
		{"create-if-missing false two-token form", []string{"--create-if-missing", "false", "list"},
			clisetup.GlobalFlags{CreateIfMissingSet: true}, []string{"list"}},
		{"create-if-missing true two-token form", []string{"--create-if-missing", "true", "list"},
			clisetup.GlobalFlags{CreateIfMissing: true, CreateIfMissingSet: true}, []string{"list"}},
		{"create-if-missing false equals form after the verb", []string{"list", "--create-if-missing=false"},
			clisetup.GlobalFlags{CreateIfMissingSet: true}, []string{"list"}},
		{"create-if-missing true equals form", []string{"--create-if-missing=true", "list"},
			clisetup.GlobalFlags{CreateIfMissing: true, CreateIfMissingSet: true}, []string{"list"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, argv, err := parseGlobalFlagStages(tc.argv)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("flags = %+v; want %+v", got, tc.want)
			}
			if !reflect.DeepEqual(argv, tc.wantArgv) {
				t.Errorf("argv = %q; want %q", argv, tc.wantArgv)
			}
		})
	}
}

// b.51h: refuse a repeated global within either stage and across stages,
// including identical values. Globals require explicit values, even bools.
func TestB51hRepeatedGlobalFlags(t *testing.T) {
	for _, name := range clisetup.GlobalFlagNames() {
		first, second := "/first", "/second"
		if name == "--create-if-missing" {
			first, second = "false", "true"
		}
		for _, form := range []struct {
			name string
			a, b []string
		}{
			{"separate", []string{name, first}, []string{name, second}},
			{"equals", []string{name + "=" + first}, []string{name + "=" + second}},
			{"mixed", []string{name, first}, []string{name + "=" + second}},
			{"identical", []string{name + "=" + first}, []string{name, first}},
		} {
			for _, stage := range []string{"prefix", "verb", "across"} {
				t.Run(strings.TrimPrefix(name, "--")+"/"+form.name+"/"+stage, func(t *testing.T) {
					var argv []string
					switch stage {
					case "prefix":
						argv = append(append(slices.Clone(form.a), form.b...), "list")
					case "verb":
						argv = append(append([]string{"list"}, form.a...), form.b...)
					case "across":
						argv = append(append(slices.Clone(form.a), "list"), form.b...)
					}
					want := "flag " + name + " may only be specified once"
					if _, _, err := parseGlobalFlagStages(argv); err == nil || err.Error() != want {
						t.Fatalf("argv %q: error = %v; want %q", argv, err, want)
					}
				})
			}
		}
	}
}

// TestParseGlobalFlagsMissingValue: a global flag with no value, at the end
// of argv, as `--flag=` or as `--flag ""` (b.pu2), is an error naming the
// flag, never a silent no-op.
func TestParseGlobalFlagsMissingValue(t *testing.T) {
	cases := []struct {
		argv []string
		flag string
	}{
		{[]string{"--home"}, "--home"},
		{[]string{"spawn", "--store-path"}, "--store-path"},
		{[]string{"--tmux-command="}, "--tmux-command"},
		{[]string{"--store-path=", "version"}, "--store-path"},
		{[]string{"--home", "", "version"}, "--home"},
		{[]string{"spawn", "--cwd", "/x", "--tmux-command", ""}, "--tmux-command"},
		{[]string{"list", "--create-if-missing"}, "--create-if-missing"},
		{[]string{"--create-if-missing=", "list"}, "--create-if-missing"},
		{[]string{"--create-if-missing", "", "list"}, "--create-if-missing"},
	}
	for _, tc := range cases {
		t.Run(strings.Join(tc.argv, "_"), func(t *testing.T) {
			_, _, err := parseGlobalFlagStages(tc.argv)
			if err == nil || err.Error() != tc.flag+" requires a value" {
				t.Errorf("argv %q: error = %v; want %q", tc.argv, err, tc.flag+" requires a value")
			}
		})
	}
}

// TestParseGlobalFlagsCreateIfMissingInvalid: a --create-if-missing value
// other than exactly "true" or "false", in either form and in any copy of a
// repeated flag, is an error naming the value (b.78b).
func TestParseGlobalFlagsCreateIfMissingInvalid(t *testing.T) {
	cases := []struct {
		argv []string
		val  string
	}{
		{[]string{"--create-if-missing", "no", "list"}, "no"},
		{[]string{"--create-if-missing=1", "list"}, "1"},
		{[]string{"list", "--create-if-missing", "False"}, "False"},
		{[]string{"--create-if-missing", "--store-path", "/x.db", "list"}, "--store-path"},
		{[]string{"--create-if-missing", "no", "--create-if-missing", "false", "list"}, "no"},
	}
	for _, tc := range cases {
		t.Run(strings.Join(tc.argv, "_"), func(t *testing.T) {
			want := fmt.Sprintf("--create-if-missing must be true or false, got %q", tc.val)
			if _, _, err := parseGlobalFlagStages(tc.argv); err == nil || err.Error() != want {
				t.Errorf("argv %q: error = %v; want %q", tc.argv, err, want)
			}
		})
	}
}

// TestGlobalFlagsApply: Apply sets HOME from --home (a bare "~" or a leading
// "~/" expanded against the HOME before it), then expands --store-path,
// --tmux-command with "~" expanded against the new HOME and --create-if-missing
// with its Set sentinel; unset flags leave HOME and the overrides alone.
func TestGlobalFlagsApply(t *testing.T) {
	cases := []struct {
		name     string
		flags    clisetup.GlobalFlags
		wantHome string
		want     clisetup.Overrides
	}{
		{"no flags", clisetup.GlobalFlags{}, "/orig", clisetup.Overrides{}},
		{"--home absolute", clisetup.GlobalFlags{Home: "/other", HomeSet: true}, "/other", clisetup.Overrides{}},
		{"--home with a tilde", clisetup.GlobalFlags{Home: "~/sub", HomeSet: true}, "/orig/sub", clisetup.Overrides{}},
		{"--home bare tilde is HOME, not a literal ~ (b.38a)", clisetup.GlobalFlags{Home: "~", HomeSet: true}, "/orig", clisetup.Overrides{}},
		{"--tmux-command bare tilde", clisetup.GlobalFlags{TmuxCommand: "~", TmuxCommandSet: true},
			"/orig", clisetup.Overrides{TmuxCommand: "/orig"}},
		{"--store-path bare tilde (b.3in)", clisetup.GlobalFlags{Home: "/other", HomeSet: true, StorePath: "~", StorePathSet: true},
			"/other", clisetup.Overrides{StorePath: "/other"}},
		{"--store-path leading tilde (b.3in F1)", clisetup.GlobalFlags{StorePath: "~/s.db", StorePathSet: true},
			"/orig", clisetup.Overrides{StorePath: "/orig/s.db"}},

		// b.3in Round 2: clean only expanded store paths, preserving other overrides.
		{"expanded store cleaned", clisetup.GlobalFlags{StorePath: "~/absent/../s.db", StorePathSet: true},
			"/orig", clisetup.Overrides{StorePath: "/orig/s.db"}},
		{"non-tilde store unchanged", clisetup.GlobalFlags{StorePath: "relative/../s.db", StorePathSet: true},
			"/orig", clisetup.Overrides{StorePath: "relative/../s.db"}},
		{"home retains path components", clisetup.GlobalFlags{Home: "~/absent/../other", HomeSet: true},
			"/orig/absent/../other", clisetup.Overrides{}},
		{"tmux retains path components", clisetup.GlobalFlags{TmuxCommand: "~/absent/../tmux", TmuxCommandSet: true},
			"/orig", clisetup.Overrides{TmuxCommand: "/orig/absent/../tmux"}},
		{"--tmux-command expanded against the old HOME", clisetup.GlobalFlags{TmuxCommand: "~/bin/tmux", TmuxCommandSet: true},
			"/orig", clisetup.Overrides{TmuxCommand: "/orig/bin/tmux"}},
		{"--tmux-command expanded against --home", clisetup.GlobalFlags{Home: "/other", HomeSet: true,
			TmuxCommand: "~/bin/tmux", TmuxCommandSet: true, StorePath: "/abs.db", StorePathSet: true},
			"/other", clisetup.Overrides{StorePath: "/abs.db", TmuxCommand: "/other/bin/tmux"}},
		{"--create-if-missing false (b.78b)", clisetup.GlobalFlags{CreateIfMissingSet: true},
			"/orig", clisetup.Overrides{CreateIfMissingSet: true}},
		{"--create-if-missing true (b.78b)", clisetup.GlobalFlags{CreateIfMissing: true, CreateIfMissingSet: true},
			"/orig", clisetup.Overrides{CreateIfMissing: true, CreateIfMissingSet: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", "/orig")
			got, err := tc.flags.Apply()
			if err != nil {
				t.Fatalf("Apply: %v", err)
			}
			if got != tc.want {
				t.Errorf("overrides = %+v; want %+v", got, tc.want)
			}
			if home := os.Getenv("HOME"); home != tc.wantHome {
				t.Errorf("HOME = %q; want %q", home, tc.wantHome)
			}
		})
	}
}

// setHome sets HOME to home for the test, or unsets it; cleanup restores it.
func setHome(t *testing.T, home string, unset bool) {
	t.Helper()
	t.Setenv("HOME", home)
	if unset {
		if err := os.Unsetenv("HOME"); err != nil {
			t.Fatalf("Unsetenv HOME: %v", err)
		}
	}
}

// TestGlobalFlagsApplyWithoutHOME: with HOME empty or unset, a --home of "~"
// or "~/…" is refused and HOME is left as it was, never set to the literal
// value nor to the passwd home (b.38a); other flags apply as before, a
// --tmux-command "~/" passed on unexpanded.
func TestGlobalFlagsApplyWithoutHOME(t *testing.T) {
	refusal := func(home string) string {
		return `--home "` + home + `": no home directory: HOME is unset or empty`
	}
	cases := []struct {
		name     string
		flags    clisetup.GlobalFlags
		wantErr  string
		wantHome string // HOME after a successful Apply; a refusal leaves HOME as it was
		want     clisetup.Overrides
	}{
		{"--home bare tilde", clisetup.GlobalFlags{Home: "~", HomeSet: true}, refusal("~"), "", clisetup.Overrides{}},
		{"--home tilde path", clisetup.GlobalFlags{Home: "~/x", HomeSet: true}, refusal("~/x"), "", clisetup.Overrides{}},
		{"--home tilde with the other flags", clisetup.GlobalFlags{Home: "~", HomeSet: true,
			StorePath: "/abs.db", StorePathSet: true, TmuxCommand: "/t", TmuxCommandSet: true}, refusal("~"), "", clisetup.Overrides{}},
		{"--home absolute", clisetup.GlobalFlags{Home: "/other", HomeSet: true}, "", "/other", clisetup.Overrides{}},
		{"--tmux-command tilde passed on unexpanded", clisetup.GlobalFlags{TmuxCommand: "~/bin/tmux", TmuxCommandSet: true},
			"", "", clisetup.Overrides{TmuxCommand: "~/bin/tmux"}},
	}
	for _, unset := range []bool{false, true} {
		for _, tc := range cases {
			t.Run(fmt.Sprintf("%s/HOME unset=%t", tc.name, unset), func(t *testing.T) {
				setHome(t, "", unset)
				got, err := tc.flags.Apply()
				if tc.wantErr != "" {
					if err == nil || err.Error() != tc.wantErr {
						t.Errorf("Apply error = %v; want %q", err, tc.wantErr)
					}
				} else if err != nil {
					t.Fatalf("Apply: %v", err)
				}
				if got != tc.want {
					t.Errorf("overrides = %+v; want %+v", got, tc.want)
				}
				home, set := os.LookupEnv("HOME")
				if tc.wantHome != "" {
					if home != tc.wantHome {
						t.Errorf("HOME = %q; want %q", home, tc.wantHome)
					}
				} else if home != "" || set == unset {
					t.Errorf("HOME = %q (set %t); want it left as it was (empty, set %t)", home, set, !unset)
				}
			})
		}
	}
}

// TestExpandTilde: a bare "~" or a leading "~/" expands against HOME, and with
// HOME empty or unset comes back unchanged with ok false (b.38a); anything
// else comes back unchanged with ok true.
func TestExpandTilde(t *testing.T) {
	cases := []struct {
		home   string
		unset  bool
		in     string
		want   string
		wantOK bool
	}{
		{"/h", false, "~/x/y", "/h/x/y", true},
		{"/h", false, "~", "/h", true},
		{"/h", false, "~user/x", "~user/x", true},
		{"/h", false, "/abs/~/x", "/abs/~/x", true},
		{"", false, "~/x", "~/x", false},
		{"", true, "~", "~", false},
		{"", true, "/abs", "/abs", true},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("HOME=%q unset=%t/%q", tc.home, tc.unset, tc.in), func(t *testing.T) {
			setHome(t, tc.home, tc.unset)
			if got, ok := clisetup.ExpandTilde(tc.in); got != tc.want || ok != tc.wantOK {
				t.Errorf("ExpandTilde(%q) = %q, %t; want %q, %t", tc.in, got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

// Compare with the actual parser registry, so a flag added on either side fails.
func TestGlobalFlagNamesMatchTypeScript(t *testing.T) {
	raw, err := os.ReadFile("../../pkg/ts-bun-client/src/internal/argv.ts")
	if err != nil {
		t.Fatal(err)
	}
	block := regexp.MustCompile(`(?s)\bconst\s+GLOBAL_FLAGS\s*=\s*\[([^]]*)\]`).FindSubmatch(raw)
	if block == nil {
		t.Fatal("GLOBAL_FLAGS literal not found")
	}
	names := regexp.MustCompile(`"(?:[^"\\]|\\.)*"`).FindAllString(string(block[1]), -1)
	if len(names) == 0 {
		t.Fatal("GLOBAL_FLAGS literal has no readable names")
	}
	client := make(map[string]bool)
	for _, quoted := range names {
		name, err := strconv.Unquote(quoted)
		if err != nil {
			t.Fatal(err)
		}
		if client[name] {
			t.Fatalf("duplicate GLOBAL_FLAGS name %q", name)
		}
		client[name] = true
	}
	parser := clisetup.GlobalFlagNames()
	if !slices.IsSorted(parser) {
		t.Errorf("GlobalFlagNames not sorted: %q", parser)
	}
	for _, name := range parser {
		if !client[name] {
			t.Errorf("parser flag %q missing from GLOBAL_FLAGS", name)
		}
		delete(client, name)
	}
	for name := range client {
		t.Errorf("GLOBAL_FLAGS name %q missing from parser registry", name)
	}
}
