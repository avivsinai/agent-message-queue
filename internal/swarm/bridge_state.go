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

const (
	bridgeStateVersion  = 1
	maxPendingEvents    = 1000
	maxBridgeStateBytes = 2 << 20
)

type bridgeIdentity struct {
	AMQRoot     string `json:"amq_root"`
	TeamName    string `json:"team_name"`
	AgentHandle string `json:"agent_handle"`
	AgentID     string `json:"agent_id"`
	TasksDir    string `json:"tasks_dir"`
}

type bridgeStateFile struct {
	Version           int               `json:"version"`
	Identity          bridgeIdentity    `json:"identity"`
	LastStates        map[string]string `json:"last_states"`
	LastDepsSatisfied map[string]bool   `json:"last_deps_satisfied"`
	PendingEvents     []BridgeEvent     `json:"pending_events,omitempty"`
	DroppedEvents     int               `json:"dropped_events,omitempty"`
}

type bridgeStateStore struct {
	identity bridgeIdentity
	path     string
	writable bool
	dirty    bool
	pending  []BridgeEvent
	dropped  int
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
	tasksDir, err := filepath.Abs(TeamTasksDir(cfg.TeamName))
	if err != nil {
		return nil, err
	}
	identity := bridgeIdentity{AMQRoot: root, TeamName: cfg.TeamName, AgentHandle: cfg.AgentHandle, AgentID: cfg.AgentID, TasksDir: tasksDir}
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
		store.pending = append([]BridgeEvent(nil), state.PendingEvents...)
		store.dropped = state.DroppedEvents
		return store, maps.Clone(state.LastStates), maps.Clone(state.LastDepsSatisfied), true, nil
	}

	kept := store.path + "." + time.Now().UTC().Format("20060102T150405.000000000Z") + ".kept"
	if renameErr := os.Rename(store.path, kept); renameErr != nil {
		store.writable = false
		fmt.Fprintf(os.Stderr, "amq swarm bridge: preserve unreadable state %s: %v; continuing without state writes\n", store.path, renameErr)
		store.resetNotice(cfg, fmt.Sprintf("state remains at %s; preserve failed: %v; state saving is off for this run, so changes while the bridge is down will be missed", store.path, renameErr))
		return store, nil, nil, false, nil
	}
	store.resetNotice(cfg, "previous state kept at "+kept)
	return store, nil, nil, false, nil
}

func (s *bridgeStateStore) resetNotice(cfg BridgeConfig, details string) {
	reset := BridgeEvent{
		Type:    "bridge_state_reset",
		TaskID:  "bridge-state",
		Title:   "bridge state was unreadable and was reset: check the task list for changes while the bridge was down",
		Status:  "running",
		Details: details,
	}
	if err := deliverBridgeEvent(cfg, reset); err != nil {
		fmt.Fprintf(os.Stderr, "amq swarm bridge: deliver state reset notice: %v\n", err)
		s.pending = append(s.pending, reset)
	}
}

func (s *bridgeStateStore) save(lastStates map[string]string, lastDepsSatisfied map[string]bool) {
	if s == nil || !s.writable {
		return
	}
	failedBefore := s.dirty
	s.dirty = true
	droppedBefore := s.dropped
	if excess := len(s.pending) - maxPendingEvents; excess > 0 {
		s.pending = append([]BridgeEvent(nil), s.pending[excess:]...)
		s.dropped += excess
	}
	var data []byte
	var err error
	for {
		data, err = json.MarshalIndent(bridgeStateFile{
			Version: bridgeStateVersion, Identity: s.identity,
			LastStates: maps.Clone(lastStates), LastDepsSatisfied: maps.Clone(lastDepsSatisfied),
			PendingEvents: append([]BridgeEvent(nil), s.pending...), DroppedEvents: s.dropped,
		}, "", "  ")
		if err != nil || len(data)+1 <= maxBridgeStateBytes || len(s.pending) == 0 {
			break
		}
		drop := len(s.pending) / 2
		if drop == 0 {
			drop = 1
		}
		s.pending = s.pending[drop:]
		s.dropped += drop
	}
	if s.dropped > droppedBefore {
		fmt.Fprintf(os.Stderr, "amq swarm bridge: %d task notices were dropped while delivery was failing: check the task list\n", s.dropped)
	}
	if err == nil {
		_, err = fsq.WriteStateFile(filepath.Dir(s.path), filepath.Base(s.path), append(data, '\n'), 0o600)
	}
	if err != nil {
		if !failedBefore {
			fmt.Fprintf(os.Stderr, "amq swarm bridge: save state %s: %v\n", s.path, err)
		}
		return
	}
	s.dirty = false
	if failedBefore {
		fmt.Fprintf(os.Stderr, "amq swarm bridge: state saving recovered: %s\n", s.path)
	}
}

// SHORTCUT: two bridges with one identity can duplicate notices; rename keeps
// the file valid. If multi-writer prevention becomes necessary, use the
// self-upgrade process lock keyed by the identity digest, not the PID.
func (s *bridgeStateStore) saveAfterPoll(changed bool, lastStates map[string]string, lastDepsSatisfied map[string]bool) {
	if changed || s != nil && s.dirty {
		s.save(lastStates, lastDepsSatisfied)
	}
}
