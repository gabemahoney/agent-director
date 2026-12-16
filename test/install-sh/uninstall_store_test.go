package installsh_test

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/internal/testsupport/sandboxguard"
)

// b.tdz: a confirmed custom-store purge includes only that store's physical
// lease directory; links never grant permission to remove their targets.
func TestUninstallPurgeConfiguredStoreLeases(t *testing.T) {
	if os.Getenv(sandboxguard.EnvVar) != "1" {
		t.Skipf("uninstall.sh runs only in the sandbox (%s=1)", sandboxguard.EnvVar)
	}
	cli2TrackInputs(t)
	for _, kind := range []string{"confirmed", "declined", "shared_without_db", "physical_parent", "lease_link", "parent_link", "directory_db", "non_purge"} {
		t.Run(kind, func(t *testing.T) {
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			root := filepath.Join(home, ".config", "agent-director")
			db := filepath.Join(home, "custom", "agents.db")
			configuredDB := db
			if kind == "physical_parent" {
				symlink(t, filepath.Dir(db), filepath.Join(home, "alias"))
				configuredDB = filepath.Join(home, "alias", filepath.Base(db))
			}
			writeMode(t, filepath.Join(root, "bin", "agent-director"), "binary", 0o755)
			writeMode(t, filepath.Join(root, "config.toml"), "[store]\ndb_path = \""+configuredDB+"\"\n", 0o600)
			if kind == "directory_db" {
				writeMode(t, filepath.Join(db, "keep"), "arbitrary directory\n", 0o600)
			} else if kind != "shared_without_db" {
				writeMode(t, db, "database\n", 0o600)
			}
			leaseRoot := filepath.Join(filepath.Dir(db), ".busy-send-leases")
			leaseDir := filepath.Join(leaseRoot, filepath.Base(db))
			protected := filepath.Join(home, "protected")
			writeMode(t, filepath.Join(protected, "keep"), "unrelated target\n", 0o600)
			switch kind {
			case "lease_link":
				symlink(t, protected, leaseDir)
			case "parent_link":
				writeMode(t, filepath.Join(protected, filepath.Base(db), "keep.lease"), "target evidence\n", 0o600)
				symlink(t, protected, leaseRoot)
			default:
				writeMode(t, filepath.Join(leaseDir, "old.lease"), "inert lease specimen\n", 0o600)
				symlink(t, protected, filepath.Join(leaseDir, "linked-evidence"))
			}
			otherLease := filepath.Join(leaseRoot, "other.db", "keep.lease")
			if kind == "shared_without_db" {
				writeMode(t, otherLease, "other store\n", 0o600)
			}
			protectedBefore := treeSnap(t, protected)
			leasesBefore := treeSnap(t, leaseRoot)
			var directoryBefore map[string]string
			if kind == "directory_db" {
				directoryBefore = treeSnap(t, db)
			}
			input := "y\n"
			if kind == "declined" {
				input = "n\n"
			}
			args := []string{"--purge"}
			if kind == "non_purge" {
				args = nil
				input = ""
			}

			stdout, stderr, code := uninstallMCPRun(t, home, filepath.Join(home, "no-tools"), input, nil, args...)

			if code != 0 || stderr != "" {
				t.Fatalf("uninstall.sh exit %d, stdout %q, stderr %q; want success", code, stdout, stderr)
			}
			inventoried := kind != "parent_link" && kind != "directory_db" && kind != "non_purge"
			if kind != "non_purge" {
				prompt, _, found := strings.Cut(stdout, " — proceed? [y/N] ")
				if !found || strings.Count(stdout, "proceed? [y/N]") != 1 {
					t.Errorf("want one purge confirmation, got %q", stdout)
				}
				if strings.Contains(prompt, leaseDir) != inventoried {
					t.Errorf("purge prompt %q contains lease directory = %v; want %v", prompt, strings.Contains(prompt, leaseDir), inventoried)
				}
			}
			removed := inventoried && kind != "declined"
			if removed {
				if _, err := os.Lstat(leaseDir); !os.IsNotExist(err) {
					t.Errorf("lease directory after confirmed purge: %v; want absent", err)
				}
				if kind == "shared_without_db" {
					if got, err := os.ReadFile(otherLease); err != nil || string(got) != "other store\n" {
						t.Errorf("other store's lease = %q, %v; want preserved", got, err)
					}
				} else if _, err := os.Lstat(leaseRoot); !os.IsNotExist(err) {
					t.Errorf("empty lease parent after purge: %v; want absent", err)
				}
			} else if after := treeSnap(t, leaseRoot); !maps.Equal(after, leasesBefore) {
				t.Errorf("unconfirmed or protected leases changed:\nbefore %v\nafter %v", leasesBefore, after)
			}
			if after := treeSnap(t, protected); !maps.Equal(after, protectedBefore) {
				t.Errorf("symlink target changed:\nbefore %v\nafter %v", protectedBefore, after)
			}
			if kind == "directory_db" {
				if after := treeSnap(t, db); !maps.Equal(after, directoryBefore) {
					t.Errorf("arbitrary database-directory spelling changed:\nbefore %v\nafter %v", directoryBefore, after)
				}
			}
		})
	}
}

