package zapslot

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
)

// Lock both names before control.lock so opposite forks cannot deadlock.
func lockRecovery(env, newEnv string, run func() error) error {
	if newEnv == "" {
		return amqhome.LockZapSlot(env, run)
	}
	if env == newEnv {
		return ErrExists
	}
	if env > newEnv {
		env, newEnv = newEnv, env
	}
	return amqhome.LockZapSlot(env, func() error { return amqhome.LockZapSlot(newEnv, run) })
}

type recovery struct {
	slot     Slot
	marker   zapgate.Marker
	gate     zapgate.Gate
	control  *fsq.DeliveryRoot
	evidence zaptx.ReclaimEvidence
}

// The original index stays at the same control path across a fork, including
// while the slot, marker and gate are at different steps of a replay.
func withRecovery(root, env, newEnv string, run func(recovery) error) error {
	if root == "" && newEnv != "" {
		return ErrMoved
	}
	return lockRecovery(env, newEnv, func() error {
		entry, err := readIndex(env)
		if err != nil {
			return err
		}
		s, err := loadControl(entry.Control)
		if err != nil || s.Control != entry.Control || (s.Env != env && s.Env != newEnv) {
			return errors.New("SLOT_INVALID: index and slot disagree")
		}
		if root != "" {
			path, err := filepath.Abs(root)
			if err != nil {
				return err
			}
			path, err = filepath.EvalSymlinks(path)
			if err != nil || path != s.Root {
				return ErrMoved
			}
		}
		return zaptx.WithReclaimControl(s.Root, func(c *fsq.DeliveryRoot, g zapgate.Gate) error {
			m, current, err := zapgate.ReadReclaimGate(s.Root)
			if err != nil || current != g || c.Base() != s.Control || m.Control != s.Control || m.RootPath != s.Root || m.RootToken != s.RootIdentity {
				return ErrMoved
			}
			e, err := zaptx.InspectOwnershipLocked(c, g, s.Root)
			if err != nil {
				return err
			}
			if e.Peer != s.PeerHostID || (e.Reclaimed && e.NewEnv != newEnv) {
				return zaptx.ErrConflict
			}
			if !e.Reclaimed && (entry.Retired || s.Env != env || g.Env != env || m.Env != env || s.Incarnation != g.Incarnation || m.Incarnation != g.Incarnation) {
				return zaptx.ErrConflict
			}
			if newEnv != "" {
				dest, err := readIndex(newEnv)
				switch {
				case err == nil:
					if !e.Reclaimed || dest.Control != s.Control || dest.Retired {
						return ErrExists
					}
				case !errors.Is(err, os.ErrNotExist):
					return err
				}
			}
			return run(recovery{s, m, g, c, e})
		})
	})
}

// InspectRecovery verifies the requested family and the proposed fork name
// before the caller requests confirmation.
func InspectRecovery(root, env, newEnv string) (zaptx.ReclaimEvidence, error) {
	var evidence zaptx.ReclaimEvidence
	err := withRecovery(root, env, newEnv, func(r recovery) error {
		evidence = r.evidence
		return nil
	})
	return evidence, err
}

// RecoverOwnership keeps the environment and control locks from evidence
// revalidation through the journal, slot, marker and gate commit sequence.
func RecoverOwnership(root, env, newEnv string, expected zaptx.ReclaimEvidence, candidate string, first, second time.Time) (Slot, error) {
	var result Slot
	err := withRecovery(root, env, newEnv, func(r recovery) error {
		if r.evidence != expected {
			return zaptx.ErrConflict
		}
		target := env
		if newEnv != "" {
			target = newEnv
		}
		err := zapgate.RecoverBindingLocked(r.control, r.marker, r.gate, func() (zapgate.Gate, error) {
			old, next, err := zaptx.RecoverOwnershipLocked(r.control, r.gate, expected, candidate, first, second, newEnv)
			if err != nil {
				return zapgate.Gate{}, err
			}
			if old.Env != env || next.Env != target {
				return zapgate.Gate{}, zaptx.ErrConflict
			}
			return next, r.publish(old, next, first)
		})
		if err != nil {
			return err
		}
		result, err = Load(target)
		return err
	})
	return result, err
}

func (r recovery) publish(old, next zapgate.Gate, first time.Time) error {
	s, m, c := r.slot, r.marker, r.control
	oldSlot := s.Env == old.Env && s.Incarnation == old.Incarnation
	nextSlot := s.Env == next.Env && s.Incarnation == next.Incarnation
	oldMarker := m.Env == old.Env && m.Incarnation == old.Incarnation
	nextMarker := m.Env == next.Env && m.Incarnation == next.Incarnation
	switch {
	case oldSlot && oldMarker && r.gate == old:
	case nextSlot && oldMarker && r.gate == old:
	case nextSlot && nextMarker && (r.gate == old || r.gate == next):
	default:
		return errors.New("UNSETTLED_STATE: recovery records do not match the slot and gate")
	}
	if err := c.SyncRegularNoFollow(filepath.Join("tx", r.evidence.Tx+".jsonl")); err != nil {
		return err
	}
	if err := c.SyncDirChain("tx"); err != nil {
		return err
	}
	fork := next.Env != old.Env
	if fork {
		// Reserve the new name before changing the slot. Load refuses the
		// reservation until all three identities agree.
		if err := publishIndex(next.Env, s.Control, false); err != nil {
			return err
		}
	}
	if !nextSlot {
		s.Env, s.Incarnation = next.Env, next.Incarnation
		if fork {
			s.Created = first
			if r.evidence.Reclaimed {
				s.Created = r.evidence.LastRecordAt
			}
		}
		raw, err := json.Marshal(s)
		if err != nil {
			return err
		}
		if _, err := c.WriteFileAtomic(".", SlotFilename, raw, 0600); err != nil {
			return err
		}
	} else if err := c.SyncDir("."); err != nil {
		return err
	}
	if fork {
		if err := publishIndex(old.Env, s.Control, true); err != nil {
			return err
		}
	}
	return nil
}

// Reconcile verifies the exact successor of the retired transaction before
// granting access to the closed queue. Only a durable discharge may reopen it.
func Reconcile(env string, run func(base, control *fsq.DeliveryRoot, marker zapgate.Marker, tx string) (bool, error)) error {
	return amqhome.LockZapSlot(env, func() error {
		s, err := Load(env)
		if err != nil {
			return err
		}
		return zaptx.WithReclaimControl(s.Root, func(c *fsq.DeliveryRoot, g zapgate.Gate) error {
			current, m, err := zapgate.Status(s.Root)
			if err != nil || current != g || m.Control != s.Control || m.Env != s.Env || m.Incarnation != s.Incarnation || m.RootToken != s.RootIdentity {
				return zapgate.ErrClosed
			}
			e, err := zaptx.InspectReclaimLocked(c, g)
			if err != nil {
				return err
			}
			if !e.Reclaimed || e.Peer != s.PeerHostID {
				return zaptx.ErrConflict
			}
			_, next, err := zaptx.ReclaimReplayLocked(c, g, e)
			if err != nil {
				return err
			}
			if next != g {
				return zaptx.ErrConflict
			}
			return zapgate.WithRecoveryLocked(c, m, g, func(b *fsq.DeliveryRoot) (bool, error) { return run(b, c, m, e.Tx) })
		})
	})
}
