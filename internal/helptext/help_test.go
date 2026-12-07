package helptext_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/gabemahoney/agent-director/internal/helptext"
	"github.com/gabemahoney/agent-director/pkg/api"
)

// b.bza: the renderer owns CLI flag spelling, positional syntax and JSON shape.
func TestMarshalVerb(t *testing.T) {
	t.Parallel()
	agentArgs := []api.VerbHelpParam{{Name: "agent_args", Type: "[]string", Description: "Agent arguments"}}
	for _, tc := range []struct {
		name string
		verb api.VerbHelp
		want string
	}{
		{
			name: "flags",
			verb: api.VerbHelp{Name: "read-pane", Description: "Read pane", Params: []api.VerbHelpParam{
				{Name: "instance_id", Type: "string", Required: true, Description: "Target instance"},
				{Name: "n_lines", Type: "int", Description: "Number of lines"},
			}},
			want: `{"name":"read-pane","description":"Read pane","params":[{"name":"instance_id","flag":"--instance-id","type":"string","required":true,"description":"Target instance"},{"name":"n_lines","flag":"--n-lines","type":"int","required":false,"description":"Number of lines"}]}`,
		},
		{
			name: "spawn-positional",
			verb: api.VerbHelp{Name: "spawn", Description: "Launch agent", Params: agentArgs},
			want: `{"name":"spawn","description":"Launch agent","params":[{"name":"agent_args","flag":null,"syntax":"-- <agent_args...>","type":"[]string","required":false,"description":"Agent arguments"}]}`,
		},
		{
			name: "template-flag",
			verb: api.VerbHelp{Name: "make-template", Description: "Save template", Params: agentArgs},
			want: `{"name":"make-template","description":"Save template","params":[{"name":"agent_args","flag":"--agent-args","type":"[]string","required":false,"description":"Agent arguments"}]}`,
		},
		{
			name: "nil-params",
			verb: api.VerbHelp{Name: "sweep", Description: "Recover state"},
			want: `{"name":"sweep","description":"Recover state","params":[]}`,
		},
		{
			name: "empty-params",
			verb: api.VerbHelp{Name: "sweep", Description: "Recover state", Params: []api.VerbHelpParam{}},
			want: `{"name":"sweep","description":"Recover state","params":[]}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data, err := helptext.MarshalVerb(tc.verb)
			if err != nil {
				t.Fatal(err)
			}
			var got, want any
			if err := json.Unmarshal(data, &got); err != nil {
				t.Fatalf("help must be one JSON object: %v; got %s", err, data)
			}
			if err := json.Unmarshal([]byte(tc.want), &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("help = %s, want %s", data, tc.want)
			}
		})
	}
}
