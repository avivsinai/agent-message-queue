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

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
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
	// Retired reserves a fork's former name without exposing it as a live slot.
	Retired bool   `json:"retired,omitempty"`
	Version int    `json:"version"`
	Env     string `json:"env"`
	Control string `json:"control"`
}

func validate(s Slot) error {
	for _, path := range []string{s.Root, s.Workspace, s.Control} {
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil || resolved != path {
			return errors.New("SLOT_INVALID: root, workspace and control must be existing canonical paths")
		}
	}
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

func readIndex(env string) (indexEntry, error) {
	raw, present, err := ReadIndex(env)
	if !present {
		if err != nil {
			return indexEntry{}, err
		}
		return indexEntry{}, os.ErrNotExist
	}
	if err != nil {
		return indexEntry{}, err
	}
	var entry indexEntry
	if err := decode(raw, &entry); err != nil || entry.Version != 1 || entry.Env != env || !filepath.IsAbs(entry.Control) {
		return indexEntry{}, errors.New("SLOT_INVALID: index does not match environment")
	}
	return entry, nil
}

// Load resolves the index and verifies both the binding and root identity.
func Load(env string) (Slot, error) {
	entry, err := readIndex(env)
	if err != nil {
		return Slot{}, err
	}
	if entry.Retired {
		return Slot{}, zaptx.ErrSuperseded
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
	dir, exists, err := slotsDir()
	if err != nil {
		return nil, err
	}
	if !exists {
		return []Slot{}, nil
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return []Slot{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := []Slot{}
	for _, entry := range entries {
		if entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		env, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || fsq.ValidateHandle(env) != nil {
			return nil, errors.New("SLOT_INVALID: unexpected index filename")
		}
		s, err := Load(env)
		if errors.Is(err, zaptx.ErrSuperseded) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Env < out[j].Env })
	return out, nil
}

func publishIndex(env, control string, retired bool) error {
	entry, err := json.Marshal(indexEntry{Version: 1, Env: env, Control: control, Retired: retired})
	if err != nil {
		return err
	}
	return writeIndex(env, entry)
}

// Add writes the slot before the binding commit and its index afterward,
// under the environment and gate control locks. A queue that is already bound
// keeps its durable identity, not the fresh CLI-generated incarnation.
func Add(s Slot) error {
	if err := validate(s); err != nil {
		return err
	}
	return Lock(s.Env, func() error {
		if _, err := readIndex(s.Env); err == nil {
			return ErrExists
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		raw, err := json.Marshal(s)
		if err != nil {
			return err
		}
		prepare := func(m zapgate.Marker) error {
			if m.RootPath != s.Root || m.RootToken != s.RootIdentity || m.Control != s.Control {
				return errors.New("SLOT_INVALID: canonical gate and slot records disagree")
			}
			_, err := fsq.WriteStateFile(s.Control, SlotFilename, raw, 0600)
			return err
		}
		err = zapgate.SlotAddWithPublication(s.Root, s.Control, s.Env, s.Incarnation, &zapgate.SlotPublication{
			Prepare: prepare,
			Publish: func(zapgate.Marker) error { return publishIndex(s.Env, s.Control, false) },
		})
		if errors.Is(err, zapgate.ErrNotFamilyBase) {
			base, baseErr := zapgate.FamilyBase(s.Root)
			if baseErr != nil {
				return err
			}
			s.Root = base
			return fmt.Errorf("%w; run %s", err, addCommand(s))
		}
		if errors.Is(err, zapgate.ErrControlBound) {
			return fmt.Errorf("%w: control folder %s already has a gate that this queue is not bound to; choose a new folder for --control", err, hookfile.ShellQuote(s.Control))
		}
		if !errors.Is(err, zapgate.ErrAlreadyBound) {
			return err
		}
		return resumeRegistration(s, err)
	})
}

// resumeRegistration registers a queue that keeps its binding: after an
// interrupted Add, which left its slot record, or after Remove, which deleted
// that record. The binding, the gate and the transaction history stay as they
// are, so the slot keeps its incarnation and its epoch. The caller holds the
// environment lock; every fact is checked again under the control lock.
func resumeRegistration(s Slot, bound error) error {
	refuse := func(format string, args ...any) error {
		return fmt.Errorf("%w: "+format, append([]any{bound}, args...)...)
	}
	_, marker, err := zapgate.Status(s.Root)
	if err != nil {
		return err
	}
	registered := s
	registered.Env, registered.Control = marker.Env, marker.Control
	if marker.Control != s.Control {
		return refuse("the queue belongs to the control folder %s; run %s", hookfile.ShellQuote(marker.Control), addCommand(registered))
	}
	if marker.Env != s.Env {
		return refuse("the queue has the name %s, not %s; run %s", marker.Env, s.Env, addCommand(registered))
	}
	return lock.WithExclusiveFileLock(filepath.Join(s.Control, zapgate.ControlLockName), func() error {
		g, current, err := zapgate.Status(s.Root)
		if err != nil {
			return err
		}
		if current != marker || !fsq.SamePersistedTreeIdentity(marker.RootToken, s.RootIdentity) {
			return refuse("the binding changed during the registration; run the command again")
		}
		record := filepath.Join(s.Control, SlotFilename)
		stored, err := loadControl(s.Control)
		switch {
		case errors.Is(err, os.ErrNotExist):
			if g.State != zapgate.StateOpen {
				return refuse("the queue is not open (%s, %s); %s", g.State, g.Reason, reopenStep(marker, g))
			}
			history, err := zaptx.Observe(marker, g)
			if err != nil {
				return fmt.Errorf("SLOT_INVALID: the slot record is missing and a transaction is in flight or its journal is unreadable: %w", err)
			}
			if history.LastPeer != "" && history.LastPeer != s.PeerHostID {
				registered.PeerHostID = history.LastPeer
				return refuse("the queue moved with the host %s, not %s; run %s", history.LastPeer, s.PeerHostID, addCommand(registered))
			}
			s.Incarnation = marker.Incarnation
			raw, err := json.Marshal(s)
			if err != nil {
				return err
			}
			if _, err := fsq.WriteStateFile(s.Control, SlotFilename, raw, 0600); err != nil {
				return err
			}
		case err != nil || stored.Incarnation != marker.Incarnation || stored.Env != s.Env || stored.Root != s.Root || stored.Control != s.Control:
			return refuse("the slot record %s does not match this queue; move it away, then run slot add again", hookfile.ShellQuote(record))
		case stored.Workspace != s.Workspace:
			return refuse("the interrupted registration has the workspace %s; run %s", hookfile.ShellQuote(stored.Workspace), addCommand(stored))
		case stored.PeerHostID != s.PeerHostID:
			return refuse("the interrupted registration has the peer %s; run %s", stored.PeerHostID, addCommand(stored))
		}
		return publishIndex(s.Env, s.Control, false)
	})
}

// addCommand is the complete slot add command for s, as a shell reads it.
func addCommand(s Slot) string {
	return fmt.Sprintf("amq-zap slot add %s --root %s --workspace %s --control %s --peer %s", s.Env,
		hookfile.ShellQuote(s.Root), hookfile.ShellQuote(s.Workspace), hookfile.ShellQuote(s.Control), s.PeerHostID)
}

// reopenStep names the step that lets slot add register a closed queue. Resume
// opens only a manual pause without an offline stage. Each other closed gate
// belongs to a transfer or a recovery. The commands that finish those need the
// slot record, and slot add accepts a kept record while the gate is closed.
func reopenStep(m zapgate.Marker, g zapgate.Gate) string {
	root := hookfile.ShellQuote(m.RootPath)
	resume := "run amq-zap resume --root " + root + ", then run slot add again"
	stage, err := zapgate.ReadStage(m, g)
	switch {
	case err == nil && stage != nil:
		return fmt.Sprintf("it holds an imported offline copy; to delete that copy, run amq-zap root discard --root %s --digest %s; then %s", root, stage.Digest, resume)
	case err == nil && g.Reason == zapgate.ReasonManualPause:
		return resume
	}
	return fmt.Sprintf("the slot record %s is missing, and slot add writes a new one only for an open queue; put the record back from a copy, then run slot add again; to see the state, run amq-zap status --root %s", hookfile.ShellQuote(filepath.Join(m.Control, SlotFilename)), root)
}

// Remove removes only the registry records. The root and gate history stay.
func Remove(env string) error {
	return Lock(env, func() error {
		s, err := Load(env)
		if err != nil {
			return err
		}
		return lock.WithExclusiveFileLock(filepath.Join(s.Control, zapgate.ControlLockName), func() error {
			current, err := loadControl(s.Control)
			if err != nil || current != s {
				return errors.New("SLOT_INVALID: slot changed during removal")
			}
			entry, err := readIndex(env)
			if err != nil || entry.Control != s.Control {
				return errors.New("SLOT_INVALID: index changed during removal")
			}
			g, marker, err := zapgate.Status(s.Root)
			if err != nil {
				return err
			}
			if g.State != zapgate.StateOpen {
				return errors.New("SLOT_NOT_REMOVABLE: gate must be open")
			}
			if _, err := zaptx.Observe(marker, g); err != nil {
				return fmt.Errorf("SLOT_NOT_REMOVABLE: a transaction is in flight or its journal is unreadable: %w", err)
			}
			if err := removeIndex(env); err != nil {
				return err
			}
			index, err := slotIndex(env)
			if err != nil {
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
	})
}
