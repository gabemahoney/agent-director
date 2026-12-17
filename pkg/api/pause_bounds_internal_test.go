package api

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/config"
)

// b.j8z: keyless pause has a separate conversion and must keep the same bounds.
func TestPauseKeylessTimeoutBounds(t *testing.T) {
	// Serial: the budget reads the process-wide pauseNow clock.
	now := time.Now()
	previous := pauseNow
	pauseNow = func() time.Time { return now }
	t.Cleanup(func() { pauseNow = previous })
	type timeoutCase struct {
		name    string
		seconds int64
		want    time.Duration
	}
	cases := []timeoutCase{
		{"negative", -1, 0},
		{"zero", 0, 0},
		{"ordinary", 30, 30 * time.Second},
	}
	if strconv.IntSize == 64 {
		cases = append(cases,
			timeoutCase{"above maximum", config.MaxPauseTimeoutSeconds + 1, 9223372036 * time.Second},
			timeoutCase{"negative wraps positive", -9223372037, 0})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			parentDeadline := now.Add(time.Second)
			parent, parentCancel := context.WithDeadline(context.Background(), parentDeadline)
			defer parentCancel()
			r := pauseRun{ctx: parent, timeoutSeconds: int(tc.seconds)}
			budget, cancel := r.newKeylessBudget()
			defer cancel()
			if got := budget.deadline.Sub(now); got != tc.want {
				t.Errorf("budget duration = %s; want %s", got, tc.want)
			}
			wantContextDeadline := now.Add(tc.want)
			if parentDeadline.Before(wantContextDeadline) {
				wantContextDeadline = parentDeadline
			}
			if got, ok := budget.ctx.Deadline(); !ok || !got.Equal(wantContextDeadline) {
				t.Errorf("context deadline = %v, %v; want %v", got, ok, wantContextDeadline)
			}
		})
	}
}
