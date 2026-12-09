package codexreadiness

import (
	"encoding/json"
	"errors"
	"math"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/gabemahoney/agent-director/test/claude-live/runner"
)

type Delay struct {
	Case         string    `json:"case"`
	Attempt      string    `json:"attempt"`
	Kind         string    `json:"kind"`
	Role         string    `json:"role"`
	Identity     Identity  `json:"identity"`
	Marker       time.Time `json:"marker"`
	Waiting      time.Time `json:"waiting_returned"`
	Milliseconds float64   `json:"milliseconds"`
	GapsMS       []float64 `json:"actual_sampling_gaps_ms"`
	Overruns     int       `json:"overruns"`
	Log          string    `json:"log"`
	Status       string    `json:"status_command"`
}

type DelaySummary struct {
	Count   int     `json:"count"`
	Minimum float64 `json:"minimum_ms"`
	Median  float64 `json:"median_ms"`
	Maximum float64 `json:"maximum_ms"`
}

func MeasureDelay(l Loaded, c Case) (Delay, error) {
	d := Delay{Case: c.ID, Attempt: l.Bundle.Attempt, Kind: c.Kind, Role: c.Role, Identity: c.After.Identity}
	cap := c.After
	problems := []error{checkCaptureBinding(l, cap), checkReadinessEvidence(l, cap)}
	if cap.Record == nil || !cap.Record.Watched {
		problems = append(problems, ErrMissing)
	}
	b, err := l.read(cap.LogRef)
	problems = append(problems, err)
	if err == nil {
		marker, line := markerTime(b)
		if marker == nil || cap.Marker == nil {
			problems = append(problems, ErrMissing)
		} else if !marker.Equal(*cap.Marker) || line != cap.MarkerLine {
			problems = append(problems, errors.New("recorded marker differs from retained log"))
		} else {
			d.Marker, d.Log = *marker, cap.LogRef
		}
	}
	var previous time.Time
	for _, s := range c.Samples {
		if s.Error != "" || !s.Identity.SameStart(cap.Identity) {
			continue
		}
		if err := checkSampleEvidence(l, s); err != nil {
			problems = append(problems, err)
			continue
		}
		if !previous.IsZero() && s.Command.Ended.Before(previous) {
			problems = append(problems, errors.New("sampling clock moved backwards"))
		}
		if !previous.IsZero() {
			d.GapsMS = append(d.GapsMS, float64(s.Command.Ended.Sub(previous))/float64(time.Millisecond))
		}
		previous = s.Command.Ended
		if s.Command.Ended.Sub(s.Scheduled) > PollInterval {
			d.Overruns++
		}
		if s.State == "waiting" && d.Waiting.IsZero() {
			d.Waiting, d.Status = s.Command.Ended, s.Command.Stdout
		}
	}
	if d.Waiting.IsZero() || d.Marker.IsZero() {
		problems = append(problems, ErrMissing)
	} else if d.Waiting.Before(d.Marker) {
		problems = append(problems, errors.New("negative marker-to-waiting delay"))
	} else {
		d.Milliseconds = float64(d.Waiting.Sub(d.Marker)) / float64(time.Millisecond)
	}
	return d, errors.Join(problems...)
}

func SummarizeDelays(delays []Delay) map[string]DelaySummary {
	out := map[string]DelaySummary{}
	for _, kind := range startKinds {
		var values []float64
		for _, d := range delays {
			if d.Kind == kind {
				values = append(values, d.Milliseconds)
			}
		}
		if len(values) == 0 {
			continue
		}
		sort.Float64s(values)
		n := len(values)
		median := values[n/2]
		if n%2 == 0 {
			median = (values[n/2-1] + values[n/2]) / 2
		}
		out[kind] = DelaySummary{n, values[0], median, values[n-1]}
	}
	return out
}

func ValidateInventory(l Loaded, c Case) error {
	if c.Size == nil {
		return ErrMissing
	}
	data, evidenceErr := l.read(c.Size.Ref)
	if evidenceErr == nil {
		var actual Inventory
		if json.Unmarshal(data, &actual) != nil || !reflect.DeepEqual(actual, *c.Size) {
			evidenceErr = errors.New("size inventory differs from retained observation")
		}
	}
	return errors.Join(evidenceErr, checkCaptureBinding(l, c.After), checkReadinessEvidence(l, c.After), checkInventoryBinding(c), checkInventoryContents(*c.Size), checkInput(l, c))
}

