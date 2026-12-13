package zaptx

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

const maxJournalBytes = 32 << 10 // At most six records, including escaped labels.

type entry struct {
	Tx         string `json:"tx"`
	Generation uint64 `json:"generation"`
	Record
}

// openControl opens the physical control directory without acquiring its
// lock. Callers that mutate or remove state must already hold control.lock.
func openControl(m zapgate.Marker) (*fsq.DeliveryRoot, error) {
	physical, err := filepath.EvalSymlinks(m.Control)
	if err != nil || physical != m.Control {
		return nil, ErrJournal
	}
	id, err := fsq.SnapshotDeliveryRoot(physical)
	if err != nil {
		return nil, err
	}
	c, err := fsq.OpenDeliveryRoot(physical, id)
	if err != nil {
		return nil, err
	}
	if c.FileInfo().Mode().Perm()&0077 != 0 {
		_ = c.Close()
		return nil, ErrJournal
	}
	return c, nil
}

// withControl takes the same lock as pause and resume. Revalidate the
// binding after locking and read the gate through the pinned directory.
func withControl(root string, run func(*fsq.DeliveryRoot, zapgate.Gate) error) error {
	_, m, err := zapgate.Status(root)
	if err != nil {
		return err
	}
	c, err := openControl(m)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	f, info, err := c.OpenRegularNoFollow(zapgate.ControlLockName)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if !fsq.SingleLink(info) {
		return ErrJournal
	}
	if err := lock.Lock(f); err != nil {
		return err
	}
	after, err := c.Lstat(zapgate.ControlLockName)
	if err != nil || !os.SameFile(info, after) {
		return ErrJournal
	}
	g, current, err := zapgate.Status(root)
	if err != nil || current != m {
		return ErrJournal
	}
	raw, err := c.ReadRegularNoFollow(zapgate.GateName)
	var pinned zapgate.Gate
	if err != nil || format.RejectDuplicateJSONKeysFold(raw, "") != nil || json.Unmarshal(raw, &pinned) != nil || pinned != g {
		return ErrJournal
	}
	return run(c, g)
}

func load(c *fsq.DeliveryRoot, g zapgate.Gate, tx string) (state, error) {
	s := state{tx: tx}
	f, info, err := c.OpenRegularNoFollow(filepath.Join("tx", tx+".jsonl"))
	if err != nil {
		return state{}, err
	}
	defer func() { _ = f.Close() }()
	if !fsq.SingleLink(info) || info.Mode().Perm() != 0600 {
		return state{}, ErrJournal
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxJournalBytes+1))
	if err != nil || len(raw) == 0 || len(raw) > maxJournalBytes || raw[len(raw)-1] != '\n' {
		return state{}, ErrJournal
	}
	for line := range bytes.Lines(raw) {
		var e entry
		if json.Unmarshal(line, &e) != nil || e.Tx != tx || e.Generation < s.generation || e.Generation > g.Generation || s.advance(e.Record) != nil {
			return state{}, ErrJournal
		}
		if e.Phase == "begin" && e.Prior != nil && e.Prior.Generation != e.Generation {
			return state{}, ErrJournal
		}
		s.generation = e.Generation
		// Accept only the encoding we wrote. This also rejects duplicate fields,
		// unknown keys and incomplete lines that might disguise a grant.
		encoded, err := json.Marshal(e)
		if err != nil || !bytes.Equal(line, append(encoded, '\n')) {
			return state{}, ErrJournal
		}
	}
	if s.begin.Env != g.Env || s.begin.local() != g.Incarnation {
		return state{}, ErrConflict
	}
	return s, nil
}

// AuthorizeHello validates a transaction against read-only local journal
// evidence. It does not write a begin record or take control.lock; Start
// repeats authorization under the transaction lock before any mutation. It is
// the error-only wrapper over AuthorizedHistory.
func AuthorizeHello(root, authenticatedPeer string, h Hello, slot Slot) error {
	_, err := AuthorizedHistory(root, authenticatedPeer, h, slot)
	return err
}

