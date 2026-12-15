package board

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"reflect"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/ownerproof"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

const (
	ownerInstructionStateSchema   = 2
	ownerInstructionStateLimit    = 16 << 20
	ownerInstructionStateFile     = "owner-instructions.json"
	ownerInstructionRevisionFile  = "owner-instructions-revision.json"
	ownerInstructionRevisionLimit = 128
)

// ownerInstructionState is owner-only publication data. The shared snapshot
// and journal never contain these rows. Generation matching prevents a crash
// between the sidecar and snapshot writes from attaching stale instructions.
// Revision matching also covers quiet updates within one generation.
type ownerInstructionState struct {
	Schema       int                `json:"schema"`
	Generation   uint64             `json:"generation"`
	Revision     string             `json:"revision"`
	Read         bool               `json:"read"`
	Instructions []OwnerInstruction `json:"instructions"`
	Roots        []string           `json:"roots,omitempty"`
}

func readOwnerInstructionRevision(dir string) (string, error) {
	data, err := fsq.ReadRegularNoFollowBounded(filepath.Join(dir, ownerInstructionRevisionFile), ownerInstructionRevisionLimit)
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	revision := string(bytes.TrimSpace(data))
	decoded, err := hex.DecodeString(revision)
	if err != nil || len(decoded) != 16 {
		return "", errors.New("invalid owner instruction revision")
	}
	return revision, nil
}

// OwnerInstructionStateRevision is the independent freshness identity of the
// owner-only sidecar. Non-owner readers neither attach rows nor probe it.
func (s Store) OwnerInstructionStateRevision() (string, error) {
	if ownerproof.GuardWrite(s.BaseRoot, thread.HumanHandle) != nil {
		return "", nil
	}
	return readOwnerInstructionRevision(s.Dir)
}

// publishOwnerInstructions writes the owner state for state.Generation. Only
// an owner-proof writer can read instructions, so only it writes them. The
// revision changes before the sidecar. A failed sidecar write therefore leaves
// the old document ineligible instead of resurrecting its rows.
func (s Store) publishOwnerInstructions(state *Snapshot) error {
	if ownerproof.GuardWrite(s.BaseRoot, thread.HumanHandle) != nil {
		return nil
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
		current, _ := fsq.ReadRegularNoFollowBounded(filepath.Join(s.Dir, ownerInstructionStateFile), ownerInstructionStateLimit)
		var previous ownerInstructionState
		if json.Unmarshal(current, &previous) == nil && previous.Schema == doc.Schema && previous.Generation == doc.Generation &&
			previous.Read == doc.Read && reflect.DeepEqual(previous.Instructions, doc.Instructions) && reflect.DeepEqual(previous.Roots, doc.Roots) {
			return nil
		}
		random := make([]byte, 16)
		if _, err := rand.Read(random); err != nil {
			return err
		}
		doc.Revision = hex.EncodeToString(random)
		data, err := json.Marshal(doc)
		if err != nil || len(data) > ownerInstructionStateLimit {
			log.Printf("amq-board: owner instruction state unavailable")
			return errors.New("owner instruction state unavailable")
		}
		if _, err := s.writeFile(ownerInstructionRevisionFile, []byte(doc.Revision+"\n"), 0o600); err != nil {
			log.Printf("amq-board: owner instruction state unavailable")
			return err
		}
		if _, err := s.writeFile(ownerInstructionStateFile, data, 0o600); err != nil {
			log.Printf("amq-board: owner instruction state unavailable")
			return err
		}
		return nil
	}
	return nil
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
// process reading a snapshot written by the owner. Any unavailable, corrupt,
// generation-mismatched, or revision-mismatched state remains unavailable.
func (s Store) attachOwnerInstructions(state *Snapshot) {
	clearOwnerInstructions(state)
	if ownerproof.GuardWrite(s.BaseRoot, thread.HumanHandle) != nil {
		return
	}
	revision, err := readOwnerInstructionRevision(s.Dir)
	if err != nil || revision == "" {
		return
	}
	data, err := fsq.ReadRegularNoFollowBounded(filepath.Join(s.Dir, ownerInstructionStateFile), ownerInstructionStateLimit)
	if err != nil {
		return
	}
	var doc ownerInstructionState
	if json.Unmarshal(data, &doc) != nil || doc.Schema != ownerInstructionStateSchema ||
		doc.Generation != state.Generation || doc.Revision != revision {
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
