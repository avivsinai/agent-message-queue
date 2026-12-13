package zapslot

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
)

// InspectReclaim verifies local registration and returns the exact evidence
// used by the terminal confirmations. It never probes the peer.
func InspectReclaim(env string) (zaptx.ReclaimEvidence, error) {
	entry, err := readIndex(env)
	if err != nil {
		return zaptx.ReclaimEvidence{}, err
	}
	s, err := loadControl(entry.Control)
	if err != nil || s.Env != env || s.Control != entry.Control {
		return zaptx.ReclaimEvidence{}, errors.New("SLOT_INVALID: index and slot disagree")
	}
	if identity, err := fsq.StableTreeIdentity(s.Root); err != nil || !fsq.SamePersistedTreeIdentity(identity, s.RootIdentity) {
		return zaptx.ReclaimEvidence{}, ErrMoved
	}
	if bridge.ValidateHost(s.PeerHostID) != nil {
		return zaptx.ReclaimEvidence{}, errors.New("SLOT_INVALID: malformed peer host")
	}
	m, g, err := zapgate.ReadReclaimGate(s.Root)
	if err != nil || m.Control != s.Control || m.Env != s.Env || m.RootPath != s.Root || m.RootToken != s.RootIdentity {
		return zaptx.ReclaimEvidence{}, errors.New("SLOT_INVALID: slot and gate binding disagree")
	}
	evidence, err := zaptx.InspectReclaimForSlot(s.Root, s.Created)
	if err != nil {
		return zaptx.ReclaimEvidence{}, err
	}
	if g.State == zapgate.StateOpen && g.Reason == "" {
		return zaptx.ReclaimEvidence{}, fmt.Errorf("this host already owns %s", env)
	}
	return evidence, nil
}

// Reclaim completes the durable retirement prepared by zaptx. A replay may
// see a new slot record with the old marker, or a new marker with the old
// gate; both are valid intermediate states only when the reclaim record
// binds the exact old gate and new incarnation.
func Reclaim(env, candidate string, first, second time.Time) (Slot, error) {
	var result Slot
	err := amqhome.LockZapSlot(env, func() error {
		entry, err := readIndex(env)
		if err != nil {
			return err
		}
		s, err := loadControl(entry.Control)
		if err != nil || s.Env != env || s.Control != entry.Control {
			return errors.New("SLOT_INVALID: index and slot disagree")
		}
		identity, err := fsq.StableTreeIdentity(s.Root)
		if err != nil || !fsq.SamePersistedTreeIdentity(identity, s.RootIdentity) {
			return ErrMoved
		}
		r, err := zaptx.ReclaimForSlot(s.Root, candidate, first, second, s.Created)
		if err != nil {
			return err
		}
		return lock.WithExclusiveFileLock(filepath.Join(s.Control, zapgate.ControlLockName), func() error {
			m, g, err := zapgate.ReadReclaimGate(s.Root)
			if err != nil || m.Control != s.Control || m.Env != s.Env || m.RootPath != s.Root || m.RootToken != s.RootIdentity {
				return errors.New("SLOT_INVALID: slot and gate binding disagree")
			}
			old := r.Retired
			newGate := zapgate.Gate{State: zapgate.StateClosed, Reason: zapgate.ReasonRecovery, Generation: old.Generation + 1, Env: r.Env, Incarnation: r.Incarnation}
			switch {
			case s.Incarnation == old.Incarnation && g == old && m.Incarnation == old.Incarnation:
			case s.Incarnation == r.Incarnation && g == old && m.Incarnation == old.Incarnation:
			case s.Incarnation == r.Incarnation && g == newGate && m.Incarnation == r.Incarnation && s.Env == r.Env:
				result = s
				return nil
			default:
				return errors.New("UNSETTLED_STATE: reclaim records do not match the slot and gate")
			}
			next := slotWithIncarnation(s, r.Incarnation)
			raw, err := json.Marshal(next)
			if err != nil {
				return err
			}
			if s.Incarnation == old.Incarnation {
				if _, err := fsq.WriteStateFile(s.Control, SlotFilename, raw, 0600); err != nil {
					return err
				}
			}
			if _, err := zapgate.ReclaimLocked(m, g, r.Incarnation); err != nil {
				return err
			}
			result, err = Load(env)
			return err
		})
	})
	return result, err
}

func slotWithIncarnation(s Slot, incarnation string) Slot {
	s.Incarnation = incarnation
	return s
}
