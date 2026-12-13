package zaptx

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// ReclaimEvidence is the exact journal evidence shown at confirmation.
type ReclaimEvidence struct {
	Tx           string
	Peer         string
	LastRecordAt time.Time
	Reclaimed    bool
}

// WithReclaimControl pins and locks the control directory. The caller must
// already hold the environment lock and keep this callback through commit.
func WithReclaimControl(root string, fn func(*fsq.DeliveryRoot, zapgate.Gate) error) error {
	marker, g0, err := zapgate.ReadReclaimGate(root)
	if err != nil {
		return err
	}
	c, err := openControl(marker)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	f, info, err := c.OpenRegularNoFollow(zapgate.ControlLockName)
	if err != nil || !fsq.SingleLink(info) {
		return ErrJournal
	}
	defer func() { _ = f.Close() }()
	if err := lock.Lock(f); err != nil {
		return err
	}
	after, err := c.Lstat(zapgate.ControlLockName)
	if err != nil || !os.SameFile(info, after) {
		return ErrJournal
	}
	raw, err := c.ReadRegularNoFollow(zapgate.GateName)
	var pinned zapgate.Gate
	if err != nil || format.RejectDuplicateJSONKeysFold(raw, "") != nil || json.Unmarshal(raw, &pinned) != nil || pinned != g0 {
		return ErrJournal
	}
	return fn(c, g0)
}

func reclaimLast(c *fsq.DeliveryRoot, g zapgate.Gate) (state, error) {
	entries, err := c.ReadDir("tx")
	if err != nil {
		return state{}, err
	}
	var pending *state
	var consumed *state
	var reclaimed *state
	consumedEpochs := make(map[uint64]bool)
	for _, file := range entries {
		id, ok := strings.CutSuffix(file.Name(), ".jsonl")
		if !ok || !hexID(id, 32) {
			return state{}, ErrJournal
		}
		item, err := loadJournal(c, g, id, true)
		if err != nil && !errors.Is(err, ErrSuperseded) {
			return state{}, err
		}
		if item.phase == "superseded" {
			if reclaimed != nil {
				return state{}, ErrJournal
			}
			copy := item
			reclaimed = &copy
			continue
		}
		if item.phase == "active" || item.phase == "acked" {
			if consumedEpochs[item.begin.Epoch] {
				return state{}, ErrJournal
			}
			consumedEpochs[item.begin.Epoch] = true
			if consumed == nil || item.begin.Epoch > consumed.begin.Epoch {
				copy := item
				consumed = &copy
			}
		}
		if !item.terminal() && item.phase != "aborted" {
			if reclaimed != nil {
				return *reclaimed, nil
			}
			if pending != nil {
				return state{}, ErrJournal
			}
			copy := item
			pending = &copy
		}
	}
	if reclaimed != nil {
		return *reclaimed, nil
	}
	if pending != nil {
		if pending.begin.Env != g.Env || pending.begin.local() != g.Incarnation {
			return state{}, ErrConflict
		}
		if consumed != nil && consumed.begin.Epoch >= pending.begin.Epoch {
			return state{}, ErrJournal
		}
		return *pending, nil
	}
	if consumed != nil {
		if consumed.begin.Env != g.Env || consumed.begin.local() != g.Incarnation {
			return state{}, ErrConflict
		}
		return *consumed, nil
	}
	return state{}, fmt.Errorf("RECLAIM_NO_TRANSACTION: the journal has no locally held transaction")
}

func reclaimRecordTime(s state) time.Time {
	if len(s.records) == 0 {
		return time.Time{}
	}
	return s.records[len(s.records)-1].At
}

func (s state) reclamation() (Record, bool) {
	if s.phase != "superseded" || len(s.records) == 0 {
		return Record{}, false
	}
	r := s.records[len(s.records)-1]
	return r, r.Reason == "reclaim" && !r.ReclaimFirst.IsZero() && hexID(r.ReclaimIncarnation, 32)
}

func reclaimSuccessor(s state, r Record) zapgate.Gate {
	return zapgate.Gate{State: zapgate.StateClosed, Reason: zapgate.ReasonRecovery, Generation: s.generation + 1, Env: s.begin.Env, Incarnation: r.ReclaimIncarnation}
}

