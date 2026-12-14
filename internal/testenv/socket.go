package testenv

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// ShortSocketDir returns a short canonical directory for a test that binds a
// Unix socket. General test state stays under the caller's TMPDIR instead.
func ShortSocketDir(t testing.TB, pattern string) string {
	t.Helper()
	base := ""
	if runtime.GOOS != "windows" {
		base = "/tmp"
	}
	dir, err := os.MkdirTemp(base, pattern)
	if err != nil {
		t.Fatal(err)
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		_ = os.RemoveAll(dir)
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := removePrivateTree(dir); err != nil {
			t.Errorf("remove short socket directory: %v", err)
		}
	})
	return dir
}
