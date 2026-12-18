package api

import (
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/gabemahoney/agent-director/internal/config"
)

// b.j8z: Go-built config and row overrides cannot wrap display/relay windows.
func TestGoConfigDisplayTimeoutBounds(t *testing.T) {
	t.Parallel()
	type displayCase struct {
		seconds     int64
		idle, relay time.Duration
	}
	cases := []displayCase{
		{-1, 1200 * time.Second, 86400 * time.Second},
		{0, 1200 * time.Second, 86400 * time.Second},
		{37, 37 * time.Second, 37 * time.Second},
		{config.MaxRelayTimeoutSeconds + 1, 2147484 * time.Second, 2147483 * time.Second},
	}
	if strconv.IntSize == 64 {
		cases = append(cases, displayCase{config.MaxIdleScreenTimeoutSeconds + 1, 9223372036 * time.Second, 2147483 * time.Second})
	}
	for _, tc := range cases {
		t.Run(fmt.Sprint(tc.seconds), func(t *testing.T) {
			cfg := config.Default()
			cfg.Relay.TimeoutSeconds = int(tc.seconds)
			cfg.State.IdleScreenTimeoutSeconds = int(tc.seconds)
			c := Client{cfg: cfg}
			view := c.relayView()
			if view.Window != tc.relay || view.idleScreenTimeout != tc.idle {
				t.Errorf("client windows = (%s, %s); want (%s, %s)", view.Window, view.idleScreenTimeout, tc.relay, tc.idle)
			}
			row := Spawn{IdleScreenTimeoutSeconds: int(tc.seconds)}
			want := tc.idle
			if tc.seconds <= 0 {
				want = 7 * time.Second
			}
			if got := idleScreenTimeout(RelayView{idleScreenTimeout: 7 * time.Second}, row); got != want {
				t.Errorf("row timeout = %s; want %s", got, want)
			}
		})
	}
	if got := idleScreenTimeout(RelayView{}, Spawn{}); got != 1200*time.Second {
		t.Errorf("empty view/row timeout = %s; want default", got)
	}
}
