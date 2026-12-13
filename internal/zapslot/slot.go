// Package zapslot owns the host-local registry of transferable environments.
package zapslot

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
)

const SlotFilename = "slot.json"

var (
	ErrExists = errors.New("SLOT_EXISTS: environment is already registered on this host")
	ErrMoved  = errors.New("SLOT_MOVED: registered root identity does not match")
)

type Slot struct {
	Version      int       `json:"version"`
	Env          string    `json:"env"`
	Root         string    `json:"root"`
	RootIdentity string    `json:"root_identity"`
	Workspace    string    `json:"workspace"`
	Control      string    `json:"control"`
	PeerHostID   string    `json:"peer_host_id"`
	Incarnation  string    `json:"incarnation"`
	Created      time.Time `json:"created"`
}

type indexEntry struct {
	Version int    `json:"version"`
	Env     string `json:"env"`
	Control string `json:"control"`
}

func validate(s Slot) error {
	if s.Version != 1 || fsq.ValidateHandle(s.Env) != nil || !filepath.IsAbs(s.Root) ||
		s.RootIdentity == "" || !filepath.IsAbs(s.Workspace) || !filepath.IsAbs(s.Control) ||
		bridge.ValidateHost(s.PeerHostID) != nil || len(s.Incarnation) != 32 ||
		strings.Trim(s.Incarnation, "0123456789abcdef") != "" || s.Created.IsZero() {
		return fmt.Errorf("SLOT_INVALID: version=%d env=%q root=%q identity=%t workspace=%q control=%q peer=%q incarnation=%q created=%v",
			s.Version, s.Env, s.Root, s.RootIdentity != "", s.Workspace, s.Control, s.PeerHostID, s.Incarnation, s.Created)
	}
	return nil
}

func decode(data []byte, value any) error {
	if format.RejectDuplicateJSONKeysFold(data, "") != nil {
		return errors.New("SLOT_INVALID: duplicate JSON key")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if dec.Decode(value) != nil {
		return errors.New("SLOT_INVALID: malformed JSON")
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("SLOT_INVALID: trailing JSON value")
	}
	return nil
}

func readIndex(env string) (indexEntry, string, error) {
	path, err := amqhome.ZapSlotIndex(env)
	if err != nil {
		return indexEntry{}, "", err
	}
	raw, err := fsq.ReadRegularNoFollowBounded(path, 64*1024)
	if err != nil {
		return indexEntry{}, path, err
	}
	var entry indexEntry
	if err := decode(raw, &entry); err != nil || entry.Version != 1 || entry.Env != env || !filepath.IsAbs(entry.Control) {
		return indexEntry{}, path, errors.New("SLOT_INVALID: index does not match environment")
	}
	return entry, path, nil
}

// Load resolves the index and verifies both the binding and root identity.
func Load(env string) (Slot, error) {
	entry, _, err := readIndex(env)
	if err != nil {
		return Slot{}, err
	}
	s, err := loadControl(entry.Control)
	if err != nil {
		return Slot{}, err
	}
	if s.Env != env || s.Control != entry.Control {
		return Slot{}, errors.New("SLOT_INVALID: index and slot disagree")
	}
	identity, err := fsq.StableTreeIdentity(s.Root)
	if err != nil {
		return Slot{}, err
	}
	if !fsq.SamePersistedTreeIdentity(identity, s.RootIdentity) {
		return Slot{}, ErrMoved
	}
	_, marker, err := zapgate.Status(s.Root)
	if err != nil {
		return Slot{}, err
	}
	if marker.Control != s.Control || marker.Env != s.Env || marker.Incarnation != s.Incarnation {
		return Slot{}, errors.New("SLOT_INVALID: slot and gate binding disagree")
	}
	return s, nil
}

func loadControl(control string) (Slot, error) {
	raw, err := fsq.ReadRegularNoFollowBounded(filepath.Join(control, SlotFilename), 64*1024)
	if err != nil {
		return Slot{}, err
	}
	var s Slot
	if err := decode(raw, &s); err != nil || validate(s) != nil {
		return Slot{}, errors.New("SLOT_INVALID: malformed slot record")
	}
	return s, nil
}

// List returns registered environments in stable name order.
func List() ([]Slot, error) {
	dir, err := amqhome.Dir()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(filepath.Join(dir, "zap", "slots"))
	if errors.Is(err, os.ErrNotExist) {
		return []Slot{}, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Slot
	for _, entry := range entries {
		env, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || fsq.ValidateHandle(env) != nil {
			return nil, errors.New("SLOT_INVALID: unexpected index filename")
		}
		s, err := Load(env)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Env < out[j].Env })
	return out, nil
}

// Add writes the slot and its index. zapgate owns the control lock during
// registration; this package owns the new registry records.
func Add(s Slot) error {
	if err := validate(s); err != nil {
		return err
	}
	if _, _, err := readIndex(s.Env); err == nil {
		return ErrExists
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := zapgate.SlotAdd(s.Root, s.Control, s.Env, s.Incarnation); err != nil {
		return err
	}
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if _, err := fsq.WriteFileAtomicFollowLinks(s.Control, SlotFilename, raw, 0600); err != nil {
		return err
	}
	index, err := amqhome.ZapSlotIndex(s.Env)
	if err != nil {
		return err
	}
	entry, err := json.Marshal(indexEntry{Version: 1, Env: s.Env, Control: s.Control})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(index), 0700); err != nil {
		return err
	}
	created, err := fsq.CreateNewFileIf(index, entry, 0600, func() error {
		if _, _, err := readIndex(s.Env); errors.Is(err, os.ErrNotExist) {
			return nil
		} else {
			return err
		}
	})
	if err != nil {
		return err
	}
	if !created {
		return ErrExists
	}
	return nil
}

// Remove removes only the registry records. The root and gate history stay.
func Remove(env string) error {
	s, err := Load(env)
	if err != nil {
		return err
	}
	return lock.WithExclusiveFileLock(filepath.Join(s.Control, zapgate.ControlLockName), func() error {
		g, _, err := zapgate.Status(s.Root)
		if err != nil {
			return err
		}
		if g.State != zapgate.StateOpen {
			return errors.New("SLOT_NOT_REMOVABLE: gate must be open")
		}
		entries, err := os.ReadDir(filepath.Join(s.Control, "tx"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		for _, entry := range entries {
			tx, ok := strings.CutSuffix(entry.Name(), ".jsonl")
			if !ok {
				return errors.New("SLOT_NOT_REMOVABLE: unexpected transaction record")
			}
			r, err := zaptx.Read(s.Control, tx)
			if err != nil || r.Next != "none" {
				return errors.New("SLOT_NOT_REMOVABLE: a transaction is in flight or its journal is unreadable")
			}
		}
		index, err := amqhome.ZapSlotIndex(env)
		if err != nil {
			return err
		}
		if err := os.Remove(index); err != nil {
			return err
		}
		if err := fsq.SyncDir(filepath.Dir(index)); err != nil {
			return err
		}
		if err := os.Remove(filepath.Join(s.Control, SlotFilename)); err != nil {
			return err
		}
		return fsq.SyncDir(s.Control)
	})
}
