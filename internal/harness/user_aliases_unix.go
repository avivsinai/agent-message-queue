//go:build darwin || linux

package harness

import (
	"fmt"
	"path/filepath"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/ownedfile"
)

func UserAliases() (Aliases, error) {
	dir, err := amqhome.Dir()
	if err != nil {
		return nil, err
	}
	if !filepath.IsAbs(dir) {
		return nil, fmt.Errorf("user harness configuration requires an absolute home directory")
	}
	path := filepath.Join(dir, "harnesses.json")
	data, exists, err := ownedfile.ReadSetting(dir, "harnesses.json", "harness aliases", 64<<10, 0)
	if err == nil && !exists {
		return nil, nil
	}
	var aliases Aliases
	if err == nil {
		aliases, err = ParseAliases(data)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %v; correct or remove this file", path, err)
	}
	return aliases, nil
}
