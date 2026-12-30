//go:build !darwin && !linux

package dirwatch

import (
	"errors"
	"fmt"
)

// Open reports that the platform has no native directory watch backend.
func Open([]string) (*Watch, error) {
	return nil, fmt.Errorf("directory watching: %w", errors.ErrUnsupported)
}
