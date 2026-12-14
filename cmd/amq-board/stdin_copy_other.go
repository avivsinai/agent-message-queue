//go:build !windows

package main

import (
	"errors"
	"os"
	"syscall"
)

func ignoreStdinCopyError(err error) bool {
	return errors.Is(err, syscall.EPIPE) || errors.Is(err, os.ErrClosed)
}
