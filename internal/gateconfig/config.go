// Package gateconfig reads root or shared native policy through bounded,
// no-follow file reads. Discovery and I/O stay out of the pure gate package.
package gateconfig

import (
	"bytes"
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
	policy, _, _, err := RootWithAgents(root)
	return policy, err
}

// RootWithAgents reads policy and declared agents from the same pinned config
// read. A malformed agents list is separate evidence failure, not a policy
// failure: only rules that need seat evidence consume agentsErr.
func RootWithAgents(root *fsq.DeliveryRoot) (policy gate.Policy, agents []string, agentsErr, err error) {
	data, err := readBounded(root, "meta/config.json")
	if errors.Is(err, fs.ErrNotExist) {
		return gate.Policy{}, nil, nil, nil
	}
	if err != nil {
		return gate.Policy{}, nil, nil, err
	}
	var config struct {
		Policy *gate.Policy `json:"one_way_actions"`
	}
	if err := json.Unmarshal(data, &config); err != nil {
		return gate.Policy{}, nil, nil, fmt.Errorf("decode gate policy: %w", err)
	}
	agents, agentsErr = decodeDeclaredAgents(data)
	if config.Policy == nil {
		return gate.Policy{}, agents, agentsErr, nil
	}
	policy, err = config.Policy.Normalize()
	return policy, agents, agentsErr, err
}

func decodeDeclaredAgents(data []byte) ([]string, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, fmt.Errorf("decode declared agents: %w", err)
	}
	raw, ok := fields["agents"]
	if !ok {
		return nil, errors.New("declared agents are missing")
	}
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, errors.New("declared agents are null")
	}
	var agents []string
	if err := json.Unmarshal(raw, &agents); err != nil {
		return nil, fmt.Errorf("decode declared agents: %w", err)
	}
	seen := make(map[string]struct{}, len(agents))
	for _, handle := range agents {
		if _, duplicate := seen[handle]; duplicate {
			return nil, fmt.Errorf("declared agent %q is duplicated", handle)
		}
		seen[handle] = struct{}{}
	}
	return agents, nil
}

// RootAtPath reads a selected root's policy. The optional verifier runs
// against the open root capability, before any policy file is read.
func RootAtPath(root string, verify func(*fsq.DeliveryRoot) error) (gate.Policy, error) {
	policy, _, _, err := RootAtPathWithAgents(root, verify)
	return policy, err
}

// RootAtPathWithAgents opens one identified root and reads policy and agents
// through that same pinned capability.
func RootAtPathWithAgents(root string, verify func(*fsq.DeliveryRoot) error) (gate.Policy, []string, error, error) {
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		if verify == nil && errors.Is(err, fs.ErrNotExist) {
			return gate.Policy{}, nil, nil, nil
		}
		return gate.Policy{}, nil, nil, err
	}
	handle, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		return gate.Policy{}, nil, nil, err
	}
	defer func() { _ = handle.Close() }()
	if verify != nil {
		if err := verify(handle); err != nil {
			return gate.Policy{}, nil, nil, err
		}
	}
	return RootWithAgents(handle)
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
