package launch

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

// PrepareSeatAddDeclaration binds original and updated declaration bytes.
func PrepareSeatAddDeclaration(path string, plan SeatAddPlan) (SeatAddPlan, error) {
	original, resolved, mode, err := readModelDeclaration(path)
	if err != nil {
		return SeatAddPlan{}, err
	}
	current, err := ParseProjectConfig(resolved, original)
	if err != nil {
		return SeatAddPlan{}, err
	}
	plan.DeclarationPath, plan.DeclarationMode = resolved, mode
	plan.DeclarationOriginal = append([]byte(nil), original...)
	if len(plan.Config.Agents) == len(current.Agents) {
		plan.DeclarationUpdated = append([]byte(nil), original...)
		return plan, nil
	}
	if len(plan.Config.Agents) != len(current.Agents)+1 {
		return SeatAddPlan{}, errors.New("seat add declaration changes more than one agent")
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(original, &document); err != nil {
		return SeatAddPlan{}, err
	}
	var agents []json.RawMessage
	if err := json.Unmarshal(document["agents"], &agents); err != nil {
		return SeatAddPlan{}, err
	}
	agent, err := json.Marshal(plan.Agent)
	if err != nil {
		return SeatAddPlan{}, err
	}
	agents = append(agents, agent)
	document["agents"], err = json.Marshal(agents)
	if err != nil {
		return SeatAddPlan{}, err
	}
	updated, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		return SeatAddPlan{}, err
	}
	updated = append(updated, '\n')
	if _, err := ParseProjectConfig(resolved, updated); err != nil {
		return SeatAddPlan{}, err
	}
	plan.DeclarationUpdated = updated
	return plan, nil
}

func withSeatAddDeclarationLock(path string, fn func() error) error {
	projectRoot := filepath.Dir(filepath.Dir(path))
	identity, err := fsq.SnapshotDeliveryRoot(projectRoot)
	if err != nil {
		return err
	}
	root, err := fsq.OpenDeliveryRoot(projectRoot, identity)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	file, err := root.OpenLockFile(".amq", "seat-add.lock", 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	if err := lock.Lock(file); err != nil {
		return err
	}
	defer func() { _ = lock.Unlock(file) }()
	return fn()
}

// WriteDeclarationLocked writes the prepared edit if the original is unchanged.
func (p *SeatAddPlan) WriteDeclarationLocked() error {
	if p.DeclarationWritten || bytes.Equal(p.DeclarationOriginal, p.DeclarationUpdated) {
		return nil
	}
	return withSeatAddDeclarationLock(p.DeclarationPath, func() error {
		current, _, _, err := readModelDeclaration(p.DeclarationPath)
		if err != nil {
			return err
		}
		if !bytes.Equal(current, p.DeclarationOriginal) {
			return errors.New("launch declaration changed before coder add")
		}
		if _, err := fsq.WriteFileAtomicFollowLinks(filepath.Dir(p.DeclarationPath), filepath.Base(p.DeclarationPath), p.DeclarationUpdated, p.DeclarationMode.Perm()); err != nil {
			return fmt.Errorf("write coder declaration: %w", err)
		}
		p.DeclarationWritten = true
		return nil
	})
}

// RollbackDeclarationLocked restores only the unchanged candidate edit written by this plan.
func (p *SeatAddPlan) RollbackDeclarationLocked() error {
	if !p.DeclarationWritten {
		return errors.New("no declaration write belongs to this add attempt")
	}
	return withSeatAddDeclarationLock(p.DeclarationPath, func() error {
		current, _, _, err := readModelDeclaration(p.DeclarationPath)
		if err != nil {
			return err
		}
		if !bytes.Equal(current, p.DeclarationUpdated) {
			return errors.New("launch declaration changed after coder add; preserve it")
		}
		if _, err := fsq.WriteFileAtomicFollowLinks(filepath.Dir(p.DeclarationPath), filepath.Base(p.DeclarationPath), p.DeclarationOriginal, p.DeclarationMode.Perm()); err != nil {
			return fmt.Errorf("restore coder declaration: %w", err)
		}
		p.DeclarationWritten = false
		return nil
	})
}
