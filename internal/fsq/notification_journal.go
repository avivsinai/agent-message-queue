package fsq

import (
	"errors"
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
	name := filepath.Join(MailboxRootRelativePath(agent, MailboxReceipts), NotificationJournal+".lock")
	file, err := r.openExistingDirLock(name, 0600)
	// Concurrent first opens can return ENOENT on macOS. As in OpenLockFile,
	// try once more, but never recreate a missing receipts directory here.
	if errors.Is(err, os.ErrNotExist) {
		return r.openExistingDirLock(name, 0600)
	}
	return file, err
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
