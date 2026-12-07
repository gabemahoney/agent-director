package store

// ObserveClaudeEndEffectForTest runs before an end effect acquires its lock.
// Names: proof, state, notification_working, notification_check_permission,
// notification_refresh, subagent, steer_read, steer, wake, heal.
// wake_touch_locked additionally runs after the checked lock is acquired;
// its observer must not synchronously wait for a competing write to commit.
func ObserveClaudeEndEffectForTest(s *Store, fn func(string)) {
	s.claudeEndBeforeEffectForTest = fn
}
