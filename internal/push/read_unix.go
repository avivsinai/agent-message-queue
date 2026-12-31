//go:build darwin || linux

package push

import (
	"os"

	"github.com/avivsinai/agent-message-queue/internal/ownedfile"
)

func privateRead(dir, name string, limit int) ([]byte, error) {
	raw, exists, err := ownedfile.ReadSetting(dir, name, "push", limit, 0600)
	if !exists && err == nil {
		return nil, os.ErrNotExist
	}
	return raw, err
}
