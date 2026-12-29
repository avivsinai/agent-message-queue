//go:build !darwin && !linux

package dirwatch

import (
	"errors"
	"testing"
)

func TestOpenReportsUnsupported(t *testing.T) {
	watch, err := Open([]string{t.TempDir()})
	if watch != nil || !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("Open = %v, %v; expected errors.ErrUnsupported", watch, err)
	}
}
