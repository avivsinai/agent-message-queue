package thread

import (
	"os"
	"path/filepath"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

// CollectNamed reads exact message identities. It opens <id>.md; after a miss it
// also reads, once per call, the headers of the inbox files of agents that do
// not have a native message-id name, and no other mail.
// Every present delivery copy must agree; missing or unreadable evidence is an
// acquisition error.
func CollectNamed(root, threadID string, agents, ids []string, includeBody bool) ([]Entry, error) {
	full := func(path string) string { return filepath.Join(root, path) }
	return collectNamed(namedReader{full, func(path string) (format.Message, error) {
		return format.ReadMessageFile(full(path))
	}, func(path string) ([]os.DirEntry, error) {
		return os.ReadDir(full(path))
	}, func(path string) (format.Header, error) {
		return format.ReadHeaderFile(full(path))
	}}, threadID, agents, ids, includeBody)
}
