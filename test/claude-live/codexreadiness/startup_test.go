package codexreadiness

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/pkg/api/apitest"
	"github.com/gabemahoney/agent-director/test/claude-live/runner"
)

// Round 8: the supplied pre-trust-off-3/0104 stderr shape. This is controlled
// test input, not a new live capture; the supplied <id> placeholder is retained.
const personSentUnconfirmedJSON = `{"err_name":"ErrSubmissionUnconfirmed","err_description":"send-keys: <id>: tmux accepted the keys and Enter, but Codex submission could not be confirmed (no turn activity was observed within 20 seconds); do not repeat the text or send another Enter automatically; check hook-derived get or status; if submission remains unknown, escalate to the caller or a human","err_details":{"keys_sent":true,"submission_confirmed":false,"row_state":"waiting"}}`

// Repair 6: the project marker must not widen approval/sandbox or add a prompt.
func TestCodexReadinessStartupFixtureArgs(t *testing.T) {
	base := []string{"--model", "gpt-6.1-sol", "-c", `model_reasoning_effort="low"`, "--sandbox", "read-only", "--ask-for-approval", "never"}
	for _, phase := range []string{"pre-trust-off", "not-signed-in", "version-unqualified", "startup-prompt"} {
		want := append([]string(nil), base...)
		if phase == "pre-trust-off" {
			want = append(want, "-c", `project_root_markers=[".readiness-trust-root"]`)
		} else if phase == "not-signed-in" {
			want = append(want, "-c", "project_root_markers=[]")
		}
		if got := startupFixtureArgs(phase); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s fixture args = %q, want %q", phase, got, want)
		}
	}
	if !reflect.DeepEqual(codexFixtureArgs(), base) {
		t.Fatal("startup fixture changed the shared safe base arguments")
	}
}

func TestCodexReadinessOwnedTrust(t *testing.T) {
	for _, mode := range []string{"quoted", "literal", "missing", "extra-field", "untrusted", "missing-value", "inline", "foreign-path", "malformed", "exact-existing", "exact-empty", "trusted-ancestor", "untrusted-ancestor"} {
		t.Run(mode, func(t *testing.T) {
			e := phaseFixture(t)
			e.c.CodexHome = filepath.Join(e.c.Home, ".codex")
			cwd := filepath.Join(e.c.Root, "untrusted-"+e.o.Attempt)
			prefix := "# unrelated before\nmodel = 'synthetic-model'\n"
			suffix := "# unrelated after\n[unrelated]\nkeep = 'exact bytes'\n"
			header := "[projects." + strconv.Quote(cwd) + "]\n"
			entry := header + "trust_level = 'trusted'\n"
			switch mode {
			case "literal":
				entry = "[projects.'" + cwd + "'] # owned\ntrust_level = 'trusted'\n"
			case "missing":
				entry = ""
			case "extra-field":
				entry += "approval_policy = 'never'\n"
			case "untrusted":
				entry = header + "trust_level = 'untrusted'\n"
			case "missing-value":
				entry = header + "trust_level = 1\n"
			case "inline":
				entry = "projects = { " + strconv.Quote(cwd) + " = { trust_level = 'trusted' } }\n"
			case "malformed":
				entry = "[projects.\n"
			case "exact-empty":
				entry = header
			case "trusted-ancestor", "untrusted-ancestor":
				value := strings.TrimSuffix(mode, "-ancestor")
				entry = "[projects." + strconv.Quote(e.c.Root) + "]\ntrust_level = '" + value + "'\n"
			}
			raw := []byte(prefix + entry + suffix)
			path := filepath.Join(e.c.CodexHome, "config.toml")
			putTestFile(t, path, raw)
			if mode == "exact-existing" || mode == "exact-empty" || strings.HasSuffix(mode, "-ancestor") {
				ok, err := untrustedFixture(e.c, cwd)
				if err != nil || ok {
					t.Fatalf("saved decision/entry authorized a fresh trust fixture: ok=%t err=%v", ok, err)
				}
			} else if mode == "foreign-path" {
				if err := removeOwnedTrust(e.c, filepath.Join(t.TempDir(), "untrusted-foreign")); err == nil {
					t.Fatal("foreign path authorized trust cleanup")
				}
			} else {
				out, err := withoutOwnedTrust(raw, cwd)
				valid := mode == "quoted" || mode == "literal" || mode == "missing"
				if valid {
					if err != nil || string(out) != prefix+suffix {
						t.Fatalf("trust transform changed unrelated bytes: %q err=%v", out, err)
					}
					if err := removeOwnedTrust(e.c, cwd); err != nil {
						t.Fatal(err)
					}
					raw = []byte(prefix + suffix)
				} else if err == nil || removeOwnedTrust(e.c, cwd) == nil {
					t.Fatal("unfamiliar trust entry authorized an overwrite")
				}
			}
			got, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(got, raw) {
				t.Fatalf("trust cleanup/refusal changed wrong bytes: %q err=%v", got, err)
			}
		})
	}
}

// Repair 6b: a changed second read must never be overwritten by the old transform.
func TestCodexReadinessOwnedTrustRecheck(t *testing.T) {
	for _, mode := range []string{"unchanged", "concurrent-change"} {
		t.Run(mode, func(t *testing.T) {
			e := phaseFixture(t)
			e.c.CodexHome = filepath.Join(e.c.Home, ".codex")
			cwd := filepath.Join(e.c.Root, "untrusted-"+e.o.Attempt)
			path := filepath.Join(e.c.CodexHome, "config.toml")
			prefix := "# unrelated before\nmodel = 'before'\n"
			suffix := "# unrelated after\n[unrelated]\nkeep = 'exact bytes'\n"
			original := []byte(prefix + "[projects." + strconv.Quote(cwd) + "]\ntrust_level = 'trusted'\n" + suffix)
			concurrent := []byte(strings.Replace(string(original), "model = 'before'", "model = 'after'", 1) + "# concurrent edit\n")
			putTestFile(t, path, original)
			reads := 0
			err := removeOwnedTrustUsing(e.c, cwd, func(gotPath string, limit int64) ([]byte, error) {
				reads++
				if gotPath != path || limit != 1<<20 || reads > 2 {
					t.Fatalf("trust recheck escaped its two bounded observations: path=%q limit=%d reads=%d", gotPath, limit, reads)
				}
				if reads == 2 && mode == "concurrent-change" {
					putTestFile(t, path, concurrent)
				}
				return readNoFollow(gotPath, limit)
			})
			if reads != 2 {
				t.Fatalf("trust recheck read %d times, want exactly two", reads)
			}
			want := []byte(prefix + suffix)
			if mode == "concurrent-change" {
				want = concurrent
				if err == nil || err.Error() != "Codex config changed during owned trust cleanup" {
					t.Errorf("concurrent change was not refused: %v", err)
				}
			} else if err != nil {
				t.Fatalf("unchanged reads did not reach the real replacement: %v", err)
			}
			got, readErr := os.ReadFile(path)
			if readErr != nil || !bytes.Equal(got, want) {
				t.Fatalf("trust recheck wrote the wrong config bytes: got=%q want=%q err=%v", got, want, readErr)
			}
		})
	}
}

// Registered, scrubbed cr-e37i startup positives; mutations alter private copies only.
func startupSpecimen(t *testing.T, phase string) *specimen {
	t.Helper()
	return specimenFor(t, phase)
}

// Keep an explicitly altered boundary coherent with its real publication and
// selection. Call only for variants whose target is outside that receipt join.
func (f *specimen) personPublication(t *testing.T, person PersonStep) {
	t.Helper()
	if person.DrawRef == "" && person.Republish == 0 {
		return
	}
	base := "raw/" + personVersionBase(person.Attempt, person.Step, person.Republish)
	person.Send = runner.Command{}
	f.JSON(base+"-answer.json", person)
	person.Action, person.Text, person.ActionAt = "", "", time.Time{}
	f.JSON(base+"-request.json", person)
}

