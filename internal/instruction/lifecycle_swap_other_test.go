//go:build !darwin && !linux

package instruction

import "errors"

func swapDirectories(string, string) error { return errors.ErrUnsupported }
