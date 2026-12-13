package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zapslot"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
)

// destinationInstaller is the required installation seam. The destination
// handler owns the transaction evidence and chunk staging; installing a staged
// generation (root state plus Git worktrees) and activating it is a separate,
// separately-owned component. Until a real installer is wired in, the handler
// refuses every offer before offer_ok, so it can never accept or grant a
// transfer it cannot install.
type destinationInstaller interface {
	// Plan verifies the staged artifacts form a complete, installable
	// generation (root state and every Git worktree) and returns the epoch the
	// install will activate. It runs after every artifact is digest-verified
	// and closure-checked, before prepared is journaled.
	Plan(ctx context.Context, staging string, artifacts []zaptx.Artifact) (epoch uint64, err error)
	// Activate installs the planned generation live and returns the activated
	// epoch. It is the one-way door: after Activate the destination owns the
	// environment. The active journal record is written by the caller.
	Activate(ctx context.Context, staging string) (epoch uint64, err error)
}

// destination implements TransferHandler for the receiving host. One serve
// child owns one destination; the slot is fixed at construction and revalidated
// against durable state at each step. Construction and probes take no locks and
// write nothing.
type destination struct {
	ctx  context.Context
	slot zapslot.Slot

	// install is nil until the real installer lands. A nil installer refuses
	// at PreflightOffer, before offer_ok.
	install destinationInstaller

	// Per-transaction state, valid only between AuthorizeHello and Close.
	tx       string
	begin    zaptx.Begin
	prepared zaptx.Prepared
	staging  *fsq.DeliveryRoot
	// closed reports whether Close already released the staging directory.
	closed bool
}

// newDestination builds a destination handler for one pinned peer connection.
// The installer is injected separately; newDestination never takes a lock or
// writes to the environment.
func newDestination(ctx context.Context, slot zapslot.Slot) *destination {
	return &destination{ctx: ctx, slot: slot}
}

// withInstaller wires the installation seam. It is separate from the
// constructor so the serve child can construct a refusing destination before
// the installer component exists.
func (d *destination) withInstaller(install destinationInstaller) {
	d.install = install
}

// AuthorizeHello validates the peer's hello against durable local evidence,
// then fences the destination and records the begin. A reused transaction or a
// second in-flight transaction is refused by the journal.
func (d *destination) AuthorizeHello(peer string, request zaptx.Hello) error {
	if peer != d.slot.PeerHostID {
		return zaptx.ErrUnauthorized
	}
	current, err := zapslot.Load(request.Env)
	if err != nil || current != d.slot {
		return zaptx.ErrConflict
	}
	local := zaptx.Slot{Env: d.slot.Env, Local: d.slot.Incarnation, Remote: request.SrcSlot, Peer: d.slot.PeerHostID, Role: zaptx.Destination}
	if request.Role == zaptx.Destination {
		// A return: this host is the source for the pull direction.
		local.Role = zaptx.Source
		local.Remote = request.DstSlot
	}
	if err := zaptx.AuthorizeHello(d.slot.Root, peer, request, local); err != nil {
		return err
	}
	// Fence, then record the begin under the transaction lock. Start repeats
	// authorization under control.lock before any mutation.
	g, m, err := zapgate.Status(d.slot.Root)
	if err != nil {
		return err
	}
	if m.Incarnation != d.slot.Incarnation || m.Control != d.slot.Control {
		return zaptx.ErrConflict
	}
	if err := zapgate.FenceLocked(m, g); err != nil {
		return err
	}
	// NextHistory takes control.lock, so it must run before Start; Start's
	// authority callback already holds that lock and must not re-acquire it.
	hist, err := zaptx.NextHistory(d.slot.Root)
	if err != nil {
		return err
	}
	remote := request
	if err := zaptx.Start(d.slot.Root, peer, remote, func(*fsq.DeliveryRoot) (zaptx.Slot, zaptx.History, error) {
		now, err := zapslot.Load(request.Env)
		if err != nil || now != d.slot {
			return zaptx.Slot{}, zaptx.History{}, zaptx.ErrUnauthorized
		}
		return local, hist, nil
	}); err != nil {
		return err
	}
	d.tx = request.Tx
	// Start records the local begin with the opposite role to the peer's hello.
	role := zaptx.Destination
	if request.Role == zaptx.Destination {
		role = zaptx.Source
	}
	d.begin = zaptx.Begin{Env: request.Env, SrcSlot: request.SrcSlot, DstSlot: request.DstSlot, Peer: peer, Role: role, Epoch: request.Epoch, Predecessor: request.Predecessor, Nonce: request.Nonce}
	return nil
}

