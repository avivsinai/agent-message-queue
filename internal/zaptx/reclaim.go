package zaptx

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// ReclaimEvidence is the exact journal evidence shown at confirmation.
type ReclaimEvidence struct {
	Remote, NewEnv string
	Epoch          uint64
	Tx             string
	Peer           string
	LastRecordAt   time.Time
	Reclaimed      bool
}

// WithReclaimControl pins and locks the control directory. The caller must
// already hold the environment lock and keep this callback through commit.
func WithReclaimControl(root string, fn func(*fsq.DeliveryRoot, zapgate.Gate) error) error {
	return withReclaimControl(root, lock.Lock, fn)
}

// TryReclaimControl is WithReclaimControl for a caller that only reads. It
// waits for the control lock until stopped reports true, and then returns
// lock.ErrStopped. The caller does not need the environment lock.
func TryReclaimControl(root string, stopped func() bool, fn func(*fsq.DeliveryRoot, zapgate.Gate) error) error {
	return withReclaimControl(root, func(f *os.File) error {
		return lock.LockUntil(f, stopped)
	}, fn)
}

func withReclaimControl(root string, take func(*os.File) error, fn func(*fsq.DeliveryRoot, zapgate.Gate) error) error {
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
	if err := take(f); err != nil {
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
	set, err := validateJournalSet(c, g)
	if err != nil {
		return state{}, err
	}
	if set.idx.pending != "" {
		return set.states[set.idx.pending], nil
	}
	var latest state
	for _, item := range set.states {
		if _, retired := set.retired[item.tx]; retired {
			continue
		}
		if (item.phase == "active" || item.phase == "acked") && (latest.tx == "" || item.begin.Epoch > latest.begin.Epoch) {
			latest = item
		}
	}
	if latest.tx != "" {
		return latest, nil
	}
	if set.reclaimed != nil {
		return *set.reclaimed, nil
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
	env := s.begin.Env
	if r.Reclaimed != nil && r.Reclaimed.NewEnv != "" {
		env = r.Reclaimed.NewEnv
	}
	return zapgate.Gate{State: zapgate.StateClosed, Reason: zapgate.ReasonRecovery, Generation: s.generation + 1, Env: env, Incarnation: r.ReclaimIncarnation}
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
	evidence := last.evidence()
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

// ReclaimReplayLocked only verifies a previously committed recovery for reconciliation.
// It must run inside WithReclaimControl and the environment lock.
func ReclaimReplayLocked(c *fsq.DeliveryRoot, g zapgate.Gate, expected ReclaimEvidence) (zapgate.Gate, zapgate.Gate, error) {
	if !expected.Reclaimed {
		return zapgate.Gate{}, zapgate.Gate{}, ErrConflict
	}
	return commitRecovery(c, g, expected, "", time.Time{}, time.Time{}, expected.NewEnv)
}

func commitRecovery(c *fsq.DeliveryRoot, g zapgate.Gate, expected ReclaimEvidence, incarnation string, first, second time.Time, newEnv string) (zapgate.Gate, zapgate.Gate, error) {
	last, err := reclaimLast(c, g)
	if err != nil && !errors.Is(err, ErrSuperseded) {
		return zapgate.Gate{}, zapgate.Gate{}, err
	}
	if last.evidence() != expected || g.Generation == ^uint64(0) {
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
	if !last.lostOwner(g) || incarnation == last.begin.remote() {
		return zapgate.Gate{}, zapgate.Gate{}, ErrConflict
	}
	a := last.attestation(newEnv, g.GrantHash)
	record.Reclaimed = &a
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
