package manifest_test

import (
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/pkg/api/manifest"
)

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
		"raw-pending Codex Start", "version_unqualified", "unsuccessful version probe",
		"resume_goal", "paused, blocked or usage_limited goal", "custom SQLite home",
		"missing/unopenable/busy store", "another schema or undecodable row",
		"unreadable launch-socket server environment", "first resume after a host restart",
		"Open string", "Omitted without a current Start record reason", "watched/no-record Starts",
		"other agents and rows that have left raw pending even during settling",
		"stops waiting for waiting", "person or an LLM", "authorizes nothing",
	} {
		if !strings.Contains(description, phrase) {
			t.Fatalf("description lacks %q", phrase)
		}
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