// PreflightOffer validates the offer before offer_ok (A16): the transaction
// must match the begun transfer, an installer must be configured, and the
// artifact set must be exactly the root archive followed by the worktree
// exports in committed scope order.
func (d *destination) PreflightOffer(offer zaptx.Offer) error {
	if d.tx == "" || offer.Tx != d.tx {
		return zaptx.ErrConflict
	}
	if d.install == nil {
		return errors.New("NOT_SUPPORTED: destination installer is not configured")
	}
	if len(offer.Artifacts) == 0 {
		return errors.New("PROTO_MISMATCH: offer carries no artifacts")
	}
	names := make(map[string]bool, len(offer.Artifacts))
	for i, a := range offer.Artifacts {
		if a.Size < 0 || !validHex(a.SHA256, 64) || names[a.Name] {
			return errors.New("PROTO_MISMATCH: malformed or duplicate artifact descriptor")
		}
		names[a.Name] = true
		if i == 0 {
			if a.Name != "root" {
				return fmt.Errorf("PROTO_MISMATCH: first artifact must be the root archive, got %q", a.Name)
			}
			continue
		}
		if want := fmt.Sprintf("repo-%d", i-1); a.Name != want {
			return fmt.Errorf("PROTO_MISMATCH: artifact %d must be %q, got %q", i, want, a.Name)
		}
	}
	return nil
}

