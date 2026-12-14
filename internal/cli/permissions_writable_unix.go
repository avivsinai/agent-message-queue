//go:build unix

package cli

import (
	"os"

	"golang.org/x/sys/unix"
)

func permissionPathWritable(path string) error {
	if err := unix.Access(path, unix.W_OK); err != nil {
		return &os.PathError{Op: "access", Path: path, Err: err}
	}
	return nil
}
