package api

// SetBusySendTouchForTest is serial and forwards observations to the saved real touch.
func SetBusySendTouchForTest(touch func(string) error) func(string) error {
	previous := busySendTouchWake
	busySendTouchWake = touch
	return previous
}
