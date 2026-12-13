// Package amqhome owns the per-user AMQ home, ~/.amq. Every per-user AMQ
// file lives below it, and no feature joins its own home path: callers ask
// this package for the directory. HOME is the only input; there is no
// override, so a wake and the CLI with the same HOME see the same files.
package amqhome

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

const dirName = ".amq"

// Dir is the per-user AMQ home: ~/.amq.
func Dir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return Under(home), nil
}

// Under is the AMQ home below home, for a process that is handed its home
// (a hook receiver) instead of resolving its own.
func Under(home string) string {
	return filepath.Join(home, dirName)
}

// ZapSlotsDir returns the host's slot registry. The boolean is false when
// AMQ's home is absent; listing does not create it.
func ZapSlotsDir() (string, bool, error) {
	dir, err := Dir()
	if err != nil {
		return "", false, err
	}
	_, err = os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return filepath.Join(dir, "zap", "slots"), true, nil
}

// ZapSlotIndex is the host-local index entry for one named zap environment.
func ZapSlotIndex(env string) (string, error) {
	if err := ValidateZapEnv(env); err != nil {
		return "", err
	}
	dir, exists, err := ZapSlotsDir()
	if err != nil || !exists {
		return "", err
	}
	return filepath.Join(dir, env+".json"), nil
}

func ValidateZapEnv(env string) error {
	if fsq.ValidateHandle(env) != nil {
		return fmt.Errorf("SLOT_INVALID: environment name is invalid")
	}
	return nil
}

// LockZapSlot serializes registration and removal of one environment. Its
// stable lock file is opened through a pinned no-follow state root.
func LockZapSlot(env string, run func() error) error {
	if fsq.ValidateHandle(env) != nil {
		return fmt.Errorf("SLOT_INVALID: environment name is invalid")
	}
	root, err := zapStateRoot()
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	f, err := root.OpenLockFile("slots", "."+env+".lock", 0600)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if err := lock.Lock(f); err != nil {
		return err
	}
	defer func() { _ = lock.Unlock(f) }()
	return run()
}

func zapStateRoot() (*fsq.DeliveryRoot, error) {
	dir, err := Dir()
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "zap")
	if err := os.MkdirAll(path, 0700); err != nil {
		return nil, err
	}
	identity, err := fsq.SnapshotDeliveryRoot(path)
	if err != nil {
		return nil, err
	}
	root, err := fsq.OpenDeliveryRoot(path, identity)
	if err != nil {
		return nil, err
	}
	return root, nil
}

// ReadZapSlotIndex reads a bounded no-follow index and reports its presence.
func ReadZapSlotIndex(env string) (data []byte, present bool, err error) {
	path, err := ZapSlotIndex(env)
	if err != nil {
		return nil, false, err
	}
	raw, err := fsq.ReadRegularNoFollowBounded(path, 64*1024)
	if os.IsNotExist(err) {
		return nil, false, nil
	}
	return raw, err == nil, err
}

// WriteZapSlotIndex atomically publishes through a no-follow state root.
func WriteZapSlotIndex(env string, data []byte) error {
	if err := ValidateZapEnv(env); err != nil {
		return err
	}
	root, err := zapStateRoot()
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	_, err = root.WriteFileAtomic("slots", env+".json", data, 0600)
	return err
}

// RemoveZapSlotIndex removes the current index. The caller holds the
// environment lock and has revalidated its identity before removal.
func RemoveZapSlotIndex(env string) error {
	if err := ValidateZapEnv(env); err != nil {
		return err
	}
	root, err := zapStateRoot()
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	return root.Remove(filepath.Join("slots", env+".json"))
}

// EnsureDir returns ~/.amq after making sure it is a plain directory: it is
// created with mode 0700 when missing and refused when it is a symlink or
// not a directory. It checks no mode or owner; a writer that needs more
// trust (the machine wake settings) checks the directory itself.
func EnsureDir() (string, error) {
	dir, err := Dir()
	if err != nil {
		return "", err
	}
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return "", err
		}
		info, err = os.Lstat(dir)
	}
	if err != nil {
		return "", err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", fmt.Errorf("%s is not a plain directory; refusing", dir)
	}
	return dir, nil
}
