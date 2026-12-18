package installsh_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// b.gow: an unpublished candidate's box kit must install its own schedule
// offline, even when the packaging checkout has different schedule files.
func TestBoxKitCandidateSchedule(t *testing.T) {
	tool, err := filepath.Abs("../../skills/release-agent-director/prepare-box-kit.sh")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadFile(tool); err != nil {
		t.Fatalf("box-kit assembler is required: %v", err)
	}
	h := newMoveHome(t)
	stub := schedStub{h}
	stub.Cron("")
	h.WriteTool("curl", "#!/bin/sh\necho unexpected-network >&2\nexit 99\n")
	repo := filepath.Join(h.Root, "candidate")
	script := filepath.Join(repo, "skills/install-agent-director/install.sh")
	h.Copy(h.S.Install, script, 0o755)
	schedule := filepath.Join(filepath.Dir(script), "schedule")
	if err := copyDir(h.S.ScheduleSrc, schedule); err != nil {
		t.Fatal(err)
	}
	cron, err := os.ReadFile(filepath.Join(schedule, "agent-director.cron"))
	if err != nil {
		t.Fatal(err)
	}
	h.Write(filepath.Join(schedule, "agent-director.cron"), string(cron)+"\n# candidate schedule\n", 0o644)
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "HOME="+h.Home, "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	git("add", "-A")
	git("commit", "-qm", "candidate")
	commit := git("rev-parse", "HEAD")
	missingFile := "agent-director-expire.timer"
	git("rm", "skills/install-agent-director/schedule/"+missingFile)
	git("commit", "-qm", "candidate missing schedule\n\nCo-authored-by: Codex <noreply@openai.com>")
	incompleteCommit := git("rev-parse", "HEAD")
	// These bytes deliberately differ from the archived candidate.
	h.Write(filepath.Join(schedule, "agent-director.cron"), "dirty checkout\n", 0o644)
	binaries := filepath.Join(h.Root, "binaries")
	for _, platform := range []string{"linux-amd64", "linux-arm64", "darwin-arm64"} {
		h.Copy(h.Pair.Main, filepath.Join(binaries, "agent-director-"+platform), 0o755)
		h.Copy(h.Pair.Admin, filepath.Join(binaries, "agent-director-admin-"+platform), 0o755)
	}
	tarball := filepath.Join(h.Root, "client.tgz")
	h.Write(tarball, "candidate tarball bytes\n", 0o644)
	kit := filepath.Join(h.Root, "box kit")
	assemble := func(rev, payload, npm, out string) moveResult {
		t.Helper()
		cmd := h.command()
		cmd.Dir = repo
		cmd.Args = []string{h.S.Bash, tool, rev, payload, npm, out}
		return schedExec(t, cmd)
	}
	if res := assemble(commit, binaries, tarball, kit); res.Code != 0 {
		t.Fatalf("assemble: %+v", res)
	}
	entries, err := os.ReadDir(binaries)
	if err != nil {
		t.Fatal(err)
	}
	inputs := []string{tarball}
	for _, entry := range entries {
		inputs = append(inputs, filepath.Join(binaries, entry.Name()))
	}
	for _, input := range inputs {
		want, err := os.ReadFile(input)
		got, readErr := os.ReadFile(filepath.Join(kit, filepath.Base(input)))
		if err != nil || readErr != nil || !bytes.Equal(got, want) {
			t.Fatalf("kit must preserve supplied %s: %v, %v", input, err, readErr)
		}
	}
	for _, name := range append([]string{"install.sh"}, schedFiles...) {
		rel := "skills/install-agent-director/" + name
		dst := filepath.Join(kit, name)
		if name != "install.sh" {
			rel = "skills/install-agent-director/schedule/" + name
			dst = filepath.Join(kit, "schedule", name)
		}
		want := exec.Command("git", "-C", repo, "show", commit+":"+rel)
		archived, err := want.Output()
		got, readErr := os.ReadFile(dst)
		if err != nil || readErr != nil || !bytes.Equal(got, archived) {
			t.Fatalf("kit %s differs from candidate: %v, %v", name, err, readErr)
		}
	}
	cmd := exec.Command("sha256sum", "-c", "SHA256SUMS")
	cmd.Dir = kit
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("kit checksums: %v\n%s", err, out)
	}
	sums, err := os.ReadFile(filepath.Join(kit, "SHA256SUMS"))
	if err != nil || len(strings.Split(strings.TrimSpace(string(sums)), "\n")) != 13 {
		t.Fatalf("want all 13 payload files checksummed: %v\n%s", err, sums)
	}
	for _, tc := range []struct{ name, rev, payload, npm, missing string }{
		{"binaries", commit, filepath.Join(h.Root, "absent"), tarball, ""},
		{"tarball", commit, binaries, filepath.Join(h.Root, "absent.tgz"), ""},
		{"commit", strings.Repeat("0", 40), binaries, tarball, ""},
		{"schedule", incompleteCommit, binaries, tarball, missingFile},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := filepath.Join(h.Root, "refused-"+tc.name)
			res := assemble(tc.rev, tc.payload, tc.npm, out)
			_, err := os.Stat(out)
			if res.Code == 0 || strings.TrimSpace(res.Stderr) == "" || !os.IsNotExist(err) {
				t.Fatalf("missing input must refuse without a half kit: %+v; output: %v", res, err)
			}
			if tc.missing != "" && !strings.Contains(res.Stderr, tc.missing) {
				t.Fatalf("refusal must name %s: %+v", tc.missing, res)
			}
		})
	}
	// The installer consumes the assembled files, with no successful fetch possible.
	h.Pair = movePair{Main: filepath.Join(kit, "agent-director-linux-amd64"), Admin: filepath.Join(kit, "agent-director-admin-linux-amd64")}
	res := schedRun(t, h, filepath.Join(kit, "install.sh"), false, "--schedule")
	if res.Code != 0 || strings.Contains(res.Stdout, "fetched them") || strings.Contains(res.Stderr, "unexpected-network") {
		t.Fatalf("kit install must use its local schedule offline: %+v", res)
	}
	wantCron := schedCronBlock(h, "") + "\n# candidate schedule\n"
	if got, _ := stub.Crontab(); got != wantCron {
		t.Fatalf("installed cron = %q, want %q", got, wantCron)
	}
	schedNothingKept(t, h)
}
