package manifest_test

import (
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/pkg/api/manifest"
)

// b.xdb: current launches use executable/goal evidence; version reasons are legacy.
func TestReadinessUnavailableField(t *testing.T) {
	var description string
	for _, name := range []string{"status", "get"} {
		verb, _ := manifest.Lookup(name)
		found := false
		for _, f := range verb.ResultFields {
			if f.Name != "readiness_unavailable" {
				continue
			}
			found = true
			// An empty Go string is omitted on the wire, not serialized as null.
			if f.Type != "string?" || f.Nullable || !f.AllowEmpty || f.AllowedValues != nil {
				t.Fatalf("%s field = %+v", name, f)
			}
			if description == "" {
				description = f.Description
			} else if description != f.Description {
				t.Fatal("inconsistent descriptions")
			}
		}
		if !found {
			t.Fatalf("%s lacks readiness_unavailable", name)
		}
	}
	for _, phrase := range []string{
		"raw-pending Codex Start", "executable_unavailable means no Codex program resolved",
		"Legacy version_unqualified records remain readable; new Starts have no readiness version pin",
		"resume_goal means a resume has a paused, blocked or usage-limited goal",
		"or its intended provider context or documented app-server goal query could not establish otherwise",
		"No running tmux server or absent launch socket alone does not exclude readiness",
		"Open string", "Omitted without a current Start record reason", "watched/no-record Starts",
		"other agents and rows that have left raw pending even during settling",
		"stops waiting for waiting", "person or an LLM", "authorizes nothing",
	} {
		if !strings.Contains(description, phrase) {
			t.Fatalf("description lacks %q", phrase)
		}
	}
	if strings.Contains(description, "goals_1.sqlite") {
		t.Fatal("readiness description still names the removed provider database")
	}
	for _, name := range []string{"list", "get-many"} {
		verb, _ := manifest.Lookup(name)
		found := false
		for _, f := range verb.ResultFields {
			if f.Name != "spawns" {
				continue
			}
			found = true
			if name == "list" {
				if strings.Contains(f.Description, "readiness_unavailable") {
					t.Fatal("list describes a Dropped Field")
				}
			} else if !strings.Contains(f.Description, description) {
				t.Fatalf("%s lacks nested readiness description", name)
			}
		}
		if !found {
			t.Fatalf("%s lacks spawns", name)
		}
	}
}
