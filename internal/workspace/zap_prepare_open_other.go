//go:build !darwin && !linux

package workspace

import (
	"fmt"
	"os"
)

func openRegularNoFollow(string) (*os.File, error) {
	return nil, fmt.Errorf("UNSUPPORTED_LAYOUT: regular-file no-follow sync requires darwin or linux")
}
