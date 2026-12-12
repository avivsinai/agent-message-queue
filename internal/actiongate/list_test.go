package actiongate

import (
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestListWritesNothing(t *testing.T) {
	store, _, _, _ := pendingBoardRequest(t, false)
	root := store.root.Base()
	if err := os.Remove(filepath.Join(root, "meta", "config.lock")); err != nil {
		t.Fatal(err)
	}
	digest := func() string {
		h := sha256.New()
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			rel, _ := filepath.Rel(root, path)
			data, readErr := os.ReadFile(path)
			if readErr != nil {
				return readErr
			}
			if _, err := fmt.Fprintf(h, "%s\x00%s\x00", rel, data); err != nil {
				return err
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%x", h.Sum(nil))
	}
	before := digest()
	if _, err := store.List(testTime); err != nil {
		t.Fatal(err)
	}
	if after := digest(); before != after {
		t.Fatal("read-only List changed the approval tree")
	}
}
