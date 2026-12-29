package thread

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// CollectNamedRoot is CollectNamed through an already-authorized root. Every
// retained copy is opened relative to that root, never through its public path.
func CollectNamedRoot(root *fsq.DeliveryRoot, threadID string, agents, ids []string, includeBody bool) ([]Entry, error) {
	return collectNamed(namedReader{root.DisplayPath, func(path string) (format.Message, error) {
		return format.ReadMessageFileRoot(root, path)
	}, root.ReadDir, func(path string) (format.Header, error) {
		return format.ReadHeaderFileRoot(root, path)
	}}, threadID, agents, ids, includeBody)
}

// namedReader reaches the mailboxes collectNamed reads, with paths relative to
// the queue root.
type namedReader struct {
	display func(string) string
	read    func(string) (format.Message, error)
	list    func(string) ([]os.DirEntry, error)
	header  func(string) (format.Header, error)
}

type mailboxFile struct{ agent, name string }

// foreignNamed indexes by header ID the inbox files of agents whose name is not
// a native message ID: a bridge delivery keeps the sender's ID in the header
// under a transfer name. A native name is its own ID and is opened by name. new
// is read before cur, so a file a drain moves during the scan is seen in cur.
func (r namedReader) foreignNamed(agents []string) (map[string][]mailboxFile, error) {
	index := map[string][]mailboxFile{}
	for _, agent := range agents {
		for _, leaf := range []fsq.MailboxLeaf{fsq.MailboxInboxNew, fsq.MailboxInboxCur} {
			dir := fsq.MailboxRootRelativePath(agent, leaf)
			files, err := r.list(dir)
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("list named messages %s: %w", r.display(dir), err)
			}
			for _, file := range files {
				name := file.Name()
				stem, isMessage := strings.CutSuffix(name, ".md")
				if !isMessage || strings.HasPrefix(name, ".") || format.IsNativeMessageID(stem) {
					continue
				}
				header, err := r.header(filepath.Join(dir, name))
				if err != nil {
					continue // no readable identity, or moved since the listing
				}
				index[header.ID] = append(index[header.ID], mailboxFile{agent, name})
			}
		}
	}
	return index, nil
}

func collectNamed(r namedReader, threadID string, agents, ids []string, includeBody bool) ([]Entry, error) {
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
	var foreign map[string][]mailboxFile // built at the first miss by name
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		var accepted *format.Message
		// accept checks and keeps every copy of one mailbox file name; a drain
		// moves a file from new to cur, the order the leaves are read in.
		accept := func(file mailboxFile) error {
			for _, leaf := range []fsq.MailboxLeaf{fsq.MailboxInboxNew, fsq.MailboxInboxCur, fsq.MailboxOutboxSent} {
				path := filepath.Join(fsq.MailboxRootRelativePath(file.agent, leaf), file.name)
				message, err := r.read(path)
				if os.IsNotExist(err) {
					continue
				}
				if err != nil {
					return fmt.Errorf("read named message %s: %w", r.display(path), err)
				}
				if message.Header.ID != id || message.Header.Thread != threadID {
					return fmt.Errorf("named message identity or thread changed: %s", r.display(path))
				}
				if accepted != nil && !reflect.DeepEqual(*accepted, message) {
					return fmt.Errorf("conflicting delivery copies for message %s", id)
				}
				accepted = &message
			}
			return nil
		}
		for _, agent := range agents {
			if err := accept(mailboxFile{agent, id + ".md"}); err != nil {
				return nil, err
			}
		}
		if accepted == nil {
			if foreign == nil {
				var err error
				if foreign, err = r.foreignNamed(agents); err != nil {
					return nil, err
				}
			}
			for _, file := range foreign[id] {
				if err := accept(file); err != nil {
					return nil, err
				}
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
