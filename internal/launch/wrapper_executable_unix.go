//go:build unix

package launch

import (
	"os"

	"golang.org/x/sys/unix"
)

func validateWrapperExecutable(path string, mode os.FileMode) error {
	if mode.Perm()&0o111 == 0 {
		return wrapperError("not executable by this user", nil)
	}
	if err := unix.Access(path, unix.X_OK); err != nil {
		return wrapperError("not executable by this user", err)
	}
	return nil
}
