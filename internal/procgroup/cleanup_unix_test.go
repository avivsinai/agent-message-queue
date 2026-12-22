//go:build unix

package procgroup

import (
	"context"
	"errors"
	"syscall"
	"testing"
	"time"
)

// macOS returns EPERM for a zombie-only group, then ESRCH after its last
// member is reaped. A good probe must survive that transient state, while a
// persistent failure remains visible instead of claiming descendants died.
func TestCleanupAfterWaitRetriesEPERM(t *testing.T) {
	for _, tc := range []struct {
		name       string
		persistent bool
		wantCalls  int
	}{
		{name: "empty after exit", wantCalls: 2},
		{name: "still uncertain", persistent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
			defer cancel()
			err := CleanupAfterWait(ctx, 12345)
			if tc.persistent {
				if !errors.Is(err, syscall.EPERM) {
					t.Fatalf("persistent EPERM = %v, want errno", err)
				}
			} else if err != nil || calls != tc.wantCalls {
				t.Fatalf("EPERM then empty = %v, calls %d; want success after %d", err, calls, tc.wantCalls)
			}
		})
	}
}
