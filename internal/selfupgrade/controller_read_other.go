//go:build !darwin && !linux

package selfupgrade

import "os"

func openControllerStateFile(path string) (*os.File, error) {
	return nil, ErrExecUnsupported
}
