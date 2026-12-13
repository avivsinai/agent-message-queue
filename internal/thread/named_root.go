package thread

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// CollectNamedRoot is CollectNamed through an already-authorized root. Every
// retained copy is opened relative to that root, never through its public path.
func CollectNamedRoot(root *fsq.DeliveryRoot, threadID string, agents, ids []string, includeBody bool) ([]Entry, error) {
	return collectNamed(root.DisplayPath, func(path string) (format.Message, error) {
		return format.ReadMessageFileRoot(root, path)
	}, threadID, agents, ids, includeBody)
}

func collectNamed(display func(string) string, read func(string) (format.Message, error), threadID string, agents, ids []string, includeBody bool) ([]Entry, error) {
	if len(ids) == 0 {
		return nil, fmt.Errorf("message identities are required")
	}
	for _, agent := range agents {
		if err := fsq.ValidateHandle(agent); err != nil {
			return nil, err
		}
	}
	for _, id := range ids {
		if id == "" {
			return nil, fmt.Errorf("empty message identity")
		}
		if err := fsq.ValidateMessageFilename(id + ".md"); err != nil {
			return nil, err
		}
	}
	entries := make([]Entry, 0, len(ids))
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		var accepted *format.Message
		for _, agent := range agents {
			for _, leaf := range []fsq.MailboxLeaf{fsq.MailboxInboxNew, fsq.MailboxInboxCur, fsq.MailboxOutboxSent} {
				path := filepath.Join(fsq.MailboxRootRelativePath(agent, leaf), id+".md")
				message, err := read(path)
				if os.IsNotExist(err) {
					continue
				}
				if err != nil {
					return nil, fmt.Errorf("read named message %s: %w", display(path), err)
				}
				if message.Header.ID != id || message.Header.Thread != threadID {
					return nil, fmt.Errorf("named message identity or thread changed: %s", display(path))
				}
				if accepted != nil && !reflect.DeepEqual(*accepted, message) {
					return nil, fmt.Errorf("conflicting delivery copies for message %s", id)
				}
				accepted = &message
			}
		}
		if accepted == nil {
			return nil, fmt.Errorf("named message not found: %s", id)
		}
		entry := EntryFromHeader(accepted.Header)
		if includeBody {
			entry.Body = accepted.Body
		}
		entries = append(entries, entry)
	}
	format.SortByTimestamp(entries)
	return entries, nil
}
