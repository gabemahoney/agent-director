package installsh_test

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// declaredReleaseRevisions reads data shared with advice_follow.sh; neither
// builder may introduce a revision without its offline dependencies.
func declaredReleaseRevisions() (map[string]string, error) {
	data, err := os.ReadFile("release-revisions.txt")
	if err != nil {
		return nil, err
	}
	revisions, seen := map[string]string{}, map[string]bool{}
	pin := regexp.MustCompile(`^(v[0-9]+\.[0-9]+\.[0-9]+|[0-9a-f]{40})$`)
	for i, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 || !pin.MatchString(fields[1]) {
			return nil, fmt.Errorf("release-revisions.txt:%d: want role and exact tag or commit", i+1)
		}
		role, rev := fields[0], fields[1]
		if revisions[role] != "" || seen[rev] {
			return nil, fmt.Errorf("release-revisions.txt:%d: duplicate role or revision", i+1)
		}
		revisions[role], seen[rev] = rev, true
	}
	if revisions["advice"] == "" {
		return nil, fmt.Errorf("release-revisions.txt: missing advice revision")
	}
	return revisions, nil
}

// b.cfm: an offline image must cover every genuine release's module set,
// independently of the candidate's current go.mod and the host's caches.
func TestGenuineReleaseModulesInSandboxImage(t *testing.T) {
	revisions, err := declaredReleaseRevisions()
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join("..", "..")
	dockerfile, err := os.ReadFile(filepath.Join(repo, "test", "sandbox", "Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	modules := map[string]bool{}
	modulePin := regexp.MustCompile(`^[A-Za-z0-9./_-]+@v[0-9][A-Za-z0-9.+_-]*$`)
	download := regexp.MustCompile(`(^RUN |&&[ \t]+)GOMODCACHE=/go/pkg/mod GOTOOLCHAIN=local go mod download \$\{INSTALL_SH_RELEASE_MODULES\}([ \t]*$|[ \t]+&&)`)
	user, instruction := "root", ""
	declared, executed := false, false
	for _, line := range strings.Split(string(dockerfile), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		continued := strings.HasSuffix(line, "\\")
		instruction += strings.TrimSuffix(line, "\\") + " "
		if continued {
			continue
		}
		instruction = strings.TrimSpace(instruction)
		if value, ok := strings.CutPrefix(instruction, "USER "); ok {
			user = strings.TrimSpace(value)
		}
		if value, ok := strings.CutPrefix(instruction, "ARG INSTALL_SH_RELEASE_MODULES="); ok {
			if declared {
				t.Error("Dockerfile declares INSTALL_SH_RELEASE_MODULES more than once")
			}
			declared = true
			list, err := strconv.Unquote(value)
			if err != nil || len(strings.Fields(list)) == 0 {
				t.Errorf("Dockerfile: missing or malformed historical module list %q", value)
			}
			for _, module := range strings.Fields(list) {
				if !modulePin.MatchString(module) || modules[module] {
					t.Errorf("Dockerfile: malformed or duplicate module pin %q", module)
				}
				modules[module] = true
			}
		}
		if download.MatchString(instruction) {
			if !declared || (user != "root" && user != "0") {
				t.Error("Dockerfile: historical download must follow its declaration and run as root")
			}
			executed = true
		}
		instruction = ""
	}
	if instruction != "" || !declared || !executed {
		t.Error("Dockerfile must execute its nonempty INSTALL_SH_RELEASE_MODULES list as root with GOMODCACHE=/go/pkg/mod GOTOOLCHAIN=local go mod download")
	}
	for _, rev := range revisions {
		t.Run(rev, func(t *testing.T) {
			ref := rev
			if strings.HasPrefix(rev, "v") {
				ref = "refs/tags/" + rev
			}
			out, err := exec.Command("git", "-C", repo, "rev-parse", "-q", "--verify", ref+"^{commit}").CombinedOutput()
			if err != nil {
				var exit *exec.ExitError
				if strings.HasPrefix(rev, "v") && errors.As(err, &exit) && exit.ExitCode() == 1 {
					t.Skipf("SKIP: git tag %s is not in this checkout", rev)
				}
				t.Fatalf("resolve declared revision %s: %v: %s", rev, err, out)
			}
			sum, err := exec.Command("git", "-C", repo, "show", strings.TrimSpace(string(out))+":go.sum").CombinedOutput()
			if err != nil {
				t.Fatalf("%s go.sum: %v: %s", rev, err, sum)
			}
			checked := map[string]bool{}
			for _, line := range strings.Split(strings.TrimSpace(string(sum)), "\n") {
				fields := strings.Fields(line)
				if len(fields) != 3 {
					t.Fatalf("%s: malformed go.sum line %q", rev, line)
				}
				module := fields[0] + "@" + strings.TrimSuffix(fields[1], "/go.mod")
				if !modules[module] && !checked[module] {
					t.Errorf("%s: Dockerfile preload is missing %s", rev, module)
				}
				checked[module] = true
			}
		})
	}
}

// b.cfm: refuse undeclared builds before running git/go or consulting a
// cached build, so new historical dependencies cannot bypass image coverage.
func TestReleaseBuildRejectsUndeclaredRevision(t *testing.T) {
	const rev = "b.cfm-undeclared-revision"
	tools := t.TempDir()
	marker := filepath.Join(tools, "invoked")
	for _, name := range []string{"git", "go"} {
		if err := os.WriteFile(filepath.Join(tools, name), []byte("#!/bin/sh\nprintf invoked >\"$CFM_TOOL_MARKER\"\nexit 1\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", tools)
	t.Setenv("CFM_TOOL_MARKER", marker)
	t.Cleanup(func() {
		releaseBuilds.mu.Lock()
		defer releaseBuilds.mu.Unlock()
		delete(releaseBuilds.m, rev)
	})
	for _, cached := range []bool{false, true} {
		if cached {
			o := &releaseOnce{b: releaseBuild{Rev: rev}}
			o.once.Do(func() {})
			releaseBuilds.mu.Lock()
			if releaseBuilds.m == nil {
				releaseBuilds.m = map[string]*releaseOnce{}
			}
			releaseBuilds.m[rev] = o
			releaseBuilds.mu.Unlock()
		}
		_, err := releaseBuildOf(rev)
		if err == nil || !strings.Contains(err.Error(), "undeclared genuine release revision") {
			t.Errorf("cached=%t: releaseBuildOf(%q) error = %v, want undeclared genuine release revision", cached, rev, err)
		}
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Errorf("undeclared revision invoked git/go: marker stat = %v", err)
	}
}