// AuthorizedHistory validates a transaction against read-only local journal
// evidence and returns the history a destination needs to Start. Unlike
// NextHistory it does not refuse a pending transaction: for an exact reconnect
// of the pending transaction it returns that pending begin (from the scan, no
// second load) so Authorize can validate the replay; for a second in-flight
// transaction it refuses. The history is returned only after Authorize passes;
// on any error it is empty. It does not write a begin record or take
// control.lock; Start repeats authorization under the transaction lock before
// any mutation.
func AuthorizedHistory(root, authenticatedPeer string, h Hello, slot Slot) (History, error) {
	gate, marker, err := zapgate.Status(root)
	if err != nil {
		return History{}, err
	}
	if slot.Env != marker.Env || slot.Local != marker.Incarnation {
		return History{}, ErrUnauthorized
	}
	control, err := openControl(marker)
	if err != nil {
		return History{}, err
	}
	defer func() { _ = control.Close() }()
	current, idx, err := scan(control, gate, h.Tx)
	if err != nil {
		return History{}, err
	}
	history := History{Epoch: idx.epoch, GrantHash: idx.grant}
	if idx.epoch == 0 {
		history.GrantHash = "0000000000000000000000000000000000000000000000000000000000000000"
	}
	if idx.pending != "" && !current.terminal() {
		if idx.pending != h.Tx {
			return History{}, ErrBusy
		}
		// Exact reconnect: the scan already loaded this transaction's state,
		// so current.begin is the pending begin. No second load.
		history.PendingTx = h.Tx
		pending := current.begin
		history.Pending = &pending
		if idx.epoch == 0 {
			history.GrantHash = current.begin.Predecessor
		}
	}
	if current.terminal() && current.phase != "aborted" {
		b := Begin{Env: h.Env, SrcSlot: h.SrcSlot, DstSlot: h.DstSlot, Role: opposite(h.Role), Peer: authenticatedPeer, Epoch: h.Epoch, Predecessor: h.Predecessor, Nonce: h.Nonce}
		if (idx.pending != "" && idx.pending != h.Tx) || current.begin != b || h.Predecessor != current.begin.Predecessor {
			return History{}, ErrConflict
		}
		history = History{Epoch: current.begin.Epoch - 1, GrantHash: current.begin.Predecessor}
	}
	if err := Authorize(authenticatedPeer, h, slot, history); err != nil {
		return History{}, err
	}
	return history, nil
}

// SourceSeal identifies the local artifacts sealed before surrender. Digest
// authenticates the descriptor manifest, which in turn binds each artifact.
type SourceSeal struct {
	Tx, Digest string
	Artifacts  []Artifact
}

// PrepareLineageLocked runs inside zapgate.WithTransferFamily before staging.
// A nil seal on success means first import. A return must reverse the same
// pair of slots and descend from the most recent acknowledged source grant.
func PrepareLineageLocked(c *fsq.DeliveryRoot, g zapgate.Gate, tx string) (Begin, *SourceSeal, error) {
	if !ValidTx(tx) || g.State != zapgate.StateClosed || g.Reason != zapgate.ReasonTransferFence {
		return Begin{}, nil, ErrConflict
	}
	s, idx, err := scan(c, g, tx)
	if err != nil {
		return Begin{}, nil, err
	}
	b := s.begin
	if idx.pending != tx || s.phase != "begin" || b.Role != Destination || !s.destinationGate(g) || b.Epoch != idx.epoch+1 {
		return Begin{}, nil, ErrConflict
	}
	if idx.epoch == 0 {
		if s.prior.State != zapgate.StateOpen || b.Predecessor != strings.Repeat("0", 64) {
			return Begin{}, nil, ErrConflict
		}
		return b, nil, nil
	}
	if !idx.acked || s.prior.Reason != zapgate.ReasonSurrendered || b.Predecessor != idx.grant ||
		b.Peer != idx.lastPeer || b.SrcSlot != idx.lastRemote {
		return Begin{}, nil, ErrConflict
	}
	seal := idx.seal
	if err := seal.readManifest(c); err != nil {
		return Begin{}, nil, fmt.Errorf("PARKED_DIVERGED: repair prior source seal %s: %w", seal.Tx, err)
	}
	return b, &seal, nil
}