// Round 8: sent-unconfirmed is person-control evidence only. The real analyzer
// must still require later machine readiness and reject every other failure.
func TestCodexReadinessPersonSentUnconfirmed(t *testing.T) {
	for _, tc := range []struct {
		mode, status, diagnostic string
	}{
		{"accepted", "pass", ""},
		{"no-later-waiting", "not_completed", "required evidence unavailable"},
		{"turn-start", "fail", "person startup observed a turn start"},
		{"prompt-hook", "fail", "unexpected UserPromptSubmit in zero-turn boundary"},
		{"other-error", "fail", "person answer send returned an unsupported error"},
		{"keys-false", "fail", "person answer send lacks accepted-key evidence"},
		{"keys-missing", "fail", "person answer send lacks accepted-key evidence"},
		{"confirmed", "fail", "person answer send contradicts an unconfirmed outcome"},
		{"confirmed-missing", "fail", "person answer send lacks an explicit unconfirmed result"},
		{"timeout", "fail", "person answer send timed out"},
		{"not-json", "fail", "person answer send stderr is not a JSON error"},
		{"native-outcome", "fail", "person answer send has a native outcome"},
		{"native-outcome-empty", "fail", "person answer send has a native outcome"},
		{"native-outcome-null", "fail", "person answer send has a native outcome"},
		{"oversized", "fail", "person answer send stderr exceeds 16384 bytes"},
		{"non-person", "fail", "send result violates tested-release path profile"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			f := startupSpecimen(t, "pre-trust-off")
			if tc.mode == "non-person" {
				f = specimenFor(t, "fresh-ordinary")
			}
			c := &f.b.Cases[0]
			var send *runner.Command
			if tc.mode == "non-person" {
				send = &c.Sends[0]
			} else {
				person := &c.Startup.People[0]
				send = &person.Send
				send.Argv = []string{c.Start.Argv[0], "send-keys", "--instance-id", person.Identity.Instance, "--allow-pending", "--expect-pane-sha256", person.Digest, "--n-lines", "80", "--text", person.Text}
			}
			send.ExitCode = 1
			if tc.mode == "timeout" {
				send.Timeout = true
			}
			raw := []byte(personSentUnconfirmedJSON)
			if tc.mode == "not-json" {
				raw = []byte("incomplete non-JSON send error")
			} else if tc.mode == "oversized" {
				// Still valid JSON without the bound: whitespace is legal.
				raw = append(raw, bytes.Repeat([]byte{' '}, 16385)...)
			} else if tc.mode == "other-error" || strings.HasPrefix(tc.mode, "keys-") || strings.HasPrefix(tc.mode, "confirmed") || strings.HasPrefix(tc.mode, "native-outcome") {
				var envelope map[string]any
				if err := json.Unmarshal(raw, &envelope); err != nil {
					t.Fatal(err)
				}
				details := envelope["err_details"].(map[string]any)
				switch tc.mode {
				case "other-error":
					envelope["err_name"] = "ErrTmuxSendKeys"
				case "keys-false":
					details["keys_sent"] = false
				case "keys-missing":
					delete(details, "keys_sent")
				case "confirmed":
					details["submission_confirmed"] = true
				case "confirmed-missing":
					delete(details, "submission_confirmed")
				case "native-outcome":
					details["outcome"] = "partial_input_unconfirmed"
				case "native-outcome-empty":
					details["outcome"] = ""
				case "native-outcome-null":
					details["outcome"] = nil
				}
				var err error
				raw, err = json.Marshal(envelope)
				if err != nil {
					t.Fatal(err)
				}
			}
			f.Put(send.Stderr, raw)
			if tc.mode == "no-later-waiting" {
				for n := range c.Samples {
					c.Samples[n].State, c.Samples[n].Identity.State, c.Samples[n].EvidenceSource = "pending", "pending", ""
				}
				c.After.Identity.State = "pending"
				for _, cap := range []*Capture{&c.After, &c.Ended} {
					cap.Ready, cap.Marker, cap.MarkerLine = false, nil, ""
					if cap.LogRef != "" {
						f.Put(cap.LogRef, nil)
					}
				}
				f.trail(c, func(events []TrailEvent) []TrailEvent {
					kept := events[:0]
					for _, event := range events {
						if !readinessMove(event, c.After.Identity.Instance) {
							kept = append(kept, event)
						}
					}
					return kept
				})
			} else if tc.mode == "prompt-hook" {
				f.trail(c, func(events []TrailEvent) []TrailEvent {
					return append(events, TrailEvent{Event: "ad.hook.received", Trigger: "UserPromptSubmit", Instance: c.After.Identity.Instance, Time: send.Ended})
				})
			} else if tc.mode == "non-person" {
				f.trail(c, func(events []TrailEvent) []TrailEvent {
					for n := range events {
						if events[n].Event == "ad.send_keys.called" {
							events[n].Outcome = "ErrSubmissionUnconfirmed"
						}
					}
					return events
				})
			}
			if tc.mode != "non-person" {
				f.modeledObservations(t)
			}
			f.save()
			if tc.mode != "non-person" {
				turns := 0
				if tc.mode == "turn-start" {
					turns = 1
					f.m.Owned[f.owner(t, *c)].ObservedTurns = 1
					f.JSON("manifest.json", f.m)
				}
				// Keep the actual raw store counters at the post-send boundaries;
				// normalized Identity deliberately does not project turn_starts.
				for _, cap := range []Capture{c.After, c.Ended} {
					var snapshot runner.Snapshot
					if err := json.Unmarshal(f.Read(cap.IdentityRef), &snapshot); err != nil {
						t.Fatal(err)
					}
					snapshot.Tables["spawns"][0]["turn_starts"] = turns
					f.JSON(cap.IdentityRef, snapshot)
				}
				f.Reindex()
			}
			loaded, err := Load(f.Root)
			if err != nil {
				f.observationDiffs(t)
				t.Fatalf("sent-unconfirmed fixture failed mechanical evidence loading: %v", err)
			}
			if tc.mode != "oversized" {
				stored, err := readNoFollow(filepath.Join(f.Root, send.Stderr), 16384)
				if err != nil || !bytes.Equal(stored, raw) {
					t.Fatalf("bounded stderr fixture read changed the supplied outcome: %v", err)
				}
			}
			if tc.mode == "non-person" {
				row := verdictResult("ordinary/input", "unchanged non-person send policy", nil, checkInput(loaded, *c))
				if row.Status != tc.status || !strings.Contains(row.Reason, tc.diagnostic) {
					t.Fatalf("person exception escaped to ordinary sends: %+v", row)
				}
				return
			}
			row := result(t, Analyze([]string{f.Root}, false), "pre-trust-off/startup", tc.status)
			if !strings.Contains(row.Reason, tc.diagnostic) {
				t.Fatalf("outcome rejected for the wrong reason: got %q want %q", row.Reason, tc.diagnostic)
			}
		})
	}
}

