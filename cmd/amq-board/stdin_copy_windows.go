//go:build windows

package main

import (
	"errors"
	"os"
	"syscall"
)

func ignoreStdinCopyError(err error) bool {
	const errorNoData = syscall.Errno(0xe8)
	return errors.Is(err, syscall.ERROR_BROKEN_PIPE) || errors.Is(err, errorNoData) || errors.Is(err, os.ErrClosed)
}
