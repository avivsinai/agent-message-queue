package fsq

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

func TestWriteStateFilesBarrierFailurePublishesNothing(t *testing.T) {
	// Bead 2677.5: a failed pre-publish durability barrier must not expose a
	// final name whose staged data is not durable, or leave temporary files.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(root, "evidence")
	barrierFailed := false
	restore := SetPackageSyncDirFaultForTest(func(dir string) error {
		if dir == parent && !barrierFailed {
			barrierFailed = true
			return errors.New("barrier failed")
		}
		return nil
	})
	defer restore()
	err = WriteStateFiles(root, []StateFile{
		{Name: filepath.Join("evidence", "one.json"), Data: []byte("one"), Perm: 0o600},
		{Name: filepath.Join("evidence", "two.json"), Data: []byte("two"), Perm: 0o600},
	})
	if err == nil {
		t.Fatal("WriteStateFiles error = nil, want barrier failure")
	}
	entries, readErr := os.ReadDir(parent)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if len(entries) != 0 {
		t.Fatalf("evidence directory contains %d entries after barrier failure, want none", len(entries))
	}
}

func TestWriteStateFilesOpenCollisionPreservesOtherWriter(t *testing.T) {
	// Review #2812 r1 item 1: an O_EXCL collision must not put another
	// writer's temp name in this batch's cleanup set.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(root, "evidence")
	if err := os.Mkdir(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	previous := stateBatchOpenCollisionForTest
	stateBatchOpenCollisionForTest = func(name string) error {
		stateBatchOpenCollisionForTest = nil
		return os.WriteFile(filepath.Join(parent, name), []byte("other writer"), 0o600)
	}
	t.Cleanup(func() { stateBatchOpenCollisionForTest = previous })
	err = WriteStateFiles(root, []StateFile{{Name: "evidence/one.json", Data: []byte("one"), Perm: 0o600}})
	if err == nil {
		t.Fatal("WriteStateFiles error = nil, want real O_EXCL collision")
	}
	entries, err := os.ReadDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || !strings.HasPrefix(entries[0].Name(), ".one.json.tmp-") {
		t.Fatalf("evidence entries = %v, want only the other writer's temp file", entries)
	}
	data, err := os.ReadFile(filepath.Join(parent, entries[0].Name()))
	if err != nil || string(data) != "other writer" {
		t.Fatalf("other writer data = %q, err = %v", data, err)
	}
}

func TestWriteStateFilesUnsupportedBarrierFullFlushesEveryFile(t *testing.T) {
	if runtime.GOOS == "darwin" {
		t.Skip("darwin uses the real FcntlInt errno regression")
	}
	// Review #2812 r1 item 2: an unsupported directory barrier must not drop
	// the per-file full flush that protected batch state before this change.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(root, "evidence")
	barrierCalls := 0
	restoreDir := SetPackageSyncDirFaultForTest(func(dir string) error {
		if dir == parent && barrierCalls == 0 {
			barrierCalls++
			return syscall.EINVAL
		}
		return nil
	})
	defer restoreDir()
	syncs := 0
	SetPackageFileSyncFaultForTest(func() error {
		syncs++
		return nil
	})
	defer SetPackageFileSyncFaultForTest(nil)
	if err := WriteStateFiles(root, []StateFile{
		{Name: "evidence/one.json", Data: []byte("one"), Perm: 0o600},
		{Name: "evidence/two.json", Data: []byte("two"), Perm: 0o600},
	}); err != nil {
		t.Fatal(err)
	}
	if syncs != 4 {
		t.Fatalf("file sync calls = %d, want two initial flushes and two full-flush fallbacks", syncs)
	}
	for _, name := range []string{"one.json", "two.json"} {
		if data, err := os.ReadFile(filepath.Join(parent, name)); err != nil || len(data) == 0 {
			t.Fatalf("published %s = %q, err = %v", name, data, err)
		}
	}
}