func checkInventoryBinding(c Case) error {
	v := c.Size
	var problems []error
	if v.Identity.Launch == "" || c.After.Identity.Launch == "" {
		problems = append(problems, ErrMissing)
	} else if !v.Identity.SameStart(c.After.Identity) {
		problems = append(problems, errors.New("size capture belongs to another Start"))
	}
	if v.Case != c.ID {
		problems = append(problems, errors.New("size capture belongs to another case"))
	}
	if c.Count == nil || c.After.Record == nil {
		problems = append(problems, ErrMissing)
	}
	if c.Count != nil && v.Charge != c.Count.ID || c.After.Record != nil && !c.After.Record.Watched {
		problems = append(problems, errors.New("size capture does not belong to the counted watched Start"))
	}
	if v.Started.IsZero() || v.Ended.IsZero() || c.After.Ended.IsZero() || c.Pause.Started.IsZero() {
		problems = append(problems, ErrMissing)
	}
	if !c.After.Ended.IsZero() && !v.Started.IsZero() && v.Started.Before(c.After.Ended) || !v.Ended.IsZero() && !v.Started.IsZero() && v.Ended.Before(v.Started) || !c.Pause.Started.IsZero() && v.Ended.After(c.Pause.Started) {
		problems = append(problems, errors.New("size capture outside post-turn/pre-pause window"))
	}
	return errors.Join(problems...)
}

func checkInventoryContents(v Inventory) error {
	var problems []error
	if !v.Complete {
		problems = append(problems, ErrMissing)
		if v.Total != nil || v.Status == "complete" {
			problems = append(problems, errors.New("partial inventory claims a complete total"))
		}
	} else if v.Status != "complete" || v.Total == nil || len(v.Excluded) != 0 || v.Error != "" || v.EntryLimit <= 0 || len(v.Files) > v.EntryLimit || v.LimitMS <= 0 || v.Ended.Sub(v.Started) > time.Duration(v.LimitMS)*time.Millisecond {
		problems = append(problems, errors.New("invalid complete inventory"))
	}
	var total int64
	seen, sidecars := map[string]bool{}, map[string]bool{}
	for _, file := range v.Files {
		if file.Name == "" || file.Name == "." || file.Name == ".." || filepath.Base(file.Name) != file.Name || strings.ContainsAny(file.Name, "/\\") || seen[file.Name] || file.Bytes < 0 || file.Bytes > math.MaxInt64-total {
			return errors.Join(append(problems, errors.New("invalid inventory file metadata"))...)
		}
		seen[file.Name] = true
		total += file.Bytes
		if strings.HasSuffix(file.Name, "-wal") || strings.HasSuffix(file.Name, "-shm") || strings.HasSuffix(file.Name, "-journal") {
			sidecars[file.Name] = true
		}
	}
	if v.Total != nil && total != *v.Total || len(sidecars) != len(v.Sidecars) {
		problems = append(problems, errors.New("inventory total or sidecars disagree with files"))
	}
	for _, sidecar := range v.Sidecars {
		if !sidecars[sidecar] {
			problems = append(problems, errors.New("invalid sidecar inventory"))
		}
		delete(sidecars, sidecar)
	}
	return errors.Join(problems...)
}

// Concurrent observes only a move inside the actual send call window. It does
// not order admission. E1's TestSendKeysCodexReadinessAdmission separately
// establishes the deterministic before-admission race.
func Concurrent(l Loaded, c Case) (_ runner.Result, _ bool, observationErr error) {
	if c.Role == "zero-turn" {
		defer func() {
			observationErr = errors.Join(observationErr, checkZeroTurn(l, c))
		}()
	}
	result := runner.Result{SignalID: c.ID + "/concurrent", Status: "not_completed", Expected: "pending first read, readiness move during send, matching non-refusal result", Observed: "no observed overlap", Evidence: []string{c.After.TrailRef}}
	if (c.Role != "matrix" || c.Form != "immediate") && c.Role != "zero-turn" {
		return result, false, nil
	}
	if len(c.Sends) != 1 {
		return result, false, ErrMissing
	}
	command := c.Sends[0]
	if err := errors.Join(checkCaptureBinding(l, c.After), checkCommandEvidence(l, command)); err != nil {
		return result, false, err
	}
	if command.ClockJump || command.Started.IsZero() || command.Ended.Before(command.Started) {
		return result, false, ErrMissing
	}
	event, err := sendEvent(l, c, 0)
	if err != nil {
		return result, false, err
	}
	if event.RowState != "pending" {
		return result, false, nil
	}
	events, err := trailEvents(l, c.After.TrailRef)
	if err != nil {
		return result, false, err
	}
	observed := false
	for _, move := range events {
		// Trail timestamps have millisecond precision: only a whole timestamp
		// bucket inside the call window is an unambiguous observation.
		if readinessMove(move, c.After.Identity.Instance) && !move.Time.Before(command.Started) && !move.Time.Add(time.Millisecond).After(command.Ended) {
			observed = true
		}
	}
	if !observed {
		return result, false, nil
	}
	form := "ordinary"
	if c.Role == "zero-turn" {
		form = "no-enter"
	}
	b, err := l.commandReply(command)
	if err != nil {
		return result, true, err
	}
	result.Status, result.Observed = "pass", "pending-origin move inside send window"
	if !l.Bundle.Campaign.Contract.ResultMatches("pending", form, command, b) {
		result.Status, result.Reason = "fail", "concurrent move refused or changed the pending-path result"
	}
	return result, true, nil
}
