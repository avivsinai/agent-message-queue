//go:build windows

package route

import (
	"fmt"
	"os"
)

// Windows has no portable Unix ownership or mode bits to validate.
func ValidateAmqrcFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	return ValidateAmqrcFileInfo(path, info)
}

// ValidateAmqrcFileInfo applies ValidateAmqrcFile's rule to an already-opened
// file's metadata. Windows has no portable Unix ownership or mode bits, so only
// the symlink check applies: a symlinked project config is rejected so lookup
// cannot escape its root.
func ValidateAmqrcFileInfo(path string, info os.FileInfo) error {
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf(".amqrc at %s is a symlink", path)
	}
	return nil
}
