//go:build linux

package writerlock

import (
	"os"
	"syscall"
	"testing"
	"time"
)

// Review finding: the any-holder query must not need to parse a PID field.
func TestProcLockRowBlockedLockCountsAsHeld(t *testing.T) {
	for _, field := range []string{"-1", "blocked"} {
		t.Run(field, func(t *testing.T) {
			line := "1: FLOCK ADVISORY WRITE " + field + " 00:00:42 0 EOF"
			held, err := procLockRowMatches(line, "00:00:42", 0)
			if err != nil || !held {
				t.Fatalf("lock row = %t, %v; want held", held, err)
			}
			held, err = procLockRowMatches(line, "00:00:42", 42)
			if field == "blocked" {
				if err == nil || held {
					t.Fatalf("specific-holder malformed row = %t, %v; want a parse error", held, err)
				}
			} else if err != nil || held {
				t.Fatalf("blocked lock is not a specific live holder = %t, %v", held, err)
			}
		})
	}
}

func TestProcLocksSeesFlockWithoutAcquiring(t *testing.T) {
	path := t.TempDir() + "/held.lock"
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) })
	time.Sleep(10 * time.Millisecond)
	held, err := procLocksHeld(path)
	if err != nil {
		t.Fatalf("procLocksHeld: %v", err)
	}
	if !held {
		dump, _ := os.ReadFile("/proc/locks")
		t.Fatalf("/proc/locks did not see a FLOCK ADVISORY WRITE on the temp file; /proc/locks=\n%s", dump)
	}
	byOwner, err := HeldBy(t.Context(), path, os.Getpid())
	if err != nil || !byOwner {
		t.Fatalf("HeldBy(current PID) = %t, %v", byOwner, err)
	}
	byOther, err := HeldBy(t.Context(), path, os.Getpid()+1)
	if err != nil || byOther {
		t.Fatalf("HeldBy(other PID) = %t, %v", byOther, err)
	}
	idle := t.TempDir() + "/idle.lock"
	if err := os.WriteFile(idle, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	idleHeld, err := procLocksHeld(idle)
	if err != nil {
		t.Fatalf("idle procLocksHeld: %v", err)
	}
	if idleHeld {
		t.Fatal("idle lock file reported held")
	}
}
