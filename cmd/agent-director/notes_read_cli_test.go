package main_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// b.oxn: exercise the built CLI's actual full-row envelopes with the shared
// production-write seed, including ended/missing and 1,024-byte UTF-8 Notes.
func TestNotesCLIReadSurfaces(t *testing.T) {
	home := t.TempDir()
	rows := apitest.SeedNotesReadSurface(t, stateDB(home))
	read := func(args ...string) []byte {
		out, stderr, code := runCLIWithHome(t, home, args...)
		if code != 0 || stderr != "" {
			t.Fatalf("%v: exit=%d stderr=%s", args, code, stderr)
		}
		return []byte(out)
	}
	ids := []string{}
	for _, r := range rows {
		apitest.CheckNotesRead(t, read("get", "--instance-id", r.ID), r.ID, r.Notes)
		ids = append(ids, r.ID)
	}
	slices.Reverse(ids)
	var batch struct {
		Spawns   []json.RawMessage `json:"spawns"`
		NotFound []string          `json:"not_found"`
	}
	if err := json.Unmarshal(read(append([]string{"get-many"}, ids...)...), &batch); err != nil {
		t.Fatal(err)
	}
	if len(batch.Spawns) != len(rows) || batch.NotFound == nil || len(batch.NotFound) != 0 {
		t.Fatalf("batch=%+v", batch)
	}
	for i, raw := range batch.Spawns {
		apitest.CheckNotesRead(t, raw, ids[i], rows[len(rows)-1-i].Notes)
	}
}

// b.oxn: every list filter and lifecycle state keeps the Light Row shape;
// status also omits Notes regardless of its stored value.
func TestNotesCLIListStatusExclusion(t *testing.T) {
	home := t.TempDir()
	rows := apitest.SeedNotesReadSurface(t, stateDB(home))
	read := func(args ...string) []byte {
		out, stderr, code := runCLIWithHome(t, home, args...)
		if code != 0 || stderr != "" {
			t.Fatalf("%v: exit=%d stderr=%s", args, code, stderr)
		}
		return []byte(out)
	}
	for _, tc := range apitest.NotesListCases(rows) {
		args := []string{"list"}
		keys := []string{}
		for k := range tc.Params {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			flag := "--" + strings.ReplaceAll(k, "_", "-")
			switch v := tc.Params[k].(type) {
			case []string:
				for _, x := range v {
					args = append(args, flag, x)
				}
			default:
				args = append(args, flag, fmt.Sprint(v))
			}
		}
		apitest.CheckNotesLightList(t, read(args...), tc.IDs)
	}
	for _, r := range rows {
		var got map[string]json.RawMessage
		if err := json.Unmarshal(read("status", "--instance-id", r.ID), &got); err != nil {
			t.Fatal(err)
		}
		if _, ok := got["notes"]; ok {
			t.Fatal("status exposed Notes")
		}
		if string(got["state"]) != fmt.Sprintf("%q", r.State) {
			t.Fatalf("%s status=%s", r.ID, got["state"])
		}
	}
}
