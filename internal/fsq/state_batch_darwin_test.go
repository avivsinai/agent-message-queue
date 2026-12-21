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
	// Review #2812 r5: count the real post-publish platform sync too, so the
	// r3 pre-publish r.syncDir + raw full flush shape cannot pass this row.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "evidence"), 0o700); err != nil {
		t.Fatal(err)
	}
	previous := stateBatchFullFsyncFaultForTest
	rawCalls := 0
	stateBatchFullFsyncFaultForTest = func() error { rawCalls++; return nil }
	defer func() { stateBatchFullFsyncFaultForTest = previous }()
	previousSync := syncDirPlatformFaultForTest
	platformSyncs := 0
	syncDirPlatformFaultForTest = func() error { platformSyncs++; return nil }
	defer func() { syncDirPlatformFaultForTest = previousSync }()
	if err := WriteStateFiles(root, []StateFile{
		{Name: "evidence/one.json", Data: []byte("one"), Perm: 0o600},
		{Name: "evidence/two.json", Data: []byte("two"), Perm: 0o600},
	}); err != nil {
		t.Fatal(err)
	}
	if rawCalls != 1 || platformSyncs != 1 {
		t.Fatalf("raw pre-publish calls = %d, platform directory syncs = %d; want 1 and 1", rawCalls, platformSyncs)
	}
}

func TestWriteStateFilesDarwinOneFileKeepsFullFlush(t *testing.T) {
	// Review #2812 r7: one file must use File.Sync, not the batch's plain fsync.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "evidence"), 0o700); err != nil {
		t.Fatal(err)
	}
	previous := stateBatchFullFsyncFaultForTest
	rawCalls := 0
	stateBatchFullFsyncFaultForTest = func() error { rawCalls++; return nil }
	defer func() { stateBatchFullFsyncFaultForTest = previous }()
	previousSync := syncDirPlatformFaultForTest
	platformSyncs := 0
	syncDirPlatformFaultForTest = func() error { platformSyncs++; return nil }
	defer func() { syncDirPlatformFaultForTest = previousSync }()
	previousPlain := stateBatchPlainFsyncForTest
	plainFsyncs := 0
	stateBatchPlainFsyncForTest = func(int) error { plainFsyncs++; return nil }
	defer func() { stateBatchPlainFsyncForTest = previousPlain }()
	if err := WriteStateFiles(root, []StateFile{{Name: "evidence/one.json", Data: []byte("one"), Perm: 0o600}}); err != nil {
		t.Fatal(err)
	}
	if plainFsyncs != 0 || rawCalls != 0 || platformSyncs != 1 {
		t.Fatalf("plain fsyncs = %d, raw calls = %d, platform syncs = %d; want 0, 0, 1", plainFsyncs, rawCalls, platformSyncs)
	}
	fileSyncs := 0
	SetPackageFileSyncFaultForTest(func() error { fileSyncs++; return nil })
	defer SetPackageFileSyncFaultForTest(nil)
	if err := WriteStateFiles(root, []StateFile{{Name: "evidence/two.json", Data: []byte("two"), Perm: 0o600}}); err != nil {
		t.Fatal(err)
	}
	if fileSyncs != 1 {
		t.Fatalf("file syncs = %d, want 1", fileSyncs)
	}
}

func TestWriteStateFilesUnsupportedPostPublishSyncSucceeds(t *testing.T) {
	// Protect main's contract: unsupported directory sync after publish is nil.
	// Review #2812 r4 M2: the injected EINVAL must reach the real mapping.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	previousBarrier := stateBatchFullFsyncFaultForTest
	stateBatchFullFsyncFaultForTest = func() error { return nil }
	defer func() { stateBatchFullFsyncFaultForTest = previousBarrier }()
	// The first platform sync creates the evidence directory; the second
	// follows publication and must preserve unsupported-to-nil mapping.
	previousSync := syncDirPlatformFaultForTest
	syncs := 0
	syncDirPlatformFaultForTest = func() error {
		syncs++
		if syncs == 1 {
			return nil
		}
		return syscall.EINVAL
	}
	defer func() { syncDirPlatformFaultForTest = previousSync }()
	if err := WriteStateFiles(root, []StateFile{
		{Name: "evidence/one.json", Data: []byte("one"), Perm: 0o600},
		{Name: "evidence/two.json", Data: []byte("two"), Perm: 0o600},
	}); err != nil {
		t.Fatal(err)
	}
	if syncs != 2 {
		t.Fatalf("platform sync calls = %d, want root setup plus one post-publish sync", syncs)
	}
	for _, name := range []string{"one.json", "two.json"} {
		data, err := os.ReadFile(filepath.Join(root, "evidence", name))
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != name[:3] {
			t.Fatalf("%s data = %q", name, data)
		}
	}
}
