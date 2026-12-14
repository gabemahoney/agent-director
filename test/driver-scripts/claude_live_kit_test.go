package driverscripts_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/test/claude-live/qualification"
	"github.com/gabemahoney/agent-director/test/claude-live/runner"
)

const liveKitCommandLimit = 2 * time.Minute

// liveKitFixture freezes small inputs and stubs go build; native mode uses
// real executables for the kit and installed-pair verification.
// Its synthetic provenance/build outputs never qualify a live provider.
type liveKitFixture struct {
	base, source, identity, archive, commit, version, stubs, binaries, marker string
	env                                                                       []string
}

func newLiveKitFixture(t *testing.T, native bool) *liveKitFixture {
	t.Helper()
	p := &liveKitFixture{base: t.TempDir(), version: "0.0.0-p9-fixture"}
	p.source, p.stubs, p.binaries = filepath.Join(p.base, "source"), filepath.Join(p.base, "stubs"), filepath.Join(p.base, "binaries")
	p.marker = filepath.Join(p.base, "unexpected-execution")
	p.env = []string{"HOME=" + filepath.Join(p.base, "home"), "TMPDIR=" + t.TempDir(), "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid"}
	for _, name := range []string{"test/claude-live/prepare.sh", "test/claude-live/build-kit.sh", "test/claude-live/codexreadiness/startup-states-050aee2d.txt", "test/driver/platform-env.sh", "test/driver/sql.sh", "go.mod", "go.sum", "docs/caller-contract.md", "pkg/api/sendkeys.go", "pkg/api/sendkeys_trail.go", "pkg/api/sendkeys_legacy_submission.go", "pkg/api/input_admission.go", "internal/store/codex_turn.go", "internal/spawn/launch.go", "internal/store/spawns.go", "skills/install-agent-director/install.sh"} {
		copyRepoFile(t, p.source, name)
	}
	entries, err := os.ReadDir(filepath.Join(repoRoot(t), "skills/install-agent-director/schedule"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		copyRepoFile(t, p.source, "skills/install-agent-director/schedule/"+e.Name())
	}
	for _, component := range []string{"agent-director", "agent-director-admin"} {
		writeFile(t, p.source, "cmd/"+component+"/main.go", "package main // committed source\n", 0600)
	}
	p.git(t, "init", "-q")
	p.git(t, "add", "-A")
	p.git(t, "commit", "-qm", "synthetic kit source")
	p.commit = strings.TrimSpace(p.git(t, "rev-parse", "HEAD"))
	p.freeze(t)
	realGo, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	for _, component := range []string{"agent-director", "agent-director-admin", "claude-live"} {
		if native {
			pkg := "./cmd/" + component
			if component == "claude-live" {
				pkg = "./test/claude-live/cmd/claude-live"
			}
			// clibuild.Build cannot stamp a pair or build the live runner. Keep
			// these builds on the existing bounded driver-script command runner.
			flags := "-s -w -X github.com/gabemahoney/agent-director/internal/version.Version=" + p.version + " -X github.com/gabemahoney/agent-director/internal/version.Commit=" + p.commit
			r := startInLimit(t, repoRoot(t), append(p.env, "CGO_ENABLED=0"), "", liveKitCommandLimit, realGo, "build", "-ldflags="+flags, "-o", filepath.Join(p.binaries, component), pkg).wait()
			if r.code != 0 {
				t.Fatalf("build %s: %s", component, r)
			}
		} else {
			body := fmt.Sprintf("#!/bin/sh\n[ \"$1\" = version ] || { touch '%s'; exit 90; }\nprintf '%%s\\n' '{\"version\":\"%s\",\"commit\":\"%s\"}'\n", p.marker, p.version, p.commit)
			if component == "claude-live" {
				body = `#!/bin/sh
case "$1" in
    verify-kit) printf '{}\n';;
    qualification-build-source)
        shift
        out=''
        while [ "$#" -gt 0 ]; do
            if [ "$1" = --out ]; then out=$2; fi
            shift 2
        done
        [ -n "$out" ] || exit 91
        printf '{}\n' > "$out";;
    *) exit 91;;
esac
`
			}
			writeFile(t, p.binaries, component, body, 0755)
		}
	}
	writeFile(t, p.stubs, "go", `#!/bin/bash
set -eu
if [[ $1 != build ]]; then
    if [[ $1 == list ]]; then printf '%s\n' "$*" >> "$P9_BUILD_LOG"; fi
    exec "$P9_REAL_GO" "$@"
fi
printf 'build\n' >> "$P9_BUILD_LOG"
sha256sum cmd/agent-director/*.go cmd/agent-director-admin/*.go >> "$P9_BUILD_LOG"
[[ ${P9_FAIL_BUILD:-} != 1 ]] || exit 73
out='' component=''
while (($#)); do
    case "$1" in -o) out=$2; shift;; ./cmd/*|./test/claude-live/cmd/*) component=${1##*/};; esac
    shift
done
mkdir -p "$(dirname "$out")"
cp "$P9_BINARIES/$component" "$out"
`, 0755)
	p.env = append(p.env, "PATH="+p.stubs+":"+os.Getenv("PATH"), "P9_REAL_GO="+realGo,
		"P9_BINARIES="+p.binaries, "P9_BUILD_LOG="+filepath.Join(p.base, "build.log"), "P9_CANARY=excluded-environment-canary")
	return p
}

func (p *liveKitFixture) git(t *testing.T, args ...string) string {
	t.Helper()
	r := runIn(t, p.source, p.env, "", "git", args...)
	if r.code != 0 {
		t.Fatalf("git %v: %s", args, r)
	}
	return r.stdout
}

// freeze matches the explicit SOURCE/IDENTITY_JSON/SOURCE_TAR contract: the
// isolated index includes intended new files, never local excluded material.
func (p *liveKitFixture) freeze(t *testing.T) {
	t.Helper()
	names := strings.Split(strings.TrimSpace(p.git(t, "ls-files")), "\n")
	files := map[string]string{}
	for _, name := range names {
		files[name] = sha256Hex(liveKitRead(t, filepath.Join(p.source, name)))
	}
	p.identity = writeFile(t, p.base, "source-identity.json", string(liveKitJSON(t, map[string]any{
		"revision": p.commitOrHead(t), "tree": strings.TrimSpace(p.git(t, "write-tree")), "files": files,
	})), 0600)
	p.archive = filepath.Join(p.base, "source.tar")
	r := runIn(t, p.source, p.env, "", "tar", "-cf", p.archive, ".")
	if r.code != 0 {
		t.Fatal(r)
	}
}

func (p *liveKitFixture) commitOrHead(t *testing.T) string {
	if p.commit != "" {
		return p.commit
	}
	return strings.TrimSpace(p.git(t, "rev-parse", "HEAD"))
}

func (p *liveKitFixture) prepare(t *testing.T, out string, extra ...string) result {
	t.Helper()
	// b.dsh: prepare.sh streams the archive with jq/base64/sha256sum per 32 KiB
	// chunk (~480 for the native kit), so its runtime scales with host load.
	return startInLimit(t, p.source, append(append([]string{}, p.env...), extra...), "", liveKitCommandLimit, "bash", filepath.Join(p.source, "test/claude-live/prepare.sh"), p.source, p.identity, p.archive, out, runtime.GOOS+"/"+runtime.GOARCH, p.version).wait()
}

func liveKitRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func liveKitJSON(t *testing.T, value any) []byte {
	t.Helper()
	b, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func (p *liveKitFixture) unpack(t *testing.T, out string) (string, runner.Kit) {
	t.Helper()
	archive := liveKitRead(t, filepath.Join(out, "claude-live-kit.tar.gz"))
	if got, want := string(liveKitRead(t, filepath.Join(out, "claude-live-kit.tar.gz.sha256"))), sha256Hex(archive)+"  claude-live-kit.tar.gz\n"; got != want {
		t.Fatalf("checksum %q, want %q", got, want)
	}
	files := untar(t, archive)
	var k runner.Kit
	if err := json.Unmarshal(files["kit.json"], &k); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(files["kit.json"], liveKitRead(t, filepath.Join(out, "kit.json"))) {
		t.Fatal("inner/outer manifest differ")
	}
	// Readiness and provenance assets are indexed; kit.json is the only extra member.
	if len(files) != 24 || len(k.Files) != 23 {
		t.Fatalf("unexpected archive membership: %d files, %d indexed", len(files), len(k.Files))
	}
	for _, component := range []string{"agent-director", "agent-director-admin"} {
		name := "payload/" + component + "-linux-" + runtime.GOARCH
		if !bytes.Equal(files[name], liveKitRead(t, filepath.Join(p.binaries, component))) {
			t.Fatalf("kit lacks the expected %s payload", component)
		}
	}
	root := filepath.Join(out, "kit")
	for name, body := range files {
		// Check members before writing them, including the manifest itself.
		if filepath.IsAbs(name) || filepath.Clean(name) != name || name == ".." || strings.HasPrefix(name, "../") {
			t.Fatalf("unsafe archive member %q", name)
		}
		if name != "kit.json" {
			if k.Files[name] != (runner.Artifact{SHA256: sha256Hex(body), Bytes: int64(len(body))}) {
				t.Fatalf("wrong manifest entry %s", name)
			}
		}
		for _, canary := range []string{"excluded-local-canary", "excluded-environment-canary"} {
			if bytes.Contains(body, []byte(canary)) {
				t.Fatalf("local material leaked in %s", name)
			}
		}
		writeFile(t, root, name, string(body), 0755)
	}
	return root, k
}

func TestClaudeLiveKitPreparation(t *testing.T) {
	for _, dirty := range []bool{false, true} {
		t.Run(fmt.Sprintf("frozen-dirty-%v", dirty), func(t *testing.T) {
			p := newLiveKitFixture(t, false)
			if dirty {
				writeFile(t, p.source, "cmd/agent-director/main.go", "package main // modified source\n", 0600)
				writeFile(t, p.source, "cmd/agent-director/new.go", "package main // new source\n", 0600)
				writeFile(t, p.source, "skills/install-agent-director/install.sh", string(liveKitRead(t, filepath.Join(p.source, "skills/install-agent-director/install.sh")))+"\n# snapshot installer\n", 0755)
				p.git(t, "add", "-A")
				p.freeze(t)
			}
			// Local working-copy edits made after freezing are not a build input.
			local := p.source
			frozen := filepath.Join(t.TempDir(), "frozen")
			if r := run(t, nil, "", "cp", "-a", local, frozen); r.code != 0 {
				t.Fatal(r)
			}
			p.source = frozen
			for _, name := range []string{"cmd/agent-director/main.go", "tickets/local", ".scratch/local", ".ad-test-ssh/config", ".config/credentials"} {
				writeFile(t, local, name, "excluded-local-canary", 0600)
			}
			out := filepath.Join(t.TempDir(), "out")
			r := p.prepare(t, out)
			if r.code != 0 {
				t.Fatal(r)
			}
			root, k := p.unpack(t, out)
			for _, name := range []string{"docs/caller-contract.md", "pkg/api/sendkeys.go", "pkg/api/sendkeys_trail.go", "pkg/api/sendkeys_legacy_submission.go", "pkg/api/input_admission.go", "internal/store/codex_turn.go"} {
				got := liveKitRead(t, filepath.Join(root, "readiness", name))
				want := liveKitRead(t, filepath.Join(p.source, name))
				if !bytes.Equal(got, want) || k.Files["readiness/"+name].SHA256 != sha256Hex(want) {
					t.Fatalf("readiness profile asset differs from frozen source: %s", name)
				}
			}
			if !bytes.Equal(liveKitRead(t, filepath.Join(root, "readiness/base-050aee2d/usage.md")), liveKitRead(t, filepath.Join(p.source, "test/claude-live/codexreadiness/startup-states-050aee2d.txt"))) {
				t.Fatal("startup state oracle differs from frozen source")
			}
			diff := p.git(t, "diff", "--binary", "HEAD")
			if !bytes.Equal(liveKitRead(t, filepath.Join(root, "qualification/source.diff")), []byte(diff)) {
				t.Fatal("packaged source diff differs from frozen source diff")
			}
			snapshotTree := strings.TrimSpace(p.git(t, "write-tree"))
			treeRecords := []byte(p.git(t, "ls-tree", "-rz", "--full-tree", snapshotTree))
			if !bytes.Equal(liveKitRead(t, filepath.Join(root, "qualification/source-tree.records")), treeRecords) {
				t.Fatal("packaged source tree records differ from frozen snapshot tree")
			}
			if k.Files["qualification/source-tree.records"] != (runner.Artifact{SHA256: sha256Hex(treeRecords), Bytes: int64(len(treeRecords))}) {
				t.Fatal("source tree records index differs from frozen snapshot tree")
			}
			if k.BaseCommit != p.commit || k.CommitStamp != p.commit || k.SnapshotTree != snapshotTree || k.Dirty != dirty || k.SourceSHA256 != sha256Hex(liveKitRead(t, p.archive)) || k.DiffSHA256 != sha256Hex([]byte(diff)) || k.Version != p.version || k.Platform != runtime.GOOS+"/"+runtime.GOARCH {
				t.Fatalf("untruthful provenance: %+v", k)
			}
			for name := range k.Files {
				if strings.HasPrefix(name, "skills/") && !bytes.Equal(liveKitRead(t, filepath.Join(root, name)), liveKitRead(t, filepath.Join(p.source, name))) {
					t.Fatalf("installer asset not from snapshot: %s", name)
				}
			}
			log := string(liveKitRead(t, filepath.Join(p.base, "build.log")))
			admin := "cmd/agent-director-admin/main.go"
			if want := sha256Hex(liveKitRead(t, filepath.Join(p.source, admin))) + "  " + admin; !strings.Contains(log, want) {
				t.Fatal("admin build did not consume frozen source")
			}
			if !strings.Contains(log, "list -deps -json ./cmd/agent-director ./cmd/agent-director-admin\n") {
				t.Fatal("product listing omitted the admin command")
			}
			var inventory struct {
				Files map[string]string `json:"files"`
			}
			if err := json.Unmarshal(liveKitRead(t, filepath.Join(root, "qualification/source-inventory.json")), &inventory); err != nil {
				t.Fatal(err)
			}
			if inventory.Files[admin] != sha256Hex(liveKitRead(t, filepath.Join(p.source, admin))) {
				t.Fatal("kit inventory omitted the frozen admin source")
			}
			for _, name := range []string{"main.go", "new.go"} {
				if name == "new.go" && !dirty {
					continue
				}
				want := sha256Hex(liveKitRead(t, filepath.Join(p.source, "cmd/agent-director", name))) + "  cmd/agent-director/" + name
				if !strings.Contains(log, want) {
					t.Fatalf("build did not consume frozen %s", name)
				}
			}
		})
	}
}

// b.e37: inherited setgid staging directories must not affect kit headers.
func TestClaudeLiveKitArchiveModes(t *testing.T) {
	p := newLiveKitFixture(t, false)
	var ordinary []byte
	for _, setgid := range []bool{false, true} {
		root := t.TempDir()
		mode := os.FileMode(0700)
		if setgid {
			mode |= os.ModeSetgid | os.ModeSticky
		}
		if err := os.Chmod(root, mode); err != nil {
			t.Fatal(err)
		}
		staging := filepath.Join(root, "staging")
		if err := os.Mkdir(staging, 0700); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(staging)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode()&os.ModeSetgid != 0; got != setgid {
			t.Fatalf("staging setgid inheritance = %v, want %v", got, setgid)
		}
		out := filepath.Join(t.TempDir(), "out")
		if r := p.prepare(t, out, "TMPDIR="+staging); r.code != 0 {
			t.Fatal(r)
		}
		archive := liveKitRead(t, filepath.Join(out, "claude-live-kit.tar.gz"))
		zr, err := gzip.NewReader(bytes.NewReader(archive))
		if err != nil {
			t.Fatal(err)
		}
		defer zr.Close()
		tr := tar.NewReader(zr)
		directories, files := 0, 0
		for {
			h, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			if h.Mode&07000 != 0 {
				t.Fatalf("special bits on %s: %04o", h.Name, h.Mode)
			}
			switch h.Typeflag {
			case tar.TypeDir:
				directories++
			case tar.TypeReg:
				files++
			default:
				t.Fatalf("unexpected member type %q on %s", h.Typeflag, h.Name)
			}
		}
		if directories == 0 || files == 0 {
			t.Fatal("archive lacks directories or regular files")
		}
		p.unpack(t, out)
		if setgid {
			if !bytes.Equal(ordinary, archive) {
				t.Fatal("staging mode changed archive bytes")
			}
		} else {
			ordinary = archive
		}
	}
}

func TestClaudeLiveKitArchiveRefusals(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode int64
		kind byte
	}{
		{"setuid-file", 04700, tar.TypeReg},
		{"setgid-directory", 02700, tar.TypeDir},
		{"sticky-directory", 01600, tar.TypeDir},
		{"symlink", 0777, tar.TypeSymlink},
		{"hardlink", 0600, tar.TypeLink},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newLiveKitFixture(t, false)
			var archive bytes.Buffer
			zw := gzip.NewWriter(&archive)
			tw := tar.NewWriter(zw)
			h := &tar.Header{Name: "member", Mode: tc.mode, Typeflag: tc.kind}
			if tc.kind == tar.TypeSymlink || tc.kind == tar.TypeLink {
				h.Linkname = "target"
			}
			if err := tw.WriteHeader(h); err != nil {
				t.Fatal(err)
			}
			if err := tw.Close(); err != nil {
				t.Fatal(err)
			}
			if err := zw.Close(); err != nil {
				t.Fatal(err)
			}
			bad := writeFile(t, p.base, "bad.tar.gz", archive.String(), 0600)
			realTar, err := exec.LookPath("tar")
			if err != nil {
				t.Fatal(err)
			}
			// Substitute the completed archive at the packaging boundary so the
			// publication guard is tested independently of mode normalization.
			writeFile(t, p.stubs, "tar", `#!/bin/bash
set -eu
previous=''
for arg in "$@"; do
    if [[ $previous == -czf && $arg == */claude-live-kit.tar.gz ]]; then
        cp -- "$P9_BAD_ARCHIVE" "$arg"
        exit 0
    fi
    previous=$arg
done
exec "$P9_REAL_TAR" "$@"
`, 0755)
			out := filepath.Join(t.TempDir(), "out")
			r := p.prepare(t, out, "P9_REAL_TAR="+realTar, "P9_BAD_ARCHIVE="+bad)
			if r.code != 2 || r.stderr != "kit archive contains an unsafe member type or mode\n" {
				t.Fatalf("unsafe archive was not refused: %s", r)
			}
			if _, err := os.Stat(out); !os.IsNotExist(err) {
				t.Fatalf("unsafe archive reached publication: %v", err)
			}
		})
	}
}

