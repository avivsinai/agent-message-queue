//go:build darwin || linux

package harness

import (
	"github.com/avivsinai/agent-message-queue/internal/ownedfile"
)

// readHarnessesSetting validates the user directory and file ownership,
// permissions and no-follow open on darwin and linux.
func readHarnessesSetting(dir string) ([]byte, bool, error) {
	return ownedfile.ReadSetting(dir, "harnesses.json", "harness aliases", 64<<10, 0)
}
