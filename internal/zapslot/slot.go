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
	"syscall"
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

	errBadRecord  = errors.New("SLOT_INVALID: malformed slot record")
	errUnfinished = errors.New("SLOT_INVALID: the recovery of this queue did not finish")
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
	if err := requireCanonical("control folder", s.Control); err != nil {
		return err
	}
	return validateNew(s)
}

// Steps that more than one refusal names.
const (
	correctIt = "correct that"
	fromCopy  = "from a copy made after the last transfer or recovery"
)

// folderError says why a registered folder cannot be used, and names the step.
type folderError struct{ cause, step string }

func (e *folderError) Error() string { return "SLOT_INVALID: " + e.cause }

func requireCanonical(name, path string) error {
	const noLink = "put the folder itself at that path, without a link"
	folder := name + " " + hookfile.ShellQuote(path)
	resolved, err := filepath.EvalSymlinks(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if _, err := os.Lstat(path); err == nil {
			return &folderError{"the " + folder + " is a link to a missing folder", noLink}
		}
		return &folderError{"the " + folder + " is missing", "put that folder back"}
	case err != nil:
		return &folderError{fmt.Sprintf("the %s cannot be read: %v", name, err), correctIt}
	case resolved != path:
		return &folderError{fmt.Sprintf("the path of the %s goes through a link to %s", folder, hookfile.ShellQuote(resolved)), noLink}
	}
	return nil
}

// validateNew accepts a control folder that does not exist yet.
func validateNew(s Slot) error {
	if err := requireCanonical("queue folder", s.Root); err != nil {
		return err
	}
	if err := requireCanonical("workspace", s.Workspace); err != nil {
		return err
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
		return Slot{}, fmt.Errorf("SLOT_INVALID: the slot record %s is for the name %s and the control folder %s",
			hookfile.ShellQuote(filepath.Join(entry.Control, SlotFilename)), s.Env, hookfile.ShellQuote(s.Control))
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
		return Slot{}, fmt.Errorf("SLOT_INVALID: the slot record %s does not match the binding of the queue %s",
			hookfile.ShellQuote(filepath.Join(entry.Control, SlotFilename)), hookfile.ShellQuote(s.Root))
	}
	return s, nil
}

func loadControl(control string) (Slot, error) {
	s, err := readRecord(control)
	if err != nil {
		return Slot{}, err
	}
	if err := validate(s); err != nil {
		return Slot{}, err
	}
	return s, nil
}

