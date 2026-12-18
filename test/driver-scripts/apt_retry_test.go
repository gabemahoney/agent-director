package driverscripts_test

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// dockerRuns reads these Dockerfiles' shell RUN instructions: continuation
// newlines disappear, and full-line comments/empty lines do not end an instruction.
func dockerRuns(text string) []string {
	var runs []string
	var instruction strings.Builder
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimRight(line, " \t\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		continued := strings.HasSuffix(line, "\\")
		instruction.WriteString(strings.TrimSuffix(line, "\\"))
		if !continued {
			command := strings.TrimSpace(instruction.String())
			if fields := strings.Fields(command); len(fields) > 1 && strings.EqualFold(fields[0], "RUN") {
				runs = append(runs, strings.TrimSpace(command[len(fields[0]):]))
			}
			instruction.Reset()
		}
	}
	return runs
}

// TestAptRetry (b.ght) exercises the shipped shell, without network or real
// sleeps: update and install must recover together and fail visibly at the bound.
func TestAptRetry(t *testing.T) {
	operationRE := regexp.MustCompile(`retry_apt\s+([a-z-]+)\s+sh\s+-c\s+'([^']+)'`)
	aptRE := regexp.MustCompile(`\bapt-get\s`)
	setupRE := regexp.MustCompile(`\bbash\s+/tmp/nodesource-setup\.sh`)
	for _, image := range []struct {
		path       string
		operations int
	}{
		{"test/Dockerfile", 3},
		{"test/sandbox/Dockerfile", 1},
		{"test/claude-live/Dockerfile", 1},
		{"test/claude-live/startup-rewake/Dockerfile", 1},
	} {
		t.Run(image.path, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join(repoRoot(t), image.path))
			if err != nil {
				t.Fatal(err)
			}
			var operations [][]string
			var function string
			for _, command := range dockerRuns(string(data)) {
				if !aptRE.MatchString(command) && !strings.Contains(command, "nodesource-setup.sh") {
					continue
				}
				if r := run(t, nil, command, "sh", "-n"); r.code != 0 {
					t.Fatalf("apt RUN syntax: %s", r)
				}
				protected := operationRE.FindAllStringSubmatch(command, -1)
				first := operationRE.FindStringIndex(command)
				if first == nil {
					t.Fatal("b.ght: apt RUN has no bounded retry_apt function")
				}
				// Execute the function definition exactly as Docker joins it, rather
				// than supplying newlines that can hide missing shell separators.
				function = strings.TrimSuffix(strings.TrimSpace(command[:first[0]]), "&&")
				unprotected := operationRE.ReplaceAllString(command, "")
				if aptRE.MatchString(unprotected) || setupRE.MatchString(unprotected) {
					t.Fatal("b.ght: apt or NodeSource setup runs outside retry_apt")
				}
				operations = append(operations, protected...)
			}
			if len(operations) != image.operations {
				t.Fatalf("got %d protected operations, want %d", len(operations), image.operations)
			}
			for _, operation := range operations {
				label, command := operation[1], operation[2]
				if r := run(t, nil, command, "sh", "-n"); r.code != 0 {
					t.Fatalf("%s operation syntax: %s", label, r)
				}
				if normalized := strings.Join(strings.Fields(command), " "); !strings.HasPrefix(normalized, "apt-get update && ") || !strings.Contains(normalized, "apt-get install -y --no-install-recommends ") {
					t.Fatalf("%s must retry update and install together: %s", label, command)
				}
				stages := []string{"update", "install"}
				if label == "nodesource" {
					stages = []string{"update", "setup", "update", "install", "version"}
				}
				type retryCase struct {
					name, stage string
					failures    int
				}
				cases := []retryCase{
					{"success", "update", 0}, {"update-recovers", "update", 1},
					{"install-recovers", "install", 1}, {"update-exhausts", "update", 6},
					{"install-exhausts", "install", 6},
				}
				if label == "nodesource" {
					cases = append(cases, retryCase{"setup-recovers", "setup", 1},
						retryCase{"silent-setup-recovers", "version", 1},
						retryCase{"silent-setup-exhausts", "version", 6})
				}
				for _, tc := range cases {
					t.Run(label+"/"+tc.name, func(t *testing.T) {
						dir := t.TempDir()
						writeFile(t, dir, "remaining", fmt.Sprint(tc.failures), 0o600)
						writeFile(t, dir, "node-version", "v20.1.0\n", 0o600)
						stub := `#!/bin/sh
stage=$1
printf '%s\n' "$stage" >> "$APT_TEST_DIR/calls"
if [ "$stage" = "$FAIL_STAGE" ]; then
    remaining=$(cat "$APT_TEST_DIR/remaining")
    if [ "$remaining" -gt 0 ]; then
        echo "$((remaining - 1))" > "$APT_TEST_DIR/remaining"
        exit 100
    fi
fi
`
						writeFile(t, dir, "apt-get", stub, 0o755)
						setup := strings.Replace(stub, "stage=$1", "stage=setup", 1)
						// Model NodeSource's real failure contract: setup can exit zero
						// without configuring its repo, leaving Debian's Node v18.
						setup += `if [ "$FAIL_STAGE" = version ]; then
    remaining=$(cat "$APT_TEST_DIR/remaining")
    if [ "$remaining" -gt 0 ]; then
        echo "$((remaining - 1))" > "$APT_TEST_DIR/remaining"
        echo v18.20.8 > "$APT_TEST_DIR/node-version"
    else
        echo v20.1.0 > "$APT_TEST_DIR/node-version"
    fi
fi
`
						writeFile(t, dir, "bash", setup, 0o755)
						writeFile(t, dir, "node", "#!/bin/sh\necho version >> \"$APT_TEST_DIR/calls\"\ncat \"$APT_TEST_DIR/node-version\"\n", 0o755)
						writeFile(t, dir, "sleep", "#!/bin/sh\nprintf '%s\\n' \"$1\" >> \"$APT_TEST_DIR/waits\"\n", 0o755)
						r := run(t, []string{"PATH=" + dir + ":" + os.Getenv("PATH"), "APT_TEST_DIR=" + dir, "FAIL_STAGE=" + tc.stage},
							function+"\n"+operation[0]+"\n", "sh", "-s")
						var calls, waits []string
						remaining, wantCode := tc.failures, 0
						failureCode := 100
						if tc.stage == "version" {
							failureCode = 1
						}
						var logs strings.Builder
						for attempt := 1; attempt <= 4; attempt++ {
							fmt.Fprintf(&logs, "apt: %s attempt %d/4\n", label, attempt)
							failed := false
							for _, stage := range stages {
								calls = append(calls, stage)
								if stage == tc.stage && remaining > 0 {
									remaining--
									failed = true
									break
								}
							}
							if !failed {
								break
							}
							if tc.stage == "version" {
								logs.WriteString("ERROR: expected Node.js v20, got v18.20.8\n")
							}
							fmt.Fprintf(&logs, "apt: %s attempt %d/4 failed rc=%d\n", label, attempt, failureCode)
							if attempt == 4 {
								wantCode = failureCode
								break
							}
							waits = append(waits, []string{"10", "30", "60"}[attempt-1])
						}
						if r.code != wantCode || r.stdout != "" || r.stderr != logs.String() {
							t.Errorf("want exit %d and logs %q: %s", wantCode, logs.String(), r)
						}
						for name, want := range map[string][]string{"calls": calls, "waits": waits} {
							got, err := os.ReadFile(filepath.Join(dir, name))
							if err != nil && !(os.IsNotExist(err) && len(want) == 0) {
								t.Fatal(err)
							}
							if !slices.Equal(strings.Fields(string(got)), want) {
								t.Errorf("%s = %q, want %q", name, got, want)
							}
						}
					})
				}
			}
		})
	}
}
