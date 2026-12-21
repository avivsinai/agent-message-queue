//go:build darwin

package fsq

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestWriteStateFilesBarrierFailurePublishesNothing(t *testing.T) {
	// Review #2812 r1: a failed pre-publish durability barrier must not expose a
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