// t2.xci.bi.4d: inherited setgid must not survive the kit build or require
// relaxing the runbook's independent pre-extraction member check.
func TestClaudeLiveKitDirectoryModes(t *testing.T) {
	p := newLiveKitFixture(t, false)
	for _, root := range []string{p.source, filepath.Join(p.base, "setgid-tmp")} {
		if err := os.MkdirAll(root, 0700); err != nil {
			t.Fatal(err)
		}
		if err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				return os.Chmod(path, 0770|os.ModeSetgid)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(root)
		if err != nil || info.Mode()&os.ModeSetgid == 0 {
			t.Fatalf("setgid setup %s: %v %v", root, info, err)
		}
	}
	p.freeze(t)
	out := filepath.Join(t.TempDir(), "out")
	if result := p.prepare(t, out, "TMPDIR="+filepath.Join(p.base, "setgid-tmp")); result.code != 0 {
		t.Fatal(result)
	}
	p.unpack(t, out)
	archive := liveKitRead(t, filepath.Join(out, "claude-live-kit.tar.gz"))
	zr, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	tr, directories := tar.NewReader(zr), 0
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeDir {
			directories++
			if h.Mode != 0700 {
				t.Errorf("archive directory %s mode=%#o; want 0700", h.Name, h.Mode)
			}
		}
	}
	if directories == 0 {
		t.Fatal("archive has no directories")
	}
	// Execute the documented checker itself so the kit passes the operator's
	// real gate, including every member type/name, without extracting first.
	doc := string(liveKitRead(t, filepath.Join(repoRoot(t), "test/claude-live/README.md")))
	_, check, ok := strings.Cut(doc, "python3 -I -c '")
	if !ok {
		t.Fatal("runbook archive member check missing")
	}
	check, _, ok = strings.Cut(check, "' /absolute/kit-output/claude-live-kit.tar.gz TRUSTED_SHA256")
	if !ok {
		t.Fatal("runbook archive member check end missing")
	}
	r := run(t, nil, "", "python3", "-I", "-c", check, filepath.Join(out, "claude-live-kit.tar.gz"), sha256Hex(archive))
	if r.code != 0 || r.stdout != "archive digest and member safety verified\n" {
		t.Fatal(r)
	}
}

