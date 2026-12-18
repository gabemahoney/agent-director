package config

import (
	"fmt"
	"math"
	"testing"
	"time"
)

// b.j8z: clamp before multiplication, including an unrepresentable ceiling.
func TestBoundedSeconds(t *testing.T) {
	t.Parallel()
	for _, maximum := range []int64{MaxRelayTimeoutSeconds, MaxPauseTimeoutSeconds} {
		for _, tc := range []struct{ seconds, want int64 }{
			{math.MinInt64, 0}, {-1, 0}, {0, 0}, {1, 1},
			{maximum - 1, maximum - 1}, {maximum, maximum},
			{maximum + 1, maximum}, {math.MaxInt64, maximum},
		} {
			t.Run(fmt.Sprintf("seconds=%d maximum=%d", tc.seconds, maximum), func(t *testing.T) {
				if got, want := BoundedSeconds(tc.seconds, maximum), time.Duration(tc.want)*time.Second; got != want {
					t.Errorf("BoundedSeconds = %s; want %s", got, want)
				}
			})
		}
	}
	for _, tc := range []struct {
		name    string
		maximum int64
		want    time.Duration
	}{
		{"negative maximum", -1, 0},
		{"zero maximum", 0, 0},
		{"unrepresentable maximum", math.MaxInt64, 9223372036 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := BoundedSeconds(math.MaxInt64, tc.maximum); got != tc.want {
				t.Errorf("BoundedSeconds = %s; want %s", got, tc.want)
			}
		})
	}
}
