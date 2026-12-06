package readinessfix

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/test/claude-live/qualification"
	"github.com/gabemahoney/agent-director/test/claude-live/runner"
)

// AlteredSources binds private copies of the real campaign to generated TEST
// kits. It proves portable qualification/export behavior, never the live kits'
// source equivalence. Captured profile, observations, history and counts stay put.
// Profile inputs come from digest-named historical test data, never the live
// tree; their bytes must still match the captured profile exactly.
// Future portable qualification/export tests must reuse this helper.
func AlteredSources(t testing.TB, fixtures []*Fixture, change string) []string {
	t.Helper()
	first := Decode[map[string]json.RawMessage](fixtures[0], "raw/readiness.json")
	var original struct {
		Contract struct {
			Inputs map[string]string `json:"inputs"`
		} `json:"contract"`
	}
	if err := json.Unmarshal(first["campaign"], &original); err != nil {
		t.Fatal(err)
	}
	_, file, _, _ := runtime.Caller(0)
	profileInputs := filepath.Join(filepath.Dir(file), "testdata", "profile-inputs")
	type receipt struct {
		root    string
		kit     runner.Kit
		product qualification.ProductSource
	}
	makeKit := func(variant bool) receipt {
		source := t.TempDir()
		contents := map[string][]byte{"go.mod": []byte("module test-only-source-kit\n"), "go.sum": []byte("test-only module pins\n"), "docs/test-kit.md": []byte("test-kit baseline\n"), "runtime.sh": []byte("test runtime baseline\n")}
		k := runner.Kit{Schema: runner.Schema, BaseCommit: strings.Repeat("1", 40), Version: "0.0.0-test-only-source-kit", CommitStamp: "test-only-source-kit", Platform: "linux/amd64", Files: map[string]runner.Artifact{}}
		for name, hash := range original.Contract.Inputs {
			content, err := os.ReadFile(filepath.Join(profileInputs, hash))
			if err != nil {
				t.Fatal(err)
			}
			if runner.Digest(content) != hash {
				t.Fatalf("frozen test kit profile input changed: %s", name)
			}
			contents[name] = content
			k.Files["readiness/"+name] = runner.Artifact{SHA256: hash, Bytes: int64(len(content))}
		}
		var diff []byte
		if variant && change != "identical" {
			name := "docs/test-kit.md"
			if change == "product" {
				name = "runtime.sh"
			}
			if change == "profile-input" {
				name = "pkg/api/sendkeys.go"
			}
			contents[name] = []byte("explicitly altered test kit\n")
			if change == "profile-input" {
				k.Files["readiness/"+name] = runner.Artifact{SHA256: runner.Digest(contents[name]), Bytes: int64(len(contents[name]))}
			}
			diff = []byte(fmt.Sprintf("diff --git a/%s b/%s\n--- a/%s\n+++ b/%s\n@@ -1 +1 @@\n-test-kit baseline\n+explicitly altered test kit\n", name, name, name, name))
		}
		files := map[string]string{}
		p := qualification.ProductSource{Schema: qualification.Schema, Algorithm: qualification.ProductAlgorithm, Toolchain: "test-only-toolchain", Platform: k.Platform, Files: map[string]string{}}
		for name, content := range contents {
			path := filepath.Join(source, name)
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, content, 0600); err != nil {
				t.Fatal(err)
			}
			files[name] = runner.Digest(content)
			if strings.HasPrefix(name, "pkg/") || name == "go.mod" || name == "go.sum" {
				p.Files[name] = files[name]
			}
		}
		git := func(args ...string) []byte {
			cmd := exec.Command("git", append([]string{"-C", source}, args...)...)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("test-only Git receipt: %v: %s", err, out)
			}
			return out
		}
		git("init", "--quiet")
		git("add", "--all")
		k.SnapshotTree = strings.TrimSpace(string(git("write-tree")))
		tree := git("ls-tree", "-rz", k.SnapshotTree)
		k.SourceSHA256, k.DiffSHA256 = runner.Digest([]byte("test-only archive "+k.SnapshotTree)), runner.Digest(diff)
		inventory, err := json.Marshal(map[string]any{"revision": k.BaseCommit, "tree": k.SnapshotTree, "files": files})
		if err != nil {
			t.Fatal(err)
		}
		p.Snapshot, p.SourceArchive, p.InventorySHA256 = k.SnapshotTree, k.SourceSHA256, runner.Digest(inventory)
		p.Product, err = qualification.ProductDigest(p)
		if err != nil {
			t.Fatal(err)
		}
		root := &Fixture{t: t, Root: t.TempDir()}
		for name, content := range map[string][]byte{"qualification/source-inventory.json": inventory, "qualification/source.diff": diff, "qualification/source-tree.records": tree} {
			root.Put(name, content)
			k.Files[name] = runner.Artifact{SHA256: runner.Digest(content), Bytes: int64(len(content))}
		}
		root.JSON("kit.json", k)
		return receipt{root.Root, k, p}
	}
	base, next := makeKit(false), makeKit(true)
	if change == "identical" && base.kit.SnapshotTree != next.kit.SnapshotTree {
		t.Fatal("identical test kits differ")
	}
	for n, f := range fixtures {
		b := Decode[map[string]json.RawMessage](f, "raw/readiness.json")
		campaign := map[string]json.RawMessage{}
		if err := json.Unmarshal(b["campaign"], &campaign); err != nil {
			t.Fatal(err)
		}
		set := func(m map[string]json.RawMessage, key string, value any) {
			raw, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			m[key] = raw
		}
		chosen := base
		if n%2 == 1 {
			chosen = next
		}
		set(campaign, "kit", base.kit)
		set(campaign, "product", base.product)
		set(b, "campaign", campaign)
		set(b, "execution_kit", chosen.kit)
		set(b, "execution_product", chosen.product)
		f.JSON("raw/readiness.json", b)
		m := Decode[runner.Manifest](f, "manifest.json")
		m.Candidate = chosen.kit.BaseCommit + "/" + chosen.kit.SnapshotTree
		m.KitSHA256 = runner.Digest([]byte("test-only-kit " + chosen.kit.SnapshotTree))
		f.JSON("manifest.json", m)
		if _, ok := m.Artifacts["raw/candidate-installed.json"]; ok {
			proof := Decode[runner.CandidateEvidence](f, "raw/candidate-installed.json")
			proof.Kit, proof.KitSHA256 = chosen.kit, m.KitSHA256
			f.JSON("raw/candidate-installed.json", proof)
			for _, ref := range []string{proof.RuntimeCommand, proof.AdminCommand} {
				f.JSON(ref, map[string]string{"version": chosen.kit.Version, "commit": chosen.kit.CommitStamp})
			}
		}
		f.Reindex()
		if !bytes.Contains(f.Read("raw/readiness.json"), []byte("0.0.0-test-only-source-kit")) {
			t.Fatal("altered copy lost its explicit test-kit label")
		}
	}
	if change == "identical" {
		return []string{base.root}
	}
	return []string{base.root, next.root}
}
