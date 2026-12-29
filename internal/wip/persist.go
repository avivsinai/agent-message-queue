package wip

import (
	"encoding/json"
	"fmt"
)

// CheckpointRelPath is the queue-relative location where amq-board persists
// dynamic WIP controller state and the latest admission decision atomically.
const CheckpointRelPath = "extensions/board/wip-state.json"

// Checkpoint is the versioned JSON payload written atomically to wip-state.json.
// Keeping both State (for amq-board's next Step) and Decision (for amq dispatch's
// Admit) in one ~2 KB file lets dispatch read learned limits without importing
// internal/board or scanning history.
type Checkpoint struct {
	Version  int      `json:"version"`
	State    State    `json:"state"`
	Decision Decision `json:"decision"`
}

// MarshalCheckpoint encodes Checkpoint deterministically as JSON.
func MarshalCheckpoint(c Checkpoint) ([]byte, error) {
	if c.Version == 0 {
		c.Version = StateVersion
	}
	if c.State.Version == 0 {
		c.State.Version = StateVersion
	}
	if c.Decision.Version == 0 {
		c.Decision.Version = StateVersion
	}
	return json.Marshal(c)
}

// UnmarshalCheckpoint decodes a persisted Checkpoint and validates its version.
func UnmarshalCheckpoint(data []byte) (Checkpoint, error) {
	var c Checkpoint
	if err := json.Unmarshal(data, &c); err != nil {
		return Checkpoint{}, fmt.Errorf("unmarshal wip checkpoint: %w", err)
	}
	if c.Version != StateVersion {
		return Checkpoint{}, fmt.Errorf("unsupported wip checkpoint version %d (want %d)", c.Version, StateVersion)
	}
	c.State = c.State.Clone()
	return c, nil
}
