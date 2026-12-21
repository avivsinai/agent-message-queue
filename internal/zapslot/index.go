package zapslot

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

// slotsDir returns the host's slot registry. The boolean is false when
// AMQ's home is absent; listing does not create it.
func slotsDir() (string, bool, error) {
	dir, err := amqhome.Dir()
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

// slotIndex is the host-local index entry for one named zap environment.
func slotIndex(env string) (string, error) {
	if err := ValidateEnv(env); err != nil {
		return "", err
	}
	dir, exists, err := slotsDir()
	if err != nil || !exists {
		return "", err
	}
	return filepath.Join(dir, env+".json"), nil
}

// ValidateEnv validates one zap environment name.
func ValidateEnv(env string) error {
	if fsq.ValidateHandle(env) != nil {
		return fmt.Errorf("SLOT_INVALID: environment name is invalid")
	}
	return nil
}

// Lock serializes registration and removal of one environment. Its stable
// lock file is opened through a pinned no-follow state root.
func Lock(env string, run func() error) error {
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
	dir, err := amqhome.Dir()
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

// ReadIndex reads a bounded no-follow index and reports its presence.
func ReadIndex(env string) (data []byte, present bool, err error) {
	path, err := slotIndex(env)
	if err != nil {
		return nil, false, err
	}
	raw, err := fsq.ReadRegularNoFollowBounded(path, 64*1024)
	if os.IsNotExist(err) {
		return nil, false, nil
	}
	return raw, err == nil, err
}

// writeIndex atomically publishes through a no-follow state root.
func writeIndex(env string, data []byte) error {
	if err := ValidateEnv(env); err != nil {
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

// removeIndex removes the current index. The caller holds the environment
// lock and has revalidated its identity before removal.
func removeIndex(env string) error {
	if err := ValidateEnv(env); err != nil {
		return err
	}
	root, err := zapStateRoot()
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	return root.Remove(filepath.Join("slots", env+".json"))
}