func TestCodexReadinessStartupEvidence(t *testing.T) {
	for _, tc := range []struct {
		phase, mode, status, reason string
	}{
		{"startup-prompt", "valid", "pass", ""},
		{"startup-prompt", "early-waiting", "fail", "Startup Prompt read waiting before working"},
		{"startup-prompt", "missing-state", "not_completed", "required evidence unavailable"},
		{"startup-prompt", "reason", "fail", "Startup Prompt carries readiness_unavailable"},
		{"startup-prompt", "record", "fail", "Startup Prompt unexpectedly has readiness evidence"},
		{"startup-prompt", "no-absence", "not_completed", "required evidence unavailable"},
		{"startup-prompt", "duplicate", "fail", "first input was duplicated, split, truncated or joined"},
		{"startup-prompt", "oracle", "fail", "Startup Prompt oracle differs from base 050aee2d"},
		{"startup-prompt", "template", "fail", "retained template contradicts startup fixture"},
		{"startup-prompt", "pane", "fail", "machine-only startup read a pane"},
		{"pre-trust-off", "valid", "pass", ""},
		{"pre-trust-off", "missing-person", "fail", "unrecorded person input, including during re-observation"},
		{"pre-trust-off", "missing-person-no-input", "not_completed", "required evidence unavailable"},
		{"pre-trust-off", "early-waiting", "fail", "pre-trust Start read waiting before the person answered"},
		{"pre-trust-off", "unsafe-person", "fail", "person selected an unauthorized startup action"},
		{"pre-trust-off", "stale-person", "fail", "person answer command differs from its bounded selection"},
		{"pre-trust-off", "pane-only", "not_completed", "required evidence unavailable"},
		{"pre-trust-off", "blank-pane", "not_completed", "person request lacks a drawn pane"},
		{"pre-trust-off", "wrong-pane-digest", "fail", "person answer does not refer to its actual pane"},
		{"not-signed-in", "valid", "pass", ""},
		{"not-signed-in", "waiting", "fail", "excluded startup state contradicts its expected bound/reason"},
		{"not-signed-in", "wrong-home", "not_completed", "required evidence unavailable"},
		{"not-signed-in", "short", "not_completed", "observation bound is shorter than effective pending grace"},
		{"not-signed-in", "missing-samples", "not_completed", "required evidence unavailable"},
		{"not-signed-in", "auth", "fail", "unsigned fixture lacks its exact-home sanitized negative login receipt"},
		{"not-signed-in", "pane", "fail", "machine-only startup read a pane"},
		{"version-unqualified", "valid", "pass", ""},
		{"version-unqualified", "light-list", "pass", ""},
		{"version-unqualified", "wrong-get-reason", "fail", "version read surface contradicts pending/version_unqualified"},
		{"version-unqualified", "wrong-many-reason", "fail", "version read surface contradicts pending/version_unqualified"},
		{"version-unqualified", "wrong-surface", "fail", "version read surface contradicts pending/version_unqualified"},
		{"version-unqualified", "missing-surface", "not_completed", "required evidence unavailable"},
		{"version-unqualified", "not-restored", "fail", "wrapper configuration was not restored or real executable changed"},
		{"version-unqualified", "wrapper", "fail", "version wrapper changes more than the version probe"},
	} {
		t.Run(tc.phase+"/"+tc.mode, func(t *testing.T) {
			f := startupSpecimen(t, tc.phase)
			f.modeledObservations(t)
			c := &f.b.Cases[0]
			s := c.Startup
			switch tc.mode {
			case "wrong-pane-digest":
				f.JSON(s.People[0].Pane.Stdout, map[string]string{"pane": "synthetic drawn pane", "pane_sha256": strings.Repeat("b", 64)})
			case "blank-pane":
				step := &s.People[0]
				step.Digest = runner.Digest([]byte(" \t\n"))
				f.JSON(step.Pane.Stdout, map[string]string{"pane": " \t\n", "pane_sha256": step.Digest})
				for n := range step.Send.Argv {
					if n > 0 && step.Send.Argv[n-1] == "--expect-pane-sha256" {
						step.Send.Argv[n] = step.Digest
					}
				}
				// Preserve the real publication/selection join while removing
				// only the observed pane content in this private control.
				f.personPublication(t, *step)
			case "early-waiting":
				changed := false
				for n := range c.Samples {
					sample := &c.Samples[n]
					if sample.Error == "" && sample.Identity.SameStart(c.After.Identity) && sample.State == "pending" {
						sample.State, sample.Identity.State = "waiting", "waiting"
						changed = true
						break
					}
				}
				if !changed {
					t.Fatal("real startup capture has no matching pending sample")
				}
			case "missing-state":
				kept := c.Samples[:0]
				for _, sample := range c.Samples {
					if sample.State != "waiting" {
						kept = append(kept, sample)
					}
				}
				c.Samples = kept
			case "reason":
				c.Samples[1].Unavailable = "version_unqualified"
			case "record":
				c.After.Ready = true
			case "no-absence":
				c.After.RecordAbsent = false
			case "duplicate":
				duplicateInput(f, c)
			case "oracle":
				f.Put(s.OracleRef, []byte("unreviewed states"))
			case "template":
				f.Put(s.TemplateRef, []byte(apitest.TemplateBody(apitest.TemplateFields{Agent: "codex", CWD: s.CWD, AgentArgs: codexFixtureArgs(), ExtraEnv: s.ExtraEnv})))
			case "pane":
				s.Reads = append(s.Reads, f.receipt("forbidden-pane", c.Start.Ended, []string{c.Start.Argv[0], "read-pane", "--instance-id", c.After.Identity.Instance}, map[string]string{"pane": "controlled"}))
			case "missing-person", "missing-person-no-input":
				if tc.mode == "missing-person-no-input" {
					control := s.People[0].Send
					f.keepCommands(t, func(command runner.Command) bool { return command.Stdout != control.Stdout })
					f.trail(c, func(events []TrailEvent) []TrailEvent {
						kept := events[:0]
						for _, event := range events {
							if event.Event != "ad.send_keys.called" {
								kept = append(kept, event)
							}
						}
						return kept
					})
				}
				s.People = nil
			case "unsafe-person":
				s.People[0].Action = "review-hooks"
			case "stale-person":
				s.People[0].Deadline = s.People[0].Send.Started.Add(-time.Nanosecond)
			case "pane-only":
				c.Samples = c.Samples[:2]
			case "waiting":
				changed := false
				for n := range c.Samples {
					sample := &c.Samples[n]
					if sample.Error == "" && sample.Identity.SameStart(c.After.Identity) {
						sample.State, sample.Identity.State = "waiting", "waiting"
						changed = true
						break
					}
				}
				if !changed {
					t.Fatal("real unsigned capture has no matching sample")
				}
			case "wrong-home":
				s.EmptyHome = false
			case "short":
				s.Until = c.Start.Ended.Add(time.Second)
			case "missing-samples":
				c.Samples = nil
			case "auth":
				f.JSON(s.Auth.Stdout, map[string]any{"redacted": true, "accepted": false, "codex_home": s.CodexHome})
			case "wrong-surface":
				f.JSON(s.Reads[1].Stdout, map[string]string{"instance_id": c.After.Identity.Instance, "state": "waiting", "readiness_unavailable": "version_unqualified"})
			case "light-list":
				f.JSON(s.Reads[1].Stdout, map[string]any{"spawns": []any{map[string]string{"instance_id": c.After.Identity.Instance, "state": "pending"}}})
			case "wrong-get-reason", "wrong-many-reason":
				index := 0
				if tc.mode == "wrong-many-reason" {
					index = 2
				}
				f.JSON(s.Reads[index].Stdout, map[string]string{"instance_id": c.After.Identity.Instance, "state": "pending", "readiness_unavailable": "resume_goal"})
			case "missing-surface":
				s.Reads = s.Reads[:2]
			case "not-restored":
				s.Restored = false
			case "wrapper":
				raw := append(f.Read(s.WrapperRef), []byte("exit 1\n")...)
				f.Put(s.WrapperRef, raw)
				var delta map[string]string
				if err := json.Unmarshal(f.Read(s.ConfigDeltaRef), &delta); err != nil {
					t.Fatal(err)
				}
				delta["wrapper_sha256"] = runner.Digest(raw)
				f.JSON(s.ConfigDeltaRef, delta)
			}
			f.loaded(t)
			row := result(t, Analyze([]string{f.Root}, false), tc.phase+"/startup", tc.status)
			if !strings.Contains(row.Reason, tc.reason) {
				t.Fatalf("wrong startup diagnostic: %+v", row)
			}
		})
	}
}

// b.e37 CR-R2-1: explicitly synthetic profile controls carry both command
// projections through Load before testing the unsigned semantic boundary.
func TestCodexReadinessStartupEvidenceUnsignedBoundary(t *testing.T) {
	for _, mode := range []string{"synthetic-v4", "login-missing", "login-changed", "template-missing", "template-changed", "synthetic-retained-v3"} {
		t.Run(mode, func(t *testing.T) {
			f := startupSpecimen(t, "not-signed-in")
			f.modeledObservations(t)
			profile := Profile{ID: currentProfileID, Inputs: maps.Clone(contractInputs), PendingSeconds: 20}
			if mode == "synthetic-retained-v3" {
				profile = Profile{ID: retainedV3ProfileID, Inputs: maps.Clone(retainedV3ContractInputs), PendingSeconds: 20}
			}
			rebindSyntheticProfile(t, f, profile, "synthetic-unsigned-boundary-control")
			s := f.b.Cases[0].Startup
			loginBoundary, templateBoundary := "project_root_markers=[]", "project_root_markers=[]"
			switch mode {
			case "login-missing":
				loginBoundary = ""
			case "login-changed":
				loginBoundary = `project_root_markers=[".git"]`
			case "template-missing":
				templateBoundary = ""
			case "template-changed":
				templateBoundary = `project_root_markers=[".git"]`
			case "synthetic-retained-v3":
				loginBoundary, templateBoundary = "", ""
			}
			s.Auth.Argv = []string{f.b.Campaign.CodexPath}
			if loginBoundary != "" {
				s.Auth.Argv = append(s.Auth.Argv, "-c", loginBoundary)
			}
			s.Auth.Argv = append(s.Auth.Argv, "login", "status")
			args := []string{"--model", "gpt-6.1-sol", "-c", `model_reasoning_effort="low"`, "--sandbox", "read-only", "--ask-for-approval", "never"}
			if templateBoundary != "" {
				args = append(args, "-c", templateBoundary)
			}
			f.Put(s.TemplateRef, []byte(apitest.TemplateBody(apitest.TemplateFields{Agent: "codex", CWD: s.CWD, AgentArgs: args, ExtraEnv: s.ExtraEnv})))
			loaded := f.loaded(t)
			if !reflect.DeepEqual(loaded.Bundle.Campaign.Contract, profile) {
				t.Fatal("synthetic profile changed during Load")
			}
			status, diagnostic := "pass", ""
			if strings.HasPrefix(mode, "login-") {
				status, diagnostic = "fail", "unsigned fixture lacks its exact-home sanitized negative login receipt"
			}
			if strings.HasPrefix(mode, "template-") {
				status, diagnostic = "fail", "retained template contradicts startup fixture"
			}
			row := result(t, Analyze([]string{f.Root}, false), "not-signed-in/startup", status)
			if row.Reason != diagnostic {
				t.Fatalf("boundary rejected at wrong semantic check: got %q want %q", row.Reason, diagnostic)
			}
		})
	}
}