// readRecord reads the slot record. The folders that it names can be missing.
func readRecord(control string) (Slot, error) {
	raw, err := fsq.ReadRegularNoFollowBounded(filepath.Join(control, SlotFilename), 64*1024)
	if err != nil {
		return Slot{}, err
	}
	var s Slot
	if err := decode(raw, &s); err != nil {
		return Slot{}, errBadRecord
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
			refusal := LoadRefusal(env, err)
			// A recovery that ran during the first Load is complete now.
			if s, err = Load(env); errors.Is(err, zaptx.ErrSuperseded) {
				continue
			} else if err != nil {
				return nil, refusal
			}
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

// resolveControl returns the canonical path of a control folder that can be
// missing. It resolves the links of the part that exists and creates nothing.
func resolveControl(path string) (string, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err == nil {
		if info, err := os.Stat(resolved); err != nil {
			return "", err
		} else if !info.IsDir() {
			return "", fmt.Errorf("%s is not a folder", hookfile.ShellQuote(path))
		}
		return resolved, nil
	}
	parent := filepath.Dir(path)
	if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) || parent == path {
		return "", err
	}
	if _, err := os.Lstat(path); err == nil {
		return "", fmt.Errorf("%s is a link to a missing folder", hookfile.ShellQuote(path))
	}
	parent, err = resolveControl(parent)
	return filepath.Join(parent, filepath.Base(path)), err
}

// Add writes the slot before the binding commit and its index afterward,
// under the environment and gate control locks. A queue that is already bound
// keeps its durable identity, not the fresh CLI-generated incarnation. Add
// creates a missing control folder only for a queue without a binding, so a
// refusal does not leave an empty folder in the place of a lost one.
func Add(s Slot) error {
	control, err := resolveControl(s.Control)
	if err != nil {
		return fmt.Errorf("SLOT_INVALID: the control folder cannot be at %s: %w; choose another path for --control", hookfile.ShellQuote(s.Control), err)
	}
	s.Control = control
	if err := validateNew(s); err != nil {
		return err
	}
	// Before the environment lock, so that this refusal creates nothing.
	if err := zapgate.CheckNewControl(s.Root, s.Control); err != nil {
		return err
	}
	return Lock(s.Env, func() error {
		if entry, err := readIndex(s.Env); err == nil {
			return nameTaken(s, entry)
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

// nameTaken refuses a name that the index holds. A queue with a binding keeps
// the name of that binding, so another name is a step only without a binding.
func nameTaken(s Slot, entry indexEntry) error {
	base, err := zapgate.FamilyBase(s.Root)
	if err != nil {
		return err
	}
	marker, bound, err := zapgate.LoadMarker(base)
	if err == nil && bound {
		err = zapgate.VerifyBinding(base, marker)
	}
	if err != nil {
		return fmt.Errorf("%w: %w", ErrExists, bindingRefusal(base, marker, err))
	}
	if bound {
		return fmt.Errorf("%w: the queue %s has the name %s; %s", ErrExists, hookfile.ShellQuote(base), marker.Env, boundStep(s, marker))
	}
	if entry.Retired {
		return fmt.Errorf("%w: a fork retired the name %s; choose another NAME", ErrExists, s.Env)
	}
	_, owner, free := nameHolder(s.Env, entry)
	return fmt.Errorf("%w: the name %s belongs to %s; choose another NAME, or to free this one, %s", ErrExists, s.Env, owner, free)
}

// nameHolder describes the slot that holds env and the step that frees the
// name. The slot is empty when its records cannot be loaded.
func nameHolder(env string, entry indexEntry) (held Slot, owner, free string) {
	held, err := Load(env)
	if err != nil {
		step, cause := loadFault(env, entry.Control, err)
		free = removeCommand(env)
		if errors.Is(cause, errUnfinished) {
			free = "run the command again" // The recovery can retire the name.
		}
		return Slot{}, fmt.Sprintf("the control folder %s, whose slot cannot be loaded (%v)", hookfile.ShellQuote(entry.Control), cause),
			step + ", then " + free
	}
	return held, "the queue " + hookfile.ShellQuote(held.Root), RemoveStep(held)
}

func removeCommand(env string) string { return "run amq-zap slot remove " + env }

// RemoveStep names the step that frees the name of a registered slot. Remove
// refuses a queue that is not open.
func RemoveStep(s Slot) string {
	if g, _, err := zapgate.Status(s.Root); err == nil && g.State != zapgate.StateOpen {
		return "open that queue (amq-zap status --root " + hookfile.ShellQuote(s.Root) + " shows its state), then " + removeCommand(s.Env)
	}
	return removeCommand(s.Env)
}

// boundStep names the step for a queue that has a binding. The binding stays
// after Remove, so only its name and its control folder register the queue. A
// completed transfer fixes the peer in the same way.
func boundStep(s Slot, m zapgate.Marker) string {
	s.Root, s.Env, s.Control = m.RootPath, m.Env, m.Control
	// The recovery needs a slot record that loads.
	if _, err := loadControl(m.Control); err == nil {
		if command, _ := unfinishedRecovery(m.RootPath); command != "" {
			return "the recovery of this queue did not finish; run " + command
		}
	}
	if g, current, err := zapgate.Status(m.RootPath); err == nil {
		history, err := zaptx.Observe(current, g)
		if err == nil && history.Peer != "" && history.Peer != s.PeerHostID {
			s.PeerHostID = history.Peer
			return fmt.Sprintf("the peer stays %s, because the queue moved with that host; %s", s.PeerHostID, boundStep(s, m))
		}
	}
	control, add := hookfile.ShellQuote(m.Control), "run "+addCommand(s)
	notLoaded := func(err error) string {
		step, cause := loadFault(m.Env, m.Control, err)
		return fmt.Sprintf("its slot cannot be loaded (%v); %s, then %s", cause, step, add)
	}
	if other, ok := otherGate(m); ok {
		return fmt.Sprintf("the control folder %s now holds the gate of another queue with the name %s, and only one of the two can be registered; to register this queue, %s, then %s",
			control, other, replaceFolder(m.Env, other, m.Control), add)
	}
	if _, _, err := zapgate.Status(m.RootPath); err != nil {
		return notLoaded(err)
	}
	entry, err := readIndex(m.Env)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return add
	case err != nil:
		return fmt.Sprintf("the registration of that name cannot be read: %v", err)
	case entry.Retired:
		return "a fork of another queue retired that name, so this queue cannot be registered again on this host"
	}
	if entry.Control == m.Control {
		if _, err := Load(m.Env); err != nil {
			return notLoaded(err)
		}
	}
	held, owner, free := nameHolder(m.Env, entry)
	switch {
	case held.Root != m.RootPath:
		return fmt.Sprintf("that name now belongs to %s; to free it, %s; then %s", owner, free, add)
	case held.Workspace == s.Workspace && held.PeerHostID == s.PeerHostID:
		return fmt.Sprintf("it is registered with the control folder %s; nothing to do", control)
	}
	return fmt.Sprintf("it is registered with the workspace %s and the peer %s; to change them, %s, then %s", hookfile.ShellQuote(held.Workspace), held.PeerHostID, free, add)
}

// otherGate returns the name in a gate that took the place of the gate of m.
// An unfinished recovery also leaves another gate, and a record or a journal
// that cannot be read proves nothing. slot remove deletes the record of a queue
// and keeps its gate.
func otherGate(m zapgate.Marker) (string, bool) {
	g, err := zapgate.ReadGate(m.Control)
	if err != nil || g.Env == m.Env && g.Incarnation == m.Incarnation {
		return "", false
	}
	stored, err := readRecord(m.Control)
	if err != nil && !errors.Is(err, os.ErrNotExist) || err == nil && stored.Root == m.RootPath {
		return "", false
	}
	command, err := unfinishedRecovery(m.RootPath)
	return g.Env, command == "" && err == nil
}

// loadFault turns err, the reason that the slot env in this control folder
// cannot be loaded, into the step that corrects it and the cause as the user
// sees it. The step replaces the control folder, which holds the live journal,
// only on proof that the folder belongs to another slot. The caller does not
// hold the control lock.
func loadFault(env, control string, err error) (step string, cause error) {
	const putBack = "put it back " + fromCopy
	folder, record := hookfile.ShellQuote(control), hookfile.ShellQuote(filepath.Join(control, SlotFilename))
	var bad *folderError
	if errors.As(requireCanonical("control folder", control), &bad) {
		if _, err := os.Lstat(control); errors.Is(err, os.ErrNotExist) {
			return putBack, bad
		}
		return bad.step, bad
	}
	g, gateErr := zapgate.ReadGate(control)
	s, recordErr := loadControl(control)
	otherQueue := fmt.Errorf("SLOT_INVALID: the control folder %s now holds the gate of another queue with the name %s", folder, g.Env)
	var unreadable *os.PathError
	switch {
	case errors.Is(gateErr, os.ErrNotExist):
		return putBack, fmt.Errorf("SLOT_INVALID: the control folder %s has no gate file", folder)
	case errors.As(gateErr, &unreadable):
		return correctIt, err
	case gateErr != nil:
		return putBack, fmt.Errorf("SLOT_INVALID: the gate file %s is damaged", hookfile.ShellQuote(filepath.Join(control, zapgate.GateName)))
	case errors.As(recordErr, &bad):
		// amq-zap reclaim needs these folders too, so they come first.
		return bad.step, bad
	case errors.Is(recordErr, errBadRecord):
		return putBack, fmt.Errorf("SLOT_INVALID: the slot record %s is damaged", record)
	case errors.Is(recordErr, os.ErrNotExist) && errors.Is(err, os.ErrNotExist):
		// Both names of an unfinished fork have this folder in the index.
		if entry, err := readIndex(g.Env); g.Env != env && (err != nil || entry.Control != control) {
			return replaceFolder(env, g.Env, control), otherQueue
		}
		return putBack, fmt.Errorf("SLOT_INVALID: the slot record %s is missing", record)
	case recordErr != nil:
		return correctIt, err
	case errors.Is(err, ErrMoved):
		return "put the registered queue folder back at " + hookfile.ShellQuote(s.Root), err
	case errors.Is(err, zapgate.ErrNotBound):
		return putBack, fmt.Errorf("SLOT_INVALID: the binding file %s is missing", hookfile.ShellQuote(zapgate.BindingPath(s.Root)))
	}
	command, recoveryErr := unfinishedRecovery(s.Root)
	switch {
	case command != "":
		return "run " + command, errUnfinished
	case errors.Is(recoveryErr, lock.ErrStopped):
		return "wait until that command ends", fmt.Errorf("SLOT_INVALID: another command uses the control folder %s", folder)
	case errors.As(recoveryErr, &unreadable):
		return correctIt, recoveryErr
	case recoveryErr == nil && g.Env != env:
		return replaceFolder(env, g.Env, control), otherQueue
	}
	return correctIt, err
}

// replaceFolder is the step for a control folder that is not the one of env.
// A slot that uses the folder, with the name in holder, is removed first.
func replaceFolder(env, holder, control string) string {
	free := ""
	if entry, err := readIndex(holder); holder != env && err == nil && entry.Control == control {
		_, _, free = nameHolder(holder, entry)
		free += ", "
	}
	return free + "move the control folder " + hookfile.ShellQuote(control) + " away and keep it, put the folder of this queue back " + fromCopy
}

// unfinishedRecovery returns the command that completes a reclaim or a fork
// that the journal of the queue holds and its gate does not. An error means
// that this is not known.
func unfinishedRecovery(root string) (command string, err error) {
	// A command holds this lock for a few file writes.
	deadline := time.Now().Add(time.Second)
	stopped := func() bool { return time.Now().After(deadline) }
	err = zaptx.TryReclaimControl(root, stopped, func(c *fsq.DeliveryRoot, g zapgate.Gate) error {
		e, err := zaptx.InspectOwnershipLocked(c, g, root)
		var unreadable *os.PathError
		if errors.Is(err, zaptx.ErrJournal) || errors.As(err, &unreadable) {
			return err
		}
		if err != nil || !e.Reclaimed || g.Reason != zapgate.ReasonSurrendered && g.Reason != zapgate.ReasonTransferFence {
			return nil
		}
		command = fmt.Sprintf("amq-zap reclaim --root %s %s", hookfile.ShellQuote(root), g.Env)
		if e.NewEnv != "" {
			command = fmt.Sprintf("amq-zap fork --root %s %s --as %s", hookfile.ShellQuote(root), g.Env, e.NewEnv)
		}
		return nil
	})
	// An unfinished recovery keeps the gate of the transfer that it replaces.
	if errors.Is(err, zapgate.ErrClosed) {
		return "", nil
	}
	return command, err
}

// LoadRefusal adds the step to err, the reason that Load refused env.
func LoadRefusal(env string, err error) error {
	entry, indexErr := readIndex(env)
	switch {
	case errors.Is(indexErr, os.ErrNotExist):
		return fmt.Errorf("SLOT_INVALID: this host has no slot with the name %s; to see the names, run amq-zap slot list", env)
	case indexErr != nil || entry.Retired:
		return err
	}
	step, cause := loadFault(env, entry.Control, err)
	return fmt.Errorf("%w; to load the slot %s, %s, then run the command again", cause, env, step)
}

// bindingRefusal names the step for a queue folder that the user renamed. The
// step of BINDING_COPIED is for a copy: it would end the registration.
func bindingRefusal(root string, m zapgate.Marker, err error) error {
	var copied *zapgate.BindingCopiedError
	if !errors.As(err, &copied) {
		return err
	}
	if _, statErr := os.Lstat(m.RootPath); !errors.Is(statErr, os.ErrNotExist) {
		return err
	}
	live, idErr := fsq.StableTreeIdentity(root)
	if idErr != nil || !fsq.SamePersistedTreeIdentity(m.RootToken, live) {
		return err
	}
	return fmt.Errorf("SLOT_INVALID: the queue folder %s was registered at %s; move it back to that path, then run slot add again with that path for --root", hookfile.ShellQuote(root), hookfile.ShellQuote(m.RootPath))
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
	marker, present, err := zapgate.LoadMarker(s.Root)
	if err != nil {
		return err
	}
	if !present {
		return bound
	}
	if err := zapgate.VerifyBinding(s.Root, marker); err != nil {
		return bindingRefusal(s.Root, marker, err)
	}
	// The other commands compare the path in the record with the binding.
	if marker.RootPath != s.Root {
		return refuse("the queue is registered as %s, not %s; %s", hookfile.ShellQuote(marker.RootPath), hookfile.ShellQuote(s.Root), boundStep(s, marker))
	}
	if _, _, err := zapgate.Status(s.Root); err != nil {
		return refuse("%s", boundStep(s, marker))
	}
	if marker.Env != s.Env {
		return refuse("the queue has the name %s, not %s; %s", marker.Env, s.Env, boundStep(s, marker))
	}
	if marker.Control != s.Control {
		return refuse("the queue belongs to the control folder %s; %s", hookfile.ShellQuote(marker.Control), boundStep(s, marker))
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
			if history.Peer != "" && history.Peer != s.PeerHostID {
				registered := s
				registered.PeerHostID = history.Peer
				return refuse("the queue moved with the host %s, not %s; run %s", history.Peer, s.PeerHostID, addCommand(registered))
			}
			// Recovery compares both identity tokens exactly, and a reboot can
			// change the device number in the live token.
			s.Incarnation, s.RootIdentity = marker.Incarnation, marker.RootToken
			raw, err := json.Marshal(s)
			if err != nil {
				return err
			}
			if _, err := fsq.WriteStateFile(s.Control, SlotFilename, raw, 0600); err != nil {
				return err
			}
		case err != nil:
			return refuse("the slot record %s cannot be loaded (%v); correct that or move the record away, then run slot add again", hookfile.ShellQuote(record), err)
		case stored.Incarnation != marker.Incarnation || stored.Env != s.Env || stored.Root != s.Root || stored.Control != s.Control:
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
			return LoadRefusal(env, err)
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
