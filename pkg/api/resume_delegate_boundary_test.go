package api_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/internal/resumedelegate"
	"github.com/gabemahoney/agent-director/internal/tmux"
	"github.com/gabemahoney/agent-director/pkg/api"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// b.kii / ip addendum CR1: unusable success replies from a started recipient
// are unknown outcomes, including legal JSON objects ordinary Unmarshal accepts.
// Reuse dj's existing sender fixture; this file is solely ip-owned.
func TestResumeDelegationInvalidSuccess(t *testing.T) {
	// Serial: newDelegateEnv changes HOME and observes the shared trail.
	for _, body := range []string{
		`{}`, `{"instance_id":%q}`, `{"pre_trust":"skipped"}`,
		`{"instance_id":null,"pre_trust":"skipped"}`,
		`{"instance_id":%q,"pre_trust":null}`,
		`{"instance_id":"different-row","pre_trust":"skipped"}`,
		`{"instance_id":%q,"pre_trust":"invented"}`,
	} {
		t.Run(body, func(t *testing.T) {
			e := newDelegateEnv(t)
			e.covering(t)
			body = strings.ReplaceAll(body, "%q", fmt.Sprintf("%q", e.row.ID))
			e.run(t, func(resumedelegate.Request) ([]byte, bool, error) {
				return []byte(`{"response_format":1,"result":` + body + `}`), true, nil
			})
			check := e.untouched(t)
			_, err := e.c.Resume(api.ResumeParams{InstanceID: e.row.ID})
			assertOneName(t, err, "ErrInternal")
			e.assertDescription(t, err, apitest.DescResumeOutcomeUnknown(), e.home, body, "different-row")
			if api.ErrDetails(err) != nil || len(e.calls) != 1 {
				t.Fatalf("unusable success: err=%v details=%+v calls=%d", err, api.ErrDetails(err), len(e.calls))
			}
			check()
		})
	}
}

// Exercise real stdout, stderr and exec failures. Codec-only tests cannot
// detect a sender accepting a truncated prefix or combining the streams.
func TestResumeDelegationProbeOutput(t *testing.T) {
	// Serial: delegateEnv changes HOME and observes the shared trail.
	for _, scene := range []string{"start", "stderr_only", "trailing", "at_limit", "overflow"} {
		t.Run(scene, func(t *testing.T) {
			e := newDelegateEnv(t)
			p := e.adoption(t)
			const credential, transcript = "private-credential", "source-transcript-private"
			t.Setenv("PROBE_SECRET", credential)
			if err := os.WriteFile(e.source.JSONLPath, []byte(transcript+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			agents := []string{"claude", "codex"}
			e.ready(t, "fallback", 1, agents, "", true, e.probeScript(acceptsAdoption))
			diagnostic := strings.Join([]string{e.storeID, e.row.Identity.Token, e.source.Identity.Token, credential, transcript}, " ")
			body := "echo " + delegateQuote(diagnostic) + " >&2\n"
			switch scene {
			case "stderr_only":
				body = acceptsAdoption + " >&2"
			case "trailing":
				body += acceptsAdoption + "\necho " + delegateQuote(diagnostic)
			case "at_limit", "overflow":
				// The same valid answer padded to the exact limit, then
				// over by one byte. A nonzero exit cannot mask an overflow.
				answer := `["future","resume_from"]`
				wire := answer + strings.Repeat(" ", resumedelegate.MaxBytes-len(answer))
				if scene == "overflow" {
					wire += "\n"
				}
				file := filepath.Join(t.TempDir(), "answer")
				if err := os.WriteFile(file, []byte(wire), 0600); err != nil {
					t.Fatal(err)
				}
				body += "/bin/cat " + delegateQuote(file) + "\nexit 1"
			}
			script := e.probeScript(body)
			if scene == "start" {
				// Valid inventory and executable bit, missing interpreter.
				script = []byte("#!/missing-probe-interpreter\n")
			}
			path := e.ready(t, "selected", 2, agents, "", true, script)
			e.run(t, func(resumedelegate.Request) ([]byte, bool, error) { return delegateResult(p.InstanceID), true, nil })
			check := e.untouched(t, tmux.CallLookup)
			res, err := e.c.Resume(p)
			check()
			if scene == "start" {
				e.assertProbes(t)
				assertOneName(t, err, "ErrInternal")
				e.assertDescription(t, err, apitest.DescResumeNoDelegateStarted(), e.home, path, credential, transcript)
				if !errors.Is(err, os.ErrNotExist) || api.ErrDetails(err) != nil || len(e.calls) != 0 {
					t.Fatalf("probe start failure = %v / %+v, calls=%d", err, api.ErrDetails(err), len(e.calls))
				}
				return
			}
			e.assertProbes(t, path)
			if scene == "at_limit" {
				if err != nil || res.InstanceID != p.InstanceID || len(e.paths) != 1 || e.paths[0] != path {
					t.Fatalf("complete positive probe: %+v / %v, dispatches %v", res, err, e.paths)
				}
			} else {
				e.assertUnsupported(t, err, path, credential, transcript)
			}
		})
	}
}
