package testenv

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// ShortSocketDir returns <short>/s for a test that binds a Unix socket. An
// empty <short>/.git marker uses the route package's existing Git-boundary
// rule as this fixture's own ceiling. No shared state or production behavior
// changes. General test state stays under the caller's TMPDIR instead.
func ShortSocketDir(t testing.TB, pattern string) string {
	t.Helper()
	return shortSocketDir(t, pattern, "")
}

func shortSocketDir(t testing.TB, pattern, base string) string {
	t.Helper()
	if base == "" {
		if runtime.GOOS == "windows" {
			// The default TEMP is long and nested in USERPROFILE. Use the
			// volume root so socket paths stay short and outside the profile.
			base = filepath.VolumeName(os.TempDir()) + string(filepath.Separator)
		} else {
			base = "/tmp"
		}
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
	for _, name := range []string{".git", "s"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
			_ = os.RemoveAll(dir)
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		if err := removePrivateTree(dir); err != nil {
			t.Errorf("remove short socket directory: %v", err)
		}
	})
	return filepath.Join(dir, "s")
}
