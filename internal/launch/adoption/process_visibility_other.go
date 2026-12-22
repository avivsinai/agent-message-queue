//go:build !darwin && !linux

package adoption

import "errors"

func fullHostProcessVisibility() error {
	return errors.New("full-host process visibility is unsupported on this platform")
}
