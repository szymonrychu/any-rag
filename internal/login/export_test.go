package login

import "time"

// SetRefreshBudget shortens the time one refresh may take under the cache lock.
func SetRefreshBudget(s *Source, d time.Duration) { s.budget = d }

// RefreshBudget and LockWait are the two durations that must keep their order.
const (
	RefreshBudget = refreshBudget
	LockWait      = lockWait
)
