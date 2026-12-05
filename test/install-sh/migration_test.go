package installsh_test

// The agent-rename migration of config.toml and the templates, end to end
// (SR-11.2, SR-11.3, SR-11.7, SR-14.4): the rewrite, its backups, modes and
// links, a re-run, the gate on the store's version, and the migration while the
// move of AD's directory is due. What it refuses is migration_refusals_test.go's.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/internal/store"
)

const (
	migOldConfig = "# agent-director config\n[defaults]\ninject_help_hook = true\ndisable_askuserquestion = true # keep\n\n[store]\nbusy_timeout_ms = 5000\n"
	migNewConfig = "# agent-director config\n[defaults]\ninject_help_hook = true\ndisable_ask_user = true # keep\n\n[store]\nbusy_timeout_ms = 5000\n"
)

// migShape is a template before the migration and what it becomes.
type migShape struct{ name, old, want string }

var migShapes = []migShape{
	{"header", // claude_args renamed, agent added before the first header
		"name = \"header\"\nclaude_args = [\"--model\", \"opus\"] # keep\n\n[extra_env]\nA = \"1\"\n",
		"name = \"header\"\nagent_args = [\"--model\", \"opus\"] # keep\n\nagent = \"claude\"\n[extra_env]\nA = \"1\"\n"},
	{"nohdr", // no header: agent appended
		"name = \"nohdr\"\ncwd = \"/work\"\n",
		"name = \"nohdr\"\ncwd = \"/work\"\nagent = \"claude\"\n"},
	{"quoted", // tables with quoted keys, and a claude_args inside one, stay byte for byte
		"name = \"quoted\"\n\n[extra_env]\n\"claude_args\" = \"kept\"\n\"my key\" = \"v\"\n\n[labels]\nclaude_args = \"also kept\"\n",
		"name = \"quoted\"\n\nagent = \"claude\"\n[extra_env]\n\"claude_args\" = \"kept\"\n\"my key\" = \"v\"\n\n[labels]\nclaude_args = \"also kept\"\n"},
	{"named", // already names an agent: no change, no backup
		"name = \"named\"\nagent = \"codex\"\nagent_args = [\"-m\", \"x\"]\n",
		"name = \"named\"\nagent = \"codex\"\nagent_args = [\"-m\", \"x\"]\n"},
}

// migShapeFiles are the shapes as template files.
func migShapeFiles() []migFile {
	var out []migFile
	for _, s := range migShapes {
		out = append(out, migTemplate(s.name, s.old))
	}
	return out
}

// migMigrated is an install's config.toml and templates, by path under AD's
// directory, with the text each shape becomes.
func migMigrated() map[string]string {
	want := map[string]string{"config.toml": migNewConfig}
	for _, s := range migShapes {
		want["templates/"+s.name+".toml"] = s.want
	}
	return want
}

func TestMigrationEndToEnd(t *testing.T) {
	h := newMoveHome(t)
	h.migLay(h.New, migStoreBelow, migOldConfig, migShapeFiles()...)
	before := h.Snapshot()
	res := moveMustInstall(t, h)

	h.migFilesAre(h.New, migMigrated())
	if v, cur := h.migStoreVersion(filepath.Join(h.New, "state.db")), moveCurrentVersion(t, h); v != cur {
		t.Errorf("the store's user_version = %s, want the current %s", v, cur)
	}
	// A backup beside each changed file holds its original bytes in its mode;
	// a file the migration did not change has none.
	got := h.Snapshot()
	changed := []string{"config.toml", "templates/header.toml", "templates/nohdr.toml", "templates/quoted.toml"}
	for _, rel := range changed {
		orig := before[filepath.Join(moveNewRel, rel)]
		bak := migBackups(filepath.Join(h.New, rel))
		if len(bak) != 1 {
			t.Errorf("backups of %s = %v, want exactly one", rel, bak)
			continue
		}
		brel, _ := filepath.Rel(h.Home, bak[0])
		if got[brel] != orig {
			t.Errorf("backup of %s = %s, want the original %s", rel, got[brel], orig)
		}
		if !strings.Contains(res.Stdout, "  migrate : "+filepath.Join(h.New, rel)+" migrated for the agent rename (copy: "+bak[0]+")") {
			t.Errorf("stdout has no migrate line for %s:\n%s", rel, res.Stdout)
		}
	}
	if all := h.migBackupsUnder(h.New); len(all) != len(changed) {
		t.Errorf("backups under the install = %v, want one per changed file (%d)", all, len(changed))
	}
}

