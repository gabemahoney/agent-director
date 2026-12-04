package api

import "github.com/gabemahoney/agent-director/pkg/api/manifest"

// Help returns the manifest-derived list of verbs as a slice of VerbSummary.
//
// The error return is always nil — manifest.Verbs is compile-time data with
// no I/O. The signature keeps an error in the return so future verbs that
// share Help's call shape have a single uniform pattern, and so callers can
// treat all api verbs identically.
func Help() ([]VerbSummary, error) {
	out := make([]VerbSummary, 0, len(manifest.Verbs))
	for _, v := range manifest.Verbs {
		out = append(out, VerbSummary{
			Name:        v.Name,
			Description: v.Description,
		})
	}
	return out, nil
}

// HelpVerb returns one verb's manifest metadata without loading config or
// opening a Client. It returns false for an unknown name. Callers may modify
// the returned parameter slice without changing the manifest.
func HelpVerb(name string) (VerbHelp, bool) {
	v, ok := manifest.Lookup(name)
	if !ok {
		return VerbHelp{}, false
	}
	out := VerbHelp{
		Name:        v.Name,
		Description: v.Description,
		Params:      make([]VerbHelpParam, 0, len(v.Params)),
	}
	for _, p := range v.Params {
		out.Params = append(out.Params, VerbHelpParam{
			Name:        p.Name,
			Type:        p.Type,
			Required:    p.Required,
			Description: p.Description,
		})
	}
	return out, true
}