func TestCodexReadinessPersonAnswerBoundary(t *testing.T) {
	f := startupSpecimen(t, "pre-trust-off")
	request := f.b.Cases[0].Startup.People[0]
	for _, mode := range []string{"valid", "launch", "digest", "deadline", "review", "newline", "long", "always-allow", "wrong-step", "revision", "draw", "negative-revision", "over-cap", "observe", "observe-step-one", "observe-text", "observe-send", "last-revision"} {
		t.Run(mode, func(t *testing.T) {
			answer := request
			now := request.Pane.Ended
			switch mode {
			case "launch":
				answer.Identity.Launch = "another-launch"
			case "digest":
				answer.Digest = strings.Repeat("0", 64)
			case "deadline":
				now = request.Deadline.Add(time.Nanosecond)
			case "review":
				answer.Action = "review-hooks"
			case "newline":
				answer.Text = "1\n"
			case "long":
				answer.Text = "always allow"
			case "always-allow":
				answer.Action = "always-allow"
			case "wrong-step":
				answer.Action = "skip-hooks"
			case "revision":
				answer.Republish++
			case "draw":
				answer.DrawRef = "raw/stale-draw.json"
			case "negative-revision", "over-cap", "last-revision":
				// Give both projections the same counter, so range validation
				// cannot be satisfied through the stale-answer guard alone.
				answer.Republish = 8
				if mode == "negative-revision" {
					answer.Republish = -1
				} else if mode == "over-cap" {
					answer.Republish = 9
				}
			case "observe", "observe-step-one", "observe-text", "observe-send":
				answer.Action, answer.Text, answer.Send = "observe-again", "", runner.Command{}
				if mode == "observe-step-one" {
					answer.Step = 1
				} else if mode == "observe-text" {
					answer.Text = "1"
				} else if mode == "observe-send" {
					answer.Send = request.Send
				}
			}
			current := request
			if mode == "negative-revision" || mode == "over-cap" || mode == "last-revision" {
				current.Republish = answer.Republish
			}
			if mode == "observe-step-one" {
				current.Step = 1
			}
			valid := mode == "valid" || mode == "observe" || mode == "observe-step-one" || mode == "last-revision"
			if err := validatePerson(current, answer, now); (err == nil) != valid {
				t.Fatalf("%s validation: %v", mode, err)
			}
		})
	}
}

// Repair 7d: use the finalized driver history's real revisions/receipts, then
// reseal only private altered copies through the existing specimen support.
func checkPersonRevisionMutations(t *testing.T, original Loaded) {
	t.Helper()
	seed := specimenFor(t, "fresh-ordinary")
	for _, mode := range []string{"valid", "missing-observation", "observation-integrity", "draw-ref", "command-ref", "counter", "deadline", "request", "selection", "observe-send", "observe-text", "send-before", "send-between", "trail-before", "trail-between", "review", "always-allow", "wrong-step", "hooks-before-trust", "missing-answer", "prompt-hook", "rollout-input"} {
		t.Run("analyzer/"+mode, func(t *testing.T) {
			copyFixture := *seed.Fixture
			copyFixture.Root = t.TempDir()
			f := &specimen{Fixture: &copyFixture}
			for ref := range original.Manifest.Artifacts {
				raw, err := original.read(ref)
				if err != nil {
					t.Fatal(err)
				}
				f.Put(ref, raw)
			}
			putTestJSON(t, filepath.Join(f.Root, "manifest.json"), original.Manifest)
			if err := json.Unmarshal(f.Read("raw/readiness.json"), &f.b); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(f.Read("manifest.json"), &f.m); err != nil {
				t.Fatal(err)
			}
			c := &f.b.Cases[0]
			s := c.Startup
			first, control := s.Reobserves[0], s.People[0]
			previousBase := "raw/" + personVersionBase(first.Attempt, first.Step, first.Republish)
			previousRequest, previousSelection := f.Read(previousBase+"-request.json"), f.Read(previousBase+"-answer.json")
			chainDiagnostic := ""
			switch mode {
			case "missing-observation", "observation-integrity":
				// b.e37 CR-1: this history contains actual driver reobservations;
				// the retained pre-trust specimen contains only an answer.
				raw := `{"rollout_observation":null,"rollout_observation_ref":""}`
				if mode == "observation-integrity" {
					raw = `{"rollout_observation_ref":"raw/wrong-observation.json"}`
					f.Put("raw/wrong-observation.json", []byte(`{"version":1}`))
				}
				if err := json.Unmarshal([]byte(raw), &s.Reobserves[0].Before); err != nil {
					t.Fatal(err)
				}
				f.personPublication(t, s.Reobserves[0])
			case "draw-ref":
				s.People[0].DrawRef, s.People[0].Before = first.DrawRef, first.Before
			case "command-ref":
				s.People[0].Pane = first.Pane
				s.People[0].Digest = first.Digest
				s.People[0].Send.Argv = append([]string(nil), control.Send.Argv...)
				for n := range s.People[0].Send.Argv {
					if n > 0 && s.People[0].Send.Argv[n-1] == "--expect-pane-sha256" {
						s.People[0].Send.Argv[n] = first.Digest
					}
				}
			case "counter":
				s.People[0].Republish++
			case "deadline":
				s.People[0].Deadline = control.Deadline.Add(time.Second)
			case "request":
				var request PersonStep
				ref := "raw/" + personVersionBase(control.Attempt, control.Step, control.Republish) + "-request.json"
				if err := json.Unmarshal(f.Read(ref), &request); err != nil {
					t.Fatal(err)
				}
				request.Text = "1"
				f.JSON(ref, request)
			case "selection":
				var selection PersonStep
				ref := "raw/" + personVersionBase(first.Attempt, first.Step, first.Republish) + "-answer.json"
				if err := json.Unmarshal(f.Read(ref), &selection); err != nil {
					t.Fatal(err)
				}
				selection.Text = "1"
				f.JSON(ref, selection)
			case "observe-send":
				s.Reobserves[0].Send = control.Send
			case "observe-text":
				s.Reobserves[0].Text = "1"
			case "send-before", "send-between":
				at := first.Pane.Started
				if mode == "send-between" {
					at = first.ActionAt.Add(time.Millisecond)
				}
				f.receipt("unrecorded-person-input", at, []string{c.Start.Argv[0], "send-keys", "--instance-id", c.After.Identity.Instance, "--allow-pending", "--text", "1"}, map[string]any{})
			case "trail-before", "trail-between", "prompt-hook":
				f.trail(c, func(events []TrailEvent) []TrailEvent {
					event := TrailEvent{Event: "ad.send_keys.called", Time: first.Pane.Started, Instance: c.After.Identity.Instance, PID: control.Send.PID}
					if mode == "trail-between" {
						event.Time = first.ActionAt.Add(time.Millisecond)
					} else if mode == "prompt-hook" {
						event.Event, event.Trigger = "ad.hook.received", "UserPromptSubmit"
					}
					return append(events, event)
				})
			case "review", "always-allow":
				s.People[0].Action = "review-hooks"
				if mode == "always-allow" {
					s.People[0].Action = "always-allow"
				}
			case "wrong-step":
				s.People[0].Step = 1
			case "hooks-before-trust":
				s.Reobserves[0].Step = 1
				s.People[0].Republish = 0
			case "missing-answer":
				s.People = nil
				var kept []byte
				for _, line := range bytes.Split(bytes.TrimSpace(f.Read("commands.jsonl")), []byte{'\n'}) {
					var command runner.Command
					if err := json.Unmarshal(line, &command); err != nil {
						t.Fatal(err)
					}
					if command.Stdout != control.Send.Stdout {
						kept = append(kept, append(line, '\n')...)
					}
				}
				f.Put("commands.jsonl", kept)
			case "rollout-input":
				thread := "30000000-0000-4000-8000-000000000001"
				meta, err := json.Marshal(map[string]any{"type": "session_meta", "timestamp": c.Start.Started, "payload": map[string]string{"id": thread, "cwd": s.CWD, "cli_version": "0.166.0"}})
				if err != nil {
					t.Fatal(err)
				}
				raw := append(append(meta, '\n'), []byte("{\"type\":\"event_msg\",\"payload\":{\"type\":\"user_message\",\"message\":\"unexpected input\"}}\n")...)
				for _, cap := range []*Capture{&c.After, &c.Ended} {
					cap.Identity.Session, cap.Identity.Transcript = thread, filepath.Join(s.CodexHome, "sessions", thread+".jsonl")
					cap.RolloutRef, cap.RolloutAbsent, cap.RolloutBytes = "raw/unexpected-person-rollout.jsonl", false, int64(len(raw))
				}
				f.Put(c.After.RolloutRef, raw)
			}
			seal := func(person PersonStep) {
				selection := person
				selection.Send = runner.Command{}
				request := selection
				request.Action, request.Text, request.ActionAt = "", "", time.Time{}
				base := "raw/" + personVersionBase(person.Attempt, person.Step, person.Republish)
				f.JSON(base+"-request.json", request)
				f.JSON(base+"-answer.json", selection)
			}
			switch mode {
			case "draw-ref", "command-ref", "deadline", "counter", "wrong-step", "review", "always-allow":
				seal(s.People[0])
			case "observe-send", "observe-text":
				seal(s.Reobserves[0])
			case "hooks-before-trust":
				seal(s.Reobserves[0])
				seal(s.People[0])
			}
			if mode == "draw-ref" || mode == "command-ref" || mode == "deadline" {
				chainDiagnostic = "person re-publication reused its old draw or extended its deadline"
			} else if mode == "counter" {
				chainDiagnostic = "person answer skipped or replayed a publication"
			} else if mode == "hooks-before-trust" {
				chainDiagnostic = "hook re-observation preceded the folder answer"
			}
			if mode == "rollout-input" {
				f.modeledObservations(t)
			}
			f.save()
			loaded, err := loadForHome(f.Root, original.Bundle.Campaign.Home)
			if mode == "observation-integrity" {
				if err == nil || isMissing(err) || !strings.Contains(err.Error(), "rollout observation differs from indexed projection") {
					t.Fatalf("contradictory reobservation was accepted: %v", err)
				}
				return
			}
			if err != nil {
				f.observationDiffs(t)
				t.Fatalf("altered revision broke integrity instead of its semantic rule: %v", err)
			}
			if chainDiagnostic != "" {
				if mode != "hooks-before-trust" && (!bytes.Equal(f.Read(previousBase+"-request.json"), previousRequest) || !bytes.Equal(f.Read(previousBase+"-answer.json"), previousSelection)) {
					t.Fatal("current-chain alteration changed its previous request/selection")
				}
				for _, person := range append(append([]PersonStep(nil), s.Reobserves...), s.People...) {
					if err := checkPersonRequest(loaded, person); err != nil {
						t.Fatalf("chain row failed an independent receipt/selection check: %v", err)
					}
				}
			}
			policyDiagnostic := ""
			person := s.People
			if mode == "observe-send" || mode == "observe-text" {
				policyDiagnostic, person = "observe-again authorizes no input", s.Reobserves
			} else if mode == "review" || mode == "always-allow" {
				policyDiagnostic = "only an explicit startup selection, never review or always-allow, is authorized"
			} else if mode == "wrong-step" {
				policyDiagnostic = "person must identify folder trust, then decline hook review"
			}
			if policyDiagnostic != "" {
				if err := checkPersonRequest(loaded, person[0]); err == nil || err.Error() != policyDiagnostic {
					t.Fatalf("policy row was masked by incoherent receipts: %v; want %q", err, policyDiagnostic)
				}
			}
			status := "fail"
			if mode == "valid" {
				status = "pass"
			} else if mode == "missing-answer" || mode == "missing-observation" {
				status = "not_completed"
			}
			row := result(t, analyzeForHome([]string{f.Root}, false, original.Bundle.Campaign.Home), "pre-trust-off/startup", status)
			if mode == "rollout-input" && !strings.Contains(row.Reason, "independently observed owned rollout contradicts absence of new conversation activity") {
				t.Fatalf("rollout control missed its no-input guard: %+v", row)
			}
			if chainDiagnostic != "" && row.Reason != chainDiagnostic {
				t.Fatalf("chain row did not isolate its semantic guard: got %q want %q", row.Reason, chainDiagnostic)
			}
			if policyDiagnostic != "" && !strings.Contains(row.Reason, policyDiagnostic) {
				t.Fatalf("semantic policy reason absent from verdict: %+v", row)
			}
		})
	}
}

