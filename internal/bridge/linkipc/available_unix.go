//go:build darwin || linux

package linkipc

import (
	"errors"
	"fmt"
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

// Older companions take link.sock.lock exclusively before loading their
// bindings. A current companion shares that lock with invitation writers
// and uses a separate exclusive lock for singleton ownership.
const companionOwner = ".owner"

// OpenInvitationGuard excludes older companions until the caller closes the
// file. Hold it from before preparing the enrollment through publication.
func OpenInvitationGuard() (*os.File, error) {
	path, err := socketPath(companionSocket, false)
	if err != nil {
		return nil, err
	}
	guard, err := tryCompanionGuard(path)
	if err == nil && guard == nil {
		return nil, fmt.Errorf("stop the running amq-link and restart with version %s or newer before adding an invitation", MinimumCompanionVersion)
	}
	return guard, err
}

// tryCompanionGuard returns nil without error when an older companion
// already holds the lock.
func tryCompanionGuard(path string) (*os.File, error) {
	f, err := os.OpenFile(path+".lock", os.O_RDWR|os.O_CREATE|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, err
	}
	held, err := lock.TryLockShared(f)
	if err != nil || !held {
		_ = f.Close()
		return nil, err
	}
	return f, nil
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
	// A writer alone can hold the shared lock. Only an exclusive holder
	// of the legacy lock or the current owner lock proves a listener.
	for _, suffix := range []string{".lock", companionOwner} {
		f, err := os.OpenFile(path+suffix, os.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		free, err := lock.TryLockShared(f)
		_ = f.Close()
		if err != nil {
			return err
		}
		if !free {
			return nil
		}
	}
	return ErrNoListener
}