// InspectReclaimLocked must run inside WithReclaimControl.
func InspectReclaimLocked(c *fsq.DeliveryRoot, g zapgate.Gate) (ReclaimEvidence, error) {
	if g.State == zapgate.StateOpen && g.Reason == "" {
		return ReclaimEvidence{}, fmt.Errorf("this host already owns %s", g.Env)
	}
	last, err := reclaimLast(c, g)
	if err != nil && !errors.Is(err, ErrSuperseded) {
		return ReclaimEvidence{}, err
	}
	if last.tx == "" {
		return ReclaimEvidence{}, fmt.Errorf("RECLAIM_NO_TRANSACTION: the journal has no locally held transaction")
	}
	evidence := ReclaimEvidence{Tx: last.tx, Peer: last.begin.Peer, LastRecordAt: reclaimRecordTime(last)}
	if _, ok := last.reclamation(); ok {
		evidence.Reclaimed = true
		return evidence, nil
	}
	if evidence.LastRecordAt.IsZero() {
		return ReclaimEvidence{}, fmt.Errorf("RECLAIM_NO_TIMESTAMP: the last journal record has no durable timestamp")
	}
	if g.State == zapgate.StateOpen && g.Reason == "" {
		return ReclaimEvidence{}, fmt.Errorf("this host already owns %s", g.Env)
	}
	if g.State != zapgate.StateClosed || (g.Reason != zapgate.ReasonTransferFence && g.Reason != zapgate.ReasonSurrendered) {
		return ReclaimEvidence{}, ErrConflict
	}
	return evidence, nil
}

// ReclaimLocked appends the sole commit record, or validates its exact replay.
// It must run inside WithReclaimControl and the environment lock.
func ReclaimLocked(c *fsq.DeliveryRoot, g zapgate.Gate, expected ReclaimEvidence, incarnation string, first, second time.Time) (zapgate.Gate, zapgate.Gate, error) {
	last, err := reclaimLast(c, g)
	if err != nil && !errors.Is(err, ErrSuperseded) {
		return zapgate.Gate{}, zapgate.Gate{}, err
	}
	if last.tx != expected.Tx || last.begin.Peer != expected.Peer || !reclaimRecordTime(last).Equal(expected.LastRecordAt) {
		return zapgate.Gate{}, zapgate.Gate{}, ErrConflict
	}
	if r, ok := last.reclamation(); ok {
		if !expected.Reclaimed {
			return zapgate.Gate{}, zapgate.Gate{}, ErrConflict
		}
		retired := last.priorGate
		if retired == nil {
			return zapgate.Gate{}, zapgate.Gate{}, ErrJournal
		}
		return *retired, reclaimSuccessor(last, r), nil
	}
	if expected.Reclaimed || g.State != zapgate.StateClosed || (g.Reason != zapgate.ReasonTransferFence && g.Reason != zapgate.ReasonSurrendered) {
		return zapgate.Gate{}, zapgate.Gate{}, ErrConflict
	}
	if !hexID(incarnation, 32) || incarnation == g.Incarnation || first.IsZero() || second.IsZero() || first.Location() != time.UTC || second.Location() != time.UTC {
		return zapgate.Gate{}, zapgate.Gate{}, ErrConflict
	}
	record := Record{Phase: "superseded", Reason: "reclaim", At: second, ReclaimFirst: first, ReclaimIncarnation: incarnation, ReclaimPriorState: g.State, ReclaimPriorReason: g.Reason}
	last.generation = g.Generation
	if err := last.advance(record); err != nil {
		return zapgate.Gate{}, zapgate.Gate{}, err
	}
	line, err := json.Marshal(entry{Tx: last.tx, Generation: g.Generation, Record: record})
	if err != nil {
		return zapgate.Gate{}, zapgate.Gate{}, err
	}
	if _, err := c.AppendLedgerLine("tx", last.tx+".jsonl", append(line, '\n')); err != nil {
		return zapgate.Gate{}, zapgate.Gate{}, err
	}
	if err := c.SyncDirChain("tx"); err != nil {
		return zapgate.Gate{}, zapgate.Gate{}, err
	}
	return g, reclaimSuccessor(last, record), nil
}
