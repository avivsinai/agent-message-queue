//go:build !darwin && !linux

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"runtime"
)

func command(context.Context, []string, io.Writer, io.Writer) error {
	return fmt.Errorf("amq-link on %s: %w; use macOS or Linux", runtime.GOOS, errors.ErrUnsupported)
}
