package codexreadiness

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestCodexReadinessDelayAndSummary(t *testing.T) {
	f := specimenFor(t, "fresh-ordinary")
	l, err := Load(f.Root)
	if err != nil {
		t.Fatal(err)
	}
	d, err := MeasureDelay(l, l.Bundle.Cases[0])
	if err != nil {
		t.Fatal(err)
	}
	if d.Milliseconds != 110 || d.Status != l.Bundle.Cases[0].Samples[1].Command.Stdout || !reflect.DeepEqual(d.GapsMS, []float64{250, 450, 250}) || d.Overruns != 0 {
		t.Fatalf("delay uses return/first waiting: %+v", d)
	}
	summary := SummarizeDelays([]Delay{{Kind: "fresh", Milliseconds: 20}, {Kind: "fresh", Milliseconds: 2}, {Kind: "fresh", Milliseconds: 6}, {Kind: "fresh", Milliseconds: 10}, {Kind: "resume", Milliseconds: 3}})
	if summary["fresh"] != (DelaySummary{Count: 4, Minimum: 2, Median: 8, Maximum: 20}) || summary["resume"].Median != 3 {
		t.Fatal(summary)
	}
	for _, mode := range []string{"negative", "missing-marker", "backwards", "clock-jump", "overrun"} {
		t.Run(mode, func(t *testing.T) {
			f := specimenFor(t, "fresh-ordinary")
			c := &f.b.Cases[0]
			switch mode {
			case "negative":
				marker := c.Samples[1].Command.Ended.Add(time.Millisecond)
				c.After.Marker = &marker
				c.After.MarkerLine = marker.Format(time.RFC3339Nano) + " INFO tui startup initial frame scheduled"
				f.Put(c.After.LogRef, []byte(c.After.MarkerLine+"\n"))
			case "missing-marker":
				c.After.Marker = nil
			case "backwards":
				c.Samples[1], c.Samples[2] = c.Samples[2], c.Samples[1]
			case "clock-jump":
				c.Samples[1].Command.ClockJump = true
			case "overrun":
				c.Samples[1].Scheduled = c.Samples[1].Command.Started.Add(-time.Second)
			}
			f.save()
			if mode == "clock-jump" {
				r := Analyze([]string{f.Root}, false)
				row := result(t, r, "load/"+f.Root, "fail")
				if !strings.Contains(row.Reason, "invalid VM command clock window") || len(r.Delays) != 0 || len(r.DelaySummary) != 0 {
					t.Fatalf("invalid clock supplied measurements: %+v", row)
				}
				return
			}
			if _, err := Load(f.Root); err != nil {
				t.Fatal(err)
			}
			r := Analyze([]string{f.Root}, false)
			status, reason := "fail", ""
			switch mode {
			case "negative":
				reason = "negative marker-to-waiting delay"
			case "missing-marker":
				status, reason = "not_completed", "required evidence unavailable"
			case "backwards":
				reason = "sampling clock moved backwards"
			case "overrun":
				status = "pass"
			}
			row := result(t, r, "fresh-ordinary/item5", status)
			if !strings.Contains(row.Reason, reason) || !reflect.DeepEqual(row.Evidence, []string{c.After.LogRef}) {
				t.Fatalf("unattributed delay: %+v", row)
			}
			if mode == "overrun" {
				if len(r.Delays) != 2 || r.Delays[0].Overruns != 1 || r.Delays[0].Milliseconds != 110 || r.DelaySummary["fresh"].Count != 1 {
					t.Fatalf("valid delay not exported: %+v", r.Delays)
				}
			} else if len(r.Delays) != 1 || r.Delays[0].Kind != "resume" || r.DelaySummary["fresh"].Count != 0 {
				t.Fatalf("invalid delay supplied measurement coverage: %+v", r.Delays)
			}
		})
	}
}

