//go:build windows

package launch

import (
	"os"
)

func validateWrapperExecutable(_ string, mode os.FileMode) error {
	if mode.Perm()&0o111 == 0 {
		return wrapperError("not executable by this user", nil)
	}
	return nil
}
