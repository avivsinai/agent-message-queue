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
	agent, err := json.Marshal(plan.Agent)
	if err != nil {
		return SeatAddPlan{}, err
	}
	updated, err := appendDeclaredAgent(original, agent)
	if err != nil {
		return SeatAddPlan{}, err
	}
	if _, err := ParseProjectConfig(resolved, updated); err != nil {
		return SeatAddPlan{}, err
	}
	plan.DeclarationUpdated = updated
	return plan, nil
}

func appendDeclaredAgent(data, agent []byte) ([]byte, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if _, err := decoder.Token(); err != nil {
		return nil, err
	}
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		if key != "agents" {
			if err := discardJSONValue(decoder); err != nil {
				return nil, err
			}
			continue
		}
		if _, err := decoder.Token(); err != nil {
			return nil, err
		}
		lastStart := -1
		for decoder.More() {
			lastStart = jsonValueStart(data, int(decoder.InputOffset()))
			var existing json.RawMessage
			if err := decoder.Decode(&existing); err != nil {
				return nil, err
			}
		}
		if _, err := decoder.Token(); err != nil {
			return nil, err
		}
		close := int(decoder.InputOffset()) - 1
		prefix := data[:close]
		trimmed := bytes.TrimRight(prefix, " \t\r\n")
		whitespace := prefix[len(trimmed):]
		updated := append([]byte(nil), trimmed...)
		if lastStart >= 0 {
			updated = append(updated, ',')
		}
		updated = append(updated, whitespace...)
		updated = append(updated, agent...)
		updated = append(updated, whitespace...)
		updated = append(updated, data[close:]...)
		return updated, nil
	}
	return nil, errors.New("declaration has no agents array")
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
	if p.DeclarationWritten {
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
		if bytes.Equal(p.DeclarationOriginal, p.DeclarationUpdated) {
			return nil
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
