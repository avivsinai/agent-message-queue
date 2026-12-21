//go:build darwin

package fsq

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

func TestWriteStateFilesDarwinRealErrnoFallsBack(t *testing.T) {
	// Review #2812 r2 B1: inject EINVAL at FcntlInt, not above the barrier.
	// The old head maps that real errno to a new string and never falls back.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	previous := stateBatchFcntlInt
	calls := 0
	stateBatchFcntlInt = func(fd uintptr, cmd int, arg int) (int, error) {
		calls++
		if calls == 1 {
			return 0, syscall.EINVAL
		}
		return previous(fd, cmd, arg)
	}
	defer func() { stateBatchFcntlInt = previous }()
	syncs := 0
	SetPackageFileSyncFaultForTest(func() error { syncs++; return nil })
	defer SetPackageFileSyncFaultForTest(nil)
	if err := WriteStateFiles(root, []StateFile{
		{Name: "evidence/one.json", Data: []byte("one"), Perm: 0o600},
		{Name: "evidence/two.json", Data: []byte("two"), Perm: 0o600},
	}); err != nil {
		t.Fatal(err)
	}
	if calls != 2 || syncs != 4 {
		t.Fatalf("FcntlInt calls = %d, file syncs = %d; want 2 and 4", calls, syncs)
	}
	for _, name := range []string{"one.json", "two.json"} {
		if _, err := os.Stat(filepath.Join(root, "evidence", name)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDarwinRealBarrierErrnoIsUnsupported(t *testing.T) {
	file, err := os.Open("/dev/null")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	_, err = unix.FcntlInt(file.Fd(), unix.F_FULLFSYNC, 0)
	if err == nil {
		t.Fatal("real F_FULLFSYNC on /dev/null unexpectedly succeeded")
	}
	if !isStateBatchBarrierUnsupported(err) {
		t.Fatalf("real barrier error %v is not classified as unsupported", err)
	}
}
