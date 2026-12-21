package driverscripts_test

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

type adReadResponse struct {
	code           int
	stdout, stderr string
}

type adReadFake struct {
	env                 []string
	calls, args, sleeps string
}

// b.ssm: script each CLI answer independently, recording argument boundaries.
func newADReadFake(t *testing.T, responses ...adReadResponse) adReadFake {
	t.Helper()
	dir := t.TempDir()
	f := adReadFake{
		calls: filepath.Join(dir, "calls"), args: filepath.Join(dir, "args"),
		sleeps: filepath.Join(dir, "sleeps"),
	}
	for _, name := range []string{"calls", "args", "sleeps"} {
		writeFile(t, dir, name, "", 0o600)
	}
	for i, response := range responses {
		prefix := strconv.Itoa(i + 1)
		writeFile(t, dir, prefix+".out", response.stdout, 0o600)
		writeFile(t, dir, prefix+".err", response.stderr, 0o600)
		writeFile(t, dir, prefix+".rc", strconv.Itoa(response.code), 0o600)
	}
	writeFile(t, dir, "agent-director", `#!/usr/bin/env bash
set -eu
printf 'call\n' >> "$AD_READ_CALLS"
printf '%s\0' "$@" >> "$AD_READ_ARGS"
n=$(wc -l < "$AD_READ_CALLS")
cat "$AD_READ_RESPONSES/$n.out"
cat "$AD_READ_RESPONSES/$n.err" >&2
exit "$(cat "$AD_READ_RESPONSES/$n.rc")"
`, 0o755)
	writeFile(t, dir, "sleep", "#!/usr/bin/env bash\nprintf '%s\\n' \"$*\" >> \"$AD_READ_SLEEPS\"\n", 0o755)
	f.env = []string{
		"PATH=" + dir + ":" + os.Getenv("PATH"), "HOME=" + t.TempDir(),
		"AD_READ_BUSY_SECONDS=0", "AD_READ_RESPONSES=" + dir,
		"AD_READ_CALLS=" + f.calls, "AD_READ_ARGS=" + f.args, "AD_READ_SLEEPS=" + f.sleeps,
	}
	return f
}

func (f adReadFake) assertCalls(t *testing.T, count int, args ...string) {
	t.Helper()
	wantArgs := ""
	if len(args) > 0 {
		wantArgs = strings.Repeat(strings.Join(args, "\x00")+"\x00", count)
	}
	for path, want := range map[string]string{
		f.calls: strings.Repeat("call\n", count), f.args: wantArgs, f.sleeps: "",
	} {
		if got, err := os.ReadFile(path); err != nil || string(got) != want {
			t.Errorf("%s = %q, %v; want %q", filepath.Base(path), got, err, want)
		}
	}
}

// b.ssm: retry only the last stderr envelope's ErrStoreBusy, without leaking
// earlier stdout or changing the last call's bytes/status; never sleep.
func TestADRead(t *testing.T) {
	busyEnvelope := `{"err_name":"ErrStoreBusy","err_description":"connection operation: context deadline exceeded"}`
	busy := adReadResponse{71, "discard this stdout\n", "diagnostic\n" +
		busyEnvelope + "\ntrailing diagnostic\n"}
	success := adReadResponse{0, "{\"state\":\"waiting\"}\n\tno final newline", "success diagnostic\r\n"}
	other := adReadResponse{23, "other output", `{"err_name":"ErrSpawnNotFound","err_description":"not ErrStoreBusy"}`}
	laterBusy := adReadResponse{72, "discard later stdout", `{"err_name":"ErrStoreBusy","err_description":"later refusal"}` + "\n"}
	lastBusy := adReadResponse{73, "last partial output", `{"err_name":"ErrStoreBusy","err_description":"last attempt"}`}
	for _, tc := range []struct {
		name          string
		responses     []adReadResponse
		defaultBudget bool
	}{
		{name: "busy once then success", responses: []adReadResponse{busy, success}},
		{name: "success", responses: []adReadResponse{success}},
		{name: "other error", responses: []adReadResponse{other}},
		{name: "non JSON error", responses: []adReadResponse{{19, "", "agent-director: failed\n"}}},
		{name: "last envelope controls", responses: []adReadResponse{{29, "", busy.stderr + other.stderr}}},
		{name: "always busy", responses: []adReadResponse{busy, laterBusy, lastBusy}},
		{name: "default budget retries past minimum", responses: []adReadResponse{busy, busy, busy, busy, success}, defaultBudget: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newADReadFake(t, tc.responses...)
			args := []string{"get", "--instance-id", "id-ssm"}
			command, commandArgs := driverScript(t, "ad-read.sh"), args
			if tc.defaultBudget {
				// Remove both the fixture's zero budget and any inherited value.
				commandArgs = append([]string{"-c", `unset AD_READ_BUSY_SECONDS; exec "$@"`, "test", command}, args...)
				command = "bash"
			}
			r := run(t, f.env, "", command, commandArgs...)
			last := tc.responses[len(tc.responses)-1]
			if r.code != last.code || r.stdout != last.stdout {
				t.Errorf("want exit %d and stdout %q: %s", last.code, last.stdout, r)
			}
			wantStderr := ""
			if retries := len(tc.responses) - 1; retries > 0 {
				wantStderr = "ad-read: retried " + strconv.Itoa(retries) + " ErrStoreBusy refusals; first: " + busyEnvelope + "\n"
			}
			wantStderr += last.stderr
			if r.stderr != wantStderr {
				t.Errorf("stderr = %q, want %q: %s", r.stderr, wantStderr, r)
			}
			f.assertCalls(t, len(tc.responses), args...)
		})
	}
}

// b.ssm: every supported read preserves spaces, empty args and shell syntax;
// writes, a missing verb and an invalid budget are rejected before any CLI call.
func TestADReadVerbsAndArguments(t *testing.T) {
	for _, tc := range []struct {
		name, verb, busySeconds, wantStderr string
	}{
		{"get", "get", "0", ""},
		{"status", "status", "0", ""},
		{"get-many", "get-many", "0", ""},
		{"list", "list", "0", ""},
		{"get-delivery", "get-delivery", "0", ""},
		{"get-force", "get-force", "0", ""},
		{"leading-zero budget", "get", "08", ""},
		{"write verb", "kill", "0", "usage: ad-read.sh {get|status|get-many|list|get-delivery|get-force} ARGS...\n"},
		{"no verb", "", "0", "usage: ad-read.sh {get|status|get-many|list|get-delivery|get-force} ARGS...\n"},
		{"invalid busy seconds", "get", "x", "ad-read: AD_READ_BUSY_SECONDS=x: want whole seconds\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newADReadFake(t, adReadResponse{0, "ok\n", ""})
			f.env = append(f.env, "AD_READ_BUSY_SECONDS="+tc.busySeconds)
			var args []string
			if tc.verb != "" {
				args = []string{tc.verb, "--store-path", "a store's path", "", "*; $(not-a-command)", "two\nlines"}
			}
			r := run(t, f.env, "", driverScript(t, "ad-read.sh"), args...)
			if tc.wantStderr != "" {
				if r.code != 2 || r.stdout != "" || r.stderr != tc.wantStderr {
					t.Errorf("want exit 2 and stderr %q: %s", tc.wantStderr, r)
				}
				f.assertCalls(t, 0)
			} else {
				if r.code != 0 || r.stdout != "ok\n" || r.stderr != "" {
					t.Errorf("want unchanged success: %s", r)
				}
				f.assertCalls(t, 1, args...)
			}
		})
	}
}
