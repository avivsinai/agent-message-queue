package zapgate

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

// ReclaimLocked changes the local binding after zaptx has durably recorded
// the attestation and superseding journal record. It never opens admission.
func ReclaimLocked(m Marker, g Gate, incarnation string) (Gate, error) {
	if m.Env != g.Env || (m.Incarnation != g.Incarnation && m.Incarnation != incarnation) || incarnation == "" || g.Generation == ^uint64(0) {
		return Gate{}, ErrClosed
	}
	want := Gate{State: StateClosed, Reason: ReasonRecovery, Generation: g.Generation + 1, Env: g.Env, Incarnation: incarnation}
	if g.State == StateClosed && g.Reason == ReasonRecovery && g.Incarnation == incarnation {
		return g, nil
	}
	if g.State != StateClosed || (g.Reason != ReasonTransferFence && g.Reason != ReasonSurrendered) {
		return Gate{}, ErrClosed
	}
	base, err := FamilyBase(m.RootPath)
	if err != nil || base != m.RootPath {
		return Gate{}, ErrClosed
	}
	if err := requireNoStage(m); err != nil {
		return Gate{}, err
	}
	return want, withIdleWriters(base, func() error {
		return lock.WithExclusiveFileLock(filepath.Join(m.Control, AdmissionLockName), func() error {
			next := m
			next.Incarnation = incarnation
			raw, err := json.Marshal(next)
			if err != nil {
				return err
			}
			if _, err := fsq.WriteStateFile(filepath.Join(base, "meta"), MarkerName, raw, 0600); err != nil {
				return err
			}
			return WriteGate(m.Control, want)
		})
	})
}

// ReadReclaimGate reads both records without imposing the retired gate's
// incarnation on the new slot during a crash replay.
func ReadReclaimGate(root string) (Marker, Gate, error) {
	m, present, err := LoadMarker(root)
	if err != nil || !present {
		return Marker{}, Gate{}, err
	}
	if err := VerifyBinding(root, m); err != nil {
		return Marker{}, Gate{}, err
	}
	raw, err := fsq.ReadRegularNoFollowBounded(filepath.Join(m.Control, GateName), 4096)
	if err != nil || format.RejectDuplicateJSONKeysFold(raw, "") != nil {
		return Marker{}, Gate{}, errors.New("SLOT_INVALID: malformed gate")
	}
	var g Gate
	if json.Unmarshal(raw, &g) != nil || !bytes.Equal(bytes.TrimSpace(raw), mustJSON(g)) || g.Env != m.Env || (g.Incarnation != m.Incarnation && g.State != StateClosed) {
		return Marker{}, Gate{}, fmt.Errorf("SLOT_INVALID: malformed gate")
	}
	return m, g, nil
}

func mustJSON(v any) []byte {
	raw, _ := json.Marshal(v)
	return raw
}
