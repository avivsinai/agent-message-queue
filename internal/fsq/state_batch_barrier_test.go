package fsq

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
	if !errors.Is(err, fs.ErrExist) {
		t.Fatalf("WriteStateFiles error = %v, want fs.ErrExist", err)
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