// TestUninstallPurgeConfiguredStore (b.ijr): purge resolves a moved store before
// deleting config.toml, names its files, and removes only confirmed store files.
func TestUninstallPurgeConfiguredStore(t *testing.T) {
	if os.Getenv(sandboxguard.EnvVar) != "1" {
		t.Skipf("uninstall.sh runs only in the sandbox (%s=1)", sandboxguard.EnvVar)
	}
	cli2TrackInputs(t)
	cases := []struct {
		name, kind, input string
		force, oldLayout  bool
	}{
		{name: "moved_force", kind: "moved", force: true},
		{name: "moved_yes", kind: "moved", input: "y\n"},
		{name: "moved_no", kind: "moved", input: "n\n"},
		{name: "only_db_and_initlock", kind: "partial", force: true},
		{name: "only_input_migration_lock", kind: "migration-lock", input: "y\n"},
		{name: "inside_ad_directory", kind: "inside", input: "y\n"},
		{name: "default_store", kind: "default", input: "y\n"},
		{name: "reader_refusal", kind: "refused", input: "y\n"},
		{name: "store_symlink", kind: "link", force: true},
		{name: "sidecar_directory", kind: "directory", input: "y\n"},
		{name: "old_only_host", kind: "moved", oldLayout: true, force: true},
		{name: "no_store_files", kind: "absent", input: "y\n"},
		{name: "linked_root", kind: "root-link", input: "y\n"},
		{name: "linked_config", kind: "config-link", input: "y\n"},
		{name: "linked_config_readonly_target", kind: "config-readonly", input: "y\n"},
		{name: "old_relative_path", kind: "relative", oldLayout: true, input: "y\n"},
		{name: "absolute_path_through_root", kind: "through-root", input: "y\n"},
		{name: "symlink_parent_path", kind: "symlink-parent", input: "y\n"},
		{name: "trailing_slash", kind: "trailing-slash", input: "y\n"},
		{name: "rm_failure", kind: "rm-failure", force: true},
		{name: "lexically_inside_physically_outside", kind: "physical-outside", input: "y\n"},
		{name: "path_through_versions", kind: "through-versions", input: "y\n"},
		{name: "only_sidecar_directory", kind: "directory-only", input: "y\n"},
		{name: "newline_parent", kind: "newline-parent", input: "y\n"},
		{name: "db_path_is_root", kind: "root-db", input: "y\n"},
		{name: "db_path_in_extra", kind: "extra-db", input: "y\n"},
		{name: "db_path_in_linked_extra", kind: "linked-extra", input: "y\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.kind == "config-readonly" && os.Geteuid() == 0 {
				t.Skip("root can write in the 0555 directory that stands in for a read-only one")
			}
			home := t.TempDir()
			directoryCase := tc.kind == "directory" || tc.kind == "directory-only"
			root := filepath.Join(home, ".config", "agent-director")
			if tc.oldLayout {
				root = filepath.Join(home, ".agent-director")
			}
			var protectedPaths []string
			if tc.kind == "root-link" {
				target := filepath.Join(home, "root-target")
				if err := os.MkdirAll(target, 0o700); err != nil {
					t.Fatal(err)
				}
				symlink(t, target, root)
				protectedPaths = append(protectedPaths, target)
			}
			cfg := filepath.Join(root, "config.toml")
			db := filepath.Join(home, "custom", "agents.db")
			value := "~/custom/agents.db"
			extra := ""
			switch tc.kind {
			case "newline-parent":
				store := filepath.Join(home, "store\n")
				if err := os.MkdirAll(store, 0o700); err != nil {
					t.Fatal(err)
				}
				symlink(t, store, filepath.Join(home, "custom"))
			case "root-db":
				db, value = root, root
			case "extra-db":
				extra = filepath.Join(home, ".agent-director.pre-move-20260101-000000")
				db, value = extra, extra
			case "linked-extra":
				extra = filepath.Join(home, ".agent-director.pre-move-20260101-000000")
				symlink(t, filepath.Join(home, "custom"), extra)
			case "inside":
				db = filepath.Join(root, "other.db")
				value = "~/.config/agent-director/other.db"
			case "default":
				db = filepath.Join(root, "state.db")
			case "refused":
				value = "~/custom/agents.db?mode=ro"
			case "relative":
				db = filepath.Join(home, "custom-old", "agents.db")
				value = "../custom-old/agents.db"
			case "through-root":
				db = root + "/../custom/agents.db" // Preserve the absolute TOML spelling.
				value = db
			case "through-versions":
				if err := os.MkdirAll(filepath.Join(root, "versions"), 0o700); err != nil {
					t.Fatal(err)
				}
				db = root + "/versions/../../custom/agents.db"
				value = db
			case "symlink-parent", "physical-outside":
				child := filepath.Join(home, "other", "child")
				if err := os.MkdirAll(child, 0o700); err != nil {
					t.Fatal(err)
				}
				symlink(t, child, filepath.Join(home, "link"))
				db = home + "/link/../agents.db"
				if tc.kind == "physical-outside" {
					db = home + "/link/../.config/agent-director/agents.db"
				}
				value = db
			case "trailing-slash":
				db += "/"
				value = db
			}
			// Check actual filesystem locations after purge: a verbatim path through
			// root/.. stops resolving once root is gone, even if its files survived.
			physicalDB := db
			switch tc.kind {
			case "through-root", "through-versions":
				physicalDB = filepath.Join(home, ".config", "custom", "agents.db")
			case "symlink-parent":
				physicalDB = filepath.Join(home, "other", "agents.db")
			case "physical-outside":
				physicalDB = filepath.Join(home, "other", ".config", "agent-director", "agents.db")
			case "trailing-slash":
				physicalDB = strings.TrimSuffix(db, "/")
				writeMode(t, physicalDB, "not a directory\n", 0o600)
				protectedPaths = append(protectedPaths, physicalDB)
			}
			config := "[store]\ndb_path = \"" + value + "\"\n"
			if tc.kind == "default" {
				config = "# no db_path: use the default store\n"
			}
			if tc.kind == "config-link" || tc.kind == "config-readonly" {
				config += "[defaults]\nrelay_mode = \"off\"\ninject_help_hook = true\n"
			}
			writeMode(t, filepath.Join(root, "bin", "agent-director"), "binary", 0o755)
			if tc.kind == "physical-outside" {
				writeMode(t, filepath.Join(root, "agents.db"), "decoy inside the AD root\n", 0o600)
			}
			configTarget := ""
			switch tc.kind {
			case "config-link":
				configTarget = filepath.Join(home, "dotfiles", "config.toml")
				writeMode(t, configTarget, config, 0o600)
				symlink(t, configTarget, cfg)
			case "config-readonly":
				configTarget = linkIntoReadOnlyDir(t, home, cfg, config)
				protectedPaths = append(protectedPaths, filepath.Dir(configTarget))
			default:
				writeMode(t, cfg, config, 0o600)
			}
			keep := filepath.Join(home, "custom", "keep.txt")
			writeMode(t, keep, "unrelated\n", 0o600)
			suffixes := []string{"", "-wal", "-shm", "-journal", ".initlock", ".input-migration.lock"}
			var paths []string
			diskPaths := map[string]string{}
			for _, suffix := range suffixes {
				p := db + suffix
				disk := physicalDB + suffix
				if suffix == ".input-migration.lock" {
					// resolveInputMigrationPath cleans before appending this suffix.
					p = filepath.Clean(db) + suffix
					disk = p
				}
				paths = append(paths, p)
				diskPaths[p] = disk
			}
			// The runtime's sentinel is lexical even when the DB path traverses links.
			sentinel := filepath.Join(filepath.Dir(db), "migrate-authorized")
			paths = append(paths, sentinel)
			diskPaths[sentinel] = sentinel
			present := paths
			switch tc.kind {
			case "partial":
				present = []string{paths[0], paths[4]}
			case "migration-lock":
				present = []string{paths[5]}
			case "directory-only":
				present = []string{paths[1]}
			case "root-db", "extra-db":
				present = []string{paths[0]} // Only the directory itself is a candidate.
			case "absent", "trailing-slash":
				present = nil
			}
			target := filepath.Join(home, "elsewhere", "real.db")
			var directoryBefore map[string]string
			for _, p := range present {
				disk := diskPaths[p]
				switch {
				case tc.kind == "link" && p == db:
					writeMode(t, target, "real database\n", 0o600)
					symlink(t, target, disk)
				case directoryCase && p == db+"-wal":
					writeMode(t, filepath.Join(disk, "keep.txt"), "directory contents\n", 0o600)
				case tc.kind == "root-db" || tc.kind == "extra-db":
					// Same real pre-move-directory fixture pattern as TestUninstallOtherADirectories.
					writeMode(t, filepath.Join(disk, "state.db"), "covered by directory purge\n", 0o600)
				default:
					writeMode(t, disk, filepath.Base(p), 0o600)
				}
			}
			var decoys []string
			switch tc.kind {
			case "newline-parent":
				wrongDB := filepath.Join(home, "store", "agents.db")
				for _, suffix := range suffixes {
					decoys = append(decoys, wrongDB+suffix)
				}
				decoys = append(decoys, filepath.Join(filepath.Dir(wrongDB), "migrate-authorized"))
			case "relative":
				wrongDB := filepath.Join(home, ".config", "custom-old", "agents.db")
				for _, suffix := range suffixes {
					decoys = append(decoys, wrongDB+suffix)
				}
				decoys = append(decoys, filepath.Join(filepath.Dir(wrongDB), "migrate-authorized"))
			case "symlink-parent":
				for _, suffix := range suffixes {
					if suffix == ".input-migration.lock" {
						continue // The cleaned-location lock is the real candidate.
					}
					decoys = append(decoys, filepath.Join(home, "agents.db")+suffix)
				}
				// The lock and sentinel are both created lexically. Distinct files
				// beside the physical database are unrelated and must survive.
				decoys = append(decoys, physicalDB+".input-migration.lock")
				decoys = append(decoys, filepath.Join(home, "other", "migrate-authorized"))
			case "physical-outside":
				// The real lock and sentinel are inside root; these physical-directory
				// names are not candidates, even though the first five files are here.
				decoys = append(decoys, physicalDB+".input-migration.lock", filepath.Join(filepath.Dir(physicalDB), "migrate-authorized"))
			}
			for _, p := range decoys {
				writeMode(t, p, "decoy: "+filepath.Base(p), 0o600)
				protectedPaths = append(protectedPaths, p)
			}
			// Canonicalize only each fixture's directory, never the last component:
			// a database link must be inventoried as a link, even under a linked TMPDIR.
			for _, p := range present {
				disk := diskPaths[p]
				dir, err := filepath.EvalSymlinks(filepath.Dir(disk))
				if err != nil {
					t.Fatal(err)
				}
				diskPaths[p] = filepath.Join(dir, filepath.Base(disk))
			}
			if directoryCase {
				directoryBefore = treeSnap(t, diskPaths[db+"-wal"])
			}
			var inventory, offered, leftDirs []string
			covered := tc.kind == "inside" || tc.kind == "default" || tc.kind == "root-link" || tc.kind == "root-db" || tc.kind == "extra-db"
			if !covered && tc.kind != "refused" {
				for _, p := range present {
					if tc.kind == "physical-outside" && (p == paths[5] || p == sentinel) {
						continue // These two fixtures belong to the root's directory purge.
					}
					inventory = append(inventory, p)
					if directoryCase && p == db+"-wal" {
						leftDirs = append(leftDirs, diskPaths[p])
					} else {
						offered = append(offered, diskPaths[p])
					}
				}
			}
			tools := filepath.Join(home, "no-tools")
			var env []string
			failed := ""
			if tc.kind == "rm-failure" {
				failed = diskPaths[db+"-shm"]
				tools = filepath.Join(home, "tools")
				standIn(t, tools, "rm", `if [[ "${!#}" == "$INSTALL_SH_FAIL_RM_PATH" ]]; then exit 1; fi`)
				env = []string{"INSTALL_SH_FAIL_RM_PATH=" + failed}
				protectedPaths = append(protectedPaths, failed)
			}
			protectedBefore := map[string]map[string]string{}
			for _, p := range protectedPaths {
				protectedBefore[p] = treeSnap(t, p)
			}
			customBefore := treeSnap(t, filepath.Dir(keep))
			args := []string{"--purge"}
			if tc.force {
				args = append(args, "--force")
			}

			// Reuse the separate-stream runner: refusal diagnostics must be stderr.
			stdout, stderr, code := uninstallMCPRun(t, home, tools, tc.input, env, args...)

			if code != 0 {
				t.Fatalf("uninstall.sh exit = %d, want 0\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
			}
			storeClause := ""
			switch {
			case tc.kind == "refused":
				storeClause = ", and leave any store [store] db_path puts outside it (the location could not be read from " + cfg + ")"
			case len(offered) > 0:
				storeClause = ", and remove the store " + db + " ([store] db_path in " + cfg + "): " + strings.Join(offered, ", ")
				if len(leftDirs) > 0 {
					storeClause += "; leave " + strings.Join(leftDirs, ", ") + " (directories, not store files)"
				}
			case len(leftDirs) > 0:
				storeClause = ", and leave " + strings.Join(leftDirs, ", ") + " (directories at the store " + db + "'s file names, [store] db_path in " + cfg + ")"
			}
			text := stdout
			if !tc.force {
				prompt := "uninstall.sh: --purge will rm -rf " + root + storeClause
				if extra != "" {
					prompt += ", and also remove these other AD directories (a link is removed as a link, never what it points to): " + extra + " (the old directory an upgrade kept)"
				}
				prompt += " — proceed? [y/N] "
				head, tail, found := strings.Cut(text, prompt)
				if !found || strings.Count(text, "proceed? [y/N]") != 1 {
					t.Errorf("stdout lacks the exact single prompt %q:\n%s", prompt, stdout)
				}
				text = head + tail // The prompt has no newline before the next output.
			} else if strings.Contains(text, "proceed? [y/N]") {
				t.Errorf("--force prompted:\n%s", stdout)
			}
			wantErr := ""
			if tc.kind == "refused" {
				wantErr = strings.Join([]string{
					"uninstall.sh: could not read [store] db_path from " + cfg + "; a store it puts outside " + root + " is left.",
					"  config  : " + cfg,
					"  line 2  : db_path = \"~/custom/agents.db?mode=ro\"",
					"  db_path's value holds a '?'. agent-director's store open reads",
					"  everything from the first '?' on as SQLite options, so it would not",
					"  open this path. Use a path without '?'.",
					"",
				}, "\n")
			} else if failed != "" {
				wantErr = "uninstall.sh: could not remove store file " + failed + "; delete it yourself if it is not needed\n"
			}
			if stderr != wantErr {
				t.Errorf("stderr = %q; want %q", stderr, wantErr)
			}
			aborted := tc.input == "n\n"
			lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
			last := "uninstall.sh: done"
			if aborted {
				last = "uninstall.sh: --purge aborted"
			}
			if got := lines[len(lines)-1]; got != last {
				t.Errorf("last stdout line = %q; want %q", got, last)
			}
			if _, err := os.Lstat(root); aborted && err != nil || !aborted && !os.IsNotExist(err) {
				t.Errorf("AD directory after purge: %v; want removed = %v", err, !aborted)
			}
			var removed []string
			if !aborted {
				for _, p := range inventory {
					disk := diskPaths[p]
					if directoryCase && p == db+"-wal" || disk == failed {
						continue
					}
					removed = append(removed, disk)
					if _, err := os.Lstat(disk); !os.IsNotExist(err) {
						t.Errorf("store file %s (physical %s) after purge: %v; want removed", p, disk, err)
					}
				}
			}
			if aborted || tc.kind == "refused" || tc.kind == "absent" || tc.kind == "root-link" || tc.kind == "trailing-slash" {
				if after := treeSnap(t, filepath.Dir(keep)); !maps.Equal(after, customBefore) {
					t.Errorf("custom directory changed:\nbefore %v\nafter %v", customBefore, after)
				}
			}
			if got, err := os.ReadFile(keep); err != nil || string(got) != "unrelated\n" {
				t.Errorf("unrelated file = %q, %v; want it and its directory kept", got, err)
			}
			if tc.kind == "linked-extra" {
				if fi, err := os.Lstat(filepath.Dir(keep)); err != nil || !fi.IsDir() {
					t.Errorf("linked extra's target after purge: %v; want the directory kept", err)
				}
			}
			if tc.kind == "link" {
				if got, err := os.ReadFile(target); err != nil || string(got) != "real database\n" {
					t.Errorf("store symlink target = %q, %v; want unchanged", got, err)
				}
			}
			var wantLeft []string
			if configTarget != "" {
				wantConfig := config
				if tc.kind == "config-link" {
					wantConfig = strings.ReplaceAll(config, "inject_help_hook = true\n", "")
				} else {
					wantLeft = append(wantLeft, "uninstall.sh: left "+cfg+" alone: its symlink cannot be written through, and --purge removes the link; its target, "+configTarget+", keeps inject_help_hook")
				}
				if got, err := os.ReadFile(configTarget); err != nil || string(got) != wantConfig {
					t.Errorf("config symlink target = %q, %v; want %q", got, err, wantConfig)
				}
			}
			var wantPurgeLines []string
			if !aborted {
				wantPurgeLines = append(wantPurgeLines, "uninstall.sh: purged "+root)
			}
			if directoryCase {
				p := diskPaths[db+"-wal"]
				line := "uninstall.sh: left " + p + " (a directory, not a store file); delete it yourself if it is not needed"
				wantLeft = append(wantLeft, line)
				wantPurgeLines = append(wantPurgeLines, line)
				if after := treeSnap(t, p); !maps.Equal(after, directoryBefore) {
					t.Errorf("sidecar directory changed:\nbefore %v\nafter %v", directoryBefore, after)
				}
			}
			if got := uninstallLinesWith([]byte(text), "uninstall.sh: left "); !slices.Equal(got, wantLeft) {
				t.Errorf("left-directory output = %q; want %q", got, wantLeft)
			}
			if len(removed) > 0 {
				wantPurgeLines = append(wantPurgeLines, "uninstall.sh: purged the store "+db+" ([store] db_path in "+cfg+"): removed "+strings.Join(removed, ", "))
			}
			if extra != "" {
				wantPurgeLines = append(wantPurgeLines, "uninstall.sh: purged "+extra+" (the old directory an upgrade kept)")
				if _, err := os.Lstat(extra); !os.IsNotExist(err) {
					t.Errorf("purge extra %s after uninstall: %v; want removed", extra, err)
				}
			}
			// Compare the entire output suffix: physical names may contain literal LFs,
			// so splitting them into lines would discard the evidence this pins.
			if !aborted {
				wantTail := strings.Join(wantPurgeLines, "\n") + "\nuninstall.sh: done\n"
				if !strings.HasSuffix(text, wantTail) {
					t.Errorf("stdout = %q; want exact purge suffix %q", text, wantTail)
				}
			}
			wantPurged := 0
			for _, line := range wantPurgeLines {
				if strings.HasPrefix(line, "uninstall.sh: purged ") {
					wantPurged++
				}
			}
			if got := strings.Count("\n"+text, "\nuninstall.sh: purged "); got != wantPurged {
				t.Errorf("purge output has %d purged messages; want %d", got, wantPurged)
			}
			for p, before := range protectedBefore {
				if after := treeSnap(t, p); !maps.Equal(after, before) {
					t.Errorf("protected path %s changed:\nbefore %v\nafter %v", p, before, after)
				}
			}
			if failed != "" || directoryCase {
				// J50: "delete it yourself if it is not needed" (b.ijr).
				t.Run("TestAdviceFollow_J50_UninstallDeleteUnneededStoreEntry", func(t *testing.T) {
					p := failed
					if directoryCase {
						p = diskPaths[db+"-wal"]
						if err := os.RemoveAll(p); err != nil {
							t.Fatal(err)
						}
					} else if err := os.Remove(p); err != nil {
						t.Fatal(err)
					}
					if _, err := os.Lstat(p); !os.IsNotExist(err) {
						t.Errorf("store entry after following deletion advice: %v; want gone", err)
					}
				})
			}
			if tc.oldLayout {
				p := filepath.Join(home, ".config")
				if tc.kind == "relative" {
					p = filepath.Join(p, "agent-director") // .config holds this row's decoys.
				}
				if _, err := os.Lstat(p); !os.IsNotExist(err) {
					t.Errorf("old-only purge made %s: %v", p, err)
				}
			}
		})
	}
}
