package gateconfig

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/gate"
)

// NativeRoot reads one-way-actions.json through an already-open AMQ-home
// capability. It does not reopen a user-controlled path or create a root.
// OpenNativeRoot opens an already-selected AMQ home for policy and approval
// reads and writes. It never creates a home or accepts a symlinked home. The
// caller must supply its installer or binding home, not a tool-input path.
func OpenNativeRoot(path string) (*fsq.DeliveryRoot, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, fmt.Errorf("AMQ home is not a plain directory")
	}
	identity, err := fsq.SnapshotDeliveryRoot(path)
	if err != nil {
		return nil, err
	}
	return fsq.OpenDeliveryRoot(path, identity)
}

func NativeRoot(root *fsq.DeliveryRoot) (gate.Policy, error) {
	data, err := readBounded(root, "one-way-actions.json")
	if errors.Is(err, fs.ErrNotExist) {
		return gate.Policy{}, nil
	}
	if err != nil {
		return gate.Policy{}, err
	}
	var policy gate.Policy
	if err := json.Unmarshal(data, &policy); err != nil {
		return gate.Policy{}, err
	}
	return policy.Normalize()
}