// readManifest verifies the exact descriptor bytes recorded at surrender.
// The caller still has to verify each artifact against its descriptor.
func (s *SourceSeal) readManifest(c *fsq.DeliveryRoot) error {
	f, info, err := c.OpenRegularNoFollow(filepath.Join("seal-"+s.Tx, "manifest.json"))
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	const limit = 64 << 10 // An offer must fit in a single wire header.
	if !fsq.SingleLink(info) || info.Mode().Perm() != 0600 || info.Size() > limit {
		return ErrJournal
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return err
	}
	sum := sha256.Sum256(data)
	if len(data) > limit || hex.EncodeToString(sum[:]) != s.Digest || json.Unmarshal(data, &s.Artifacts) != nil {
		return ErrJournal
	}
	return ValidateArtifacts(s.Artifacts)
}

type index struct {
	seal                 SourceSeal
	lastPeer, lastRemote string
	acked                bool
	fenced               bool
	activeEpoch          uint64
	activeAt             time.Time
	activeGrant          string
	pending              string
	epoch                uint64
	grant                string
}

// Fail closed on torn records or competing attempts. Keep the newest
// consumed grant as a floor even if the caller supplies stale history.
func scan(c *fsq.DeliveryRoot, g zapgate.Gate, tx string) (state, index, error) {
	var idx index
	s := state{tx: tx}
	info, err := c.Lstat("tx")
	if errors.Is(err, os.ErrNotExist) {
		return s, idx, nil
	}
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return state{}, idx, ErrJournal
	}
	entries, err := c.ReadDir("tx")
	if err != nil {
		return state{}, idx, err
	}

	consumed := make(map[uint64]bool)
	for _, file := range entries {
		id, ok := strings.CutSuffix(file.Name(), ".jsonl")
		if !ok || !hexID(id, 32) {
			return state{}, idx, ErrJournal
		}
		item, err := load(c, g, id)
		if err != nil {
			return state{}, idx, err
		}
		for _, record := range item.records {
			idx.fenced = idx.fenced || record.Phase == "fenced"
			if record.Phase == "active" && record.Epoch > idx.activeEpoch {
				idx.activeEpoch, idx.activeAt = record.Epoch, record.At
				idx.activeGrant = GrantDigest(item.tx, item.begin, item.prepared)
			}
		}
		if item.phase == "acked" || item.phase == "active" {
			if consumed[item.begin.Epoch] {
				return state{}, idx, ErrJournal
			}
			consumed[item.begin.Epoch] = true
			if item.begin.Epoch > idx.epoch {
				idx.acked = item.phase == "acked"
				idx.seal = SourceSeal{Tx: item.tx, Digest: item.digest}
				idx.lastPeer, idx.lastRemote = item.begin.Peer, item.begin.remote()
				idx.epoch = item.begin.Epoch
				idx.grant = GrantDigest(item.tx, item.begin, item.prepared)
			}
		}
		if !item.terminal() || item.view(g).Next == "inspect" {
			if idx.pending != "" {
				return state{}, idx, ErrJournal
			}
			idx.pending = id
		}
		if id == tx {
			s = item
		}
	}
	return s, idx, nil
}

// Authority reads the operator reservation and current grant from the
// pinned control directory under control.lock. The transport must never
// construct these facts from the hello frame.
type Authority func(*fsq.DeliveryRoot) (Slot, History, error)