func TestClaudeLiveKitPreparationRefusals(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*testing.T, *liveKitFixture, map[string]any)
		extra  string
	}{
		{"malformed", nil, ""},
		{"missing-files", func(t *testing.T, p *liveKitFixture, m map[string]any) { delete(m, "files") }, ""},
		{"incomplete-files", func(t *testing.T, p *liveKitFixture, m map[string]any) {
			delete(m["files"].(map[string]any), "cmd/agent-director/main.go")
			writeFile(t, p.source, "cmd/agent-director/main.go", "package main // not frozen\n", 0600)
		}, ""},
		{"source-hash", func(t *testing.T, p *liveKitFixture, m map[string]any) {
			writeFile(t, p.source, "cmd/agent-director/main.go", "package main // changed\n", 0600)
		}, ""},
		{"wrong-tree", func(t *testing.T, p *liveKitFixture, m map[string]any) { m["tree"] = strings.Repeat("f", 40) }, ""},
		{"unsafe-path", func(t *testing.T, p *liveKitFixture, m map[string]any) {
			m["files"].(map[string]any)["../outside"] = zeroHash
		}, ""},
		{"excluded-path", func(t *testing.T, p *liveKitFixture, m map[string]any) {
			writeFile(t, p.source, "tickets/local", "excluded-local-canary", 0600)
			m["files"].(map[string]any)["tickets/local"] = sha256Hex([]byte("excluded-local-canary"))
		}, ""},
		{"metadata-is-data", func(t *testing.T, p *liveKitFixture, m map[string]any) { m["revision"] = "$(touch " + p.marker + ")" }, ""},
		{"source-symlink", func(t *testing.T, p *liveKitFixture, m map[string]any) {
			path := filepath.Join(p.source, "cmd/agent-director/main.go")
			b := liveKitRead(t, path)
			outside := writeFile(t, p.base, "outside", string(b), 0600)
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, path); err != nil {
				t.Fatal(err)
			}
		}, ""},
		{"nonempty-output", nil, ""},
		{"build-failure", nil, "P9_FAIL_BUILD=1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newLiveKitFixture(t, false)
			var m map[string]any
			if err := json.Unmarshal(liveKitRead(t, p.identity), &m); err != nil {
				t.Fatal(err)
			}
			if tc.change != nil {
				tc.change(t, p, m)
			}
			writeFile(t, p.base, "source-identity.json", string(liveKitJSON(t, m)), 0600)
			if tc.name == "malformed" {
				writeFile(t, p.base, "source-identity.json", "{", 0600)
			}
			out := filepath.Join(t.TempDir(), "out")
			if tc.name == "nonempty-output" {
				writeFile(t, out, "keep", "keep me", 0600)
			}
			var before string
			if tc.name == "nonempty-output" {
				before = dirState(t, out)
			}
			extra := []string{}
			if tc.extra != "" {
				extra = append(extra, tc.extra)
			}
			r := p.prepare(t, out, extra...)
			if r.code == 0 {
				t.Errorf("unsafe preparation accepted (%s), stderr %q", tc.name, r.stderr)
				if b, err := os.ReadFile(filepath.Join(out, "kit.json")); err == nil {
					t.Logf("published manifest: %s", b)
				}
			}
			if tc.name == "nonempty-output" {
				if r.stderr != "output must be absent or empty\n" || dirState(t, out) != before {
					t.Errorf("refusal changed output or diagnostic: %s", r)
				}
			} else if entries, err := os.ReadDir(out); err == nil && len(entries) != 0 {
				t.Errorf("failed preparation published %v", entries)
			}
			if tc.name != "build-failure" {
				if _, err := os.Stat(filepath.Join(p.base, "build.log")); !os.IsNotExist(err) {
					t.Error("validation reached build boundary")
				}
			}
			if _, err := os.Stat(p.marker); !os.IsNotExist(err) {
				t.Error("metadata/payload executed")
			}
			if tc.name == "nonempty-output" {
				// Follow "output must be absent or empty" literally with a new
				// absent directory; the user's existing output still survives.
				fresh := filepath.Join(t.TempDir(), "fresh")
				if next := p.prepare(t, fresh); next.code != 0 {
					t.Fatal(next)
				}
				p.unpack(t, fresh)
				if dirState(t, out) != before {
					t.Fatal("recovery changed existing output")
				}
			}
		})
	}
}

