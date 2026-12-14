package installsh_test

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// uninstallCopiesRun reuses the move fixture's isolated environment and tools.
func uninstallCopiesRun(t *testing.T, h *moveHome, linkDir, input, wantErr string, args ...string) moveResult {
	t.Helper()
	script, err := filepath.Abs("../../skills/install-agent-director/uninstall.sh")
	if err != nil {
		t.Fatal(err)
	}
	cmd := h.command()
	cmd.Args = append([]string{h.S.Bash, script, "--symlink-dir", linkDir}, args...)
	cmd.Stdin = strings.NewReader(input)
	res := schedExec(t, cmd)
	if res.Code != 0 || res.Stderr != wantErr {
		t.Errorf("uninstall exit = %d, stderr = %q; want 0 and %q\nstdout:\n%s", res.Code, res.Stderr, wantErr, res.Stdout)
	}
	return res
}

// uninstallCopiesPrompt pins the whole confirmation, including clause placement.
func uninstallCopiesPrompt(t *testing.T, stdout, root, storeClause string, remove, leave []string, extras ...string) string {
	t.Helper()
	clause := ""
	if len(remove) > 0 {
		clause = ", and remove these restore copies an interrupted upgrade kept: " + strings.Join(remove, ", ")
	}
	if len(leave) > 0 {
		if clause == "" {
			clause = ", and leave "
		} else {
			clause += "; leave "
		}
		clause += strings.Join(leave, ", ") + " (named like restore copies, but not as install.sh makes them)"
	}
	if len(extras) > 0 {
		clause += ", and also remove these other AD directories (a link is removed as a link, never what it points to): " + strings.Join(extras, ", ")
	}
	want := "uninstall.sh: --purge will rm -rf " + root + storeClause + clause + " — proceed? [y/N] "
	before, after, found := strings.Cut(stdout, want)
	if !found || strings.Count(stdout, "proceed? [y/N]") != 1 {
		t.Errorf("stdout lacks exact single prompt %q:\n%s", want, stdout)
		return stdout
	}
	return before + after
}

// uninstallCopiesOutput compares the exact set of restore-copy result lines.
func uninstallCopiesOutput(t *testing.T, stdout string, remove, leave []string) {
	t.Helper()
	var want, got []string
	for _, p := range remove {
		want = append(want, "uninstall.sh: purged restore copy "+p+" (kept by an interrupted upgrade)")
	}
	for _, p := range leave {
		want = append(want, "uninstall.sh: left "+p+" (named like a restore copy, but not as install.sh makes it); delete it yourself if it is not needed")
	}
	for _, line := range strings.Split(stdout, "\n") {
		if strings.HasPrefix(line, "uninstall.sh:") && (strings.Contains(line, "restore copy") || strings.Contains(line, "restore copies")) {
			got = append(got, line)
		}
	}
	// Removed and left entries may be interleaved as the inventory is traversed.
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("restore-copy result lines = %q; want %q\nstdout:\n%s", got, want, stdout)
	}
}

// uninstallCopiesNames recognizes a whole path followed by an output delimiter,
// so a short suffix or missing suffix cannot match a longer reported name.
func uninstallCopiesNames(text, path string) bool {
	for {
		_, tail, found := strings.Cut(text, path)
		if !found {
			return false
		}
		if tail == "" || strings.HasPrefix(tail, ",") || strings.HasPrefix(tail, ";") ||
			strings.HasPrefix(tail, " (") || strings.HasPrefix(tail, " —") || strings.HasPrefix(tail, "\n") {
			return true
		}
		// A prefix match must not hide a later, genuinely named occurrence.
		text = tail
	}
}

