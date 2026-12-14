package testenv

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

// ShortSocketDir returns a short canonical directory for a test that binds a
// Unix socket. Its Git boundary keeps route walks inside the fixture even
// though the directory is outside the private home. General test state stays
// under the caller's TMPDIR instead.
func ShortSocketDir(t testing.TB, pattern string) string {
	t.Helper()
	return shortSocketDir(t, pattern, "")
}

func shortSocketDir(t testing.TB, pattern, base string) string {
	t.Helper()
	if base == "" && runtime.GOOS != "windows" {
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
	if out, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil {
		_ = os.RemoveAll(dir)
		t.Fatalf("initialize short socket repository: %v: %s", err, out)
	}
	t.Cleanup(func() {
		if err := removePrivateTree(dir); err != nil {
			t.Errorf("remove short socket directory: %v", err)
		}
	})
	return dir
}
