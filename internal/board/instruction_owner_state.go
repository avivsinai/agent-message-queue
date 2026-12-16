package board

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/ownerproof"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

const (
	ownerInstructionStateSchema = 2
	ownerInstructionStateLimit  = 16 << 20
	// OwnerInstructionStateLimit is the owner sidecar bound readers budget history against.
	OwnerInstructionStateLimit    = ownerInstructionStateLimit
	ownerInstructionStateFile     = "owner-instructions.json"
	ownerInstructionRevisionFile  = "owner-instructions-revision.json"
	ownerInstructionRevisionLimit = 128
)

// ownerInstructionState is owner-only publication data. The shared snapshot
// and journal never contain these rows. Generation matching prevents a crash
// between the sidecar and snapshot writes from attaching stale instructions.
// Revision matching also covers quiet updates within one generation.
type ownerInstructionState struct {
	Schema         int                `json:"schema"`
	Generation     uint64             `json:"generation"`
	Revision       string             `json:"revision"`
	Read           bool               `json:"read"`
	Truncated      int                `json:"truncated,omitempty"`
	HistoryUnread  bool               `json:"history_unread,omitempty"`
	Instructions   []OwnerInstruction `json:"instructions"`
	Unrecorded     []OwnerCapture     `json:"unrecorded,omitempty"`
	UnrecordedRead bool               `json:"unrecorded_read"`
	Roots          []string           `json:"roots,omitempty"`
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
	revision, err := readOwnerInstructionRevision(s.Dir)
	if err != nil || revision == "" {
		return revision, err
	}
	path := filepath.Join(s.Dir, ownerInstructionStateFile)
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return "unavailable", nil
	}
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() > ownerInstructionStateLimit {
		return "unavailable", nil
	}
	version, stable, err := fsq.LstatVersion(path, time.Now())
	if err != nil {
		return "", err
	}
	if !stable {
		data, err := fsq.ReadRegularNoFollowBounded(path, ownerInstructionStateLimit)
		if err != nil {
			return "unavailable", nil
		}
		var doc ownerInstructionState
		if json.Unmarshal(data, &doc) != nil || doc.Schema != ownerInstructionStateSchema || doc.Revision != revision {
			return "unavailable", nil
		}
		sum := sha256.Sum256(data)
		return revision + " content:" + hex.EncodeToString(sum[:]), nil
	}
	identity, err := json.Marshal(version.Fields())
	if err != nil {
		return "", err
	}
	return revision + " " + string(identity), nil
}

// publishOwnerInstructions writes the owner state for state.Generation. Only
// an owner-proof writer can read instructions, so only it writes them. A
// pending revision precedes the sidecar, and its matching revision follows
// it. Readers never cache a new revision with the previous document. A failed
// write removes the revision and leaves older rows ineligible.
func (s Store) publishOwnerInstructions(state *Snapshot) error {
	if ownerproof.GuardWrite(s.BaseRoot, thread.HumanHandle) != nil {
		return nil
	}
	for _, named := range state.Input.Results {
		if named.Name != "amq" {
			continue
		}
		doc := ownerInstructionState{Schema: ownerInstructionStateSchema, Generation: state.Generation,
			Read: named.Result.InstructionsRead, Truncated: named.Result.InstructionsTruncated, HistoryUnread: named.Result.InstructionHistoryUnread, Instructions: named.Result.Instructions,
			Unrecorded: named.Result.Unrecorded, UnrecordedRead: named.Result.UnrecordedRead}
		if doc.Read {
			doc.Roots = make([]string, len(doc.Instructions))
			for i := range doc.Instructions {
				doc.Roots[i] = doc.Instructions[i].Root
			}
		} else {
			doc.Instructions = nil
		}
		// The reader budgets instruction rows only. Capture times must never push
		// them out: keep the rows and report the capture summary as not read.
		if len(doc.Unrecorded) > 0 {
			if data, err := json.Marshal(doc); err == nil && len(data)+32 > ownerInstructionStateLimit {
				doc.Unrecorded, doc.UnrecordedRead = nil, false
			}
		}
		current, _ := fsq.ReadRegularNoFollowBounded(filepath.Join(s.Dir, ownerInstructionStateFile), ownerInstructionStateLimit)
		var previous ownerInstructionState
		if revision, err := readOwnerInstructionRevision(s.Dir); err == nil && revision != "" && json.Unmarshal(current, &previous) == nil && previous.Revision == revision {
			doc.Revision = revision
			if same, err := json.Marshal(doc); err == nil && bytes.Equal(same, current) {
				return nil
			}
		}
		newRevision := func() (string, error) {
			random := make([]byte, 16)
			if _, err := rand.Read(random); err != nil {
				return "", err
			}
			return hex.EncodeToString(random), nil
		}
		pending, err := newRevision()
		if err != nil {
			return err
		}
		doc.Revision, err = newRevision()
		if err != nil {
			return err
		}
		data, err := json.Marshal(doc)
		if err != nil || len(data) > ownerInstructionStateLimit {
			return s.ownerInstructionStateWriteError(errors.New("owner instruction state unavailable"))
		}
		if _, err := s.writeFile(ownerInstructionRevisionFile, []byte(pending+"\n"), 0o600); err != nil {
			return s.ownerInstructionStateWriteError(err)
		}
		if _, err := s.writeFile(ownerInstructionStateFile, data, 0o600); err != nil {
			return s.ownerInstructionStateWriteError(err)
		}
		if _, err := s.writeFile(ownerInstructionRevisionFile, []byte(doc.Revision+"\n"), 0o600); err != nil {
			return s.ownerInstructionStateWriteError(err)
		}
		return nil
	}
	return nil
}

func (s Store) ownerInstructionStateWriteError(err error) error {
	log.Printf("amq-board: owner instruction state unavailable")
	_ = os.Remove(filepath.Join(s.Dir, ownerInstructionRevisionFile))
	return err
}

func clearOwnerInstructions(state *Snapshot) {
	for i := range state.Input.Results {
		if state.Input.Results[i].Name == "amq" {
			state.Input.Results[i].Result.Instructions = nil
			state.Input.Results[i].Result.Unrecorded = nil
			state.Input.Results[i].Result.UnrecordedRead = false
			state.Input.Results[i].Result.InstructionsRead = false
			state.Input.Results[i].Result.InstructionsTruncated = 0
			state.Input.Results[i].Result.InstructionHistoryUnread = false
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
		state.Input.Results[i].Result.Unrecorded = doc.Unrecorded
		state.Input.Results[i].Result.UnrecordedRead = doc.UnrecordedRead
		state.Input.Results[i].Result.InstructionsRead = doc.Read
		state.Input.Results[i].Result.InstructionsTruncated = doc.Truncated
		state.Input.Results[i].Result.InstructionHistoryUnread = doc.HistoryUnread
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