// TestUninstallRestoreCopiesKilledUpgrade (b.442): purge removes genuine copies
// stranded by SIGKILL at the swap, including a moved store's external sentinel.
func TestUninstallRestoreCopiesKilledUpgrade(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and installs v0.17.3 and v0.11.1")
	}
	for _, name := range []string{"R1_in_place_force", "R2_move_external_store_force", "R3_in_place_prompt_yes"} {
		t.Run(name, func(t *testing.T) {
			var h *moveHome
			var linkDir, sentinel, target string
			var flags []string
			if name == "R2_move_external_store_force" {
				var link string
				h, sentinel, link = newCopiesMoveHome(t, linksInHome)
				linkDir = filepath.Dir(link)
			} else {
				c, p := newCopiesCrossing(t)
				h, linkDir, flags = c.h, p.linkDir, c.valid()
				// Keep the genuine release target outside HOME: deleting the copy
				// must unlink its inner link without touching this binary.
				target = filepath.Join(h.Root, "protected-target")
				h.Copy(p.bin, target, 0o751)
				if err := os.Remove(p.link); err != nil {
					t.Fatal(err)
				}
				h.Link(target, p.link)
			}
			var targetBefore map[string]string
			if target != "" {
				targetBefore = treeSnap(t, target)
			}
			// StartInstall makes install.sh the process-group leader. The swap's
			// destination suffix is its pid; killing the group leaves no worker.
			h.WrapTool("cp", `if [[ "${!#}" == */bin/agent-director.tmp.* ]]; then
    dest="${!#}"
    kill -KILL -- "-${dest##*.}"
    exit 99
fi`)
			res := h.StartInstall(flags...).Wait(t)
			if res.Code != 137 {
				t.Fatalf("install exit = %d; want SIGKILL at swap (137)\nstdout:\n%s\nstderr:\n%s", res.Code, res.Stdout, res.Stderr)
			}
			if err := os.Remove(filepath.Join(h.Tools, "cp")); err != nil {
				t.Fatal(err)
			}
			var remove []string
			var linkCopies, sentinelCopies int
			for _, rel := range restoreCopyNames(t, h) {
				p := filepath.Join(h.Home, rel)
				switch {
				case filepath.Dir(p) == linkDir:
					linkCopies++
					remove = append(remove, p)
					if raw, err := os.Readlink(filepath.Join(p, "agent-director")); err != nil || target != "" && raw != target {
						t.Fatalf("killed run's link copy = %q, %v; want original target", raw, err)
					}
				case sentinel != "" && strings.HasPrefix(p, sentinel+".restore-"):
					sentinelCopies++
				}
			}
			if linkCopies != 1 || sentinel != "" && sentinelCopies != 1 {
				t.Fatalf("killed run's link/sentinel copies = %d/%d; want 1 link and external sentinel when move due", linkCopies, sentinelCopies)
			}
			if sentinel != "" {
				for _, rel := range restoreCopyNames(t, h) {
					p := filepath.Join(h.Home, rel)
					if strings.HasPrefix(p, sentinel+".restore-") {
						remove = append(remove, p)
					}
				}
			}
			t.Logf("killed upgrade left copies: %v", restoreCopyNames(t, h))
			args, input := []string{"--purge", "--force"}, ""
			if name == "R3_in_place_prompt_yes" {
				args, input = []string{"--purge"}, "y\n"
			}
			un := uninstallCopiesRun(t, h, linkDir, input, "", args...)
			stdout := un.Stdout
			if input != "" {
				stdout = uninstallCopiesPrompt(t, stdout, h.New, "", remove, nil)
			} else if strings.Contains(stdout, "proceed? [y/N]") {
				t.Errorf("--force prompted:\n%s", stdout)
			}
			uninstallCopiesOutput(t, stdout, remove, nil)
			if left := restoreCopyNames(t, h); len(left) != 0 {
				t.Errorf("b.442: purge left restore copies under HOME: %v; want none", left)
			}
			if target != "" && !maps.Equal(treeSnap(t, target), targetBefore) {
				t.Error("purge changed the copied link's target outside HOME")
			}
		})
	}
}

