package fsq

import (
	"io"
	"os"
	"path/filepath"
)

// The host-local notification journal shares a directory with portable receipts.
// These operations can touch only the fixed journal names and never create directories.
const NotificationJournal = "notification-attempts.jsonl"

func (r *DeliveryRoot) OpenNotificationLock(agent string) (*os.File, error) {
	if err := ValidateHandle(agent); err != nil {
		return nil, err
	}
	if err := r.VerifyBase(); err != nil {
		return nil, err
	}
	return r.openExistingDirLock(filepath.Join(MailboxRootRelativePath(agent, MailboxReceipts), NotificationJournal+".lock"), 0600)
}

func (r *DeliveryRoot) ReplaceNotificationArchive(agent string, data []byte) error {
	if err := ValidateHandle(agent); err != nil {
		return err
	}
	if err := r.VerifyBase(); err != nil {
		return err
	}
	_, err := r.replaceInExistingDir(MailboxRootRelativePath(agent, MailboxReceipts), NotificationJournal+".1", 0600, func(w io.Writer) error { return writeAll(w, data) })
	return err
}
