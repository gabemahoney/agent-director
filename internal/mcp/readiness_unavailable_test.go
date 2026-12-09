package mcp_test

import (
	"encoding/json"
	"github.com/gabemahoney/agent-director/pkg/api/apitest"
	"os"
	"testing"
)

func TestReadinessUnavailableMCP(t *testing.T) {
	e := newEnv(t)
	db := e.storePath
	cases, err := apitest.SeedReadinessSurface(db, os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := apitest.RemoveReadinessSurfaceFiles(db, cases); err != nil {
			t.Error(err)
		}
	})
	call := func(verb string, ids ...string) map[string]json.RawMessage {
		params := map[string]any{}
		if verb == "get-many" {
			params["instance_ids"] = ids
		} else if verb != "list" {
			params["instance_id"] = ids[0]
		}
		raw, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		return callToolText(t, e.d, verb, string(raw))
	}
	assert := func(row map[string]json.RawMessage, tc apitest.ReadinessSurfaceCase) {
		t.Helper()
		want := ""
		if tc.Reason != "" {
			data, _ := json.Marshal(tc.Reason)
			want = string(data)
		}
		if string(row["readiness_unavailable"]) != want || string(row["state"]) != `"`+tc.State+`"` {
			t.Fatalf("%s: state=%s reason=%s; want %s %q (empty=absent)", tc.ID, row["state"], row["readiness_unavailable"], tc.State, want)
		}
	}
	var ids []string
	for _, tc := range cases {
		ids = append(ids, tc.ID)
		for _, verb := range []string{"status", "get"} {
			t.Run(verb+"/"+tc.ID, func(t *testing.T) { assert(call(verb, tc.ID), tc) })
		}
	}
	for _, verb := range []string{"list", "get-many"} {
		out := call(verb, append(ids, "readiness-absent-id")...)
		var rows []map[string]json.RawMessage
		if err := json.Unmarshal(out["spawns"], &rows); err != nil {
			t.Fatal(err)
		}
		if len(rows) != len(cases) {
			t.Fatalf("%s: %d rows", verb, len(rows))
		}
		for i, row := range rows {
			if verb == "get-many" && string(row["instance_id"]) != `"`+ids[i]+`"` {
				t.Fatalf("get-many order: %s", out["spawns"])
			}
			for _, tc := range cases {
				if string(row["instance_id"]) == `"`+tc.ID+`"` {
					if verb == "list" {
						light := tc
						light.Reason = ""
						assert(row, light)
						assert(call("get", tc.ID), tc)
					} else {
						assert(row, tc)
					}
				}
			}
		}
		if verb == "get-many" && string(out["not_found"]) != `["readiness-absent-id"]` {
			t.Fatalf("not_found = %s", out["not_found"])
		}
	}
}
