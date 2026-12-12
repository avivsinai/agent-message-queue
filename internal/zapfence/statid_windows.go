//go:build windows

package zapfence

import "os"

// statID returns a path-based key on Windows (no dev+ino).
func statID(path string) (treeID, error) {
	if _, err := os.Stat(path); err != nil {
		return treeID{}, err
	}
	// Windows has no dev+ino; hash the path into dev+ino.
	h := uint64(0)
	for _, c := range path {
		h = h*31 + uint64(c)
	}
	return treeID{dev: h, ino: h}, nil
}
