package fsq

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestWriteStateFilesSyncsParentOnce(t *testing.T) {
	// The first board pass synced the evidence directory once per evidence file.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	files := make([]StateFile, 3)
	for i := range files {
		files[i] = StateFile{
			Name: filepath.Join("evidence", fmt.Sprintf("%d.json", i)),
			Data: []byte(fmt.Sprintf("blob-%d", i)),
			Perm: 0o600,
		}
	}
	parent := filepath.Join(root, "evidence")
	calls := 0
	restore := SetPackageSyncDirFaultForTest(func(dir string) error {
		if dir == parent {
			calls++
		}
		return nil
	})
	defer restore()
	if err := WriteStateFiles(root, files); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("evidence parent directory syncs = %d, want 1", calls)
	}
	for _, file := range files {
		data, err := os.ReadFile(filepath.Join(root, file.Name))
		if err != nil || string(data) != string(file.Data) {
			t.Fatalf("%s = %q, %v; want %q", file.Name, data, err, file.Data)
		}
	}
}

func TestWriteStateFilesDirectorySyncFailureNamesParent(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(root, "evidence")
	restore := SetPackageSyncDirFaultForTest(func(dir string) error {
		if dir == parent {
			return errors.New("sync failed")
		}
		return nil
	})
	defer restore()
	err = WriteStateFiles(root, []StateFile{{Name: filepath.Join("evidence", "one.json"), Data: []byte("one"), Perm: 0o600}})
	var committed *CommittedDurabilityError
	if !errors.As(err, &committed) {
		t.Fatalf("error = %T %v, want CommittedDurabilityError", err, err)
	}
	if committed.FinalPath != parent {
		t.Fatalf("FinalPath = %q, want parent %q", committed.FinalPath, parent)
	}
}

func TestWriteStateFilesSyncsParentAfterLaterRenameFailure(t *testing.T) {
	// PR 2803 r1: the first file was renamed but the second failed; the batch
	// returned without syncing the directory that owned both final names.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(root, "evidence")
	calls := 0
	restoreSync := SetPackageSyncDirFaultForTest(func(dir string) error {
		if dir == parent {
			calls++
		}
		return nil
	})
	defer restoreSync()
	renames := 0
	restoreRename := SetRenameAtomicFaultForTest(func(oldPath, newPath string) error {
		renames++
		if renames == 2 {
			return errors.New("second rename failed")
		}
		return os.Rename(filepath.Join(root, oldPath), filepath.Join(root, newPath))
	})
	defer restoreRename()
	files := []StateFile{
		{Name: filepath.Join("evidence", "one.json"), Data: []byte("one"), Perm: 0o600},
		{Name: filepath.Join("evidence", "two.json"), Data: []byte("two"), Perm: 0o600},
	}
	if err := WriteStateFiles(root, files); err == nil {
		t.Fatal("WriteStateFiles error = nil, want second rename failure")
	}
	if calls != 1 {
		t.Fatalf("evidence parent directory syncs = %d, want 1 after failed rename", calls)
	}
}
