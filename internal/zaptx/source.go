package zaptx

import (
	"cmp"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// NextHistory reads the grant chain from local durable evidence. Start
// must repeat authorization under control.lock before recording a begin.
func NextHistory(root string) (History, error) {
	var h History
	err := withControl(root, func(c *fsq.DeliveryRoot, g zapgate.Gate) error {
		_, idx, err := scan(c, g, "")
		if err != nil {
			return err
		}
		if idx.pending != "" {
			return ErrBusy
		}
		h = History{Epoch: idx.epoch, GrantHash: idx.grant, Reclaimed: idx.reclaimed(), Fenced: idx.fenced}
		if h.Epoch == 0 {
			h.GrantHash = strings.Repeat("0", 64)
		}
		return nil
	})
	return h, err
}

// FenceSource rechecks the durable intent while holding control.lock. It also
// finishes a fence that ended while it waited for admitted operations.
// A delayed caller cannot close a successor's gate after an abort.
func FenceSource(m zapgate.Marker, tx string, expected zapgate.Gate) error {
	if !ValidTx(tx) {
		return ErrConflict
	}
	return withControl(m.RootPath, func(c *fsq.DeliveryRoot, g zapgate.Gate) error {
		s, idx, err := scan(c, g, tx)
		if err != nil {
			return err
		}
		open := g.State == zapgate.StateOpen && s.generation == g.Generation
		if g != expected || !open && !s.closingFence(g) || idx.pending != tx || s.begin.Role != Source || s.phase != "fenced" {
			return ErrConflict
		}
		return zapgate.FenceLocked(m, g)
	})
}

// FinishSource applies only this generation's durable terminal record.
// In particular a lost grant response cannot make the source writable.
func FinishSource(root, tx string) error {
	if !ValidTx(tx) {
		return ErrConflict
	}
	return withControl(root, func(c *fsq.DeliveryRoot, g zapgate.Gate) error {
		s, idx, err := scan(c, g, tx)
		if err != nil {
			return err
		}
		if s.phase == "superseded" {
			return ErrSuperseded
		}
		if s.begin.Role != Source || !s.terminal() {
			return ErrConflict
		}
		// A previous append may have lost its final sync. Never reopen
		// admission on the strength of bytes that are merely readable.
		if err := c.SyncRegularNoFollow(filepath.Join("tx", tx+".jsonl")); err != nil {
			return err
		}
		if err := c.SyncDirChain("tx"); err != nil {
			return err
		}
		// A confirmed abort has no return lineage. Retry cleanup even when
		// the source was still open or a previous finalization already reopened it.
		if s.phase == "aborted" {
			if err := c.RemoveAllDirectChild("seal-" + tx); err != nil {
				return err
			}
			if err := c.SyncDir("."); err != nil {
				return err
			}
		}
		if s.view(g).Next == "none" {
			return nil
		}
		if s.generation != g.Generation || g.Generation == ^uint64(0) || idx.pending != tx || g.Reason != zapgate.ReasonTransferFence {
			return ErrConflict
		}
		switch {
		case s.phase == "acked" && g.State == zapgate.StateClosed:
			return zapgate.SetClosedReason(c, g, zapgate.ReasonSurrendered)
		case s.phase == "aborted":
			return zapgate.ReopenFromTransferFence(c, g)
		default:
			return ErrConflict
		}
	})
}

// SourceEvidence is the complete durable continuation of one source transfer.
// Prepared and Grant are already bound to Begin; callers never reconstruct
// them from a peer response after a crash.
type SourceEvidence struct {
	Intent     *SourceIntent
	Generation uint64
	View       View
	Begin      Begin
	Prepared   Prepared
	Grant      Grant
	// Unconfirmed marks a push that the owner settled here. The other computer
	// can still be closed for it.
	Unconfirmed bool
	// SlotPeer is the computer that the slot must name now. It differs from the
	// peer of a cancelled push when the queue moved with another computer since.
	SlotPeer string
}

// ReadSourceEvidence returns one source transaction under control.lock. It is
// recovery evidence, not permission to start a different transaction.
func ReadSourceEvidence(root, tx string) (SourceEvidence, error) {
	var evidence SourceEvidence
	err := withTransaction(root, tx, func(s state, g zapgate.Gate, idx index) error {
		if s.begin.Role != Source {
			return ErrUnauthorized
		}
		evidence = s.sourceEvidence(g)
		evidence.Unconfirmed = idx.unconfirmed(s)
		evidence.SlotPeer = cmp.Or(idx.peer, s.begin.Peer)
		return nil
	})
	return evidence, err
}

// CompleteSourceAck durably records the destination's acknowledgement and
// applies the surrendered gate effect. It is idempotent after a lost append.
func CompleteSourceAck(root, tx string) error {
	evidence, err := ReadSourceEvidence(root, tx)
	if err != nil {
		return err
	}
	if evidence.View.Phase != "acked" {
		if evidence.View.Phase != "granted" {
			return ErrConflict
		}
		if err := Append(root, tx, Record{Phase: "acked"}); err != nil {
			return err
		}
	}
	return FinishSource(root, tx)
}

// ResumeSealLocked authenticates the manifest while the caller holds the
// transfer family lock. Only the pending source may reuse its sealed bytes.
func ResumeSealLocked(c *fsq.DeliveryRoot, g zapgate.Gate, e SourceEvidence) (SourceSeal, error) {
	s, idx, err := scan(c, g, e.View.Tx)
	if err != nil {
		return SourceSeal{}, err
	}
	if idx.pending != s.tx || s.begin.Role != Source || s.begin != e.Begin || s.view(g) != e.View || (s.phase != "sealed" && s.phase != "prepared") || s.generation != g.Generation || g.State != zapgate.StateClosed || g.Reason != zapgate.ReasonTransferFence {
		return SourceSeal{}, ErrConflict
	}
	seal := SourceSeal{Tx: s.tx, Digest: s.digest}
	err = seal.readManifest(c)
	return seal, err
}

// StartSealLocked discards only uncommitted source bytes. The caller holds
// the transfer family lock continuously through CommitSealLocked.
func StartSealLocked(c *fsq.DeliveryRoot, g zapgate.Gate, tx string) (*fsq.DeliveryRoot, error) {
	if !ValidTx(tx) || g.State != zapgate.StateClosed || g.Reason != zapgate.ReasonTransferFence {
		return nil, ErrConflict
	}
	s, idx, err := scan(c, g, tx)
	if err != nil {
		return nil, err
	}
	if idx.pending != tx || s.phase != "fenced" || s.begin.Role != Source || s.generation+1 != g.Generation {
		return nil, ErrConflict
	}
	name := "seal-" + tx
	if info, err := c.Lstat(name); errors.Is(err, os.ErrNotExist) {
		return c.CreateDirectChildExclusive(name, 0700)
	} else if err != nil {
		return nil, err
	} else if !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return nil, ErrConflict
	}
	if err := c.RemoveAllDirectChild(name); err != nil {
		return nil, err
	}
	if err := c.SyncDir("."); err != nil {
		return nil, err
	}
	return c.CreateDirectChildExclusive(name, 0700)
}

