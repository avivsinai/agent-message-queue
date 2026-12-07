//go:build !darwin && !linux

package selfupgrade

import "os"

func lockControllerState(string) (*os.File, error) {
	return nil, ErrExecUnsupported
}
