package zapslot

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
)

func reclaimSlot(env string) (Slot, error) {
	entry, err := readIndex(env)
	if err != nil {
		return Slot{}, err
	}
	s, err := loadControl(entry.Control)
	if err != nil || s.Env != env || s.Control != entry.Control {
		return Slot{}, errors.New("SLOT_INVALID: index and slot disagree")
	}
	identity, err := fsq.StableTreeIdentity(s.Root)
	if err != nil || !fsq.SamePersistedTreeIdentity(identity, s.RootIdentity) {
		return Slot{}, ErrMoved
	}
	return s, nil
}

func InspectReclaim(env string) (zaptx.ReclaimEvidence, error) {
	var evidence zaptx.ReclaimEvidence
	err := amqhome.LockZapSlot(env, func() error {
		s, err := reclaimSlot(env)
		if err != nil {
			return err
		}
		return zaptx.WithReclaimControl(s.Root, func(c *fsq.DeliveryRoot, g zapgate.Gate) error {
			var err error
			evidence, err = zaptx.InspectReclaimLocked(c, g)
			return err
		})
	})
	return evidence, err
}

// Reclaim keeps the environment and pinned control locks from evidence
// revalidation through the journal, slot, marker and gate commit sequence.
func Reclaim(env string, expected zaptx.ReclaimEvidence, candidate string, first, second time.Time) (Slot, error) {
	var result Slot
	err := amqhome.LockZapSlot(env, func() error {
		s, err := reclaimSlot(env)
		if err != nil {
			return err
		}
		return zaptx.WithReclaimControl(s.Root, func(c *fsq.DeliveryRoot, g zapgate.Gate) error {
			m, current, err := zapgate.ReadReclaimGate(s.Root)
			if err != nil || current != g || m.Control != s.Control || m.Env != s.Env || m.RootPath != s.Root || m.RootToken != s.RootIdentity || s.PeerHostID != expected.Peer {
				return errors.New("SLOT_INVALID: slot and gate binding disagree")
			}
			if g.State == zapgate.StateOpen && g.Reason == "" {
				return fmt.Errorf("this host already owns %s", g.Env)
			}
			if !expected.Reclaimed && (s.Incarnation != g.Incarnation || m.Incarnation != g.Incarnation) {
				return errors.New("SLOT_INVALID: slot and gate binding disagree")
			}
			old, next, err := zaptx.ReclaimLocked(c, g, expected, candidate, first, second)
			if err != nil {
				return err
			}
			if current != old && current != next {
				return errors.New("SLOT_INVALID: reclaim gate does not match the committed predecessor")
			}
			switch {
			case s.Incarnation == old.Incarnation && m.Incarnation == old.Incarnation && current == old:
			case s.Incarnation == next.Incarnation && m.Incarnation == old.Incarnation && current == old:
			case s.Incarnation == next.Incarnation && m.Incarnation == next.Incarnation && (current == old || current == next):
				if current == next {
					result = s
					return nil
				}
			default:
				return fmt.Errorf("UNSETTLED_STATE: reclaim records do not match the slot and gate")
			}
			if err := c.SyncRegularNoFollow(filepath.Join("tx", expected.Tx+".jsonl")); err != nil {
				return err
			}
			if err := c.SyncDirChain("tx"); err != nil {
				return err
			}
			if s.Incarnation != next.Incarnation {
				s.Incarnation = next.Incarnation
				raw, err := json.Marshal(s)
				if err != nil {
					return err
				}
				if _, err := fsq.WriteStateFile(s.Control, SlotFilename, raw, 0600); err != nil {
					return err
				}
			}
			if _, err := zapgate.ReclaimLocked(m, current, next.Incarnation); err != nil {
				return err
			}
			result, err = Load(env)
			return err
		})
	})
	return result, err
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
			_, next, err := zaptx.ReclaimLocked(c, g, e, "", time.Time{}, time.Time{})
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