// b.mte: copies can retain a rotated credential; every later install and plain
// uninstall must name them with a warning, while keeping their bytes and modes.
func TestMigrationCopyWarnings(t *testing.T) {
	h := newMoveHome(t)
	const oldValue = "decoy-old-0000-not-a-real-token"
	const newValue = "decoy-new-1111-not-a-real-token"
	const name = "tok,o'q\"$x`y`"
	template := "name = \"tok\"\nclaude_args = [\"--model\", \"opus\"]\n\n[extra_env]\nSERVICE_TOKEN = \"" + oldValue + "\"\n"
	h.migLay(h.New, migStoreBelow, migOldConfig, migFile{Name: "templates/" + name + ".toml", Text: template, Mode: 0o600})
	live := filepath.Join(h.New, "templates", name+".toml")
	crossing := moveMustInstall(t, h)

	var copies, rels []string
	for _, path := range []string{filepath.Join(h.New, "config.toml"), live} {
		backups := migBackups(path)
		if len(backups) != 1 {
			t.Fatalf("copies of %s = %v, want exactly one", path, backups)
		}
		copies = append(copies, backups[0])
		rel, err := filepath.Rel(h.Home, backups[0])
		if err != nil {
			t.Fatal(err)
		}
		rels = append(rels, rel)
	}
	if got := h.migRead(copies[1]); got != template {
		t.Fatal("template copy does not hold the original bytes")
	}
	kept := h.Snapshot()
	checkOutput := func(stage, stdout, stderr, phrase string) {
		t.Helper()
		output := stdout + "\n" + stderr
		for _, value := range []string{oldValue, newValue} {
			if strings.Contains(output, value) {
				t.Errorf("%s printed a decoy credential", stage)
			}
		}
		if phrase != "" {
			if got := copiesNamed(t, output, phrase, "agent-rename copies"); !reflect.DeepEqual(got, copies) {
				t.Errorf("%s inventory names %q; want exactly %q", stage, got, copies)
			}
			return
		}
		for _, copy := range copies {
			quoted := h.Run(h.S.Bash, "-c", `printf '%q' "$1"`, "bash", copy)
			if quoted.Code != 0 {
				t.Fatalf("quoting a migration-copy path: %+v", quoted)
			}
			found := false
			for _, line := range strings.Split(output, "\n") {
				if strings.Contains(line, "migrate :") && strings.Contains(line, quoted.Stdout) && strings.Contains(line, "token") {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("%s lacks a migrate line naming %s and warning about tokens", stage, copy)
			}
		}
	}
	checkOutput("crossing install", crossing.Stdout, crossing.Stderr, "")

	// Rotate only the live value. A user's similarly named file is not a
	// migration copy, and must not be included in the later warning scans.
	h.Write(live, strings.Replace(h.migRead(live), oldValue, newValue, 1), 0o600)
	other := live + ".pre-agent-rename.mine"
	h.Write(other, template, 0o600)
	later := moveMustInstall(t, h)
	checkOutput("later install", later.Stdout, later.Stderr, installRenameCopies)
	if strings.Contains(later.Stdout+later.Stderr, ".pre-agent-rename.mine") {
		t.Error("later install named a file without a migration timestamp")
	}
	migUnchanged(t, kept, h.Snapshot(), rels...)

	out, code := uninstallExit(t, h.Home, "", "", nil)
	if code != 0 {
		t.Fatalf("plain uninstall exited %d:\n%s", code, out)
	}
	checkOutput("plain uninstall", string(out), "", uninstallRenameCopies)
	if strings.Contains(string(out), ".pre-agent-rename.mine") {
		t.Error("plain uninstall named a file without a migration timestamp")
	}
	migUnchanged(t, kept, h.Snapshot(), rels...)
}

const (
	installRenameCopies   = "  copies  : agent-rename copies may hold tokens and can be deleted once the upgrade is confirmed:"
	uninstallRenameCopies = "uninstall.sh: agent-rename copies may hold tokens and can be deleted once the upgrade is confirmed:"
)

// J49 (b.mte): "agent-rename copies may hold tokens and can be deleted once
// the upgrade is confirmed:". Confirm the upgrade, shell-parse the inventory,
// delete exactly its paths, and rerun without losing unrelated files.
func TestAdviceFollow_J49_MigrationCopiesDeleteAndRerun(t *testing.T) {
	h := newMoveHome(t)
	const text = "name = \"tok\"\n"
	const name = "tok,o'q\"$x`y`"
	h.migLay(h.New, migStoreBelow, migOldConfig, migTemplate(name, text))
	live := filepath.Join(h.New, "templates", name+".toml")
	cfg := filepath.Join(h.New, "config.toml")
	installed := moveMustInstall(t, h)
	// A successful upgrade has the current store and the migrated live files.
	if got, want := h.migStoreVersion(filepath.Join(h.New, "state.db")), moveCurrentVersion(t, h); got != want {
		t.Fatalf("store version = %s; want current %s", got, want)
	}
	copies := append(migBackups(cfg), migBackups(live)...)
	wantKept := map[string]string{cfg: migNewConfig, live: text + "agent = \"claude\"\n"}
	for _, path := range []string{live + ".pre-agent-rename.mine", filepath.Join(h.New, "notes.txt")} {
		h.Write(path, "operator-owned\n", 0o600)
		wantKept[path] = "operator-owned\n"
	}
	for path, want := range wantKept {
		if h.migRead(path) != want {
			t.Fatalf("upgrade did not leave the expected live/user file %s", path)
		}
	}
	named := copiesNamed(t, installed.Stdout, installRenameCopies, "agent-rename copies")
	if len(copies) != 2 || !reflect.DeepEqual(named, copies) {
		t.Fatalf("inventory names %q; want the two crossing copies %q", named, copies)
	}
	for _, path := range named {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	rerun := moveMustInstall(t, h)
	if strings.Contains(rerun.Stdout+rerun.Stderr, "agent-rename copies") {
		t.Error("install still prints the copy inventory after its named paths were deleted")
	}
	for path, want := range wantKept {
		if h.migRead(path) != want {
			t.Errorf("deleting the inventory and rerunning changed unrelated file %s", path)
		}
	}
}

func TestMigrationBackupsBesideTheMergeBackup(t *testing.T) {
	h := newMoveHome(t)
	h.Flags = []string{"--no-symlink"} // hooks on: the inject_help_hook merge makes config.toml.bak.<ts>
	h.migLay(h.New, migStoreBelow, migOldConfig)
	moveMustInstall(t, h)

	cfg := filepath.Join(h.New, "config.toml")
	mig, bak := migBackups(cfg), mustGlob(t, cfg+".bak.*")
	if len(mig) != 1 || len(bak) != 1 {
		t.Fatalf("config.toml.pre-agent-rename.* = %v, config.toml.bak.* = %v; want one each", mig, bak)
	}
	if got := h.migRead(mig[0]); got != migOldConfig {
		t.Errorf("the migration's backup = %q, want the original config.toml", got)
	}
	// The merge runs after the migration, so its backup is the migrated file.
	if got := h.migRead(bak[0]); got != migNewConfig {
		t.Errorf("the merge's backup = %q, want the migrated config.toml", got)
	}
	if got := h.migRead(cfg); got != migNewConfig {
		t.Errorf("config.toml = %q, want the migrated bytes (the merge found the hook set)", got)
	}
}

func mustGlob(t *testing.T, pattern string) []string {
	t.Helper()
	m, err := filepath.Glob(pattern)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestMigrationModes(t *testing.T) {
	h := newMoveHome(t)
	private := migFile{Name: "templates/private.toml", Text: "name = \"private\"\n", Mode: 0o600}
	open := migFile{Name: "templates/open.toml", Text: "name = \"open\"\n", Mode: 0o640}
	h.migLay(h.New, migStoreBelow, migOldConfig, private, open)
	moveMustInstall(t, h)

	for _, f := range []migFile{private, open} {
		path := filepath.Join(h.New, f.Name)
		for _, p := range append([]string{path}, migBackups(path)...) {
			if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != f.Mode {
				t.Errorf("%s: mode %v, %v; want %v", p, fi.Mode().Perm(), err, f.Mode)
			}
		}
		if bak := migBackups(path); len(bak) != 1 {
			t.Errorf("backups of %s = %v, want one", f.Name, bak)
		}
		if got := h.migRead(path); got != f.Text+"agent = \"claude\"\n" {
			t.Errorf("%s = %q, want the agent appended", f.Name, got)
		}
	}
}

func TestMigrationThroughLinks(t *testing.T) {
	h := newMoveHome(t)
	dots := filepath.Join(h.Home, "dotfiles")
	h.Write(filepath.Join(dots, "config.toml"), migOldConfig, 0o640)
	h.Write(filepath.Join(dots, "linked.toml"), migShapes[1].old, 0o600)
	h.migLay(h.New, migStoreBelow, "")
	h.Link("../../dotfiles/config.toml", filepath.Join(h.New, "config.toml"))
	h.Link(filepath.Join(dots, "linked.toml"), filepath.Join(h.New, "templates", "linked.toml"))
	moveMustInstall(t, h)

	for link, want := range map[string]struct{ target, text string }{
		"config.toml":           {"../../dotfiles/config.toml", migNewConfig},
		"templates/linked.toml": {filepath.Join(dots, "linked.toml"), migShapes[1].want},
	} {
		p := filepath.Join(h.New, link)
		if tgt, err := os.Readlink(p); err != nil || tgt != want.target {
			t.Errorf("%s: link %q, %v; want it kept as %q", link, tgt, err, want.target)
		}
		if got := h.migRead(p); got != want.text {
			t.Errorf("%s reads %q through the link, want %q", link, got, want.text)
		}
		// The backup is a regular copy beside the link.
		bak := migBackups(p)
		if len(bak) != 1 {
			t.Errorf("backups of %s = %v, want one", link, bak)
			continue
		}
		if fi, err := os.Lstat(bak[0]); err != nil || !fi.Mode().IsRegular() {
			t.Errorf("backup %s is not a regular file: %v, %v", bak[0], fi, err)
		}
	}
	// The targets keep their modes, and so do the backups of them.
	for p, mode := range map[string]os.FileMode{filepath.Join(dots, "config.toml"): 0o640, filepath.Join(dots, "linked.toml"): 0o600} {
		if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != mode {
			t.Errorf("%s: mode %v, %v; want %v", p, fi.Mode().Perm(), err, mode)
		}
	}
	for p, mode := range map[string]os.FileMode{filepath.Join(h.New, "config.toml"): 0o640, filepath.Join(h.New, "templates", "linked.toml"): 0o600} {
		if fi, err := os.Stat(migBackups(p)[0]); err != nil || fi.Mode().Perm() != mode {
			t.Errorf("backup of %s: mode %v, %v; want %v", p, fi.Mode().Perm(), err, mode)
		}
	}
}

// TestMigrationRerunOverMigratedFiles: files that are already migrated, over a
// store still below the rename (a first run that stopped before the store), are
// not read as changes: no write, no new backup.
func TestMigrationRerunOverMigratedFiles(t *testing.T) {
	h := newMoveHome(t)
	var files []migFile
	for _, s := range migShapes {
		files = append(files, migTemplate(s.name, s.want))
	}
	h.migLay(h.New, migStoreBelow, migNewConfig, files...)
	before := h.Snapshot()
	res := moveMustInstall(t, h)

	if !strings.Contains(res.Stdout, "  migrate : config.toml and the templates need no agent-rename change") {
		t.Errorf("stdout lacks the no-change line:\n%s", res.Stdout)
	}
	migUnchanged(t, before, h.Snapshot(), moveNewRel+"/config.toml", moveNewRel+"/templates")
	if got := h.migBackupsUnder(h.New); len(got) != 0 {
		t.Errorf("backups = %v, want none", got)
	}
	if v, cur := h.migStoreVersion(filepath.Join(h.New, "state.db")), moveCurrentVersion(t, h); v != cur {
		t.Errorf("the store's user_version = %s, want the current %s", v, cur)
	}
}

// migLater is a template made after the upgrade: no agent, a multi-line
// agent_args array. Read as top-level lines it would be refused.
const migLater = "name = \"later\"\nagent_args = [\n  \"--model\",\n  \"opus\",\n]\n"

// These are user-owned bytes, including old files without a delivery key.
// An upgrade must neither parse/normalize them nor backfill that key.
func migDeliveryTemplates() []migFile {
	return []migFile{
		migTemplate("pre-setting", "# old Claude preset: keep spacing\nagent = 'claude'  # no delivery\nagent_args = [ '--model', 'opus' ]\n"),
		migTemplate("agent-less", "# resolve the agent on the call\nagent_args = [\n  '--model', 'opus',\n]\n"),
		migTemplate("typed", "# operator chose typed\nagent = 'claude'\ndelivery  = 'typed' # keep me\n"),
		migTemplate("covered", "# operator chose hooks\nagent='claude'\ndelivery = 'busy_send'\n\n[labels]\npurpose = 'preserve bytes'\n"),
	}
}

func TestMigrationGate(t *testing.T) {
	later, old := migTemplate("later", migLater), migTemplate("old", migShapes[0].old)
	rows := []struct {
		name  string
		store migStoreKind
		files []migFile
	}{
		{"v9-reads-no-template", migStoreV9, []migFile{later, old}},
		{"v10-reads-no-template", migStoreV10, []migFile{later, old}},
		{"current-reads-no-template", migStoreAt, append([]migFile{later, old}, migDeliveryTemplates()...)},
		{"no-store-reads-and-changes-nothing", migNoStore, []migFile{later, old}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			h := newMoveHome(t)
			h.migLay(h.New, row.store, migNewConfig, row.files...)
			before := h.Snapshot()
			res := moveMustInstall(t, h)
			migUnchanged(t, before, h.Snapshot(), moveNewRel+"/config.toml", moveNewRel+"/templates")
			if got := h.migBackupsUnder(h.New); len(got) != 0 {
				t.Errorf("backups = %v, want none", got)
			}
			if v, current := h.migStoreVersion(filepath.Join(h.New, "state.db")), moveCurrentVersion(t, h); v != current {
				t.Errorf("installed store version %s; want current %s", v, current)
			}
			if strings.Contains(res.Stdout, "migrate :") {
				t.Errorf("stdout reports a migration:\n%s", res.Stdout)
			}
		})
	}

	t.Run("no-store-and-the-old-key-stops-at-the-store-open", func(t *testing.T) {
		h := newMoveHome(t)
		h.migLay(h.New, migNoStore, migOldConfig, migTemplate("later", migLater), migTemplate("old", migShapes[0].old))
		before := h.Snapshot()
		res := h.Install()
		moveWant{Code: 5, Err: "ErrConfigMalformed", Stderr: []string{"disable_ask_user"}}.Check(t, h, res)
		migUnchanged(t, before, h.Snapshot(), moveNewRel+"/config.toml", moveNewRel+"/templates")
		if got := h.migBackupsUnder(h.New); len(got) != 0 {
			t.Errorf("backups = %v, want none", got)
		}
	})
}

func TestMigrationWhileTheMoveIsDue(t *testing.T) {
	t.Run("below-the-hop-reads-the-old-directory-and-migrates-the-new-one", func(t *testing.T) {
		h := newMoveHome(t)
		h.BuildOld(withMoveConfig(func(*moveHome) string { return migOldConfig }))
		h.migLay(h.Old, migNoStore, "", migShapeFiles()...)
		before := h.Snapshot()
		moveMustInstall(t, h)

		got := h.Snapshot()
		kept := moveKeptDir(t, h)
		if d := moveDiff(moveUnder(before, moveOldRel), moveUnder(got, kept)); d != "" {
			t.Errorf("the kept directory is not the original:\n%s", d)
		}
		h.migFilesAre(h.New, migMigrated())
		for _, rel := range []string{"config.toml", "templates/header.toml", "templates/nohdr.toml", "templates/quoted.toml"} {
			if bak := migBackups(filepath.Join(h.New, rel)); len(bak) != 1 {
				t.Errorf("backups of %s in the new directory = %v, want one", rel, bak)
			}
		}
		// BuildOld's own worker and reviewer templates are migrated too.
		if all := h.migBackupsUnder(h.New); len(all) != 6 {
			t.Errorf("backups in the new directory = %v, want six", all)
		}
		if all := h.migBackupsUnder(h.Home); len(all) != 6 {
			t.Errorf("backups under HOME = %v, want only the six in the new directory", all)
		}
		for _, p := range h.migBackupsUnder(filepath.Join(h.Home, kept)) {
			t.Errorf("the kept directory holds a backup: %s", p)
		}
	})

	t.Run("store-at-the-hop-outside-the-old-directory-migrates-nothing", func(t *testing.T) {
		h := newMoveHome(t)
		db := filepath.Join(h.Home, "data", "state.db")
		h.migMakeStore(db)
		cfg := moveConfig(db, 5000)
		h.BuildOld(withMoveNoStore(), withMoveConfig(func(*moveHome) string { return cfg }))
		h.migLay(h.Old, migNoStore, "", migShapeFiles()...)
		before := h.Snapshot()
		moveMustInstall(t, h)

		got := h.Snapshot()
		original := moveUnder(before, moveOldRel)
		for _, rel := range []string{"config.toml", "templates/header.toml", "templates/nohdr.toml", "templates/quoted.toml", "templates/named.toml", "templates/worker.toml", "templates/reviewer.toml"} {
			if got[moveNewRel+"/"+rel] != original[rel] {
				t.Errorf("new %s = %s, want the original's %s", rel, got[moveNewRel+"/"+rel], original[rel])
			}
		}
		if all := h.migBackupsUnder(h.Home); len(all) != 0 {
			t.Errorf("backups = %v, want none", all)
		}
	})
}

// TestMigrationExemptCoreHop: the exempt v20→v21 hop through the real
// installer (SR-7.1; Plan b.xis "Exempt-hop authorization"). A genuine
// v0.18.4 install's v20 store, upgraded by this tree's installer, takes the
// post-v16 path: the ordinary list open with the exact sentinel step 3 writes
// beside the resolved store, no migrate-journal. It lands at the current
// version with the busy-send core and the row's conversation and current
// Launch, and consumes the sentinel. The core's spawns.template_name (b.7ff
// SR-2.1, D2) is nullable TEXT with no default after turn_starts, NULL on every
// migrated row, and the installed binary recognizes the core it migrated
// (its list opens the store). A second install is file-only and
// writes no sentinel; v0.18.4's own binary then refuses the store
// (ErrSchemaMismatch) and leaves it as it is, so the way back is the
// restore of docs/migration-guide.md §5.
func TestMigrationExemptCoreHop(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and installs v0.18.4")
	}
	r := genuineRelease(t, "v0.18.4")
	h := newMoveHome(t)
	h.InstallRelease(r)
	db := filepath.Join(h.New, "state.db")
	if v := moveUserVersion(t, h, db); v != "20" {
		t.Fatalf("v0.18.4 made a store at v%s; want v20", v)
	}
	h.Sqlite(db, "INSERT INTO spawns (instance_id, state, cwd, tmux_session_name, relay_mode, agent, life_number, launch_token) "+
		"VALUES ('kept', 'ended', '/work/kept', 'ad-kept', 'off', 'codex', 2, '0123456789abcdef');")
	current := moveCurrentVersion(t, h)
	sentinel := filepath.Join(h.New, "migrate-authorized")
	// The historical binary is finished before files with the new key exist.
	for _, f := range migDeliveryTemplates() {
		h.Write(filepath.Join(h.New, f.Name), f.Text, 0o600)
	}
	templates := h.Snapshot()

	res := moveMustInstall(t, h)
	migUnchanged(t, templates, h.Snapshot(), moveNewRel+"/templates")
	if backups := h.migBackupsUnder(h.New); len(backups) != 0 {
		t.Errorf("core-hop upgrade created Template migration backups: %v", backups)
	}
	for _, line := range []string{"  schema  : authorized migration v20→v" + current + " (sentinel " + sentinel + ")",
		"  schema  : migration verified — state.db now at v" + current} {
		if !strings.Contains(res.Stdout, line+"\n") {
			t.Errorf("stdout lacks %q:\n%s", line, res.Stdout)
		}
	}
	for _, crossing := range []string{"  journal :", "  cutover :"} {
		if strings.Contains(res.Stdout, crossing) {
			t.Errorf("a post-v16 upgrade took the cutover path (%q):\n%s", crossing, res.Stdout)
		}
	}
	if _, err := os.Lstat(sentinel); !os.IsNotExist(err) {
		t.Errorf("the hop's authorization was not consumed: %v", err)
	}
	want := fmt.Sprintf("codex|%s|migrated|current|2|0123456789abcdef|1|0\n", store.BusySendCoverageForAgent("codex"))
	if got := h.Sqlite(db, "SELECT c.provider, c.busy_send, l.kind, l.phase, l.life_number, l.launch_token, "+
		"s.busy_conversation_id = c.conversation_id, s.turn_starts FROM spawns s JOIN busy_conversations c USING (instance_id) "+
		"JOIN busy_send_launches l ON l.conversation_id = c.conversation_id WHERE s.instance_id = 'kept';", "-readonly"); got != want {
		t.Errorf("the row's recorded conversation and Launch = %q; want %q", got, want)
	}
	if got := h.Sqlite(db, "SELECT value = 'busy-send-core-v1:' || (SELECT value FROM store_meta WHERE key = 'store_id') FROM store_meta WHERE key = 'busy_send_core';", "-readonly"); got != "1\n" {
		t.Errorf("busy-send core identity check = %q; want 1", got)
	}
	const templateTail = `SELECT name || '|' || type || '|' || "notnull" || '|' || ifnull(dflt_value, 'no default') FROM pragma_table_info('spawns')
		WHERE cid >= (SELECT cid FROM pragma_table_info('spawns') WHERE name = 'turn_starts') ORDER BY cid;`
	if got, want := h.Sqlite(db, templateTail, "-readonly"), "turn_starts|INTEGER|1|0\ntemplate_name|TEXT|0|no default\n"; got != want {
		t.Errorf("spawns' last columns = %q; want %q, the nullable Template name last", got, want)
	}
	if got := h.Sqlite(db, "SELECT count(*) > 0 AND count(*) = sum(template_name IS NULL), quote((SELECT template_name FROM spawns WHERE instance_id = 'kept')) FROM spawns;", "-readonly"); got != "1|NULL\n" {
		t.Errorf("migrated rows' template_name check = %q; want every row NULL, kept's included (1|NULL)", got)
	}
	moveListHas(t, h, "kept")

	migrated := h.Sqlite(db, ".dump")
	res = moveMustInstall(t, h)
	migUnchanged(t, templates, h.Snapshot(), moveNewRel+"/templates")
	if line := "  schema  : not inspected (file-only upgrade)"; !strings.Contains(res.Stdout, line+"\n") {
		t.Errorf("the second install's stdout lacks %q:\n%s", line, res.Stdout)
	}
	if _, err := os.Lstat(sentinel); !os.IsNotExist(err) {
		t.Errorf("the second install wrote a sentinel: %v", err)
	}
	if got := h.Sqlite(db, ".dump"); got != migrated {
		t.Error("the second install changed the store")
	}
	old := h.Run(r.Pair.Main, "list")
	if old.Code == 0 || !strings.Contains(old.Stderr, `"err_name":"ErrSchemaMismatch"`) {
		t.Errorf("v0.18.4's list over the v%s store: exit %d, stderr %q; want an ErrSchemaMismatch refusal", current, old.Code, old.Stderr)
	}
	if got := h.Sqlite(db, ".dump"); got != migrated {
		t.Error("v0.18.4's refused open changed the store")
	}
}

// G10 (doc-review D3): after a committed cutover's verification failed, the
// operator's direct command refuses the unresolved root with
// legacy_root_access_unestablished's action, "make the store and every legacy
// root owned by the user running the migration and private to it (chmod 0600
// the store, chmod 0700 each root, and remove any access-control entry, for example chmod -N <path>), keep the maintenance window, then re-run
// this release's installer with a new --journal-backup, which finishes any
// pending schema step, then run migrate-journal with a new --backup-dir until
// it exits 0 with authority "sqlite"", followed literally: the fix, the
// installer (its ordinary list on this current store), then the direct
// command to authority sqlite.
func TestAdviceFollow_G10_PostcommitAdministratorVerification(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("administrator process inventory requires Linux")
	}
	h := newMoveHome(t)
	moveMustInstall(t, h)
	t.Setenv("HOME", h.Home)
	current := moveCurrentVersion(t, h)
	db := filepath.Join(h.Home, "custom", "state.db")
	h.WriteStore(db) // genuine released schema, never a reset current store
	prior := h.migStoreVersion(db)
	h.Sqlite(db, moveLiveRow("ended"))
	h.Write(filepath.Join(h.New, "config.toml"), moveConfig(db, 5000), 0600)
	roots := []string{filepath.Join(h.New, "input"), filepath.Join(h.Old, "input"), filepath.Join(h.Home, "additional-one"), filepath.Join(h.Home, "additional-two")}
	for _, root := range roots {
		if root == filepath.Join(h.Old, "input") {
			continue // established absent; both invoking-HOME roots still belong in the manifest
		}
		if err := os.MkdirAll(root, 0700); err != nil {
			t.Fatal(err)
		}
		h.Write(filepath.Join(root, "provider.log"), "preserved provider evidence\x00\xff", 0600)
	}
	extra := roots[2:]
	roots = append([]string(nil), roots...)
	sort.Strings(roots)
	recovery := filepath.Join(h.Home, "original-recovery")
	verification := filepath.Join(h.Home, "verification-backup")
	sentinel := filepath.Join(filepath.Dir(db), "migrate-authorized")
	h.Write(sentinel, fmt.Sprintf(`{"from":%s,"to":%s}`, prior, current), 0600)
	checks := 0
	lostAccess := errors.New("postcommit root access lost")
	result, err := store.MigrateInputJournal(context.Background(), db, roots, recovery, func(context.Context, string, []string) error {
		checks++
		if checks == 3 { // existing verification seam, after the atomic commit
			if err := os.Chmod(extra[1], 0755); err != nil {
				t.Fatal(err)
			}
			return lostAccess
		}
		return nil
	})
	if !errors.Is(err, lostAccess) || checks != 3 || result.Authority != "sqlite" || result.Backup != recovery || err.Error() != "SQLite cutover committed; keep the maintenance boundary and restart administrator verification: postcommit root access lost" {
		t.Fatalf("must reach postcommit verification failure: %+v, %v (checks %d)", result, err, checks)
	}
	if got := h.Sqlite(db, "PRAGMA user_version; SELECT value FROM store_meta WHERE key='native_input_authority';"); got != current+"\nsqlite-v1:"+result.StoreID+"\n" {
		t.Fatalf("failure did not leave committed SQLite authority: %q", got)
	}
	if _, err := os.Lstat(sentinel); !os.IsNotExist(err) {
		t.Fatalf("committed transition did not consume its original sentinel: %v", err)
	}
	// Preserve a real later database write across the current-authority retry.
	h.Sqlite(db, "UPDATE spawns SET labels='{\"after_commit\":\"retained\"}' WHERE instance_id='live-ended';")
	retained := h.PhysicalSnapshot() // never open the sole recovery DB copy
	moveMustInstall(t, h, "--journal-legacy-root", extra[0], "--journal-legacy-root", extra[1])
	wantDB := h.Sqlite(db, ".dump")
	if _, err := os.Stat(verification); !os.IsNotExist(err) {
		t.Fatalf("ordinary installer created a verification backup: %v", err)
	}

	doc := h.migRead("../../docs/operator-actions.md")
	_, section, ok := strings.Cut(doc, "## Upgrading the native-input journal\n")
	if !ok {
		t.Fatal("journal upgrade procedure missing")
	}
	section, _, _ = strings.Cut(section, "\n## ")
	var command string
	for _, line := range strings.Split(section, "\n") {
		if strings.HasPrefix(line, "~/.config/agent-director/admin/agent-director-admin ") {
			if command != "" {
				t.Fatal("ambiguous direct administrator command")
			}
			command = line
		}
	}
	const expectedCommand = "~/.config/agent-director/admin/agent-director-admin --store-path /absolute/actual-state.db migrate-journal --maintenance-window --roots-complete --backup-dir /absolute/new-verification-backup --legacy-root /absolute/additional/input"
	if command != expectedCommand {
		t.Fatalf("direct administrator verification command changed: %q", command)
	}
	const expectedOutcome = "Use the same invoking `HOME`, actual DB and complete root list as the failed run; omit or repeat `--legacy-root` as in step 3. Choose a new exclusive backup directory. This retry backup can contain the already-migrated store: retain the original pre-upgrade recovery backup separately. Require exit 0 and `authority: \"sqlite\"`; an authority field on an error is not successful verification. An already-current store needs no new sentinel. Rerunning the installer on it uses ordinary `list` and does not replace this administrator verification. If the schema transition is still pending, step 3 supplies its authorization."
	if !strings.Contains(strings.Join(strings.Fields(section), " "), expectedOutcome) {
		t.Fatal("postcommit verification conditions changed; recheck the literal follow")
	}
	// Substitute only the documented operands, repeating the additional-root
	// pair for our two roots; execute the command read from the actual runbook.
	commandWith := func(backup string) string {
		return strings.NewReplacer(
			"/absolute/actual-state.db", moveQuote(db),
			"/absolute/new-verification-backup", moveQuote(backup),
			"/absolute/additional/input", moveQuote(extra[0])+" --legacy-root "+moveQuote(extra[1]),
		).Replace(command)
	}
	refusedBackup := filepath.Join(h.Home, "refused-verification-backup")
	refused := h.Run(h.S.Bash, "-c", commandWith(refusedBackup))
	var failure struct {
		Name    string `json:"err_name"`
		Details struct {
			Refusal        struct{ Reason, Action string }
			Cutover        string `json:"cutover"`
			StepsCommitted *bool  `json:"steps_committed"`
		} `json:"details"`
	}
	const action = "make the store and every legacy root owned by the user running the migration and private to it (chmod 0600 the store, chmod 0700 each root, and remove any access-control entry, for example chmod -N <path>), keep the maintenance window, then re-run this release's installer with a new --journal-backup, which finishes any pending schema step, then run migrate-journal with a new --backup-dir until it exits 0 with authority \"sqlite\""
	if err := json.Unmarshal([]byte(refused.Stderr), &failure); err != nil || refused.Code != 1 || refused.Stdout != "" || failure.Name != "ErrJournalMigrationRefused" || failure.Details.Refusal.Reason != "legacy_root_access_unestablished" || failure.Details.Refusal.Action != action {
		t.Fatalf("direct verification must still refuse the unresolved root: %+v (%v)", refused, err)
	}
	// Its first verification refuses before the lock: nothing committed.
	if d := failure.Details; d.Cutover != "not_committed" || d.StepsCommitted == nil || *d.StepsCommitted {
		t.Fatalf("refusal's commit state = %q, steps %v; want not_committed, false", d.Cutover, d.StepsCommitted)
	}
	if _, err := os.Stat(refusedBackup); !os.IsNotExist(err) {
		t.Fatalf("refused verification created a backup: %v", err)
	}
	// Literally: chmod 0600 the store and 0700 each (existing) root, re-run
	// this release's installer with a new --journal-backup, then
	// migrate-journal with a new --backup-dir.
	if err := os.Chmod(db, 0600); err != nil {
		t.Fatal(err)
	}
	for _, root := range roots {
		if err := os.Chmod(root, 0700); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	moveMustInstall(t, h, "--journal-legacy-root", extra[0], "--journal-legacy-root", extra[1], "--journal-backup", filepath.Join(h.Home, "installer-backup"))
	passed := h.Run(h.S.Bash, "-c", commandWith(verification))
	var verified store.InputMigrationResult
	if err := json.Unmarshal([]byte(passed.Stdout), &verified); err != nil || passed.Code != 0 || passed.Stderr != "" || verified != (store.InputMigrationResult{StoreID: result.StoreID, Authority: "sqlite", Backup: verification}) {
		t.Fatalf("cause-clears direct verification must succeed: %+v, result %+v (%v)", passed, verified, err)
	}
	if got := h.Sqlite(db, ".dump"); got != wantDB {
		t.Fatalf("verification changed committed database state:\n%s", got)
	}
	if _, err := os.Lstat(sentinel); !os.IsNotExist(err) {
		t.Fatalf("current-authority retry manufactured a sentinel: %v", err)
	}
	for _, backup := range []string{recovery, verification} {
		if got := h.migRead(filepath.Join(backup, "COMPLETE")); got != "stopped-writer pre-upgrade backup\n" {
			t.Fatalf("incomplete backup %s: %q", backup, got)
		}
		var manifest struct {
			Database string
			Roots    []string
		}
		if err := json.Unmarshal([]byte(h.migRead(filepath.Join(backup, "manifest.json"))), &manifest); err != nil || manifest.Database != db || !reflect.DeepEqual(manifest.Roots, roots) {
			t.Fatalf("backup did not retain the actual database and every root: %+v (%v)", manifest, err)
		}
		for i := range roots {
			if roots[i] == filepath.Join(h.Old, "input") {
				if _, err := os.Lstat(filepath.Join(backup, fmt.Sprintf("legacy-%d", i))); !os.IsNotExist(err) {
					t.Fatalf("backup invented the absent invoking-home root: %v", err)
				}
				continue
			}
			if got := h.migRead(filepath.Join(backup, fmt.Sprintf("legacy-%d", i), "provider.log")); got != "preserved provider evidence\x00\xff" {
				t.Fatalf("backup omitted evidence in root %d: %q", i, got)
			}
		}
		// Inspect separate copies, preserving both retained backup sets exactly.
		inspection := filepath.Join(t.TempDir(), "state.db")
		rollbackRestoreStore(t, h, inspection, rollbackStoreCopy(t, filepath.Join(backup, "database")))
		wantVersion := prior
		if backup == verification {
			wantVersion = current
			if got := h.Sqlite(inspection, ".dump"); got != wantDB {
				t.Fatal("verification backup is not the existing committed authority")
			}
		}
		if got := h.migStoreVersion(inspection); got != wantVersion {
			t.Fatalf("backup version = %s, want %s", got, wantVersion)
		}
	}
	migUnchanged(t, retained, h.PhysicalSnapshot(), "original-recovery")
	t.Log("postcommit failure, ordinary installer bypass, direct refusal, cause-clears verification: PASS; original recovery retained, no new sentinel or reimport")
}

// G14: the direct administrator command over a store with no migration
// authorization refuses authorization_missing, whose action is "the installer
// writes the migration authorization, which migrate-journal never does:
// re-run this release's installer with a new --journal-backup, which finishes
// any pending schema step, then run migrate-journal with a new --backup-dir
// until it exits 0 with authority "sqlite"; the store was not changed".
// Followed literally: the installer migrates the store, then the direct
// command verifies it.
func TestAdviceFollow_G14_AuthorizationMissingRunsInstaller(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("administrator process inventory requires Linux")
	}
	h := newMoveHome(t)
	// This is legacy/exempt authorization advice. A versioned layout with an
	// old configured store instead follows the explicit non-purge recovery
	// covered by TestStagedRetainedCustomStoreExemptRecovery.
	h.Copy(h.Pair.Main, filepath.Join(h.New, "bin/agent-director"), 0755)
	h.Copy(h.Pair.Admin, filepath.Join(h.New, "admin/agent-director-admin"), 0700)
	current := moveCurrentVersion(t, h)
	db := filepath.Join(h.Home, "custom", "state.db")
	h.WriteStore(db) // genuine released schema, with the fixture's journal flags and no sentinel
	// A private store, as the verifier requires.
	if err := os.Chmod(db, 0600); err != nil {
		t.Fatal(err)
	}
	h.Write(filepath.Join(h.New, "config.toml"), moveConfig(db, 5000), 0600)
	sentinel := filepath.Join(filepath.Dir(db), "migrate-authorized")
	if _, err := os.Lstat(sentinel); !os.IsNotExist(err) {
		t.Fatalf("the fixture wrote a sentinel: %v", err)
	}
	before := h.Sqlite(db, ".dump")
	backup := filepath.Join(h.Home, "direct-backup")
	refused := h.Run(h.S.Bash, "-c", "~/.config/agent-director/admin/agent-director-admin --store-path "+moveQuote(db)+" migrate-journal --maintenance-window --roots-complete --backup-dir "+moveQuote(backup))
	var failure struct {
		Name    string `json:"err_name"`
		Details struct {
			Refusal        struct{ Reason, Action string }
			Cutover        string `json:"cutover"`
			StepsCommitted *bool  `json:"steps_committed"`
		} `json:"details"`
	}
	const action = "the installer writes the migration authorization, which migrate-journal never does: re-run this release's installer with a new --journal-backup, which finishes any pending schema step, then run migrate-journal with a new --backup-dir until it exits 0 with authority \"sqlite\"; the store was not changed"
	if err := json.Unmarshal([]byte(refused.Stderr), &failure); err != nil || refused.Code != 1 || refused.Stdout != "" || failure.Name != "ErrJournalMigrationRefused" || failure.Details.Refusal.Reason != "authorization_missing" || failure.Details.Refusal.Action != action {
		t.Fatalf("direct migrate-journal without authorization: %+v (%v)", refused, err)
	}
	if d := failure.Details; d.Cutover != "not_committed" || d.StepsCommitted == nil || *d.StepsCommitted {
		t.Fatalf("refusal's commit state = %q, steps %v; want not_committed, false", d.Cutover, d.StepsCommitted)
	}
	if _, err := os.Lstat(backup); !os.IsNotExist(err) {
		t.Fatalf("the refusal made a backup: %v", err)
	}
	if got := h.Sqlite(db, ".dump"); got != before {
		t.Fatal("the refusal changed the store")
	}
	// Literally: this release's installer with its journal flags and a new
	// --journal-backup (the fixture's, not yet made), then migrate-journal
	// with a new --backup-dir.
	moveMustInstall(t, h)
	if got := h.migStoreVersion(db); got != current {
		t.Fatalf("store at v%s after the installer; want v%s", got, current)
	}
	if got := h.Sqlite(db, "SELECT value FROM store_meta WHERE key='native_input_authority';"); !strings.HasPrefix(got, "sqlite-v1:") {
		t.Fatalf("native_input_authority = %q; want sqlite-v1:<store id>", got)
	}
	if _, err := os.Lstat(sentinel); !os.IsNotExist(err) {
		t.Fatalf("the installer's authorization was not consumed: %v", err)
	}
	passed := h.Run(h.S.Bash, "-c", "~/.config/agent-director/admin/agent-director-admin --store-path "+moveQuote(db)+" migrate-journal --maintenance-window --roots-complete --backup-dir "+moveQuote(filepath.Join(h.Home, "verify-backup")))
	var verified store.InputMigrationResult
	if err := json.Unmarshal([]byte(passed.Stdout), &verified); err != nil || passed.Code != 0 || passed.Stderr != "" || verified.Authority != "sqlite" {
		t.Fatalf("migrate-journal after the installer: %+v (%v)", passed, err)
	}
}