// TestUninstallRestoreCopiesSafety (b.442): inventory exact names and shapes,
// preserve everything else, and remove copies only after confirmed purge.
func TestUninstallRestoreCopiesSafety(t *testing.T) {
	for _, action := range []string{
		"mixed_yes", "only_left_yes", "plain", "aborted", "post_inventory",
		"fail_inner_unlink", "fail_copy_rmdir", "fail_sentinel_unlink",
		"linked_root", "refused_config", "covered_root", "covered_extra", "extras_prompt",
	} {
		t.Run(action, func(t *testing.T) {
			h := newMoveHome(t)
			linkDir := withLinkDir(h)
			if res := h.Install(); res.Code != 0 {
				t.Fatalf("ordinary install: %+v", res)
			}
			storeDir := filepath.Join(h.Home, "external-store")
			db := filepath.Join(storeDir, "state.db")
			h.Write(filepath.Join(h.New, "config.toml"), "[store]\ndb_path = \""+db+"\"\n", 0o600)
			h.Write(db, "external database\n", 0o600)
			sentinel := filepath.Join(storeDir, "migrate-authorized")
			h.Write(sentinel, "sentinel\n", 0o600)
			outside := filepath.Join(h.Root, "outside-HOME")
			h.Write(filepath.Join(outside, "target"), "must never change\n", 0o640)
			switch action {
			case "post_inventory", "fail_inner_unlink", "fail_copy_rmdir", "fail_sentinel_unlink",
				"linked_root", "refused_config", "covered_root", "covered_extra", "extras_prompt":
				uninstallCopiesEdge(t, h, linkDir, db, sentinel, outside, action)
				return
			}
			var protected, remove, leave, near []string
			protected = append(protected, outside)
			// Reverse creation order so the prompt has to sort each inventory.
			for i, kind := range []string{"inner_file", "extra_entry", "directory_link", "file", "sentinel_directory", "sentinel_link"} {
				base := filepath.Join(linkDir, "agent-director")
				if strings.HasPrefix(kind, "sentinel_") {
					base = sentinel
				}
				p := base + ".restore-20260101-000000." + string(rune('f'-i)) + "BC123"
				switch kind {
				case "file":
					h.Write(p, "not a link-copy directory\n", 0o640)
				case "directory_link":
					h.Link(outside, p)
				case "extra_entry":
					h.Link(filepath.Join(outside, "target"), filepath.Join(p, "agent-director"))
					h.Write(filepath.Join(p, ".extra"), "hidden extra entry\n", 0o600)
				case "inner_file":
					h.Write(filepath.Join(p, "agent-director"), "regular inner file\n", 0o700)
				case "sentinel_directory":
					h.Write(filepath.Join(p, "keep"), "not a sentinel copy\n", 0o600)
				case "sentinel_link":
					h.Link(filepath.Join(outside, "target"), p)
				}
				leave = append(leave, p)
				protected = append(protected, p)
			}
			// Prefix, timestamp and suffix near misses get the valid shape so
			// only exact-name matching keeps them out of the inventory.
			for _, name := range []string{
				"agent-director.restore-2026011-000000.ABC123",
				"agent-director.restore-202601011-000000.ABC123",
				"agent-director.restore-20260101-00000.ABC123",
				"agent-director.restore-20260101-0000000.ABC123",
				"agent-director.restore-20260101-000000.ABC12",
				"agent-director.restore-20260101-000000.ABC1234",
				"agent-director-admin.restore-20260101-000000.ABC123",
				"agent-director.restore-20260101-000000",
			} {
				p := filepath.Join(linkDir, name)
				h.Link(filepath.Join(outside, "target"), filepath.Join(p, "agent-director"))
				near = append(near, p)
				protected = append(protected, p)
				// Exercise the same name boundary for external sentinel copies.
				if strings.HasPrefix(name, "agent-director.") {
					p = filepath.Join(storeDir, strings.Replace(name, "agent-director", "migrate-authorized", 1))
					h.Write(p, "near sentinel name\n", 0o640)
					near = append(near, p)
					protected = append(protected, p)
				}
			}
			if action != "only_left_yes" {
				for _, stamp := range []string{"20260202-000000.ZYX987", "20260101-000000.ABC123"} {
					p := filepath.Join(linkDir, "agent-director.restore-"+stamp)
					h.Link(filepath.Join(outside, "target"), filepath.Join(p, "agent-director"))
					remove = append(remove, p)
					p = sentinel + ".restore-" + stamp
					h.Write(p, "sentinel copy\n", 0o600)
					remove = append(remove, p)
				}
			}
			// Physical paths, link entries sorted first, then sentinel entries.
			slices.Sort(remove)
			slices.Sort(leave)
			slices.SortStableFunc(remove, func(a, b string) int {
				return strings.Compare(filepath.Dir(b), filepath.Dir(a))
			})
			slices.SortStableFunc(leave, func(a, b string) int {
				return strings.Compare(filepath.Dir(b), filepath.Dir(a))
			})
			kept := slices.Clone(protected)
			if action == "plain" || action == "aborted" {
				kept = append(kept, remove...)
			}
			before := map[string]map[string]string{}
			for _, p := range kept {
				before[p] = treeSnap(t, p)
			}
			args, input := []string{"--purge"}, "y\n"
			if action == "plain" {
				args, input = nil, ""
			} else if action == "aborted" {
				input = "n\n"
			}
			// Use an alias to require physical inventory names in prompt/output.
			alias := filepath.Join(h.Home, "links-alias")
			h.Link(linkDir, alias)
			un := uninstallCopiesRun(t, h, alias, input, "", args...)
			stdout := un.Stdout
			if action != "plain" {
				storeClause := ", and remove the store " + db + " ([store] db_path in " + filepath.Join(h.New, "config.toml") + "): " + db + ", " + sentinel
				stdout = uninstallCopiesPrompt(t, stdout, h.New, storeClause, remove, leave)
			}
			for _, p := range near {
				if uninstallCopiesNames(un.Stdout, p) || uninstallCopiesNames(un.Stderr, p) {
					t.Errorf("near-miss name was reported: %s\n%s", p, un.Stdout)
				}
			}
			for p, want := range before {
				if got := treeSnap(t, p); !maps.Equal(got, want) {
					t.Errorf("protected path %s changed: before %v; after %v", p, want, got)
				}
			}
			if action == "plain" || action == "aborted" {
				uninstallCopiesOutput(t, stdout, nil, nil)
			} else {
				uninstallCopiesOutput(t, stdout, remove, leave)
				for _, p := range remove {
					if _, err := os.Lstat(p); !os.IsNotExist(err) {
						t.Errorf("restore copy %s after confirmed purge: %v; want absent", p, err)
					}
				}
				uninstallCopiesAdvice(t, leave)
				if !maps.Equal(treeSnap(t, outside), before[outside]) {
					t.Error("following deletion advice changed a symlink target")
				}
			}
		})
	}
}

