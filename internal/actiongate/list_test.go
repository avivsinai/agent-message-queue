package actiongate

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func actionGateTreeDigest(t *testing.T, root string) string {
	t.Helper()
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

func TestListWritesNothing(t *testing.T) {
	store, _, _, _ := pendingBoardRequest(t, false)
	root := store.root.Base()
	if err := os.Remove(filepath.Join(root, "meta", "config.lock")); err != nil {
		t.Fatal(err)
	}
	before := actionGateTreeDigest(t, root)
	if _, err := store.List(testTime); err != nil {
		t.Fatal(err)
	}
	broken := *store
	broken.scopeErr = errors.New("fixture scope error")
	if _, err := broken.List(testTime); err == nil || !strings.Contains(err.Error(), "approval root scope is invalid") {
		t.Fatalf("invalid scope List error = %v", err)
	}
	if _, err := (&Store{}).List(testTime); err == nil || !strings.Contains(err.Error(), "approval root is unavailable") {
		t.Fatalf("nil-root List error = %v", err)
	}
	var nilStore *Store
	if _, err := nilStore.List(testTime); err == nil || !strings.Contains(err.Error(), "approval root is unavailable") {
		t.Fatalf("nil-store List error = %v", err)
	}
	if after := actionGateTreeDigest(t, root); before != after {
		t.Fatal("read-only List changed the approval tree")
	}
}
