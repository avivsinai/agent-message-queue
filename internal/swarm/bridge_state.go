package swarm

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const bridgeStateVersion = 1

type bridgeIdentity struct {
	AMQRoot     string `json:"amq_root"`
	TeamName    string `json:"team_name"`
	AgentHandle string `json:"agent_handle"`
	AgentID     string `json:"agent_id"`
}

type bridgeStateFile struct {
	Version           int               `json:"version"`
	Identity          bridgeIdentity    `json:"identity"`
	LastStates        map[string]string `json:"last_states"`
	LastDepsSatisfied map[string]bool   `json:"last_deps_satisfied"`
}

type bridgeStateStore struct {
	identity bridgeIdentity
	path     string
	writable bool
	dirty    bool
}

func newBridgeStateStore(cfg BridgeConfig) (*bridgeStateStore, error) {
	if cfg.StateDir == "" {
		cfg.StateDir = cfg.AMQRoot
	}
	root, err := filepath.Abs(cfg.AMQRoot)
	if err != nil {
		return nil, err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return nil, fmt.Errorf("canonical AMQ root: %w", err)
	}
	identity := bridgeIdentity{AMQRoot: root, TeamName: cfg.TeamName, AgentHandle: cfg.AgentHandle, AgentID: cfg.AgentID}
	encoded, err := json.Marshal(identity)
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256(encoded)
	return &bridgeStateStore{
		identity: identity,
		path:     filepath.Join(cfg.StateDir, "meta", "swarm-bridge", hex.EncodeToString(digest[:])+".json"),
		writable: true,
	}, nil
}

func openBridgeState(cfg BridgeConfig) (*bridgeStateStore, map[string]string, map[string]bool, bool, error) {
	store, err := newBridgeStateStore(cfg)
	if err != nil {
		return nil, nil, nil, false, err
	}
	data, err := fsq.ReadRegularNoFollowBounded(store.path, 4<<20)
	if errors.Is(err, os.ErrNotExist) {
		return store, nil, nil, false, nil
	}
	valid := false
	var state bridgeStateFile
	if err == nil && json.Unmarshal(data, &state) == nil && state.Version == bridgeStateVersion &&
		state.Identity == store.identity && state.LastStates != nil && state.LastDepsSatisfied != nil {
		valid = true
	}
	if valid {
		return store, maps.Clone(state.LastStates), maps.Clone(state.LastDepsSatisfied), true, nil
	}

	kept := store.path + "." + time.Now().UTC().Format("20060102T150405.000000000Z") + ".kept"
	if renameErr := os.Rename(store.path, kept); renameErr != nil {
		store.writable = false
		fmt.Fprintf(os.Stderr, "amq swarm bridge: preserve unreadable state %s: %v; continuing without state writes\n", store.path, renameErr)
		return store, nil, nil, false, nil
	}
	reset := BridgeEvent{
		Type:    "bridge_state_reset",
		TaskID:  "bridge-state",
		Title:   "bridge state reset",
		Status:  "running",
		Details: "previous state kept at " + kept,
		Reason:  "check for downtime changes",
	}
	if err := deliverBridgeEvent(cfg, reset); err != nil {
		fmt.Fprintf(os.Stderr, "amq swarm bridge: deliver state reset notice: %v\n", err)
	}
	return store, nil, nil, false, nil
}

func (s *bridgeStateStore) save(lastStates map[string]string, lastDepsSatisfied map[string]bool) {
	if s == nil || !s.writable {
		return
	}
	s.dirty = true
	data, err := json.MarshalIndent(bridgeStateFile{
		Version: bridgeStateVersion, Identity: s.identity,
		LastStates: maps.Clone(lastStates), LastDepsSatisfied: maps.Clone(lastDepsSatisfied),
	}, "", "  ")
	if err == nil {
		_, err = fsq.WriteStateFile(filepath.Dir(s.path), filepath.Base(s.path), append(data, '\n'), 0o600)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "amq swarm bridge: save state %s: %v\n", s.path, err)
		return
	}
	s.dirty = false
}

// SHORTCUT: two bridges with one identity can duplicate notices; rename keeps
// the file valid. Use the self-upgrade process lock if multi-writer prevention
// becomes necessary.
func (s *bridgeStateStore) saveAfterPoll(changed bool, lastStates map[string]string, lastDepsSatisfied map[string]bool) {
	if changed || s != nil && s.dirty {
		s.save(lastStates, lastDepsSatisfied)
	}
}
