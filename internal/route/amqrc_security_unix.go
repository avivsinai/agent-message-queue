//go:build !windows

package route

import (
	"fmt"
	"os"
	"syscall"
)

// ValidateAmqrcFile enforces that project configuration is owned by the
// invoking user, is not a symlink, and is not group- or world-writable. Read
// bits are not enforced: older configs commonly use 0644 and the file
// contains no secrets.
func ValidateAmqrcFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	return ValidateAmqrcFileInfo(path, info)
}

// ValidateAmqrcFileInfo applies ValidateAmqrcFile's ownership and mode rules to
// an already-opened file's metadata, so a caller holding a no-follow handle does
// not re-stat the path. Read bits are not enforced: older configs commonly use
// 0644 and the file contains no secrets.
func ValidateAmqrcFileInfo(path string, info os.FileInfo) error {
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf(".amqrc at %s is a symlink", path)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf(".amqrc at %s has unavailable ownership metadata", path)
	}
	if uint32(st.Uid) != uint32(os.Geteuid()) {
		return fmt.Errorf(".amqrc at %s is owned by uid %d, want euid %d", path, st.Uid, os.Geteuid())
	}
	if info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf(".amqrc at %s is group/world-writable", path)
	}
	return nil
}