func TestClaudeLiveKitPublicationFailure(t *testing.T) {
	for _, interrupt := range []bool{false, true} {
		t.Run(fmt.Sprintf("interrupt-%v", interrupt), func(t *testing.T) {
			p := newLiveKitFixture(t, false)
			realLN, err := exec.LookPath("ln")
			if err != nil {
				t.Fatal(err)
			}
			// Fail after the first published output, and create an unrelated file
			// at that same boundary: rollback must remove only its own outputs.
			writeFile(t, p.stubs, "ln", `#!/bin/bash
case "$2" in *.sha256)
  printf 'keep me' > "$(dirname "$2")/unrelated"
  if [[ "$P9_INTERRUPT" = true ]]; then kill -TERM "$PPID"; fi
  exit 74;;
esac
exec "$P9_REAL_LN" "$@"
`, 0755)
			out := filepath.Join(t.TempDir(), "out")
			r := p.prepare(t, out, "P9_REAL_LN="+realLN, fmt.Sprintf("P9_INTERRUPT=%v", interrupt))
			if r.code == 0 {
				t.Fatal("publication fault passed")
			}
			if got := dirState(t, out); got != "unrelated -rw------- keep me\n" {
				t.Fatalf("partial publication or lost unrelated file: %q", got)
			}
		})
	}
}