func checkStagedPersonPublication(t *testing.T, temp, final string, expected PersonStep) {
	t.Helper()
	if _, err := os.Lstat(final); !os.IsNotExist(err) {
		t.Fatalf("final name became visible before publication: %v", err)
	}
	if _, err := readNoFollow(final, 16384); !os.IsNotExist(err) {
		t.Fatalf("phase reader could read the final name before publication: %v", err)
	}
	st, err := os.Lstat(temp)
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm() != 0600 || filepath.Dir(temp) != filepath.Dir(final) {
		t.Fatalf("staging file is not a private same-directory regular file: %v", err)
	}
	raw, err := readNoFollow(temp, 16384)
	if err != nil {
		t.Fatal(err)
	}
	var staged PersonStep
	if err := json.Unmarshal(raw, &staged); err != nil || !reflect.DeepEqual(staged, expected) {
		t.Fatalf("caller checkpoint did not receive complete expected JSON: %+v %v", staged, err)
	}
}

// CR-2q-R7-1: the beforePublish checkpoint is after the real synced close,
// before any final name exists; the real filesystem publishes the winner.
func TestCodexReadinessPersonPublication(t *testing.T) {
	seed := startupSpecimen(t, "pre-trust-off").b.Cases[0].Startup.People[0]
	for _, kind := range []string{"request", "observe", "control"} {
		for _, mode := range []string{"complete", "compete", "callback-error"} {
			t.Run(kind+"/"+mode, func(t *testing.T) {
				root := t.TempDir()
				expected := seed
				expected.Attempt, expected.Step, expected.Republish = "publication", 0, 0
				expected.DrawRef = expected.Before.IdentityRef
				expected.Action, expected.Text, expected.Send, expected.ActionAt = "", "", runner.Command{}, time.Time{}
				suffix := "-request.json"
				if kind != "request" {
					suffix = "-answer.json"
					expected.Action = "observe-again"
					if kind == "control" {
						expected.Action, expected.Text, expected.Republish = "trust-folder", "1", 1
					}
				}
				path := filepath.Join(root, personVersionBase(expected.Attempt, expected.Step, expected.Republish)+suffix)
				winner := expected
				if kind == "request" {
					winner.DrawRef += "-winner"
					winner.Before.IdentityRef = winner.DrawRef
				} else {
					winner.Action, winner.Text = "trust-folder", "2"
				}
				sentinel := errors.New("controlled beforePublish refusal")
				var tempPath string
				checkRead := func(path string, want PersonStep) {
					t.Helper()
					raw, err := readNoFollow(path, 16384)
					if err != nil {
						t.Fatal(err)
					}
					var got PersonStep
					if err := json.Unmarshal(raw, &got); err != nil || !reflect.DeepEqual(got, want) {
						t.Fatalf("publication exposed partial/different JSON: %q: %v", raw, err)
					}
					encoded, err := json.MarshalIndent(want, "", "  ")
					if err != nil || !bytes.Equal(raw, append(encoded, '\n')) {
						t.Fatalf("publication changed complete serialized bytes: %v", err)
					}
				}
				err := writePersonJSONUsing(path, expected, func(temp string) error {
					tempPath = temp
					if _, err := os.Lstat(path); !os.IsNotExist(err) {
						t.Fatalf("final name visible before complete publication: %v", err)
					}
					if _, err := readNoFollow(path, 16384); !os.IsNotExist(err) {
						t.Fatalf("phase reader could see an unpublished answer: %v", err)
					}
					st, err := os.Lstat(temp)
					if err != nil || !st.Mode().IsRegular() || st.Mode().Perm() != 0600 || filepath.Dir(temp) != root || !strings.HasPrefix(filepath.Base(temp), ".person-") {
						t.Fatalf("staging file is not private and beside its final name: %s %v", temp, err)
					}
					checkRead(temp, expected)
					if mode == "compete" {
						if err := writePersonJSON(path, winner); err != nil {
							t.Fatalf("competing complete publication failed: %v", err)
						}
						checkRead(path, winner)
					} else if mode == "callback-error" {
						return sentinel
					}
					return nil
				})
				if tempPath == "" {
					t.Fatal("publisher skipped its causal checkpoint")
				}
				if _, err := os.Lstat(tempPath); !os.IsNotExist(err) {
					t.Fatalf("owned staging file survived completion/refusal: %v", err)
				}
				temps, globErr := filepath.Glob(filepath.Join(root, ".person-*.json"))
				if globErr != nil || len(temps) != 0 {
					t.Fatalf("publisher left staging files: %v %v", temps, globErr)
				}
				switch mode {
				case "complete":
					if err != nil {
						t.Fatal(err)
					}
					checkRead(path, expected)
				case "compete":
					if !errors.Is(err, os.ErrExist) {
						t.Fatalf("losing publication replaced or lost the winner: %v", err)
					}
					checkRead(path, winner)
					if err := writePersonJSON(path, expected); !errors.Is(err, os.ErrExist) {
						t.Fatalf("sequential same-revision publication replaced its winner: %v", err)
					}
					checkRead(path, winner)
					other := filepath.Join(root, personVersionBase(expected.Attempt, expected.Step, expected.Republish+1)+suffix)
					if err := writePersonJSON(other, expected); err != nil {
						t.Fatalf("another revision's filename was blocked by the winner: %v", err)
					}
					checkRead(other, expected)
				case "callback-error":
					if !errors.Is(err, sentinel) {
						t.Fatalf("publication lost the checkpoint error: %v", err)
					}
					if _, err := os.Lstat(path); !os.IsNotExist(err) {
						t.Fatalf("failed checkpoint exposed a final file: %v", err)
					}
				}
				if temps, err := filepath.Glob(filepath.Join(root, ".person-*.json")); err != nil || len(temps) != 0 {
					t.Fatalf("follow-up publication leaked staging files: %v %v", temps, err)
				}
			})
		}
	}
}

