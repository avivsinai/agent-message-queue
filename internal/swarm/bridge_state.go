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
	bridgeStateVersion   = 1
	maxPendingEvents     = 1000
	maxPendingEventBytes = 2 << 20
	maxBridgeStateBytes  = 4 << 20
	pendingEventsPrefix  = `,"pending_events":[`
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
	data, err := fsq.ReadRegularNoFollowBounded(store.path, maxBridgeStateBytes)
	if errors.Is(err, os.ErrNotExist) {
		return store, nil, nil, false, nil
	}
	if err != nil && !errors.Is(err, fsq.ErrTooLarge) {
		return nil, nil, nil, false, fmt.Errorf("read bridge state %s; move it away to reset the bridge baseline: %w", store.path, err)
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

// fitPending applies both the independent pending budget and the combined
// checkpoint budget. An oversized baseline gets no combined trim: save refuses
// it below while the bounded pending queue stays in memory.
func (s *bridgeStateStore) fitPending(lastStates map[string]string, lastDepsSatisfied map[string]bool) error {
	base, err := json.Marshal(bridgeStateFile{
		Version: bridgeStateVersion, Identity: s.identity,
		LastStates: maps.Clone(lastStates), LastDepsSatisfied: maps.Clone(lastDepsSatisfied),
		DroppedEvents: s.dropped + len(s.pending),
	})
	if err != nil {
		return err
	}
	available := maxPendingEventBytes
	if remaining := maxBridgeStateBytes - 1 - len(base); remaining >= 0 && remaining < available {
		available = remaining
	}
	encoded := make([][]byte, len(s.pending))
	for i, event := range s.pending {
		encoded[i], err = json.Marshal(event)
		if err != nil {
			return err
		}
	}
	kept := make([]BridgeEvent, 0, len(s.pending))
	keptEncoded := make([][]byte, 0, len(s.pending))
	used := 0
	for i, event := range s.pending {
		if len(encoded[i]) > available {
			s.dropped++
			continue
		}
		kept = append(kept, event)
		keptEncoded = append(keptEncoded, encoded[i])
		used += len(encoded[i])
	}
	if len(kept) > 0 {
		used += len(pendingEventsPrefix) + len(kept) // closing bracket and commas
	}
	for used > available && len(kept) > 0 {
		if len(kept) == 1 {
			used = 0
		} else {
			used -= len(keptEncoded[0]) + 1
		}
		kept, keptEncoded = kept[1:], keptEncoded[1:]
		s.dropped++
	}
	s.pending = kept
	return nil
}

func (s *bridgeStateStore) save(lastStates map[string]string, lastDepsSatisfied map[string]bool) {
	if s == nil {
		return
	}
	droppedBefore := s.dropped
	if excess := len(s.pending) - maxPendingEvents; excess > 0 {
		s.pending = append([]BridgeEvent(nil), s.pending[excess:]...)
		s.dropped += excess
	}
	err := s.fitPending(lastStates, lastDepsSatisfied)
	if s.dropped > droppedBefore {
		fmt.Fprintf(os.Stderr, "amq swarm bridge: %d task notices were dropped while delivery was failing: check the task list\n", s.dropped)
	}
	if !s.writable {
		return
	}
	failedBefore := s.dirty
	s.dirty = true
	var data []byte
	if err == nil {
		data, err = json.Marshal(bridgeStateFile{
			Version: bridgeStateVersion, Identity: s.identity,
			LastStates: maps.Clone(lastStates), LastDepsSatisfied: maps.Clone(lastDepsSatisfied),
			PendingEvents: s.pending, DroppedEvents: s.dropped,
		})
	}
	if err == nil && len(data)+1 > maxBridgeStateBytes {
		outcome := "old checkpoint preserved"
		if _, statErr := os.Stat(s.path); errors.Is(statErr, os.ErrNotExist) {
			outcome = "no checkpoint written"
		}
		err = fmt.Errorf("checkpoint is %d bytes, over the %d-byte limit; %s", len(data)+1, maxBridgeStateBytes, outcome)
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

// Catch-up is best effort. A stop after delivery and before the checkpoint
// save can replay that notice from the previous readable checkpoint on restart.
// Pending events keep their count and byte caps; overflow is dropped oldest
// first and summarized. Two bridges with one identity can also duplicate notices.
//
// SHORTCUT: rename keeps the file valid but does not prevent those duplicates.
// If prevention becomes necessary, use the self-upgrade process lock keyed by
// the identity digest, not the PID.
func (s *bridgeStateStore) saveAfterPoll(changed bool, lastStates map[string]string, lastDepsSatisfied map[string]bool) {
	if changed || s != nil && s.dirty {
		s.save(lastStates, lastDepsSatisfied)
	}
}
