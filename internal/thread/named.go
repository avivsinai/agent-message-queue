package thread

import (
	"path/filepath"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

// CollectNamed reads exact message identities without scanning unrelated mail.
// Every present delivery copy must agree; missing or unreadable evidence is an
// acquisition error, never a reason to fall back to a mailbox scan.
func CollectNamed(root, threadID string, agents, ids []string, includeBody bool) ([]Entry, error) {
	return collectNamed(func(path string) string { return filepath.Join(root, path) }, func(path string) (format.Message, error) {
		return format.ReadMessageFile(filepath.Join(root, path))
	}, threadID, agents, ids, includeBody)
}
