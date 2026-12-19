package instruction

import (
	"errors"
	"os"

	"github.com/avivsinai/agent-message-queue/internal/displayid"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// StartNumbering initializes aliases only for a family with no owner records.
// Existing roots must import their previous numbers before native allocation.
func StartNumbering(base *fsq.DeliveryRoot) (bool, error) {
	return displayid.StartNumbering(base, func() (bool, error) {
		return hasOwnerRecords(base)
	})
}

func hasOwnerRecords(base *fsq.DeliveryRoot) (bool, error) {
	records, err := ProjectAll(base)
	if err != nil || len(records) > 0 {
		return len(records) > 0, err
	}
	entries, err := base.ReadDir(".")
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		if !entry.IsDir() || fsq.BaseOwnsDirName(entry.Name()) {
			continue
		}
		session, err := base.OpenDirectChild(entry.Name())
		if err != nil {
			return false, err
		}
		outbox := fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent)
		_, statErr := session.Stat(outbox)
		if errors.Is(statErr, os.ErrNotExist) {
			_ = session.Close()
			continue
		}
		if statErr != nil {
			_ = session.Close()
			return false, statErr
		}
		records, err := ProjectAll(session)
		_ = session.Close()
		if err != nil || len(records) > 0 {
			return len(records) > 0, err
		}
	}
	return false, nil
}