func TestClaudeLiveKitVerification(t *testing.T) {
	p := newLiveKitFixture(t, true)
	out := filepath.Join(t.TempDir(), "out")
	if r := p.prepare(t, out); r.code != 0 {
		t.Fatal(r)
	}
	root, k := p.unpack(t, out)
	if got, err := runner.VerifyKit(root); err != nil || !reflect.DeepEqual(got, k) {
		t.Fatalf("real verifier: %+v %v", got, err)
	}
	source, err := qualification.LoadProductSource(root, "qualification/source.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = qualification.VerifyProductKit(source, k); err != nil {
		t.Fatal(err)
	}
	for _, component := range []string{"agent-director", "agent-director-admin"} {
		name := "cmd/" + component + "/main.go"
		if source.Files[name] != sha256Hex(liveKitRead(t, filepath.Join(p.source, name))) {
			t.Fatalf("native product listing omitted frozen %s", name)
		}
	}
	t.Run("record-hook-packaged", func(t *testing.T) {
		evidence := t.TempDir()
		if err := os.MkdirAll(filepath.Join(evidence, "raw/hooks"), 0700); err != nil {
			t.Fatal(err)
		}
		r := run(t, []string{"AGENT_DIRECTOR_INSTANCE_ID=live-p9-record-owned"}, `{"hook_event_name":"Stop"}`, filepath.Join(root, "bin/claude-live"), "record-hook", "--evidence", evidence, "--run-id", "p9-record", "--event", "Stop")
		if r.code != 0 || r.stdout != "" || r.stderr != "" {
			t.Fatal(r)
		}
		inv, err := runner.InspectRecordings(evidence, "p9-record", []string{"Stop"})
		if err != nil || len(inv) != 1 || !inv[0].Complete {
			t.Fatalf("packaged recorder unavailable: %+v %v", inv, err)
		}
	})
	for _, name := range []string{"incomplete", "malformed", "platform", "stamp", "missing-asset", "corrupt", "wrong-executable", "unmanifested", "traversal", "absolute", "symlink", "executable-marker"} {
		t.Run(name, func(t *testing.T) {
			copyRoot := filepath.Join(t.TempDir(), "kit")
			if r := run(t, nil, "", "cp", "-a", root, copyRoot); r.code != 0 {
				t.Fatal(r)
			}
			var specimen runner.Kit
			if err := json.Unmarshal(liveKitRead(t, filepath.Join(copyRoot, "kit.json")), &specimen); err != nil {
				t.Fatal(err)
			}
			payload := "payload/agent-director-admin-linux-" + runtime.GOARCH
			switch name {
			case "incomplete":
				specimen.SourceSHA256 = ""
			case "platform":
				specimen.Platform = "darwin/arm64"
			case "stamp":
				specimen.Version = "0.0.0-other"
			case "missing-asset":
				delete(specimen.Files, "skills/install-agent-director/schedule/agent-director-expire.timer")
			case "corrupt":
				writeFile(t, copyRoot, "skills/install-agent-director/install.sh", "corrupt", 0755)
			case "wrong-executable":
				b := liveKitRead(t, filepath.Join(copyRoot, "payload/agent-director-linux-"+runtime.GOARCH))
				writeFile(t, copyRoot, payload, string(b), 0755)
				specimen.Files[payload] = runner.Artifact{SHA256: sha256Hex(b), Bytes: int64(len(b))}
			case "unmanifested":
				writeFile(t, copyRoot, "extra", "not indexed", 0600)
			case "traversal":
				specimen.Files["../outside"] = runner.Artifact{SHA256: zeroHash}
			case "absolute":
				specimen.Files[filepath.Join(p.base, "outside")] = runner.Artifact{SHA256: zeroHash}
			case "symlink":
				if err := os.Remove(filepath.Join(copyRoot, payload)); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join(root, payload), filepath.Join(copyRoot, payload)); err != nil {
					t.Fatal(err)
				}
			case "executable-marker":
				b := []byte("#!/bin/sh\ntouch '" + p.marker + "'\n")
				writeFile(t, copyRoot, payload, string(b), 0755)
				specimen.Files[payload] = runner.Artifact{SHA256: sha256Hex(b), Bytes: int64(len(b))}
			}
			body := liveKitJSON(t, specimen)
			if name == "malformed" {
				body = []byte("{")
			}
			writeFile(t, copyRoot, "kit.json", string(body), 0600)
			if _, err := runner.VerifyKit(copyRoot); err == nil {
				t.Errorf("invalid kit accepted: %s", name)
			}
			if _, err := os.Stat(p.marker); !os.IsNotExist(err) {
				t.Fatal("verifier executed payload")
			}
		})
	}
	t.Run("candidate-provenance", func(t *testing.T) { testLiveCandidate(t, p, root, k) })
}

