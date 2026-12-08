package codexreadiness

import (
	"fmt"
	"strings"

	"github.com/gabemahoney/agent-director/test/claude-live/runner"
)

// WriteReport publishes derived outputs separately from immutable raw capture.
// Task 2 must carry the product source, versions and both measurement families
// together when checking its same-product-source carry-over rule.
func WriteReport(destination string, report Report) error {
	e, err := runner.NewEvidence(destination)
	if err != nil {
		return err
	}
	if err = e.JSON("report.json", report); err != nil {
		return err
	}
	if err = e.JSON("verdict.json", report.Verdict); err != nil {
		return err
	}
	measurement := struct {
		Schema           int                     `json:"schema"`
		Scope            string                  `json:"scope"`
		Campaign         Campaign                `json:"provenance"`
		Sources          []Provenance            `json:"attempt_sources"`
		PollMilliseconds int                     `json:"poll_milliseconds"`
		Convention       string                  `json:"time_convention"`
		Delays           []Delay                 `json:"delays"`
		Summary          map[string]DelaySummary `json:"delay_summary"`
		Sizes            []Inventory             `json:"log_folder_inventories"`
		ValidSizes       []string                `json:"valid_size_captures"`
	}{Schema, report.Scope, report.Campaign, report.Sources, report.PollMilliseconds, report.TimeConvention, report.Delays, report.DelaySummary, report.Sizes, report.ValidSizeCaptures}
	if err = e.JSON("measurements.json", measurement); err != nil {
		return err
	}
	var text strings.Builder
	fmt.Fprintf(&text, "%s: %s\nScope: %s (not full SR-7.2 qualification)\nCodex sends: %d; planned=%d waiting=%d repair=%d; Claude=%d\n", report.Verdict.Phase, report.Verdict.Status, report.Scope, report.Counts.Codex, report.Counts.Planned, report.Counts.Waiting, report.Counts.Repair, report.Counts.Claude)
	for _, result := range report.Verdict.Results {
		fmt.Fprintf(&text, "%s %s: %s\n", result.Status, result.SignalID, result.Reason)
	}
	return e.Put("report.txt", []byte(text.String()))
}
