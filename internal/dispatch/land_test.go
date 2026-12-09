package dispatch

import (
	"errors"
	"testing"
	"time"
)

// Concurrent landings previously failed when another PR advanced the base.
func TestLandingRetriesBaseChangeOnce(t *testing.T) {
	calls := 0
	var waited time.Duration
	checks := 0
	err := mergeWithBaseRetry(func() error { checks++; return nil }, func() error {
		calls++
		if calls == 1 {
			return errors.New("GraphQL: Base branch was modified. Review and try again")
		}
		return nil
	}, func(d time.Duration) { waited += d })
	if err != nil || checks != 2 || calls != 2 || waited != 10*time.Second {
		t.Fatalf("merge calls %d, delay %v, err %v", calls, waited, err)
	}
}
