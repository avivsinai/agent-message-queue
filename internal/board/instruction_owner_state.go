package board

import (
	"bytes"
	"encoding/json"
	"log"
	"path/filepath"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/ownerproof"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

const (
	ownerInstructionStateSchema = 1
	ownerInstructionStateLimit  = 16 << 20
	ownerInstructionStateFile   = "owner-instructions.json"
)

// ownerInstructionState is owner-only publication data. The shared snapshot
// and journal never contain these rows. Generation matching prevents a crash
// between the sidecar and snapshot writes from attaching stale instructions.
type ownerInstructionState struct {
	Schema       int                `json:"schema"`
	Generation   uint64             `json:"generation"`
	Read         bool               `json:"read"`
	Instructions []OwnerInstruction `json:"instructions"`
	Roots        []string           `json:"roots,omitempty"`
}

// publishOwnerInstructions writes the owner state for state.Generation. Only an
// owner-proof writer can read instructions, so only it writes them; a
// non-owner pass leaves the owner state alone, and a new generation it
// publishes no longer matches that state.
func (s Store) publishOwnerInstructions(state *Snapshot) {
	if ownerproof.GuardWrite(s.BaseRoot, thread.HumanHandle) != nil {
		return
	}
	for _, named := range state.Input.Results {
		if named.Name != "amq" {
			continue
		}
		doc := ownerInstructionState{Schema: ownerInstructionStateSchema, Generation: state.Generation,
			Read: named.Result.InstructionsRead, Instructions: named.Result.Instructions}
		if doc.Read {
			doc.Roots = make([]string, len(doc.Instructions))
			for i := range doc.Instructions {
				doc.Roots[i] = doc.Instructions[i].Root
			}
		} else {
			doc.Instructions = nil
		}
		data, err := json.Marshal(doc)
		if err != nil || len(data) > ownerInstructionStateLimit {
			log.Printf("amq-board: owner instruction state unavailable")
			return
		}
		current, err := fsq.ReadRegularNoFollowBounded(filepath.Join(s.Dir, ownerInstructionStateFile), ownerInstructionStateLimit)
		if err == nil && bytes.Equal(current, data) {
			return
		}
		if _, err := s.writeFile(ownerInstructionStateFile, data, 0o600); err != nil {
			log.Printf("amq-board: owner instruction state unavailable")
		}
		return
	}
}

func clearOwnerInstructions(state *Snapshot) {
	for i := range state.Input.Results {
		if state.Input.Results[i].Name == "amq" {
			state.Input.Results[i].Result.Instructions = nil
			state.Input.Results[i].Result.InstructionsRead = false
		}
	}
}

// attachOwnerInstructions authenticates every reader, including a non-owner
// process reading a snapshot written by the owner. Any unavailable, corrupt or
// generation-mismatched sidecar keeps the existing not-read state.
func (s Store) attachOwnerInstructions(state *Snapshot) {
	clearOwnerInstructions(state)
	if ownerproof.GuardWrite(s.BaseRoot, thread.HumanHandle) != nil {
		return
	}
	data, err := fsq.ReadRegularNoFollowBounded(filepath.Join(s.Dir, ownerInstructionStateFile), ownerInstructionStateLimit)
	if err != nil {
		return
	}
	var doc ownerInstructionState
	if json.Unmarshal(data, &doc) != nil || doc.Schema != ownerInstructionStateSchema || doc.Generation != state.Generation {
		return
	}
	for i := range state.Input.Results {
		if state.Input.Results[i].Name != "amq" {
			continue
		}
		state.Input.Results[i].Result.InstructionsRead = doc.Read
		if !doc.Read {
			return
		}
		rows := doc.Instructions
		for row := range rows {
			if row < len(doc.Roots) {
				rows[row].Root = doc.Roots[row]
			}
		}
		state.Input.Results[i].Result.Instructions = rows
		return
	}
}