func testLiveCandidate(t *testing.T, p *liveKitFixture, root string, k runner.Kit) {
	t.Helper()
	for _, outcome := range []string{"success", "installed-hash", "pair-identity", "command-failure"} {
		t.Run(outcome, func(t *testing.T) {
			e, err := runner.NewEvidence(filepath.Join(t.TempDir(), "evidence"))
			if err != nil {
				t.Fatal(err)
			}
			r := &runner.Run{Home: t.TempDir(), Kit: root, Evidence: e, Manifest: runner.Manifest{RunID: "p9-run", ProviderVersion: "synthetic-provider"}}
			calls := 0
			r.Commands = &runner.Commands{Evidence: e, Now: time.Now, Execute: func(ctx context.Context, argv, env []string, out, errout io.Writer) (int, error) {
				calls++
				if reflect.DeepEqual(argv, []string{"claude", "--version"}) {
					fmt.Fprint(out, "synthetic-provider\n")
					return 0, nil
				}
				if len(argv) != 2 || argv[1] != "version" {
					t.Fatalf("unexpected command %q", argv)
				}
				if outcome == "command-failure" {
					return 3, nil
				}
				commit := k.CommitStamp
				if outcome == "pair-identity" && strings.Contains(argv[0], "admin") {
					commit = strings.Repeat("a", 40)
				}
				fmt.Fprintf(out, "{\"version\":%q,\"commit\":%q}", k.Version, commit)
				return 0, nil
			}}
			provider, _, err := r.Commands.Run(context.Background(), "claude-version", time.Second, "claude", "--version")
			if err != nil {
				t.Fatal(err)
			}
			r.ProviderCommand = provider.Stdout
			for _, component := range []string{"agent-director", "agent-director-admin"} {
				subdir := "bin"
				if component == "agent-director-admin" {
					subdir = "admin"
				}
				b := liveKitRead(t, filepath.Join(root, "payload", component+"-linux-"+runtime.GOARCH))
				if outcome == "installed-hash" && component == "agent-director" {
					b = []byte("wrong installed candidate")
				}
				writeFile(t, r.Home, ".config/agent-director/"+subdir+"/"+component, string(b), 0755)
			}
			if outcome != "success" {
				if _, err := r.VerifyCandidate(context.Background(), true); err == nil {
					t.Fatal("invalid installed pair accepted")
				}
				if _, err := os.Stat(filepath.Join(e.Root, "raw/candidate-installed.json")); !os.IsNotExist(err) {
					t.Fatal("failed verification published candidate proof")
				}
				if outcome == "installed-hash" && calls != 1 {
					t.Fatal("mismatched installed binary executed")
				}
				return
			}
			for _, installed := range []bool{false, true} {
				if _, err := r.VerifyCandidate(context.Background(), installed); err != nil {
					t.Fatal(err)
				}
				name := "raw/candidate-payload.json"
				if installed {
					name = "raw/candidate-installed.json"
				}
				before := liveKitRead(t, filepath.Join(e.Root, name))
				var proof runner.CandidateEvidence
				if err := json.Unmarshal(before, &proof); err != nil {
					t.Fatal(err)
				}
				if proof.Schema != runner.Schema || proof.RunID != "p9-run" || !reflect.DeepEqual(proof.Kit, k) || proof.KitSHA256 != sha256Hex(liveKitRead(t, filepath.Join(filepath.Dir(root), "claude-live-kit.tar.gz"))) || proof.Installed != installed || proof.ProviderCommand != provider.Stdout || proof.ProviderVersion != "synthetic-provider" || proof.RuntimeCommand == "" || proof.AdminCommand == "" || proof.RuntimeCommand == proof.AdminCommand {
					t.Fatalf("candidate proof lost provenance: %+v", proof)
				}
				for _, ref := range []string{proof.RuntimeCommand, proof.AdminCommand} {
					if got := string(liveKitRead(t, filepath.Join(e.Root, ref))); got != fmt.Sprintf("{\"version\":%q,\"commit\":%q}", k.Version, k.CommitStamp) {
						t.Fatalf("proof references wrong identity output: %q", got)
					}
				}
				if got := string(liveKitRead(t, filepath.Join(e.Root, proof.ProviderCommand))); got != "synthetic-provider\n" {
					t.Fatalf("wrong provider reference: %q", got)
				}
				if _, err := r.VerifyCandidate(context.Background(), installed); err == nil {
					t.Fatal("immutable candidate proof overwritten")
				}
				if !bytes.Equal(before, liveKitRead(t, filepath.Join(e.Root, name))) {
					t.Fatal("candidate proof changed")
				}
			}
			if err := r.Commands.Finish(); err != nil {
				t.Fatal(err)
			}
			if r.Manifest.Candidate != k.BaseCommit+"/"+k.SnapshotTree || r.Manifest.KitSHA256 == "" {
				t.Fatal("manifest candidate identity missing")
			}
		})
	}
}
