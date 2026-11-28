package wakelock

import (
	"fmt"
	"io"
	"os"

	"github.com/avivsinai/agent-message-queue/internal/ownedfile"
)

// MaxMetadataFileBytes bounds every wake metadata read.
const MaxMetadataFileBytes = 64 * 1024

// ReadBounded reads at most MaxMetadataFileBytes from file and refuses a
// larger file.
func ReadBounded(file *os.File, label, path string) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(file, MaxMetadataFileBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", label, err)
	}
	if len(data) > MaxMetadataFileBytes {
		return nil, fmt.Errorf("%s %s is too large", label, path)
	}
	return data, nil
}

type SnapshotReadChangedError = ownedfile.SnapshotReadChangedError

func NewSnapshotReadChangedError(err error) error { return ownedfile.NewSnapshotReadChangedError(err) }