// uninstallCopiesAdvice follows J50: "delete it yourself if it is not needed"
// (b.442), shared with uninstall_store_test.go's store-entry advice.
func uninstallCopiesAdvice(t *testing.T, paths []string) {
	t.Helper()
	t.Run("TestAdviceFollow_J50_UninstallDeleteUnneededRestoreEntry", func(t *testing.T) {
		for _, p := range paths {
			if err := os.RemoveAll(p); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Lstat(p); !os.IsNotExist(err) {
				t.Errorf("entry after following deletion advice: %s: %v", p, err)
			}
		}
	})
}

// uninstallCopiesSnapshot makes treeSnap comparable to a cp -a snapshot at a
// different root, retaining bytes, modes, link targets and modification times.
func uninstallCopiesSnapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	snap := map[string]string{}
	for p, value := range treeSnap(t, root) {
		snap[strings.TrimPrefix(p, root)] = value
	}
	return snap
}

// uninstallCopiesEdge adds b.442's recheck, removal-error and inventory-boundary
// rows to the same ordinary-install fixture and top-level test selector.
func uninstallCopiesEdge(t *testing.T, h *moveHome, linkDir, db, sentinel, outside, action string) {
	t.Helper()
	target := filepath.Join(outside, "target")
	protected := map[string]map[string]string{outside: treeSnap(t, outside)}
	cfg := filepath.Join(h.New, "config.toml")
	storeClause := ", and remove the store " + db + " ([store] db_path in " + cfg + "): " + db + ", " + sentinel
	wantErr := ""
	var extras, extraDirs []string
	if action == "covered_extra" || action == "extras_prompt" {
		extra := h.Old + ".pre-move-20260101-000000"
		h.Write(filepath.Join(extra, "state.db"), "old store\n", 0o600)
		extras = []string{extra + " (the old directory an upgrade kept)"}
		extraDirs = []string{extra}
	}
	if action == "covered_root" || action == "covered_extra" {
		covered := filepath.Join(h.New, "covered")
		if action == "covered_extra" {
			covered = filepath.Join(extraDirs[0], "covered")
		}
		db, sentinel, linkDir = filepath.Join(covered, "state.db"), filepath.Join(covered, "migrate-authorized"), covered
		h.Write(db, "covered store\n", 0o600)
		h.Write(sentinel, "covered sentinel\n", 0o600)
		alias := filepath.Join(h.Home, "covered-alias")
		h.Link(covered, alias)
		h.Write(cfg, "[store]\ndb_path = \""+filepath.Join(alias, "state.db")+"\"\n", 0o600)
		storeClause = ""
	}
	linkCopy := filepath.Join(linkDir, "agent-director.restore-20260101-000000.ABC123")
	sentinelCopy := sentinel + ".restore-20260101-000000.ABC123"
	h.Link(target, filepath.Join(linkCopy, "agent-director"))
	if err := os.Chmod(linkCopy, 0o700); err != nil {
		t.Fatal(err)
	}
	h.Write(sentinelCopy, "restore sentinel\n", 0o640)
	remove := []string{linkCopy, sentinelCopy}
	var leave, unnamed, failed []string
	offered := slices.Clone(remove)
	if action == "linked_root" {
		rootTarget := filepath.Join(h.Home, "root-target")
		if err := os.Rename(h.New, rootTarget); err != nil {
			t.Fatal(err)
		}
		h.Link(rootTarget, h.New)
		protected[rootTarget] = treeSnap(t, rootTarget)
		storeClause = ""
	}
	if action == "refused_config" {
		value := "~/external-store/state.db?mode=ro"
		h.Write(cfg, "[store]\ndb_path = \""+value+"\"\n", 0o600)
		storeClause = ", and leave any store [store] db_path puts outside it (the location could not be read from " + cfg + ")"
		wantErr = strings.Join([]string{
			"uninstall.sh: could not read [store] db_path from " + cfg + "; a store it puts outside " + h.New + " is left.",
			"  config  : " + cfg,
			"  line 2  : db_path = \"" + value + "\"",
			"  db_path's value holds a '?'. agent-director's store open reads",
			"  everything from the first '?' on as SQLite options, so it would not",
			"  open this path. Use a path without '?'.", "",
		}, "\n")
	}
	if action == "linked_root" || action == "refused_config" {
		offered, remove = []string{linkCopy}, []string{linkCopy}
		unnamed = append(unnamed, sentinelCopy)
		for _, p := range []string{db, sentinel, sentinelCopy} {
			protected[p] = treeSnap(t, p)
		}
	}
	if action == "covered_root" || action == "covered_extra" {
		offered, remove = nil, nil
		unnamed = append(unnamed, linkCopy, sentinelCopy)
	}
	var snapshots map[string]string
	if action == "post_inventory" {
		late := filepath.Join(linkDir, "agent-director.restore-20260303-000000.NEW123")
		extraSource := filepath.Join(h.Root, "extra-source")
		h.Write(extraSource, "added after confirmation\n", 0o640)
		snapshots = map[string]string{
			linkCopy:     filepath.Join(h.Root, "changed-link"),
			sentinelCopy: filepath.Join(h.Root, "changed-sentinel"),
			late:         filepath.Join(h.Root, "new-copy"),
		}
		// Root deletion is after confirmation and before restore-copy cleanup.
		// Save cp -a snapshots at the intervention itself, not after uninstall.
		h.WrapTool("rm", `if [[ "${!#}" == `+moveQuote(h.New)+` && "$1" == -rf ]]; then
    `+moveQuote(h.RealTool("cp"))+` -p -- `+moveQuote(extraSource)+` `+moveQuote(filepath.Join(linkCopy, ".extra"))+` || exit
    `+moveQuote(h.RealTool("rm"))+` -f -- `+moveQuote(sentinelCopy)+` || exit
    ln -s -- `+moveQuote(target)+` `+moveQuote(sentinelCopy)+` || exit
    mkdir -m 0700 -- `+moveQuote(late)+` || exit
    ln -s -- `+moveQuote(target)+` `+moveQuote(filepath.Join(late, "agent-director"))+` || exit
    cp -a -- `+moveQuote(linkCopy)+` `+moveQuote(snapshots[linkCopy])+` || exit
    cp -a -- `+moveQuote(sentinelCopy)+` `+moveQuote(snapshots[sentinelCopy])+` || exit
    cp -a -- `+moveQuote(late)+` `+moveQuote(snapshots[late])+` || exit
fi`)
		remove, leave = nil, []string{linkCopy, sentinelCopy}
		unnamed = append(unnamed, late)
	}
	if strings.HasPrefix(action, "fail_") {
		later := sentinel + ".restore-20260303-000000.DEF456"
		h.Write(later, "later independent copy\n", 0o600)
		offered = append(offered, later)
		tool, path, copyPath := "rm", filepath.Join(linkCopy, "agent-director"), linkCopy
		if action == "fail_copy_rmdir" {
			tool, path = "rmdir", linkCopy
		} else if action == "fail_sentinel_unlink" {
			path, copyPath = sentinelCopy, sentinelCopy
		}
		h.WrapTool(tool, `if [[ "${!#}" == `+moveQuote(path)+` ]]; then exit 1; fi`)
		failed = []string{copyPath}
		wantErr = "uninstall.sh: could not remove restore copy " + copyPath + "; delete it yourself if it is not needed\n"
		remove = nil
		for _, p := range offered {
			if p != copyPath {
				remove = append(remove, p)
			}
		}
		if action != "fail_copy_rmdir" {
			protected[copyPath] = treeSnap(t, copyPath)
		}
	}
	alias := filepath.Join(h.Home, "edge-links-alias")
	h.Link(linkDir, alias)
	un := uninstallCopiesRun(t, h, alias, "y\n", wantErr, "--purge")
	stdout := uninstallCopiesPrompt(t, un.Stdout, h.New, storeClause, offered, nil, extras...)
	uninstallCopiesOutput(t, stdout, remove, leave)
	for _, p := range unnamed {
		if uninstallCopiesNames(un.Stdout, p) || uninstallCopiesNames(un.Stderr, p) {
			t.Errorf("entry outside inventory was named: %s\nstdout:\n%s\nstderr:\n%s", p, un.Stdout, un.Stderr)
		}
	}
	for p, want := range protected {
		if got := treeSnap(t, p); !maps.Equal(got, want) {
			t.Errorf("protected path %s changed: before %v; after %v", p, want, got)
		}
	}
	for p, snapshot := range snapshots {
		if got, want := uninstallCopiesSnapshot(t, p), uninstallCopiesSnapshot(t, snapshot); !maps.Equal(got, want) {
			t.Errorf("post-inventory entry %s changed: snapshot %v; after %v", p, want, got)
		}
	}
	if action == "fail_copy_rmdir" {
		if got := restoreDescribe(t, linkCopy); got != "dir\t700\t0" {
			t.Errorf("failed rmdir left %q; want the empty original 0700 directory", got)
		}
	}
	gone := slices.Concat(remove, extraDirs)
	if action == "covered_root" || action == "covered_extra" {
		gone = append(gone, linkCopy, sentinelCopy)
	}
	for _, p := range gone {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Errorf("purged path %s remains: %v", p, err)
		}
	}
	if len(failed) > 0 || len(leave) > 0 {
		uninstallCopiesAdvice(t, slices.Concat(failed, leave))
		if !maps.Equal(treeSnap(t, outside), protected[outside]) {
			t.Error("following deletion advice changed a symlink target")
		}
	}
}
