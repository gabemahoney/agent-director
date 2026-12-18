package hook

import (
	"math"
	"strconv"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/config"
)

// b.j8z: Go-built config and explicit duration overrides share the hook ceiling.
func TestRelayClockGoConfigBounds(t *testing.T) {
	t.Parallel()
	const maximum = 2147483 * time.Second
	start := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		name           string
		seconds        int
		override, want time.Duration
	}{
		{"zero config default", 0, 0, 86400 * time.Second},
		{"negative config default", -1, 0, 86400 * time.Second},
		{"ordinary config", 37, 0, 37 * time.Second},
		{"above maximum config", config.MaxRelayTimeoutSeconds + 1, 0, maximum},
		{"fractional override", 37, 4500 * time.Millisecond, 4500 * time.Millisecond},
		{"negative override fallback", 37, -time.Second, 37 * time.Second},
		{"maximum duration override", 37, time.Duration(math.MaxInt64), maximum},
	}
	if strconv.IntSize == 64 {
		huge := int64(9223372037)
		cases = append(cases, struct {
			name           string
			seconds        int
			override, want time.Duration
		}{"overflowing config", int(huge), 0, maximum})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clock := newRelayClock(HandleConfig{Cfg: config.Relay{TimeoutSeconds: tc.seconds}, RelayTimeout: tc.override}, start)
			if got := clock.killAt.Sub(start); got != tc.want {
				t.Errorf("hook window = %s; want %s", got, tc.want)
			}
			if got := clock.ackBy(); !got.Equal(start.Add(tc.want - 2*time.Second)) {
				t.Errorf("ack deadline = %v; want %v", got, start.Add(tc.want-2*time.Second))
			}
			if got := clock.pollEnd(); !got.Equal(start.Add(tc.want - 3*time.Second)) {
				t.Errorf("poll deadline = %v; want %v", got, start.Add(tc.want-3*time.Second))
			}
		})
	}
}
