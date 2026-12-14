// Package gateconfig reads root or shared native policy through bounded,
// no-follow file reads. Discovery and I/O stay out of the pure gate package.
package gateconfig

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
	"github.com/avivsinai/agent-message-queue/internal/sessionpin"
)

const maxPolicyBytes = 1 << 20

// Root reads root/meta/config.json and preserves an absent or empty policy as
// disabled. Unknown settings remain outside this package's model.
func Root(root *fsq.DeliveryRoot) (gate.Policy, error) {
	data, err := readBounded(root, "meta/config.json")
	if errors.Is(err, fs.ErrNotExist) {
		return gate.Policy{}, nil
	}
	if err != nil {
		return gate.Policy{}, err
	}
	var config struct {
		Policy *gate.Policy `json:"one_way_actions"`
	}
	if err := json.Unmarshal(data, &config); err != nil {
		return gate.Policy{}, fmt.Errorf("decode gate policy: %w", err)
	}
	if config.Policy == nil {
		return gate.Policy{}, nil
	}
	return config.Policy.Normalize()
}

// RootAtPath reads a selected root's policy. The optional verifier runs
// against the open root capability, before any policy file is read.
func RootAtPath(root string, verify func(*fsq.DeliveryRoot) error) (gate.Policy, error) {
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		if verify == nil && errors.Is(err, fs.ErrNotExist) {
			return gate.Policy{}, nil
		}
		return gate.Policy{}, err
	}
	handle, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		return gate.Policy{}, err
	}
	defer func() { _ = handle.Close() }()
	if verify != nil {
		if err := verify(handle); err != nil {
			return gate.Policy{}, err
		}
	}
	// Root handles an absent policy itself. Unlike a preliminary os.Stat,
	// its no-follow read does not turn a dangling config symlink into an
	// absent policy.
	return Root(handle)
}

// ForHook selects the environment root or native home for a harness receiver.
// Queue-root policy requires the inherited session pin; root is absent only
// when no queue pin remains. The installer handed the receiver its native home.
func ForHook(home string) (gate.Policy, error) {
	root := strings.TrimSpace(os.Getenv(sessionpin.EnvRoot))
	if root == "" {
		if err := sessionguard.VerifyEnvPin(""); err != nil {
			return gate.Policy{}, err
		}
		return nativeAt(home)
	}
	return RootAtPath(root, sessionguard.VerifyEnvPinOn)
}

// Native reads ~/.amq/one-way-actions.json for a session with no AMQ root.
func Native() (gate.Policy, error) {
	dir, err := amqhome.Dir()
	if err != nil {
		return gate.Policy{}, err
	}
	return nativeFile(filepath.Join(dir, "one-way-actions.json"))
}

// nativeAt is Native for a harness receiver that was handed its home.
func nativeAt(home string) (gate.Policy, error) {
	return nativeFile(filepath.Join(amqhome.Under(home), "one-way-actions.json"))
}

func nativeFile(path string) (gate.Policy, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return gate.Policy{}, nil
	}
	if err != nil {
		return gate.Policy{}, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o022 != 0 || info.Size() > maxPolicyBytes {
		return gate.Policy{}, errors.New("native gate policy must be a bounded, non-writable regular file")
	}
	file, err := os.Open(path)
	if err != nil {
		return gate.Policy{}, err
	}
	defer func() { _ = file.Close() }()
	openedInfo, err := file.Stat()
	if err != nil || !os.SameFile(info, openedInfo) || !openedInfo.Mode().IsRegular() || openedInfo.Mode().Perm()&0o022 != 0 || openedInfo.Size() > maxPolicyBytes {
		return gate.Policy{}, errors.New("native gate policy changed or is not a bounded regular file")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxPolicyBytes+1))
	if err != nil {
		return gate.Policy{}, err
	}
	if len(data) > maxPolicyBytes {
		return gate.Policy{}, errors.New("native gate policy exceeds 1 MiB")
	}
	var policy gate.Policy
	if err := json.Unmarshal(data, &policy); err != nil {
		return gate.Policy{}, fmt.Errorf("decode native gate policy: %w", err)
	}
	return policy.Normalize()
}

func readBounded(root *fsq.DeliveryRoot, path string) ([]byte, error) {
	file, info, err := root.OpenRegularNoFollow(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	if info.Size() > maxPolicyBytes || info.Mode().Perm()&0o022 != 0 {
		return nil, errors.New("gate policy exceeds the size bound or is group/world-writable")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxPolicyBytes+1))
	if err == nil && len(data) > maxPolicyBytes {
		return nil, errors.New("gate policy exceeds 1 MiB")
	}
	return data, err
}
