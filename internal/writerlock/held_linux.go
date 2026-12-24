//go:build linux

package writerlock

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// Held reads /proc/locks. On Linux, flock(2) and
// fcntl(F_GETLK) are independent lock types (except over NFS), and Codex's
// writer lock is an flock, so F_GETLK would always report idle. Match FLOCK
// ADVISORY WRITE rows whose maj:min:ino equals the lock file. Inspection
// errors fail closed; lsof is not a lock inspector (an open fd is not a held
// flock).
func Held(_ context.Context, path string) (bool, error) {
	return procLocksHeld(path)
}

// HeldBy reports whether pid holds the exclusive flock on path.
func HeldBy(_ context.Context, path string, pid int) (bool, error) {
	return procLocksHeldBy(path, pid)
}

func procLocksHeld(path string) (bool, error) {
	return procLocksHeldBy(path, 0)
}

func procLocksHeldBy(path string, pid int) (bool, error) {
	var st unix.Stat_t
	if err := unix.Stat(path, &st); err != nil {
		if errors.Is(err, unix.ENOENT) {
			return false, nil
		}
		return false, err
	}
	// fs/locks.c prints "%02x:%02x:%lu" — hex major/minor, decimal inode.
	want := fmt.Sprintf("%02x:%02x:%d", unix.Major(st.Dev), unix.Minor(st.Dev), st.Ino)
	f, err := os.Open("/proc/locks")
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		held, err := procLockRowMatches(sc.Text(), want, pid)
		if err != nil {
			return false, err
		}
		if held {
			return true, nil
		}
	}
	if err := sc.Err(); err != nil {
		return false, err
	}
	return false, nil
}

func procLockRowMatches(line, want string, pid int) (bool, error) {
	fields := strings.Fields(line)
	if len(fields) < 6 {
		return false, nil
	}
	// Codex takes flock LOCK_EX, which /proc/locks reports as WRITE.
	// LOCK_SH is not an exclusive writer; do not treat it as a live seat.
	if fields[1] != "FLOCK" || fields[2] != "ADVISORY" || fields[3] != "WRITE" || fields[5] != want {
		return false, nil
	}
	if pid == 0 {
		// A blocked lock has no holding PID. It still proves the conversation
		// has a writer; only a specific-holder query may ignore that row.
		return true, nil
	}
	holder, err := strconv.Atoi(fields[4])
	if err != nil {
		return false, err
	}
	return holder == pid, nil
}
