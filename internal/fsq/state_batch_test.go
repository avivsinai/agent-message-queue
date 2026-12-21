//go:build !windows

package fsq

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestWriteStateFilesSyncsParentBeforeAndAfterPublication(t *testing.T) {
	// The first board pass synced the evidence directory once per evidence file.
	// One barrier now precedes publication and one commit follows it.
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
	if calls != 2 {
		t.Fatalf("evidence parent directory syncs = %d, want 2", calls)
	}
	for _, file := range files {
		data, err := os.ReadFile(filepath.Join(root, file.Name))
		if err != nil || string(data) != string(file.Data) {
			t.Fatalf("%s = %q, %v; want %q", file.Name, data, err, file.Data)
		}
	}
}

func TestWriteStateFilesDirectorySyncFailureNamesParent(t *testing.T) {
	// A committed rename followed by a directory-sync failure must name the
	// directory whose entry needs the caller's recovery attention.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(root, "evidence")
	calls := 0
	restore := SetPackageSyncDirFaultForTest(func(dir string) error {
		if dir == parent {
			calls++
			if calls == 2 {
				return errors.New("sync failed")
			}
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
	if err := os.MkdirAll(filepath.Join(parent, "two.json", "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	calls := 0
	restoreSync := SetPackageSyncDirFaultForTest(func(dir string) error {
		if dir == parent {
			calls++
		}
		return nil
	})
	defer restoreSync()
	files := []StateFile{
		{Name: filepath.Join("evidence", "one.json"), Data: []byte("one"), Perm: 0o600},
		{Name: filepath.Join("evidence", "two.json"), Data: []byte("two"), Perm: 0o600},
	}
	if err := WriteStateFiles(root, files); err == nil {
		t.Fatal("WriteStateFiles error = nil, want second rename failure")
	}
	if calls != 2 {
		t.Fatalf("evidence parent directory syncs = %d, want 2 after failed rename", calls)
	}
}

func TestWriteStateFilesRefusesExemptPath(t *testing.T) {
	// A presence path's single-file guard exemption must not disable the
	// fence guard for every other file in a content-addressed batch.
	root := t.TempDir()
	err := WriteStateFiles(root, []StateFile{
		{Name: filepath.Join("agents", "worker", "presence.json"), Data: []byte("presence"), Perm: 0o600},
		{Name: filepath.Join("agents", "worker", "presence.json"), Data: []byte("presence"), Perm: 0o600},
	})
	var pathErr *StateBatchPathError
	if !errors.As(err, &pathErr) {
		t.Fatalf("error = %T %v, want StateBatchPathError", err, err)
	}
	if _, err := os.Lstat(filepath.Join(root, "agents")); !os.IsNotExist(err) {
		t.Fatalf("batch created agents path before refusal: %v", err)
	}
}
