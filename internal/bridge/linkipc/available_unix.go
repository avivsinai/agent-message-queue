//go:build darwin || linux

package linkipc

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"

	"github.com/avivsinai/agent-message-queue/internal/lock"
)

// OpenBindingsLock opens the writer lock only inside the verified private
// directory. Readers see an entire old or new map through atomic rename.
func OpenBindingsLock() (*os.File, error) {
	dir, err := linkPath()
	if err != nil {
		return nil, err
	}
	return os.OpenFile(filepath.Join(dir, "bindings.lock"), os.O_RDWR|os.O_CREATE|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0o600)
}

// CheckCompanion checks the listening socket and the listener's lifetime
// lock without opening a bogus exchange. An actual open verifies the user
// and the protocol again.
func CheckCompanion() error {
	path, err := socketPath(companionSocket, false)
	if err != nil {
		return err
	}
	if _, err := checkSocket(path); err != nil {
		return err
	}
	f, err := os.OpenFile(path+".lock", os.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	held, err := lock.TryLockShared(f)
	if err != nil {
		return err
	}
	if held {
		_ = lock.Unlock(f)
		return ErrNoListener
	}
	return nil
}
