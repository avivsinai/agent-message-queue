package fsq

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestWriteStateFilesStageFailureRemovesCurrentTemp(t *testing.T) {
	// Review #2812 r2 B2: a flush failure after a successful create must
	// remove the current file, not only the previously staged files.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	flushErr := errors.New("injected flush failure")
	calls := 0
	SetPackageFileSyncFaultForTest(func() error {
		calls++
		if calls == 2 {
			return flushErr
		}
		return nil
	})
	defer SetPackageFileSyncFaultForTest(nil)
	err = WriteStateFiles(root, []StateFile{
		{Name: "evidence/one.json", Data: []byte("one"), Perm: 0o600},
		{Name: "evidence/two.json", Data: []byte("two"), Perm: 0o600},
	})
	if !errors.Is(err, flushErr) {
		t.Fatalf("WriteStateFiles error = %v, want flush failure", err)
	}
	entries, readErr := os.ReadDir(filepath.Join(root, "evidence"))
	if readErr != nil {
		t.Fatal(readErr)
	}
	if len(entries) != 0 {
		t.Fatalf("evidence contains %d entries after staging failure, want none: %v", len(entries), entries)
	}
}
