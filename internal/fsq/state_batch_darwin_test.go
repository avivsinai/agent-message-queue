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
	if calls != 1 || syncs != 4 {
		t.Fatalf("raw barrier calls = %d, file syncs = %d; want 1 and 4", calls, syncs)
	}
	for _, name := range []string{"one.json", "two.json"} {
		if _, err := os.Stat(filepath.Join(root, "evidence", name)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestWriteStateFilesDarwinOneRawBarrierPerBatch(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	previous := stateBatchFullFsyncFaultForTest
	calls := 0
	stateBatchFullFsyncFaultForTest = func() error { calls++; return nil }
	defer func() { stateBatchFullFsyncFaultForTest = previous }()
	if err := WriteStateFiles(root, []StateFile{{Name: "evidence/one.json", Data: []byte("one"), Perm: 0o600}}); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("raw pre-publish barrier calls = %d, want 1", calls)
	}
}

func TestWriteStateFilesUnsupportedPostPublishSyncSucceeds(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	previousBarrier := stateBatchFullFsyncFaultForTest
	stateBatchFullFsyncFaultForTest = func() error { return nil }
	defer func() { stateBatchFullFsyncFaultForTest = previousBarrier }()
	previousSync := stateBatchPlatformSyncFaultForTest
	syncs := 0
	stateBatchPlatformSyncFaultForTest = func() error {
		syncs++
		if syncs == 1 {
			return nil
		}
		return syscall.EINVAL
	}
	defer func() { stateBatchPlatformSyncFaultForTest = previousSync }()
	if err := WriteStateFiles(root, []StateFile{
		{Name: "evidence/one.json", Data: []byte("one"), Perm: 0o600},
		{Name: "evidence/two.json", Data: []byte("two"), Perm: 0o600},
	}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"one.json", "two.json"} {
		if _, err := os.Stat(filepath.Join(root, "evidence", name)); err != nil {
			t.Fatal(err)
		}
	}
}
