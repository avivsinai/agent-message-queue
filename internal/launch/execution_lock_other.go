//go:build !darwin && !linux

package launch

import (
	"fmt"
	"os"
)

func tryExecutionLock(file *os.File) (bool, error) {
	return false, fmt.Errorf("execution locks are not supported on this platform")
}

func inheritExecutionLock(file *os.File) error {
	return fmt.Errorf("provider execution lock inheritance is not supported on this platform")
}
