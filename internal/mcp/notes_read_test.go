package mcp_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/gabemahoney/agent-director/pkg/api/apitest"
)

// b.oxn: the real MCP dispatcher serializes exact Notes on every full row.
func TestNotesMCPReadSurfaces(t *testing.T) {
	e := newEnv(t)
	rows := apitest.SeedNotesReadSurface(t, e.storePath)
	ids := []string{}
	for _, r := range rows {
		raw := toolText(t, callTool(t, e.d, "get", paramJSON(t, map[string]any{"instance_id": r.ID})))
		apitest.CheckNotesRead(t, []byte(raw), r.ID, r.Notes)
		ids = append(ids, r.ID)
	}
	slices.Reverse(ids)
	raw := toolText(t, callTool(t, e.d, "get_many", paramJSON(t, map[string]any{"instance_ids": ids})))
	var batch struct {
		Spawns   []json.RawMessage `json:"spawns"`
		NotFound []string          `json:"not_found"`
	}
	if err := json.Unmarshal([]byte(raw), &batch); err != nil {
		t.Fatal(err)
	}
	if len(batch.Spawns) != len(rows) || batch.NotFound == nil || len(batch.NotFound) != 0 {
		t.Fatalf("batch=%s", raw)
	}
	for i, row := range batch.Spawns {
		apitest.CheckNotesRead(t, row, ids[i], rows[len(rows)-1-i].Notes)
	}
}

// b.oxn: MCP list/status retain their Notes-free shapes on nonempty selections.
func TestNotesMCPListStatusExclusion(t *testing.T) {
	e := newEnv(t)
	rows := apitest.SeedNotesReadSurface(t, e.storePath)
	for _, tc := range apitest.NotesListCases(rows) {
		raw := toolText(t, callTool(t, e.d, "list", paramJSON(t, tc.Params)))
		apitest.CheckNotesLightList(t, []byte(raw), tc.IDs)
	}
	for _, r := range rows {
		raw := toolText(t, callTool(t, e.d, "status", paramJSON(t, map[string]any{"instance_id": r.ID})))
		var got map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &got); err != nil {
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
