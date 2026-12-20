package fsq

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestWriteStateFilesSyncsParentOnce(t *testing.T) {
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
	if _, err := WriteStateFiles(root, files); err != nil {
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