func TestCodexReadinessPersonRequestPublication(t *testing.T) {
	for _, mode := range []string{"valid-revision", "compete", "callback-error", "skipped-revision", "extended-deadline", "changed-launch", "malformed"} {
		t.Run(mode, func(t *testing.T) {
			e := phaseFixture(t)
			request := PersonStep{Schema: Schema, Campaign: e.c.ID, Attempt: e.o.Attempt, Step: 0,
				Identity: Identity{Store: "synthetic-store", Instance: "synthetic-start", Life: 1, Launch: "0123456789abcdef", Socket: e.r.Socket},
				Deadline: e.r.Now().Add(time.Minute).UTC(), DrawRef: "raw/draw-0.json", Before: Capture{IdentityRef: "raw/draw-0.json"}}
			name := personVersionBase(request.Attempt, 0, 0) + "-request.json"
			path := filepath.Join(e.c.Root, name)
			checkpoints := 0
			sentinel := errors.New("controlled request caller checkpoint refusal")
			winner := request
			winner.DrawRef, winner.Before.IdentityRef = "raw/winner-draw.json", "raw/winner-draw.json"
			var winnerBytes []byte
			e.personBeforePublish = func(temp string) error {
				checkpoints++
				if checkpoints != 1 {
					t.Fatal("initial request caller reached its checkpoint more than once")
				}
				checkStagedPersonPublication(t, temp, path, request)
				var retained PersonStep
				if err := readJSON(e.r.Evidence.Root, "raw/"+name, &retained); err != nil || !reflect.DeepEqual(retained, request) {
					t.Fatalf("caller exposed its stage before completing immutable evidence: %v", err)
				}
				if mode == "compete" {
					if err := writePersonJSON(path, winner); err != nil {
						return err
					}
					raw, err := readNoFollow(path, 16384)
					winnerBytes = raw
					return err
				}
				if mode == "callback-error" {
					return sentinel
				}
				return nil
			}
			publishErr := e.publishPerson(request)
			if checkpoints != 1 {
				t.Fatal("initial request caller bypassed the atomic-publication checkpoint")
			}
			if temps, err := filepath.Glob(filepath.Join(e.c.Root, ".person-*.json")); err != nil || len(temps) != 0 {
				t.Fatalf("request caller leaked publication temps: %v %v", temps, err)
			}
			if mode == "compete" {
				var retained PersonStep
				raw, readErr := readNoFollow(path, 16384)
				if !errors.Is(publishErr, os.ErrExist) || readErr != nil || !bytes.Equal(raw, winnerBytes) || json.Unmarshal(raw, &retained) != nil || !reflect.DeepEqual(retained, winner) {
					t.Fatalf("caller overwrote its complete competing final-name winner: %+v %v", retained, publishErr)
				}
				return
			}
			if mode == "callback-error" {
				if !errors.Is(publishErr, sentinel) {
					t.Fatalf("request caller lost its checkpoint error: %v", publishErr)
				}
				if _, err := os.Lstat(path); !os.IsNotExist(err) {
					t.Fatalf("refused request caller published its final name: %v", err)
				}
				return
			}
			if publishErr != nil {
				t.Fatal(publishErr)
			}
			original, err := readNoFollow(filepath.Join(e.c.Root, name), 16384)
			if err != nil {
				t.Fatal(err)
			}
			var immutable PersonStep
			if err := readJSON(e.r.Evidence.Root, "raw/"+name, &immutable); err != nil || !reflect.DeepEqual(immutable, request) {
				t.Fatalf("initial publication lost immutable receipt: %+v %v", immutable, err)
			}
			next := request
			next.Republish, next.DrawRef, next.Before.IdentityRef = 1, "raw/draw-1.json", "raw/draw-1.json"
			switch mode {
			case "skipped-revision":
				next.Republish = 2
			case "extended-deadline":
				next.Deadline = next.Deadline.Add(time.Second)
			case "changed-launch":
				next.Identity.Launch = "fedcba9876543210"
			case "malformed":
				original = []byte("{")
				putTestFile(t, filepath.Join(e.c.Root, name), original)
			}
			err = e.publishPerson(next)
			if mode == "valid-revision" {
				var latest, retained PersonStep
				if err != nil || readJSON(e.c.Root, name, &latest) != nil || !reflect.DeepEqual(latest, next) || readJSON(e.r.Evidence.Root, "raw/"+personVersionBase(next.Attempt, 0, 1)+"-request.json", &retained) != nil || !reflect.DeepEqual(retained, next) {
					t.Fatalf("revision did not atomically replace its checked predecessor: %v latest=%+v", err, latest)
				}
			} else {
				if err == nil {
					t.Fatalf("publication accepted an invalid/existing predecessor: %v", err)
				}
				raw, readErr := readNoFollow(filepath.Join(e.c.Root, name), 16384)
				if readErr != nil || !bytes.Equal(raw, original) {
					t.Fatalf("refused publication replaced its predecessor: %q %v", raw, readErr)
				}
			}
			if temps, err := filepath.Glob(filepath.Join(e.c.Root, ".person-*.json")); err != nil || len(temps) != 0 {
				t.Fatalf("request caller leaked publication temps: %v %v", temps, err)
			}
			if checkpoints != 1 {
				t.Fatal("revision replacement entered the initial publication checkpoint")
			}
			if err := readJSON(e.r.Evidence.Root, "raw/"+name, &immutable); err != nil || !reflect.DeepEqual(immutable, request) {
				t.Fatalf("later publication changed its retained initial request: %+v %v", immutable, err)
			}
		})
	}
}

