//go:build unix

package procgroup

import (
	"context"
	"errors"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

// macOS returns EPERM for a zombie-only group, then ESRCH after its last
// member is reaped. Fake time proves both the retry and its upper bound.
func TestCleanupAfterWaitRetriesEPERM(t *testing.T) {
	for _, tc := range []struct {
		name        string
		cancelled   bool
		persistent  bool
		wantCalls   int
		wantElapsed time.Duration
	}{
		{name: "empty after exit", wantCalls: 2, wantElapsed: retryDelay},
		{name: "bound", persistent: true, wantCalls: 201, wantElapsed: 2 * time.Second},
		{name: "cancelled", cancelled: true, persistent: true, wantCalls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				calls := 0
				old := signalGroup
				signalGroup = func(int) error {
					calls++
					if calls > 1 && !tc.persistent {
						return syscall.ESRCH
					}
					return syscall.EPERM
				}
				t.Cleanup(func() { signalGroup = old })
				ctx, cancel := context.WithCancel(context.Background())
				if tc.cancelled {
					cancel()
				} else {
					t.Cleanup(cancel)
				}
				start := time.Now()
				err := CleanupAfterWait(ctx, 12345)
				if !errors.Is(err, syscall.EPERM) && tc.persistent {
					t.Fatalf("persistent EPERM = %v, want errno", err)
				} else if !tc.persistent && err != nil {
					t.Fatalf("EPERM then empty = %v, want success", err)
				}
				if calls != tc.wantCalls || time.Since(start) != tc.wantElapsed {
					t.Fatalf("calls = %d, elapsed = %v; want %d, %v", calls, time.Since(start), tc.wantCalls, tc.wantElapsed)
				}
			})
		})
	}
}
