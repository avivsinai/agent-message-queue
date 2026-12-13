//go:build !darwin && !linux

package harness

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// readHarnessesSetting reads and parses the file on every platform. This
// platform has no ownedfile owner/mode validation, so the ownership guarantee
// is weaker than on darwin and linux; the read still refuses symlinks, special
// files and oversized content through the shared no-follow bounded reader. A
// configured alias resolves here, which is the point of the cross-platform read.
func readHarnessesSetting(dir string) ([]byte, bool, error) {
	path := filepath.Join(dir, "harnesses.json")
	data, err := fsq.ReadRegularNoFollowBounded(path, 64<<10)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return nil, false, nil
	}
	if err != nil {
		return nil, true, err
	}
	return data, true, nil
}
