//go:build unix

package zapfence

import "syscall"

// statID returns the dev+ino of a path.
func statID(path string) (treeID, error) {
	var st syscall.Stat_t
	if err := syscall.Stat(path, &st); err != nil {
		return treeID{}, err
	}
	return treeID{dev: uint64(st.Dev), ino: st.Ino}, nil
}