// Start records the first step only after authorization. A replay can
// retrieve the earlier result but can never create a fresh grant.
func Start(root, authenticatedPeer string, h Hello, authority Authority) error {
	if authority == nil {
		return ErrUnauthorized
	}
	b := Begin{Env: h.Env, SrcSlot: h.SrcSlot, DstSlot: h.DstSlot, Role: opposite(h.Role), Peer: authenticatedPeer, Epoch: h.Epoch, Predecessor: h.Predecessor, Nonce: h.Nonce}
	return appendStep(root, h.Tx, Record{Phase: "begin", Begin: &b}, func(c *fsq.DeliveryRoot, s state) error {
		slot, history, err := authority(c)
		if err != nil {
			return err
		}
		if s.phase != "" {
			if s.begin != b {
				return ErrConflict
			}
			// Replays of a finished transaction are matched to its original
			// immutable binding, never to a successor using the same tx id.
			if s.terminal() && slot.Peer == s.begin.Peer && slot.Env == s.begin.Env && slot.Local == s.begin.local() && slot.Remote == s.begin.remote() && h.Proto == 1 {
				return nil
			}
		}
		return Authorize(authenticatedPeer, h, slot, history)
	})
}

// Append persists a single transition before the caller performs its effect.
// A retry of an identical step never appends a second copy. The caller must
// consult Read for the current phase before attempting any external effect.
func Append(root, tx string, r Record) error {
	if r.Phase == "begin" {
		return ErrUnauthorized
	}
	return appendStep(root, tx, r, nil)
}

func appendStep(root, tx string, r Record, authorize func(*fsq.DeliveryRoot, state) error) error {
	if !ValidTx(tx) {
		return ErrConflict
	}
	return withControl(root, func(c *fsq.DeliveryRoot, g zapgate.Gate) error {
		s, idx, err := scan(c, g, tx)
		if err != nil {
			return err
		}
		if authorize != nil {
			if err := authorize(c, s); err != nil {
				return err
			}
		}
		if r.Phase == "begin" && r.Begin.Role == Destination {
			if s.phase != "" {
				r.Prior = s.prior
			} else {
				if idx.pending != "" {
					return ErrBusy
				}
				fresh := idx.epoch == 0 && g.State == zapgate.StateOpen
				returning := idx.acked && g.Reason == zapgate.ReasonSurrendered
				if !validPrior(g) || !fresh && !returning {
					return ErrConflict
				}
				r.Prior = &g
			}
		}
		name := tx + ".jsonl"
		for _, prior := range s.records {
			if prior.Phase == r.Phase {
				if !reflect.DeepEqual(prior, r) {
					return ErrConflict
				}
				// A previous append may have failed its final sync.
				if err := c.SyncRegularNoFollow(filepath.Join("tx", name)); err != nil {
					return err
				}
				if err := c.SyncDirChain("tx"); err != nil {
					return err
				}
				if r.Phase == "begin" && s.prior != nil && s.phase == "begin" {
					if idx.pending != tx || !s.destinationGate(g) {
						return ErrConflict
					}
					return beginDestination(root, c, g)
				}
				return nil
			}
		}
		if idx.pending != "" && idx.pending != tx {
			return ErrBusy
		}
		if r.Phase == "begin" && idx.epoch != 0 && (r.Begin.Epoch != idx.epoch+1 || r.Begin.Predecessor != idx.grant) {
			return ErrConflict
		}
		if err := s.advance(r); err != nil {
			return err
		}
		if s.begin.Env != g.Env || s.begin.local() != g.Incarnation {
			return ErrConflict
		}
		fenced := g.State == zapgate.StateClosed && g.Reason == zapgate.ReasonTransferFence
		openSource := s.begin.Role == Source && g.State == zapgate.StateOpen && g.Reason == ""
		closingAbort := r.Phase == "aborted" && s.begin.Role == Source && g.State == zapgate.StateClosing && g.Reason == zapgate.ReasonTransferFence
		allowedOpen := openSource && (r.Phase == "begin" || r.Phase == "fenced" || r.Phase == "aborted")
		if s.prior != nil {
			if !s.destinationGate(g) || !fenced && r.Phase != "begin" && r.Phase != "aborted" {
				return ErrConflict
			}
		} else if !fenced && !closingAbort && !allowedOpen {
			return ErrConflict
		}
		raw, err := json.Marshal(entry{Tx: tx, Generation: g.Generation, Record: r})
		if err != nil {
			return err
		}
		if _, err := c.AppendLedgerLine("tx", name, append(raw, '\n')); err != nil {
			return err
		}
		if err := c.SyncDirChain("tx"); err != nil {
			return err
		}
		if r.Phase == "begin" && s.prior != nil {
			return beginDestination(root, c, g)
		}
		return nil
	})
}