// CommitSealLocked binds the durable manifest before another recovery can
// mistake a completed archive for an interrupted build.
func CommitSealLocked(c *fsq.DeliveryRoot, g zapgate.Gate, tx, digest string) error {
	if !ValidTx(tx) || g.State != zapgate.StateClosed || g.Reason != zapgate.ReasonTransferFence {
		return ErrConflict
	}
	return appendTransferLocked(c, g, tx, Record{Phase: "sealed", Digest: digest, At: time.Now().UTC()})
}

// PullHistory permits only a return to the previous source. An interrupted
// handshake can reuse its own begin, never a push or an already fenced grant.
func PullHistory(root, peer string, req Pull) (History, error) {
	var h History
	err := withControl(root, func(c *fsq.DeliveryRoot, g zapgate.Gate) error {
		set, err := validateJournalSet(c, g)
		if err != nil {
			return err
		}
		idx := set.idx
		if idx.superseded(req.Env, peer, req.DstSlot, req.Epoch) {
			return ErrSuperseded
		}
		if req.Env != g.Env || req.Epoch == 0 || req.Epoch != idx.epoch || idx.activeEpoch != idx.epoch || idx.grant != g.GrantHash || g.State != zapgate.StateOpen || g.Reason != "" || peer != idx.lastPeer || req.DstSlot != idx.lastRemote {
			return ErrUnauthorized
		}
		h = History{Epoch: idx.epoch, GrantHash: idx.grant, Fenced: idx.fenced}
		if idx.pending != "" {
			s := set.states[idx.pending]
			b := s.begin
			if s.phase != "begin" || s.records[0].PullHello == "" || s.generation != g.Generation || b.Role != Source || b.Peer != peer || b.DstSlot != req.DstSlot || b.Epoch != req.Epoch+1 || b.Predecessor != idx.grant {
				return ErrBusy
			}
			h.PendingTx, h.Pending = idx.pending, &b
		}
		return nil
	})
	return h, err
}

// PullSourceEvidence binds recovery to a pull on the authenticated slot.
// Never let a recovery request turn an ordinary push into a remote abort.
func PullSourceEvidence(root, peer string, req Pull) (SourceEvidence, error) {
	var e SourceEvidence
	if !ValidTx(req.ResumeTx) || req.Epoch == ^uint64(0) {
		return e, ErrUnauthorized
	}
	err := withControl(root, func(c *fsq.DeliveryRoot, g zapgate.Gate) error {
		s, idx, err := scan(c, g, req.ResumeTx)
		if err != nil {
			return err
		}
		if idx.superseded(req.Env, peer, req.DstSlot, req.Epoch) {
			return ErrSuperseded
		}
		b := s.begin
		if s.phase == "" || s.phase == "superseded" || s.records[0].PullHello == "" || b.Role != Source || b.SrcSlot != g.Incarnation || b.Peer != peer || b.Env != req.Env || b.DstSlot != req.DstSlot || b.Epoch != req.Epoch+1 {
			return ErrUnauthorized
		}
		if idx.pending != req.ResumeTx && (idx.pending != "" || !s.terminal() || s.phase == "acked" && idx.epoch != b.Epoch || s.phase == "aborted" && idx.grant != b.Predecessor) {
			return ErrConflict
		}
		if req.AbortOnly && (s.phase == "granted" || s.phase == "acked") {
			return ErrConflict
		}
		e = s.sourceEvidence(g)
		return nil
	})
	return e, err
}

func (s state) sourceEvidence(g zapgate.Gate) SourceEvidence {
	var evidence SourceEvidence
	evidence.View = s.view(g)
	evidence.Generation = s.generation
	for _, r := range s.records {
		if r.Phase == "fenced" {
			evidence.Intent = r.Intent
		}
	}
	evidence.Begin = s.begin
	evidence.Prepared = s.prepared
	evidence.Grant = Grant{Tx: s.tx, Epoch: s.begin.Epoch, GrantHash: GrantDigest(s.tx, s.begin, s.prepared)}
	return evidence
}