// Repair 7f: exercise the production answer-writing body under the real
// campaign loader's existing temporary-root seam, never the fixed VM HOME.
func TestCodexReadinessAnswerPersonRevision(t *testing.T) {
	kit := readinessKit(t)
	for _, mode := range []string{"control", "observe", "checkpoint", "compete", "callback-error", "stale-revision", "stale-digest", "expired", "campaign", "attempt", "step", "malformed", "review", "always-allow", "observe-text", "newline", "loader-malformed", "loader-foreign", "loader-profile", "loader-missing"} {
		t.Run(mode, func(t *testing.T) {
			fixture := setupReadinessFixture(t, kit, "valid")
			r := fixture.newRun("setup")
			if verdict, err := RunSetup(context.Background(), r, fixture.o); err != nil || verdict.Status != "pass" {
				t.Fatalf("answer fixture setup failed: %+v %v", verdict, err)
			}
			loadCalls := 0
			var observedLoadError error
			load := func(root string) (Campaign, error) {
				loadCalls++
				campaign, err := loadCampaignAt(fixture.o.testRoot, root)
				observedLoadError = err
				return campaign, err
			}
			campaign, err := loadCampaignAt(fixture.o.testRoot, fixture.o.Root)
			if err != nil {
				t.Fatal(err)
			}
			attempt := "answer-writer"
			root := campaign.Root
			now := time.Now().UTC()
			identity := Identity{Store: campaign.Store, Instance: "live-" + campaign.ID + "-startup", Agent: "codex", Life: 1, Launch: "0123456789abcdef", Socket: filepath.Join(root, "synthetic.sock"), State: "pending"}
			pane := "Synthetic current folder trust selection"
			oldDigest := runner.Digest([]byte("Synthetic earlier loading pane"))
			request := PersonStep{Schema: Schema, Campaign: campaign.ID, Attempt: attempt, Identity: identity, Step: 0, Republish: 1,
				DrawRef: "raw/synthetic-current-draw.json", Digest: runner.Digest([]byte(pane)), Deadline: now.Add(time.Minute),
				Before: Capture{Identity: identity, IdentityRef: "raw/synthetic-current-draw.json", Started: now, Ended: now},
				Pane:   runner.Command{Argv: []string{filepath.Join(campaign.Home, ".config/agent-director/bin/agent-director"), "read-pane", "--instance-id", identity.Instance, "--n-lines", "80"}, Stdout: "raw/synthetic-current-pane.json", Started: now, Ended: now}}
			if mode == "expired" {
				request.Deadline = now.Add(-time.Second)
			} else if mode == "campaign" {
				request.Campaign += "-other"
			} else if mode == "attempt" {
				request.Attempt += "-other"
			} else if mode == "step" {
				request.Step = 1
			}
			name := personVersionBase(attempt, 0, 0) + "-request.json"
			requestPath := filepath.Join(root, name)
			if err := writePersonJSON(requestPath, request); err != nil {
				t.Fatal(err)
			}
			requestBytes, err := readNoFollow(requestPath, 16384)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "malformed" {
				requestBytes = []byte("{")
				putTestFile(t, requestPath, requestBytes)
			}
			var loadCause error
			switch mode {
			case "loader-malformed":
				putTestFile(t, filepath.Join(root, "campaign.json"), []byte("{"))
			case "loader-foreign":
				root = t.TempDir()
			case "loader-profile":
				campaign.Contract.ID = "unsupported-person-test-profile"
				putTestJSON(t, filepath.Join(root, "campaign.json"), campaign)
			case "loader-missing":
				if err := os.Rename(filepath.Join(root, "campaign.json"), filepath.Join(root, "campaign-retained.json")); err != nil {
					t.Fatal(err)
				}
			}
			if strings.HasPrefix(mode, "loader-") {
				_, loadCause = loadCampaignAt(fixture.o.testRoot, root)
				if loadCause == nil {
					t.Fatal("real scoped loader accepted the invalid campaign")
				}
			}
			revision, action, text, digest := 1, "trust-folder", "1", request.Digest
			switch mode {
			case "observe":
				action, text = "observe-again", ""
			case "stale-revision":
				// Even an unchanged current digest cannot preserve revision 0.
				revision = 0
			case "stale-digest":
				digest = oldDigest
			case "review", "always-allow":
				action = "review-hooks"
				if mode == "always-allow" {
					action = "always-allow"
				}
			case "observe-text":
				action = "observe-again"
			case "newline":
				text = "1\n"
			}
			answerPath := filepath.Join(root, personVersionBase(attempt, 0, 1)+"-answer.json")
			checkpoints := 0
			sentinel := errors.New("controlled answer caller checkpoint refusal")
			expected := request
			expected.Action, expected.Text, expected.Digest = action, text, digest
			winner := request
			winner.Action, winner.Text = "trust-folder", "2"
			var winnerBytes []byte
			beforePublish := func(temp string) error {
				checkpoints++
				if checkpoints != 1 {
					t.Fatal("answer caller reached its checkpoint more than once")
				}
				checkStagedPersonPublication(t, temp, answerPath, expected)
				if mode == "compete" {
					if err := writePersonJSON(answerPath, winner); err != nil {
						return err
					}
					raw, err := readNoFollow(answerPath, 16384)
					winnerBytes = raw
					return err
				}
				if mode == "callback-error" {
					return sentinel
				}
				return nil
			}
			if mode == "control" || mode == "observe" {
				beforePublish = nil // retain the production nil-checkpoint controls
			}
			err = answerPersonRevisionUsing(root, attempt, 0, revision, action, text, digest, load, beforePublish)
			if loadCalls != 1 || fixture.caseCommands != 0 || fixture.keeperCalls != 0 {
				t.Fatalf("answer writer bypassed its loader or issued a runtime command: loads=%d cases=%d keepers=%d", loadCalls, fixture.caseCommands, fixture.keeperCalls)
			}
			wantCheckpoints := 0
			if mode == "checkpoint" || mode == "compete" || mode == "callback-error" {
				wantCheckpoints = 1
			}
			if checkpoints != wantCheckpoints {
				t.Fatalf("answer caller bypassed its publisher or published before validation: got %d checkpoints, want %d", checkpoints, wantCheckpoints)
			}
			if mode == "compete" || mode == "callback-error" {
				if mode == "compete" {
					raw, readErr := readNoFollow(answerPath, 16384)
					var actual PersonStep
					if !errors.Is(err, os.ErrExist) || readErr != nil || !bytes.Equal(raw, winnerBytes) || json.Unmarshal(raw, &actual) != nil || !reflect.DeepEqual(actual, winner) {
						t.Fatalf("answer caller replaced its complete competing winner: err=%v read=%v", err, readErr)
					}
				} else {
					if !errors.Is(err, sentinel) {
						t.Fatalf("answer caller lost its checkpoint error: %v", err)
					}
					if _, err := os.Lstat(answerPath); !os.IsNotExist(err) {
						t.Fatalf("failed answer checkpoint exposed a final name: %v", err)
					}
				}
				if raw, err := readNoFollow(requestPath, 16384); err != nil || !bytes.Equal(raw, requestBytes) {
					t.Fatalf("answer caller changed its request during publication: %v", err)
				}
				if temps, err := filepath.Glob(filepath.Join(root, ".person-*.json")); err != nil || len(temps) != 0 {
					t.Fatalf("answer caller left staging files: %v %v", temps, err)
				}
				return
			}
			valid := mode == "control" || mode == "observe" || mode == "checkpoint"
			if !valid {
				if err == nil {
					t.Fatal("answer writer accepted invalid authority")
				}
				if mode == "stale-revision" || mode == "campaign" || mode == "attempt" || mode == "step" {
					if err.Error() != "person handoff identity mismatch" {
						t.Fatalf("identity/revision refused for the wrong reason: %v", err)
					}
				} else if mode == "stale-digest" || mode == "expired" {
					if err.Error() != "person answer is stale or belongs to another handoff" {
						t.Fatalf("digest/deadline refused for the wrong reason: %v", err)
					}
				} else if mode == "observe-text" {
					if err.Error() != "observe-again authorizes no input" {
						t.Fatalf("re-observation text refused for the wrong reason: %v", err)
					}
				} else if mode == "review" || mode == "always-allow" || mode == "newline" {
					if err.Error() != "only an explicit startup selection, never review or always-allow, is authorized" {
						t.Fatalf("unsafe action/text refused for the wrong reason: %v", err)
					}
				} else if loadCause != nil {
					if observedLoadError == nil || !errors.Is(err, observedLoadError) || err.Error() != loadCause.Error()+"\ninvalid person handoff" || mode == "loader-missing" && !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("answer writer lost the real loader error: %v cause=%v", err, loadCause)
					}
				} else if mode == "malformed" {
					var syntax *json.SyntaxError
					if !errors.As(err, &syntax) {
						t.Fatalf("malformed request did not retain its decode failure: %v", err)
					}
				}
				for _, rev := range []int{0, 1} {
					path := filepath.Join(root, personVersionBase(attempt, 0, rev)+"-answer.json")
					if _, err := os.Lstat(path); !os.IsNotExist(err) {
						t.Fatalf("invalid selection published an answer: %s %v", path, err)
					}
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				first, err := readNoFollow(answerPath, 16384)
				if err != nil {
					t.Fatal(err)
				}
				var answer PersonStep
				if err := json.Unmarshal(first, &answer); err != nil || !reflect.DeepEqual(answer, expected) {
					t.Fatalf("answer publication was partial or changed request authority: %+v %v", answer, err)
				}
				if err := answerPersonRevisionUsing(root, attempt, 0, 1, "trust-folder", "2", request.Digest, load, nil); !errors.Is(err, os.ErrExist) {
					t.Fatalf("second valid same-revision answer was not refused: %v", err)
				}
				if retained, err := readNoFollow(answerPath, 16384); err != nil || !bytes.Equal(retained, first) {
					t.Fatalf("second answer changed the complete first winner: %v", err)
				}
				next := request
				next.Republish, next.DrawRef, next.Before.IdentityRef = 2, "raw/synthetic-next-draw.json", "raw/synthetic-next-draw.json"
				putTestJSON(t, requestPath, next)
				if err := answerPersonRevisionUsing(root, attempt, 0, 2, "trust-folder", "1", next.Digest, load, nil); err != nil {
					t.Fatalf("previous revision's exclusive answer blocked the next revision: %v", err)
				}
				var nextAnswer PersonStep
				nextExpected := next
				nextExpected.Action, nextExpected.Text = "trust-folder", "1"
				if err := readJSON(root, personVersionBase(attempt, 0, 2)+"-answer.json", &nextAnswer); err != nil || !reflect.DeepEqual(nextAnswer, nextExpected) || !nextAnswer.Deadline.Equal(request.Deadline) {
					t.Fatalf("independent revision lost current request binding: %+v %v", nextAnswer, err)
				}
				if retained, err := readNoFollow(answerPath, 16384); err != nil || !bytes.Equal(retained, first) || loadCalls != 3 {
					t.Fatalf("later revision replaced its prior answer or bypassed loader: %v loads=%d", err, loadCalls)
				}
			}
			if !valid {
				if retained, err := readNoFollow(requestPath, 16384); err != nil || !bytes.Equal(retained, requestBytes) {
					t.Fatalf("answer refusal changed its request: %v", err)
				}
			}
			if temps, err := filepath.Glob(filepath.Join(root, ".person-*.json")); err != nil || len(temps) != 0 {
				t.Fatalf("answer writer left staging files: %v %v", temps, err)
			}
		})
	}
}

