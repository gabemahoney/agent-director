package config

import (
	"math"
	"time"
)

// BoundedSeconds converts seconds after clamping them to [0, maximumSeconds].
// The maximum is itself clamped to the whole-second duration range; negative
// seconds or maxima give zero. No default is applied. Consumers of bounded
// seconds settings must reuse this helper before duration arithmetic, passing
// the setting's Max constant and resolving any config default first.
func BoundedSeconds(seconds, maximumSeconds int64) time.Duration {
	maximumSeconds = max(0, min(maximumSeconds, math.MaxInt64/int64(time.Second)))
	return time.Duration(max(0, min(seconds, maximumSeconds))) * time.Second
}
