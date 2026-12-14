package testenv

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/route"
)

// ShortSocketDir returns <short>/s for a test that binds a Unix socket and
// binds a fixture-local walk ceiling to <short>. General test state stays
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
	socketDir := filepath.Join(dir, "s")
	if err := os.Mkdir(socketDir, 0o700); err != nil {
		_ = os.RemoveAll(dir)
		t.Fatal(err)
	}
	removeCeiling := route.AddTestWalkCeiling(dir)
	t.Cleanup(func() {
		removeCeiling()
		if err := removePrivateTree(dir); err != nil {
			t.Errorf("remove short socket directory: %v", err)
		}
	})
	return socketDir
}
