package harness

import (
	"fmt"
	"path/filepath"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
)

// UserAliases reads and parses ~/.amq/harnesses.json on every platform so a
// configured alias resolves the same everywhere. Ownership, permission and
// no-follow validation run only where the platform supports them (darwin and
// linux, via ownedfile); elsewhere the file is read plainly and a one-line note
// documents the weaker guarantee.
func UserAliases() (Aliases, error) {
	dir, err := amqhome.Dir()
	if err != nil {
		return nil, err
	}
	if !filepath.IsAbs(dir) {
		return nil, fmt.Errorf("user harness configuration requires an absolute home directory")
	}
	path := filepath.Join(dir, "harnesses.json")
	data, exists, err := readHarnessesSetting(dir)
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