// Offer streams each artifact in descriptor order into the private staging
// directory, verifies its digest, proves closure, and stages the import. On any
// failure it keeps draining the declared bytes so the wire can discard them,
// then returns the refusal (A16).
func (d *destination) Offer(offer zaptx.Offer, reader io.Reader) error {
	if d.tx == "" || offer.Tx != d.tx {
		return drainOffer(reader, offer, zaptx.ErrConflict)
	}
	if d.install == nil {
		return drainOffer(reader, offer, errors.New("NOT_SUPPORTED: destination installer is not configured"))
	}
	if err := d.openStaging(); err != nil {
		return drainOffer(reader, offer, err)
	}
	var firstErr error
	for _, a := range offer.Artifacts {
		if err := d.stageArtifact(a, reader); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if firstErr != nil {
		return firstErr
	}
	// prepared digest must equal the manifest digest over the descriptors.
	manifest, err := json.Marshal(offer.Artifacts)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(manifest)
	digest := hex.EncodeToString(sum[:])
	if offer.ManifestDigest != "" && offer.ManifestDigest != digest {
		return zaptx.ErrConflict
	}
	// Build the verified install plan (root + every Git worktree). The plan is
	// the complete, installable generation; a refusal here means no prepared
	// record is ever journaled.
	if _, err := d.install.Plan(d.ctx, d.stagingPath(), offer.Artifacts); err != nil {
		return err
	}
	nonce, err := zapRandomID()
	if err != nil {
		return err
	}
	d.prepared = zaptx.Prepared{Tx: d.tx, Digest: digest, Nonce: nonce}
	return nil
}

// Prepared journals the durable prepared evidence and returns it. The append
// precedes any external effect; the prepared nonce is fresh and differs from
// the begin nonce.
func (d *destination) Prepared() (zaptx.Prepared, error) {
	if d.tx == "" || d.prepared.Tx == "" {
		return zaptx.Prepared{}, zaptx.ErrConflict
	}
	if err := zaptx.Append(d.slot.Root, d.tx, zaptx.Record{Phase: "prepared", Digest: d.prepared.Digest, Nonce: d.prepared.Nonce}); err != nil {
		return zaptx.Prepared{}, err
	}
	return d.prepared, nil
}

// Grant verifies the grant hash against the begin and prepared evidence and
// journals the grant. After Grant the transaction cannot be aborted locally.
func (d *destination) Grant(grant zaptx.Grant) error {
	if d.tx == "" || grant.Tx != d.tx || grant.Epoch != d.begin.Epoch {
		return zaptx.ErrConflict
	}
	want := zaptx.GrantDigest(d.tx, d.begin, d.prepared)
	if grant.GrantHash != want {
		return zaptx.ErrConflict
	}
	return zaptx.Append(d.slot.Root, d.tx, zaptx.Record{Phase: "granted", GrantHash: grant.GrantHash})
}

// Activated installs the staged generation (the one-way door), journals the
// durable active record, then reopens admission with the new generation.
func (d *destination) Activated(act zaptx.Activated) (zaptx.Activated, error) {
	if d.tx == "" || act.Tx != d.tx {
		return zaptx.Activated{}, zaptx.ErrConflict
	}
	if d.install == nil {
		return zaptx.Activated{}, zaptx.ErrConflict
	}
	epoch, err := d.install.Activate(d.ctx, d.stagingPath())
	if err != nil {
		return zaptx.Activated{}, err
	}
	if epoch != d.begin.Epoch {
		return zaptx.Activated{}, zaptx.ErrConflict
	}
	if err := zaptx.Append(d.slot.Root, d.tx, zaptx.Record{Phase: "active", Epoch: epoch}); err != nil {
		return zaptx.Activated{}, err
	}
	if err := zaptx.FinishDestination(d.slot.Root, d.tx); err != nil {
		return zaptx.Activated{}, err
	}
	return zaptx.Activated{Tx: d.tx, Epoch: epoch}, nil
}

// Ack acknowledges a return (pull) transfer the source has completed. The
// destination role does not drive Ack; it is a no-op beyond validation.
func (d *destination) Ack(tx string) error {
	if tx == "" || tx != d.tx {
		return zaptx.ErrConflict
	}
	return nil
}

// Abort records a durable abort and reopens the destination without installing
// anything. After a grant (or when the grant outcome is uncertain) it refuses
// and leaves recovery to the recover path.
func (d *destination) Abort(tx string) error {
	if tx == "" || tx != d.tx {
		return zaptx.ErrConflict
	}
	if err := zaptx.Append(d.slot.Root, tx, zaptx.Record{Phase: "aborted", Reason: "offer refused"}); err != nil {
		return err
	}
	return zaptx.FinishDestination(d.slot.Root, tx)
}

// Close releases the per-transaction staging directory and closure-verification
// scratch. It never touches live environment state.
func (d *destination) Close() error {
	if d.closed {
		return nil
	}
	d.closed = true
	var errs []error
	if d.staging != nil {
		if err := d.staging.Close(); err != nil {
			errs = append(errs, err)
		}
		if d.slot.Control != "" && d.tx != "" {
			_ = os.RemoveAll(filepath.Join(d.slot.Control, "receive-"+d.tx))
		}
	}
	return errors.Join(errs...)
}

// --- staging helpers ---

func (d *destination) stagingPath() string {
	if d.staging == nil {
		return ""
	}
	return filepath.Join(d.slot.Control, "receive-"+d.tx)
}

func (d *destination) openStaging() error {
	if d.staging != nil {
		return nil
	}
	g, m, err := zapgate.Status(d.slot.Root)
	if err != nil {
		return err
	}
	_ = g
	if m.Control != d.slot.Control {
		return zaptx.ErrConflict
	}
	id, err := fsq.SnapshotDeliveryRoot(m.Control)
	if err != nil {
		return err
	}
	c, err := fsq.OpenDeliveryRoot(m.Control, id)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	stage, err := c.CreateDirectChildExclusive("receive-"+d.tx, 0700)
	if err != nil {
		return err
	}
	d.staging = stage
	return nil
}

// stageArtifact reads exactly a.Size bytes, writes them to a generated local
// filename inside staging, and verifies the SHA256. A short read, digest
// mismatch, or oversize send is refused; the caller drains the rest.
func (d *destination) stageArtifact(a zaptx.Artifact, reader io.Reader) error {
	name := strings.NewReplacer("/", "_", "\\", "_", "..", "_").Replace(a.Name) + ".tar"
	hash := sha256.New()
	var written int64
	err := d.staging.CreateExclusiveStream(name, 0600, func(w io.Writer) error {
		n, err := io.CopyN(io.MultiWriter(w, hash), reader, a.Size)
		written = n
		return err
	})
	if err != nil {
		return fmt.Errorf("OFFER_FAILED: staging %q: %w", a.Name, err)
	}
	if written != a.Size {
		return fmt.Errorf("OFFER_FAILED: artifact %q short: wrote %d of %d bytes", a.Name, written, a.Size)
	}
	if hex.EncodeToString(hash.Sum(nil)) != a.SHA256 {
		return fmt.Errorf("OFFER_FAILED: artifact %q digest mismatch", a.Name)
	}
	return nil
}

// drainOffer discards the declared artifact bytes so the wire can finish the
// exchange, then returns the refusal.
func drainOffer(reader io.Reader, offer zaptx.Offer, refusal error) error {
	var total int64
	for _, a := range offer.Artifacts {
		if a.Size > 0 {
			total += a.Size
		}
	}
	if total > 0 {
		_, _ = io.CopyN(io.Discard, reader, total)
	}
	return refusal
}

func validHex(s string, n int) bool {
	if len(s) != n {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}
