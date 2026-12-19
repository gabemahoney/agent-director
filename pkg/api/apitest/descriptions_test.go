package apitest

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

type descriptionRecordingTB struct {
	testing.TB
	errors []string
}

func (r *descriptionRecordingTB) Helper() {}
func (r *descriptionRecordingTB) Errorf(format string, args ...any) {
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

// b.ok5: incidental UUID groups are exempt, but explicit values and prose are not.
func TestDescriptionMustNotIgnoresUUIDs(t *testing.T) {
	const refusal = "tmux: agent process still running: instance %s: tmux session \"rt-e9d37e07\": a kill was sent to the agent's pane and to its labelled session, and another process of a pane of the labelled session (pid 16752) was still running after the kill exit wait of 0.3 s; retry kill later; never delete this row"
	for _, assert := range []struct {
		name  string
		check func(testing.TB, string, DescCase)
	}{
		{"description", func(tb testing.TB, text string, c DescCase) { AssertDescription(tb, text, c) }},
		{"agent text", func(tb testing.TB, text string, c DescCase) { AssertAgentTextCase(tb, "manifest", text, c) }},
	} {
		t.Run(assert.name+"/excluded UUID session", func(t *testing.T) {
			const session = `"old-43e305b5-beef-4122-8c47-c150b8e400f1"`
			c := DescCase{Name: "excluded session", MustNot: []string{"dead", session}}
			r := &descriptionRecordingTB{TB: t}
			assert.check(r, "instance agent-43e305b5-dead-4122-8c47-c150b8e400f1; tmux session "+session, c)
			if len(r.errors) != 1 || !strings.Contains(r.errors[0], fmt.Sprintf("contains must-not phrase %q", session)) {
				t.Fatalf("want one excluded-session error, got %q", r.errors)
			}
		})
		for _, id := range []string{
			"agent-43e305b5-dead-4122-8c47-c150b8e400f1",
			"agent-43E305B5-DEAD-4122-8C47-C150B8E400F1",
		} {
			for _, prose := range []string{"", "; dead"} {
				t.Run(assert.name+"/"+id+prose, func(t *testing.T) {
					c := DescKillWaitExpired(KillWaitExpired{
						InstanceID: id, Name: "rt-e9d37e07",
						Sent:     KillSent{Pane: true, Session: true},
						ExitWait: 300 * time.Millisecond, SurvivorPIDs: []int{16752},
					})
					r := &descriptionRecordingTB{TB: t}
					assert.check(r, fmt.Sprintf(refusal, id)+prose, c)
					want := 0
					if prose != "" {
						want = 1
					}
					if len(r.errors) != want {
						t.Fatalf("got %d errors, want %d: %q", len(r.errors), want, r.errors)
					}
					if want == 1 && !strings.Contains(r.errors[0], `contains must-not phrase "dead" ("dead")`) {
						t.Fatalf("expected prose must-not error, got %q", r.errors)
					}
				})
			}
		}
	}
}

// b.ok5: UUID masking applies only to must-not phrases, never other checks.
func TestDescriptionUUIDOtherChecks(t *testing.T) {
	cursor := DescResumeCursorTranscriptMissing()
	const id = "agent-43e305b5-dead-4122-8c47-c150b8e400f1"
	for _, tc := range []struct {
		name   string
		text   string
		c      DescCase
		forbid []string
		want   string
	}{
		// b.erq: exact description cases reject additions, truncation and case changes.
		{name: "exact value", text: "stable text", c: DescCase{exact: "stable text"}},
		{name: "exact prefix", text: "extra stable text", c: DescCase{exact: "stable text"}, want: "does not exactly equal"},
		{name: "exact suffix", text: "stable text extra", c: DescCase{exact: "stable text"}, want: "does not exactly equal"},
		{name: "exact truncated", text: "stable", c: DescCase{exact: "stable text"}, want: "does not exactly equal"},
		{name: "exact case", text: "Stable text", c: DescCase{exact: "stable text"}, want: "does not exactly equal"},
		{name: "exact documented command", text: cursor.exact, c: cursor},
		{name: "required value", text: id, c: DescCase{Require: []string{id}, requireFold: []string{strings.ToUpper(id)}}},
		{name: "missing required value", text: "instance", c: DescCase{Require: []string{id}}, want: "missing required phrase"},
		{name: "missing folded value", text: "instance", c: DescCase{requireFold: []string{id}}, want: "missing required phrase"},
		{name: "case forbid", text: id, c: DescCase{Forbid: []string{id}}, want: "contains forbidden value"},
		{name: "argument forbid", text: id, forbid: []string{id}, want: "contains forbidden value"},
		{name: "label value", text: id + " ad1 deadbeefdeadbeef", want: "contains a label value"},
		{name: "non UUID", text: "agent-43e305b5-dead-4122-8c47-c150b8e400fz", c: DescCase{MustNot: []string{"dead"}}, want: "contains must-not phrase"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &descriptionRecordingTB{TB: t}
			AssertDescription(r, tc.text, tc.c, tc.forbid...)
			if tc.want == "" {
				if len(r.errors) != 0 {
					t.Fatalf("unexpected errors: %q", r.errors)
				}
			} else if len(r.errors) != 1 || !strings.Contains(r.errors[0], tc.want) {
				t.Fatalf("want one %q error, got %q", tc.want, r.errors)
			}
		})
	}
}
