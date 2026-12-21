//go:build darwin

package fsq

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestWriteStateFilesDarwinRealErrnoFallsBack(t *testing.T) {
	// Review #2812 r2 B1: inject EINVAL at the raw F_FULLFSYNC boundary.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	previous := stateBatchFullFsyncFaultForTest
	calls := 0
	stateBatchFullFsyncFaultForTest = func() error {
		calls++
		if calls == 1 {
			return syscall.EINVAL
		}
		return nil
	}
	defer func() { stateBatchFullFsyncFaultForTest = previous }()
	syncs := 0
	SetPackageFileSyncFaultForTest(func() error { syncs++; return nil })
	defer SetPackageFileSyncFaultForTest(nil)
	if err := WriteStateFiles(root, []StateFile{
		{Name: "evidence/one.json", Data: []byte("one"), Perm: 0o600},
		{Name: "evidence/two.json", Data: []byte("two"), Perm: 0o600},
	}); err != nil {
		t.Fatal(err)
	}
	if calls != 2 || syncs != 2 {
		t.Fatalf("full-flush calls = %d, file syncs = %d; want 2 and 2", calls, syncs)
	}
	for _, name := range []string{"one.json", "two.json"} {
		if _, err := os.Stat(filepath.Join(root, "evidence", name)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDarwinBarrierUnsupportedUsesPlainDirectorySync(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	identity, err := SnapshotDeliveryRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	delivery, err := OpenDeliveryRoot(root, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = delivery.Close() }()
	previous := stateBatchFullFsyncFaultForTest
	stateBatchFullFsyncFaultForTest = func() error { return syscall.ENOTSUP }
	defer func() { stateBatchFullFsyncFaultForTest = previous }()
	if err := delivery.syncStateBatchBarrier("."); err != nil {
		t.Fatalf("plain directory fsync fallback: %v", err)
	}
}
