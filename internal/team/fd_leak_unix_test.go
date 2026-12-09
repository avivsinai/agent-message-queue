//go:build unix

package team

import (
	"os"
	"runtime"
	"testing"
)

func TestReadAllClosesLayerDirectories(t *testing.T) {
	root := initializedRoot(t)
	if err := EnsureRecord(root, testRecord(root, "alpha")); err != nil {
		t.Fatal(err)
	}
	before := descriptorCount(t)
	for range 50 {
		if _, err := ReadAll(root); err != nil {
			t.Fatal(err)
		}
	}
	after := descriptorCount(t)
	if after >= before+10 {
		t.Fatalf("descriptor count grew across 50 reads: before=%d after=%d", before, after)
	}
}

func descriptorCount(t *testing.T) int {
	t.Helper()
	dir := "/dev/fd"
	if runtime.GOOS == "linux" {
		dir = "/proc/self/fd"
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Skipf("cannot inspect descriptors in %s: %v", dir, err)
	}
	return len(entries)
}
