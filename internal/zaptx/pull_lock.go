package zaptx

import (
	"errors"
	"os"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// LockPull reserves one slot for the lifetime of a pull connection. Take it
// before inspecting history and keep it through the last protocol step.
// The separate lock lets those steps take control.lock for journal updates.
func LockPull(root string) (release func(), err error) {
	_, marker, err := zapgate.Status(root)
	if err != nil {
		return nil, err
	}
	c, err := openControl(marker)
	if err != nil {
		return nil, err
	}
	defer func() { _ = c.Close() }()

	const name = "pull.lock"
	if info, err := c.Lstat(name); err == nil {
		if !info.Mode().IsRegular() || !fsq.SingleLink(info) {
			return nil, ErrJournal
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	f, err := c.OpenLockFile(".", name, 0o600)
	if err != nil {
		return nil, err
	}
	// Leave the inode in place so every contender locks the same file.
	closeFile := func() { _ = f.Close() }
	defer func() {
		if release == nil {
			closeFile()
		}
	}()
	ok, err := lock.TryLock(f)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrBusy
	}
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	after, err := c.Lstat(name)
	if err != nil || !os.SameFile(info, after) || !fsq.SingleLink(after) {
		return nil, ErrJournal
	}
	_, current, err := zapgate.Status(root)
	if err != nil || current != marker {
		return nil, ErrJournal
	}
	return closeFile, nil
}
