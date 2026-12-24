// Package backoff is the delay before a program that supervises another one
// starts it again after a failure.
package backoff

import "time"

// The failure backoff that supervisors share: the first delay and the cap.
const (
	DefaultBase = time.Minute
	DefaultMax  = 15 * time.Minute
)

// Step is the delay after failureCount failures in a row, before jitter:
// base doubled per failure after the first, capped at maxDelay.
func Step(failureCount int, base, maxDelay time.Duration) time.Duration {
	if failureCount < 1 {
		failureCount = 1
	}
	delay := base
	for i := 1; i < failureCount; i++ {
		delay *= 2
		if delay >= maxDelay {
			return maxDelay
		}
	}
	return min(delay, maxDelay)
}
