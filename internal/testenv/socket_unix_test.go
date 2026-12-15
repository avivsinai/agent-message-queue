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
	const (
		pattern      = "amqrrclr2-long" // Longer than any production caller.
		randomDigits = 10
		// Longest suffix measured from cmd/amq-remote startServe endpoint paths.
		remoteSocketSuffixMax = 73
	)
	dir := ShortSocketDir(t, pattern)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	if privatePathWithin(home, dir) {
		t.Fatalf("socket dir %q is inside the test home %q", dir, home)
	}
	limit := 108
	if runtime.GOOS == "darwin" {
		limit = 104
	}
	base := filepath.Base(dir)
	digit := len(base)
	for digit > 0 && base[digit-1] >= '0' && base[digit-1] <= '9' {
		digit--
	}
	random := base[digit:]
	if len(random) > randomDigits {
		t.Fatalf("MkdirTemp suffix = %q, want at most %d digits", random, randomDigits)
	}
	worstRootBytes := len(dir) - len(random) + randomDigits
	bytes := worstRootBytes + remoteSocketSuffixMax
	if bytes >= limit {
		t.Fatalf("worst socket path = %d bytes, want < %d", bytes, limit)
	}
	if prefixBytes := len(base) - len(random); prefixBytes > 6 {
		t.Fatalf("socket prefix = %d bytes, want cap of 6", prefixBytes)
	}
	t.Logf("socket root = %d bytes; worst socket path = %d bytes; limit = %d", worstRootBytes, bytes, limit)
}
