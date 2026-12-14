package zaptx

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// Reclaimed binds the owner's exact acknowledgements to the last grant.
// The remote slot is the incarnation advertised in the transfer protocol.
type Reclaimed struct {
	Env        string `json:"env"`
	NewEnv     string `json:"new_env,omitempty"`
	Epoch      uint64 `json:"superseded_epoch"`
	Peer       string `json:"peer"`
	Remote     string `json:"peer_incarnation"`
	Checkpoint string `json:"checkpoint"`
	Loss       string `json:"loss"`
	Retirement string `json:"retirement,omitempty"`
	GateGrant  string `json:"gate_grant,omitempty"`
	PriorGrant string `json:"prior_grant,omitempty"`
}

func (e ReclaimEvidence) LossText() string {
	return fmt.Sprintf("lose work after %s epoch %d", e.Tx, e.Epoch)
}
func (e ReclaimEvidence) RetirementText() string {
	return fmt.Sprintf("retired %s %s epoch %d checkpoint %s", e.Peer, e.Remote, e.Epoch, e.Tx)
}

func (s state) attestation(newEnv, prior string) Reclaimed {
	e := s.evidence()
	r := Reclaimed{Env: s.begin.Env, NewEnv: newEnv, Epoch: e.Epoch, Peer: e.Peer, Remote: e.Remote, Checkpoint: e.Tx, Loss: e.LossText(), PriorGrant: GrantDigest(s.tx, s.begin, s.prepared), GateGrant: prior}
	if newEnv == "" {
		r.Retirement = e.RetirementText()
	}
	return r
}

func (s state) evidence() ReclaimEvidence {
	e := ReclaimEvidence{Tx: s.tx, Peer: s.begin.Peer, Remote: s.begin.remote(), Epoch: s.begin.Epoch, LastRecordAt: reclaimRecordTime(s)}
	if r, ok := s.reclamation(); ok {
		e.Reclaimed = true
		if r.Reclaimed != nil {
			e.NewEnv = r.Reclaimed.NewEnv
		}
	}
	return e
}

// A source grant survives a lost acknowledgement. Earlier phases must be
// settled through the abort protocol before ownership can change.
func (s state) lostOwner(g zapgate.Gate) bool {
	return s.begin.Role == Source && g.State == zapgate.StateClosed && (s.phase == "acked" && g.Reason == zapgate.ReasonSurrendered || (s.phase == "granted" || s.phase == "acked") && g.Reason == zapgate.ReasonTransferFence)
}

type PendingRecovery struct {
	Root, Tx string
}

func (e *PendingRecovery) Error() string { return ErrBusy.Error() }
func (e *PendingRecovery) Unwrap() error { return ErrBusy }

func InspectOwnershipLocked(c *fsq.DeliveryRoot, g zapgate.Gate, root string) (ReclaimEvidence, error) {
	s, err := reclaimLast(c, g)
	if err != nil {
		return ReclaimEvidence{}, err
	}
	if _, ok := s.reclamation(); ok {
		if g.State != zapgate.StateClosed {
			return ReclaimEvidence{}, ErrConflict
		}
		return s.evidence(), nil
	}
	if s.phase == "active" && g.State == zapgate.StateOpen && g.Reason == "" {
		return ReclaimEvidence{}, fmt.Errorf("this host already owns %s", g.Env)
	}
	if !s.lostOwner(g) {
		if s.begin.Role == Source && !s.terminal() {
			return ReclaimEvidence{}, &PendingRecovery{Root: root, Tx: s.tx}
		}
		return ReclaimEvidence{}, ErrConflict
	}
	if reclaimRecordTime(s).IsZero() {
		return ReclaimEvidence{}, ErrJournal
	}
	return s.evidence(), nil
}

// RecoverOwnershipLocked checks the same checkpoint again at commit time.
func RecoverOwnershipLocked(c *fsq.DeliveryRoot, g zapgate.Gate, e ReclaimEvidence, candidate string, first, second time.Time, newEnv string) (zapgate.Gate, zapgate.Gate, error) {
	if newEnv != "" && (fsq.ValidateHandle(newEnv) != nil || !e.Reclaimed && newEnv == g.Env) || e.Reclaimed && newEnv != e.NewEnv {
		return zapgate.Gate{}, zapgate.Gate{}, ErrConflict
	}
	if !e.Reclaimed && newEnv != "" {
		if !second.IsZero() {
			return zapgate.Gate{}, zapgate.Gate{}, ErrConflict
		}
		second = first
	}
	return commitRecovery(c, g, e, candidate, first, second, newEnv)
}

// A reclaimed floor has a predecessor but no live destination yet.
func (idx index) reclaimed() bool {
	return idx.epoch != 0 && idx.lastPeer == "" && len(idx.retiredOwners) > 0
}

func (idx index) superseded(env, peer, remote string, epoch uint64) bool {
	for _, b := range idx.retiredOwners {
		if b.Env == env && b.Peer == peer && (b.remote() == remote || epoch <= b.Epoch) {
			return true
		}
	}
	return false
}

// Each recovery retires exactly one incarnation. A later fork or reclaim
// must extend this chain after discharge, never create a second successor.
func (set *journalSet) validateRetirements(g zapgate.Gate, chain []state) error {
	slices.SortFunc(chain, func(a, b state) int { return cmp.Compare(a.generation, b.generation) })
	retired := make(map[string]*state, len(chain))
	var next zapgate.Gate
	for i := range chain {
		r := &chain[i]
		if i > 0 && (r.begin.Env != next.Env || r.begin.local() != next.Incarnation || r.generation <= next.Generation) {
			return ErrJournal
		}
		retired[r.begin.local()] = r
		set.retired[r.tx] = *r
		record := r.records[len(r.records)-1]
		next = reclaimSuccessor(*r, record)
		if next.Generation == 0 || retired[next.Incarnation] != nil {
			return ErrJournal
		}
		set.idx.retiredOwners = append(set.idx.retiredOwners, r.begin)
		// A fork is a new ownership chain. Reclaim keeps the source grant,
		// which differs from the last grant that activated the local gate.
		if next.Env != r.begin.Env {
			set.idx.epoch, set.idx.grant = 0, ""
		} else if a := record.Reclaimed; a != nil {
			if a.Epoch <= set.idx.epoch {
				return ErrJournal
			}
			set.idx.epoch, set.idx.grant = a.Epoch, a.PriorGrant
		}
	}
	last := &chain[len(chain)-1]
	set.reclaimed = last
	for id, item := range set.states {
		if r := retired[item.begin.local()]; r != nil {
			if item.begin.Env != r.begin.Env || item.generation > r.generation || !item.terminal() {
				return ErrJournal
			}
			set.retired[id] = item
		} else if item.begin.local() != next.Incarnation || item.begin.Env != next.Env || item.generation < next.Generation {
			return ErrConflict
		}
	}
	// A crash can leave the predecessor gate in place. After publication
	// the successor stays closed until discharge advances its generation.
	if last.priorGate != nil && g == *last.priorGate {
		return nil
	}
	if g.Incarnation != next.Incarnation || g.Env != next.Env || g.Generation < next.Generation || g.Generation == next.Generation && g != next {
		return ErrConflict
	}
	return nil
}