func TestCodexReadinessSharedIdentityAvailability(t *testing.T) {
	// Repair 3: comparisons need an observed binding; actual mismatched
	// bound Starts and retained unsafe cleanup commands remain failures.
	for _, seam := range []string{"case", "exit", "keyless"} {
		modes := []string{"valid", "ended-unavailable", "wrong-ended"}
		if seam == "case" {
			modes = append(modes, "before-unavailable", "wrong-before")
		} else {
			modes = append(modes, "after-unavailable", "wrong-after")
		}
		if seam == "keyless" {
			modes = append(modes, "no-command", "retained-pause", "wrong-target")
		}
		for _, mode := range modes {
			t.Run(seam+"/"+mode, func(t *testing.T) {
				f := specimenFor(t, "lifecycle-fresh")
				c, other := &f.b.Cases[0], f.b.Cases[1]
				if seam == "keyless" {
					c.Pause.Argv[1] = "kill"
				}
				var wrong *Capture
				switch mode {
				case "before-unavailable":
					c.Before = &Capture{Errors: []string{"before identity collection interrupted"}}
				case "after-unavailable":
					c.After = Capture{Errors: []string{"after identity collection interrupted"}}
				case "ended-unavailable":
					c.Ended.IdentityRef = "raw/unavailable-shared-ended.json"
					c.Ended.Errors = []string{"ended identity unavailable"}
				case "wrong-before":
					before := *other.Before
					c.Before, wrong = &before, &before
				case "wrong-after":
					c.After, wrong = other.After, &other.After
				case "wrong-ended":
					c.Ended, c.ExitedAt, wrong = other.Ended, other.ExitedAt, &other.Ended
				case "no-command":
					ref := c.Pause.Stdout
					f.keepCommands(t, func(command runner.Command) bool { return command.Stdout != ref })
					c.Pause = runner.Command{}
				case "retained-pause":
					c.Pause.Argv[1] = "pause"
				case "wrong-target":
					c.Pause.Argv[3] = "another-instance"
				}
				f.save()
				l, err := Load(f.Root)
				if !l.Attributable || err != nil && !isMissing(err) {
					t.Fatalf("shared-seam control broke attribution: %v", err)
				}
				if wrong != nil {
					if err := checkCaptureBinding(l, *wrong); err != nil {
						t.Fatalf("wrong Start was not actually bound: %v", err)
					}
				}
				current := l.Bundle.Cases[0]
				switch seam {
				case "case":
					err = checkCaseIdentity(l, current)
				case "exit":
					err = checkExit(l, current)
				case "keyless":
					err = checkStopped(l, current, true)
				}
				status := "not_completed"
				if mode == "valid" {
					status = "pass"
				} else if wrong != nil || mode == "retained-pause" || mode == "wrong-target" {
					status = "fail"
				}
				row := verdictResult(seam+"/identity", "available matching owned identities and legal cleanup", mode, err)
				result(t, Report{Verdict: runner.Verdict{Results: []runner.Result{row}}}, row.SignalID, status)
				if status == "not_completed" {
					for _, invented := range []string{"belongs to another Start", "misidentifies", "lost its observed launch identity", "did not target"} {
						if strings.Contains(row.Reason, invented) {
							t.Fatalf("unavailable shared binding invented a mismatch: %+v", row)
						}
					}
				}
				if seam == "keyless" && (mode == "retained-pause" || mode == "wrong-target") && !strings.Contains(row.Reason, "excluded launch was not stopped with owned kill") {
					t.Fatalf("retained unsafe cleanup lost its diagnosis: %+v", row)
				}
			})
		}
	}
}

func TestCodexReadinessPersonIdentityAvailability(t *testing.T) {
	for _, mode := range []string{"valid", "before-unavailable", "descriptor-unavailable", "wrong-launch", "wrong-state"} {
		t.Run(mode, func(t *testing.T) {
			f := startupSpecimen(t, "pre-trust-off")
			f.modeledObservations(t)
			c := &f.b.Cases[0]
			before := &c.Startup.People[0].Before
			switch mode {
			case "before-unavailable":
				// Lose the actual observation, keeping the published draw facts
				// coherent rather than contradicting a retained selection.
				if err := os.Remove(filepath.Join(f.Root, before.IdentityRef)); err != nil {
					t.Fatal(err)
				}
			case "descriptor-unavailable":
				before.IdentityRef = "raw/unavailable-person-before.json"
				before.Errors = []string{"person before identity unavailable"}
				c.Startup.People[0].DrawRef = before.IdentityRef
			case "wrong-launch":
				other := specimenFor(t, "cr-e37i-lifecycle-fresh-1")
				*before = *other.b.Cases[1].Before
				boundOwner := false
				for _, owner := range other.m.Owned {
					if owner.InstanceID == before.Identity.Instance && owner.LaunchToken == before.Identity.Launch && owner.Socket == before.Identity.Socket && owner.Agent == before.Identity.Agent {
						f.m.Owned = append(f.m.Owned, owner)
						boundOwner = true
						break
					}
				}
				if !boundOwner {
					t.Fatal("real wrong-launch boundary lacks its owner")
				}
				before.Identity.State, before.Marker, before.Ready = "pending", nil, false
				before.LogRef, before.MarkerLine = "", ""
				for _, ref := range []*string{&before.IdentityRef, &before.RolloutRef, &before.TrailRef, &before.RecordRef} {
					if *ref != "" {
						old := *ref
						*ref = "raw/person-wrong-launch/" + filepath.Base(old)
						f.Put(*ref, other.Read(old))
					}
				}
				c.Startup.People[0].DrawRef = before.IdentityRef
			case "wrong-state":
				before.Identity.State = "waiting"
				f.alterObservation(t, before, func(o map[string]any) { o["identity"] = before.Identity })
			}
			f.personPublication(t, c.Startup.People[0])
			f.save()
			l, err := Load(f.Root)
			if !l.Attributable || err != nil && !isMissing(err) {
				t.Fatalf("person control broke attribution: %v", err)
			}
			status := "not_completed"
			if mode == "valid" {
				status = "pass"
			} else if strings.HasPrefix(mode, "wrong-") {
				status = "fail"
				if err := checkCaptureBinding(l, l.Bundle.Cases[0].Startup.People[0].Before); err != nil {
					t.Fatalf("wrong person boundary was not bound: %v", err)
				}
			}
			row := verdictResult("person/before", "bound pending person boundary", mode, checkPersonStartup(l, l.Bundle.Cases[0]))
			result(t, Report{Verdict: runner.Verdict{Results: []runner.Result{row}}}, row.SignalID, status)
			result(t, Analyze([]string{f.Root}, false), "pre-trust-off/startup", status)
			if status == "fail" && !strings.Contains(row.Reason, "person boundary lost its observed launch or pending state") {
				t.Fatalf("bound wrong person identity lost its diagnosis: %+v", row)
			}
		})
	}
}

func TestCodexReadinessVersionWrapperRestoration(t *testing.T) {
	for _, changed := range []bool{false, true} {
		t.Run(map[bool]string{false: "restore", true: "retain-intervening-edit"}[changed], func(t *testing.T) {
			e := phaseFixture(t)
			e.c.CodexPath = filepath.Join(e.c.Root, "payload with ' quote")
			path := filepath.Join(e.c.Home, ".config/agent-director/config.toml")
			before := []byte("[launch]\ncodex_path = '/recorded/payload'\n")
			putTestFile(t, path, before)
			e.c.ConfigOverlay = runner.Digest(before)
			if err := os.MkdirAll(filepath.Join(e.c.Root, "bin"), 0700); err != nil {
				t.Fatal(err)
			}
			s := &StartupEvidence{}
			restore, err := e.versionWrapper(s)
			if err != nil {
				t.Fatal(err)
			}
			wrapper, err := os.ReadFile(s.WrapperPath)
			if err != nil || !bytes.Contains(wrapper, []byte("'\\''")) || !bytes.HasSuffix(wrapper, []byte(" \"$@\"\n")) {
				t.Fatalf("wrapper lost literal payload/argv delegation: %q %v", wrapper, err)
			}
			want := before
			if changed {
				want = []byte("[launch]\ncodex_path = '/intervening/edit'\n")
				putTestFile(t, path, want)
			}
			if err := restore(); (err != nil) != changed {
				t.Fatalf("restoration: %v", err)
			}
			got, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(got, want) {
				t.Fatalf("restoration overwrote source config: %q %v", got, err)
			}
			_, err = os.Stat(s.WrapperPath)
			if changed && err != nil || !changed && !os.IsNotExist(err) {
				t.Fatalf("wrapper ownership after restoration: %v", err)
			}
		})
	}
}
