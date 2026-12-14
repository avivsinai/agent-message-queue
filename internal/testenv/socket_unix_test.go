//go:build unix

package testenv

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// Native Windows CI does not run packages that bind sockets through
// ShortSocketDir. The route-boundary test remains cross-platform in
// socket_test.go; this budget covers only platforms that bind Unix sockets.
func TestShortSocketDirPathBudget(t *testing.T) {
	const remoteSocketSuffixMax = 73
	dir := ShortSocketDir(t, "amqcxn")
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	if privatePathWithin(home, dir) {
		t.Fatalf("socket dir %q is inside the test home %q", dir, home)
	}
	if filepath.Base(dir) != "s" {
		t.Fatalf("socket dir = %q, want <short>/s", dir)
	}
	limit := 108
	if runtime.GOOS == "darwin" {
		limit = 104
	}
	bytes := len(dir) + remoteSocketSuffixMax
	if bytes > limit {
		t.Fatalf("worst socket path = %d bytes, want <= %d", bytes, limit)
	}
	t.Logf("socket root = %d bytes; worst socket path = %d bytes; limit = %d", len(dir), bytes, limit)
}
