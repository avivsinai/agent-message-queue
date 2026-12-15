package testenv

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// ShortSocketBase is the short, excluded parent for tests whose Unix endpoint
// path must fit sun_path while remaining under the workspace scratch area.
const ShortSocketBase = "/Users/aviv.s/workspace/agent-message-queue-wt-scratch"

// ShortSocketDir returns <short> for a test that binds a Unix socket. An
// empty <short>/.git marker uses the route package's existing Git-boundary
// rule as this fixture's own ceiling. No shared state or production behavior
// changes. General test state stays under the caller's TMPDIR instead.
func ShortSocketDir(t testing.TB, pattern string) string {
	t.Helper()
	return shortSocketDir(t, pattern, "")
}

func shortSocketDir(t testing.TB, pattern, base string) string {
	t.Helper()
	// Keep the path budget independent of caller prefixes.
	if len(pattern) > 6 {
		pattern = pattern[:6]
	}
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
	if err := os.Mkdir(filepath.Join(dir, ".git"), 0o700); err != nil {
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
