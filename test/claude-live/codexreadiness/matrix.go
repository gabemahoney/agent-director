package codexreadiness

import (
	"errors"
	"strings"
)

var startKinds = []string{"fresh", "reuse-codex", "reuse-claude", "resume"}
var inputForms = []string{"ordinary", "separate-enter", "immediate"}

type Phase struct {
	ID    string   `json:"id"`
	Cases []string `json:"cases"`
	Turns int      `json:"turns"`
}

// Registry pairs each fresh matrix seed with its matching resume, keeping
// their owned tmux server alive within the twelve planned matrix inputs.
// Startup Prompt and the paused-goal and completed-goal fixtures each have a
// separately counted one-prompt share.
func Registry() []Phase {
	var out []Phase
	for _, form := range inputForms {
		out = append(out, Phase{"fresh-" + form, []string{"fresh-" + form, "resume-" + form}, 2})
	}
	for _, kind := range []string{"reuse-codex", "reuse-claude"} {
		for _, form := range inputForms {
			out = append(out, Phase{kind + "-" + form, []string{kind + "-" + form}, 1})
		}
	}
	for _, kind := range startKinds {
		out = append(out, Phase{"lifecycle-" + kind, []string{"lifecycle-" + kind}, 0})
	}
	return append(out, Phase{"waiting-path", []string{"fresh-waiting-path"}, 1}, Phase{"concurrent", []string{"zero-turn-concurrent"}, 0}, Phase{"pre-trust-off", []string{"pre-trust-off"}, 0}, Phase{"not-signed-in", []string{"not-signed-in"}, 0}, Phase{"startup-prompt", []string{"startup-prompt"}, 1}, Phase{"version-unqualified", []string{"version-unqualified"}, 0}, Phase{"paused-goal", []string{"paused-goal-fixture", "goal-resumed-resume-none"}, 1}, Phase{"completed-goal", []string{"completed-goal-fixture", "goal-resumed-resume-none", "goal-later-resume-none", "goal-reused-reuse-codex-none"}, 1}, Phase{"cleanup", nil, 0})
}

func FindPhase(id string) (Phase, error) {
	for _, p := range Registry() {
		if p.ID == id {
			return p, nil
		}
	}
	return Phase{}, errors.New("unknown codex-readiness phase")
}

func matrixCase(id string) bool {
	for _, k := range startKinds {
		for _, f := range inputForms {
			if id == k+"-"+f {
				return true
			}
		}
	}
	return false
}

func caseKind(id string) (string, string) {
	for _, k := range startKinds {
		if strings.HasPrefix(id, k+"-") {
			return k, strings.TrimPrefix(id, k+"-")
		}
	}
	return "", ""
}