// Observation describes durable local evidence without taking control.lock.
// It cannot substitute for an authorization check at transaction start.
type Observation struct {
	Surrendered bool
	Fenced      bool
	Activated   bool
	Epoch       uint64
}

// TenureStart returns the activation time of the latest local destination
// epoch. The original source has no lower bound. This read also runs under
// the source fence, so it must neither acquire control.lock nor reject the
// ongoing source transfer.
func TenureStart(root string) (time.Time, bool, error) {
	g, m, err := zapgate.Status(root)
	if err != nil {
		return time.Time{}, false, err
	}
	c, err := openControl(m)
	if err != nil {
		return time.Time{}, false, err
	}
	defer func() { _ = c.Close() }()
	_, idx, err := scan(c, g, "")
	if err != nil {
		return time.Time{}, false, err
	}
	after, current, err := zapgate.Status(root)
	if err != nil || idx.activeGrant != g.GrantHash || after != g || current != m || c.VerifyBase() != nil {
		return time.Time{}, false, ErrJournal
	}
	return idx.activeAt, idx.activeEpoch != 0, nil
}

// Observe refuses competing or incomplete attempts. Callers hold the
// appropriate lock or recheck the binding and gate before acting.
func Observe(m zapgate.Marker, g zapgate.Gate) (Observation, error) {
	if g.Env != m.Env || g.Incarnation != m.Incarnation {
		return Observation{}, ErrJournal
	}
	c, err := openControl(m)
	if err != nil {
		return Observation{}, err
	}
	defer func() { _ = c.Close() }()
	_, idx, err := scan(c, g, "")
	if err != nil {
		return Observation{}, err
	}
	if idx.pending != "" {
		return Observation{}, ErrBusy
	}
	return Observation{Surrendered: idx.acked && g.State == zapgate.StateClosed && g.Reason == zapgate.ReasonSurrendered, Fenced: idx.fenced, Activated: idx.activeEpoch != 0, Epoch: idx.epoch}, nil
}

// withTransaction runs fn under control.lock with the scanned state for tx,
// after validating tx and rejecting an unknown transaction. Read and
// DestinationEvidence share this single locked lookup.
func withTransaction(root, tx string, fn func(s state, g zapgate.Gate) error) error {
	if !ValidTx(tx) {
		return ErrConflict
	}
	return withControl(root, func(c *fsq.DeliveryRoot, g zapgate.Gate) error {
		s, _, err := scan(c, g, tx)
		if err != nil {
			return err
		}
		if s.phase == "" {
			return errors.New("TX_UNKNOWN: no local transaction record")
		}
		return fn(s, g)
	})
}

// Read returns advice only. It does not contact the peer or change admission.
func Read(root, tx string) (View, error) {
	var v View
	err := withTransaction(root, tx, func(s state, g zapgate.Gate) error {
		v = s.view(g)
		return nil
	})
	return v, err
}

// DestinationEvidence returns one snapshot of a destination transaction's
// durable evidence under control.lock: its phase, begin, prepared record and
// plan digest. It lets a reconnected or fresh destination handler restore the
// prepared evidence (including the prepared nonce, which the public View omits)
// so a duplicate Prepared is idempotent and the original Grant still verifies.
// An unknown transaction or a non-destination transaction is rejected.
func DestinationEvidence(root, tx string) (phase string, begin Begin, prepared Prepared, plan string, err error) {
	err = withTransaction(root, tx, func(s state, _ zapgate.Gate) error {
		if s.begin.Role != Destination {
			return ErrUnauthorized
		}
		phase, begin, prepared, plan = s.phase, s.begin, s.prepared, s.plan
		return nil
	})
	if err != nil {
		return "", Begin{}, Prepared{}, "", err
	}
	return phase, begin, prepared, plan, nil
}
