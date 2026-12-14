package zapgate

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/zapfence"
)

// RecoverBindingLocked keeps family writers and admission locked while commit
// records the retirement and replaces the slot. Ordinary admission refuses
// the intermediate marker until the matching recovery gate is durable.
func RecoverBindingLocked(c *fsq.DeliveryRoot, m Marker, g Gate, commit func() (Gate, error)) error {
	if c.Base() != m.Control || g.State != StateClosed || g.Generation == ^uint64(0) ||
		(g.Reason != ReasonTransferFence && g.Reason != ReasonSurrendered && g.Reason != ReasonRecovery) {
		return ErrClosed
	}
	base, err := FamilyBase(m.RootPath)
	if err != nil || base != m.RootPath {
		return ErrClosed
	}
	return withIdleWriters(base, func() error {
		admission, info, err := c.OpenRegularNoFollow(AdmissionLockName)
		if err != nil {
			return err
		}
		defer func() { _ = admission.Close() }()
		if !fsq.SingleLink(info) {
			return ErrClosed
		}
		if err := lock.Lock(admission); err != nil {
			return err
		}
		after, err := c.Lstat(AdmissionLockName)
		if err != nil || !os.SameFile(info, after) {
			return ErrClosed
		}
		now, current, err := ReadReclaimGate(base)
		if err != nil || now != m || current != g || c.VerifyBase() != nil {
			return ErrClosed
		}
		if err := requireNoStage(m); err != nil {
			return err
		}
		next, err := commit()
		if err != nil {
			return err
		}
		if g.Reason == ReasonRecovery {
			if next != g || m.Env != g.Env || m.Incarnation != g.Incarnation {
				return ErrClosed
			}
			return c.SyncDir(".")
		}
		if next.Env == "" || next.Incarnation == "" || next.Incarnation == g.Incarnation ||
			next != (Gate{State: StateClosed, Reason: ReasonRecovery, Generation: g.Generation + 1, Env: next.Env, Incarnation: next.Incarnation}) {
			return ErrClosed
		}
		if (m.Env != g.Env || m.Incarnation != g.Incarnation) && (m.Env != next.Env || m.Incarnation != next.Incarnation) {
			return ErrClosed
		}
		m.Env, m.Incarnation = next.Env, next.Incarnation
		raw, err := json.Marshal(m)
		if err != nil {
			return err
		}
		if _, err := fsq.WriteStateFile(filepath.Join(base, "meta"), MarkerName, raw, 0600); err != nil {
			return err
		}
		return replaceGate(c, next)
	})
}

// ReadReclaimGate reads both records without imposing the retired gate's
// incarnation on the new slot during a crash replay.
func ReadReclaimGate(root string) (Marker, Gate, error) {
	var m Marker
	meta, err := canonical(filepath.Join(root, "meta"))
	if err != nil {
		return Marker{}, Gate{}, err
	}
	raw, err := fsq.ReadRegularNoFollowBounded(filepath.Join(meta, MarkerName), 64<<10)
	if err != nil || format.RejectDuplicateJSONKeysFold(raw, "") != nil || json.Unmarshal(raw, &m) != nil ||
		!bytes.Equal(bytes.TrimSpace(raw), mustJSON(m)) || meta != filepath.Join(m.RootPath, "meta") || !filepath.IsAbs(m.Control) {
		return Marker{}, Gate{}, errors.New("SLOT_INVALID: malformed marker")
	}
	if err := VerifyBinding(root, m); err != nil {
		return Marker{}, Gate{}, err
	}
	raw, err = fsq.ReadRegularNoFollowBounded(filepath.Join(m.Control, GateName), 4096)
	var g Gate
	if err != nil || format.RejectDuplicateJSONKeysFold(raw, "") != nil || json.Unmarshal(raw, &g) != nil || !bytes.Equal(bytes.TrimSpace(raw), mustJSON(g)) {
		return Marker{}, Gate{}, errors.New("SLOT_INVALID: malformed gate")
	}
	// A marker can precede its gate only while the predecessor is fenced.
	// The recovery caller verifies both identities against the journal.
	if g.Env != m.Env || g.Incarnation != m.Incarnation {
		if g.State != StateClosed || (g.Reason != ReasonSurrendered && g.Reason != ReasonTransferFence) {
			return Marker{}, Gate{}, ErrClosed
		}
	}
	return m, g, nil
}

func mustJSON(v any) []byte {
	raw, _ := json.Marshal(v)
	return raw
}

// WithRecoveryLocked admits only reconciliation of the journaled recovery
// gate. The caller holds the environment and control locks. A true return
// from reconcile means a separate discharge record is already durable.
func WithRecoveryLocked(c *fsq.DeliveryRoot, m Marker, g Gate, reconcile func(*fsq.DeliveryRoot) (bool, error)) error {
	if g.State != StateClosed || g.Reason != ReasonRecovery || g.Generation == ^uint64(0) || c.Base() != m.Control {
		return ErrClosed
	}
	base := m.RootPath
	return withIdleWriters(base, func() error {
		return lock.WithExclusiveFileLock(filepath.Join(m.Control, AdmissionLockName), func() error {
			verify := func() error {
				if err := c.VerifyBase(); err != nil {
					return err
				}
				now, marker, err := Status(base)
				if err != nil || now != g || marker != m {
					return ErrClosed
				}
				return requireNoStage(m)
			}
			if err := verify(); err != nil {
				return err
			}
			id, err := fsq.SnapshotDeliveryRoot(base)
			if err != nil {
				return err
			}
			b, err := fsq.OpenDeliveryRoot(base, id)
			if err != nil {
				return err
			}
			defer func() { _ = b.Close() }()
			if err := CheckOutside(base, c.FileInfo()); err != nil {
				return err
			}
			if err := CheckOutside(c.Base(), b.FileInfo()); err != nil {
				return err
			}
			held, err := holdBase(base, m)
			if err != nil {
				return err
			}
			defer zapfence.Drop(held)
			open, err := reconcile(b)
			if err != nil || !open {
				return err
			}
			if err := verify(); err != nil {
				return err
			}
			g.State, g.Reason = StateOpen, ""
			g.Generation++
			return replaceGate(c, g)
		})
	})
}