func TestCodexReadinessConcurrentWindow(t *testing.T) {
	for _, mode := range []string{"inside", "waiting", "outside", "edge", "wrong-instance", "wrong-pid", "clock-jump", "refusal"} {
		t.Run(mode, func(t *testing.T) {
			f := specimenFor(t, "fresh-immediate")
			c := &f.b.Cases[0]
			f.trail(c, func(events []TrailEvent) []TrailEvent {
				switch mode {
				case "waiting":
					events[1].RowState = "waiting"
				case "outside":
					events[0].Time = c.Sends[0].Started.Add(-time.Millisecond)
				case "edge":
					events[0].Time = c.Sends[0].Ended.Add(-500 * time.Microsecond)
				case "wrong-instance":
					events[0].Instance = "another-start"
				case "wrong-pid":
					events[1].PID++
				}
				return events
			})
			if mode == "clock-jump" {
				c.Sends[0].ClockJump = true
			}
			if mode == "refusal" {
				f.Put(c.Sends[0].Stdout, []byte("{\"err_name\":\"ErrNotReady\"}\n"))
			}
			f.save()
			if mode == "clock-jump" || mode == "wrong-instance" {
				r := Analyze([]string{f.Root}, true)
				row := result(t, r, "load/"+f.Root, "fail")
				reason := "invalid VM command clock window"
				if mode == "wrong-instance" {
					reason = "trail capture includes another instance"
				}
				if !strings.Contains(row.Reason, reason) || r.ConcurrentObserved || r.Coverage["fresh"].Immediate {
					t.Fatalf("invalid observation supplied coverage: %+v", row)
				}
				result(t, r, "concurrent", "not_completed")
				return
			}
			if _, err := Load(f.Root); err != nil {
				t.Fatal(err)
			}
			r := Analyze([]string{f.Root}, true)
			status, reason := "not_completed", "required evidence unavailable"
			id := "concurrent"
			switch mode {
			case "inside":
				id, status, reason = "fresh-immediate/concurrent", "pass", ""
			case "refusal":
				id, status, reason = "fresh-immediate/concurrent", "fail", "concurrent move refused or changed the pending-path result"
			case "wrong-pid":
				id = "fresh-immediate/concurrent"
			}
			row := result(t, r, id, status)
			if !strings.Contains(row.Reason, reason) {
				t.Fatal(row)
			}
			if id != "concurrent" && !reflect.DeepEqual(row.Evidence, []string{c.After.TrailRef}) {
				t.Fatalf("overlap diagnosis lost trail: %+v", row)
			}
			if r.ConcurrentObserved != (mode == "inside") {
				t.Fatalf("invalid overlap supplied coverage: %+v", row)
			}
			if mode != "inside" {
				result(t, r, "concurrent", "not_completed")
			}
		})
	}
}

func TestCodexReadinessEveryZeroTurnValidated(t *testing.T) {
	// CR-1: a waiting-origin or outside-window attempt still has obligations,
	// even when another immediate case supplies the run-wide overlap.
	for _, route := range []string{"waiting", "pending-outside"} {
		for _, fault := range []string{"submitted", "bad-result", "counted", "wrong-form", "post-pause-input"} {
			t.Run(route+"/"+fault, func(t *testing.T) {
				f := specimenFor(t, "concurrent")
				c := &f.b.Cases[0]
				if route == "pending-outside" {
					f.trail(c, func(events []TrailEvent) []TrailEvent {
						events[1].RowState = "pending"
						return events
					})
				}
				switch fault {
				case "submitted", "post-pause-input":
					cap := &c.After
					if fault == "post-pause-input" {
						cap = &c.Ended
					}
					f.rollout(cap, func(b []byte) []byte {
						return append(b, []byte("{\"type\":\"event_msg\",\"payload\":{\"type\":\"user_message\",\"message\":\"unexpected\"}}\n")...)
					})
				case "bad-result":
					f.Put(c.Sends[0].Stdout, []byte("{\"err_name\":\"ErrSubmissionUnconfirmed\"}\n"))
				case "counted":
					c.Count = &f.b.Counts.Charges[0]
				case "wrong-form":
					c.Sends[0].Argv = c.Sends[0].Argv[:len(c.Sends[0].Argv)-1]
				}
				f.save()
				witness := specimenFor(t, "fresh-immediate")
				r := Analyze([]string{f.Root, witness.Root}, false)
				requireStatus(t, r, "fail")
				result(t, r, "concurrent/zero-0/zero-turn", "fail")
				if !r.ConcurrentObserved {
					t.Fatal("positive independent witness lost")
				}
			})
		}
	}
}

func TestCodexReadinessInventorySemanticControls(t *testing.T) {
	for _, mode := range []string{"total", "negative-size", "wrong-start", "wrong-turn", "before-turn", "after-pause", "partial", "partial-total", "sidecar", "missing-count-bad-total"} {
		t.Run(mode, func(t *testing.T) {
			f := specimenFor(t, "fresh-ordinary")
			c := &f.b.Cases[0]
			v := c.Size
			status := "fail"
			switch mode {
			case "total", "missing-count-bad-total":
				*v.Total = 99
			case "negative-size":
				v.Files[0].Bytes = -1
			case "wrong-start":
				v.Identity.Launch = "wrong-launch"
			case "wrong-turn":
				v.Charge = "wrong-charge"
			case "before-turn":
				v.Started = c.Start.Ended
			case "after-pause":
				v.Ended = c.ExitedAt
			case "partial", "partial-total":
				v.Complete, v.Status = false, "truncated"
				if mode == "partial" {
					v.Total = nil
					status = "not_completed"
				}
			case "sidecar":
				v.Sidecars = nil
			}
			if mode == "missing-count-bad-total" {
				c.Count = nil
			}
			f.save()
			if _, err := Load(f.Root); err != nil {
				t.Fatal(err)
			}
			r := Analyze([]string{f.Root}, false)
			row := result(t, r, "fresh-ordinary/sizes", status)
			if len(r.ValidSizeCaptures) != 0 || len(r.Sizes) != 1 {
				t.Fatal("invalid measurement lost or promoted")
			}
			if mode == "missing-count-bad-total" && !strings.Contains(row.Reason, "inventory total or sidecars disagree with files") {
				t.Fatal(row.Reason)
			}
		})
	}
}
