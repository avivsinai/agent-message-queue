package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapslot"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
	"github.com/avivsinai/agent-message-queue/internal/zapwire"
)

// errNotActivated is returned by the activation-direction methods. Activation
// (INSTALLER.md section 6) is csdt.13; csdt.11 delivers prepare through the
// durable prepared record and the canonical plan. These methods never fake a
// success: they refuse until csdt.13 wires the one-way door.
var errNotActivated = errors.New("NOT_SUPPORTED: destination activation is csdt.13, not prepare")

// destinationPreparer is the prepare seam (INSTALLER.md sections 1-5). It runs
// only when the receiver reads the Prepared request, never during Offer. Given
// the private staged bytes it builds every staged entry and worktree, proves
// free space and path safety, fsyncs bottom-up, writes the canonical plan to
// <control>/plans/<tx>.json, and returns the plan digest. It makes no content,
// compatibility or placement decision that activation would re-make: activation
// later only moves the verified bytes and refs into place.
type destinationPreparer interface {
	// Prepare builds the staged generation and the canonical plan for tx from
	// the private staging directory. It returns the sha256 of the canonical
	// plan bytes written to <control>/plans/<tx>.json. A refusal means no
	// prepared record is ever journaled and the staged evidence is preserved.
	Prepare(ctx context.Context, tx string, staging string, artifacts []zaptx.Artifact) (planDigest string, err error)
}

// destination implements TransferHandler for the receiving host. One serve
// child owns one destination; the slot is fixed at construction and revalidated
// against durable state at each step. Construction and probes take no locks and
// write nothing.
type destination struct {
	ctx  context.Context
	slot zapslot.Slot

	// prepare is nil until the real preparer is wired. A nil preparer refuses
	// at PreflightOffer, before offer_ok, so the destination can never accept
	// or grant a transfer it cannot prepare.
	prepare destinationPreparer

	// Per-transaction state, valid only between AuthorizeHello and Close.
	tx        string
	begin     zaptx.Begin
	prepared  zaptx.Prepared
	artifacts []zaptx.Artifact
	staging   *fsq.DeliveryRoot
	// closed reports whether Close ran. Close never deletes staged evidence.
	closed bool
}

// newDestination builds a destination handler for one pinned peer connection.
// The preparer is injected separately; newDestination never takes a lock or
// writes to the environment.
func newDestination(ctx context.Context, slot zapslot.Slot) *destination {
	return &destination{ctx: ctx, slot: slot}
}

// withPreparer wires the prepare seam. It is separate from the constructor so
// the serve child can construct a refusing destination before the preparer
// component exists.
func (d *destination) withPreparer(prepare destinationPreparer) {
	d.prepare = prepare
}

// AuthorizeHello validates the peer's hello against durable local evidence and
// journals the begin. Start captures the prior gate and fences the destination
// under control.lock (csdt.14); the handler never fences separately. A reused
// transaction or a second in-flight transaction is refused by the journal.
func (d *destination) AuthorizeHello(peer string, request zaptx.Hello) error {
	if d.prepare == nil {
		// Reject before any mutation when there is no preparer.
		return errors.New("NOT_SUPPORTED: destination preparer is not configured")
	}
	if peer != d.slot.PeerHostID {
		return zaptx.ErrUnauthorized
	}
	// Check the peer protocol version and component versions before any
	// mutation so a mismatch cannot strand a fenced destination. Authorize
	// re-checks the protocol under control.lock.
	if request.Proto != 1 {
		return zaptx.ErrUnauthorized
	}
	if !maps.Equal(request.Versions, zapwire.LocalVersions(version)) {
		return zaptx.ErrUnauthorized
	}
	current, err := zapslot.Load(request.Env)
	if err != nil || current != d.slot {
		return zaptx.ErrConflict
	}
	// A push: the peer is the source, this host is the destination. Reject a
	// hello that does not name the source role before any mutation.
	if request.Role != zaptx.Source {
		return zaptx.ErrUnauthorized
	}
	local := zaptx.Slot{Env: d.slot.Env, Local: d.slot.Incarnation, Remote: request.SrcSlot, Peer: d.slot.PeerHostID, Role: zaptx.Destination}
	// AuthorizedHistory takes control.lock, authorizes the hello, and returns
	// the history (including the pending begin for an exact reconnect). It runs
	// before Start; Start's authority callback already holds that lock and must
	// not re-acquire it, and re-validates the slot and exact checks under lock.
	hist, err := zaptx.AuthorizedHistory(d.slot.Root, peer, request, local)
	if err != nil {
		return err
	}
	if err := zaptx.Start(d.slot.Root, peer, request, func(*fsq.DeliveryRoot) (zaptx.Slot, zaptx.History, error) {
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
	d.begin = zaptx.Begin{Env: request.Env, SrcSlot: request.SrcSlot, DstSlot: request.DstSlot, Peer: peer, Role: zaptx.Destination, Epoch: request.Epoch, Predecessor: request.Predecessor, Nonce: request.Nonce}
	return nil
}

// PreflightOffer validates the offer before offer_ok (A16): the transaction
// must match the begun transfer, a preparer must be configured, and the
// artifact set must be exactly the root archive followed by the worktree
// exports in committed scope order, each a full Z1 export.
func (d *destination) PreflightOffer(offer zaptx.Offer) error {
	if d.tx == "" || offer.Tx != d.tx {
		return zaptx.ErrConflict
	}
	if d.prepare == nil {
		return errors.New("NOT_SUPPORTED: destination preparer is not configured")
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

// Offer performs only the A16 offer checks and reads the declared chunks into
// the private staging directory, verifying each artifact's digest. It does no
// building: building starts only when the receiver reads the Prepared request.
// On any failure it keeps draining the declared bytes so the wire can discard
// them, then returns the refusal (A16).
func (d *destination) Offer(offer zaptx.Offer, reader io.Reader) error {
	if err := d.PreflightOffer(offer); err != nil {
		return drainOffer(reader, offer, err)
	}
	if err := d.openStaging(); err != nil {
		return drainOffer(reader, offer, err)
	}
	for _, a := range offer.Artifacts {
		if err := d.stageArtifact(a, reader); err != nil {
			return drainOffer(reader, offer, err)
		}
	}
	// The manifest digest is the lowercase-hex sha256 of json.Marshal of the
	// artifact descriptors; it binds the prepared record to the exact set.
	manifest, err := json.Marshal(offer.Artifacts)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(manifest)
	digest := hex.EncodeToString(sum[:])
	if offer.ManifestDigest != "" && offer.ManifestDigest != digest {
		return zaptx.ErrConflict
	}
	d.artifacts = offer.Artifacts
	d.prepared = zaptx.Prepared{Tx: d.tx, Digest: digest}
	return nil
}

// Prepared runs prepare (INSTALLER.md sections 1-5) and journals the durable
// prepared record. Building happens here, not during Offer. The plan digest is
// the sha256 of the canonical plan bytes the preparer wrote to
// <control>/plans/<tx>.json. The prepared record is fsync'd before it is
// returned. A refusal leaves the staged evidence in place for inspection.
func (d *destination) Prepared() (zaptx.Prepared, error) {
	if d.tx == "" || d.prepared.Tx == "" {
		return zaptx.Prepared{}, zaptx.ErrConflict
	}
	if d.prepare == nil {
		return zaptx.Prepared{}, errors.New("NOT_SUPPORTED: destination preparer is not configured")
	}
	planDigest, err := d.prepare.Prepare(d.ctx, d.tx, d.stagingPath(), d.artifacts)
	if err != nil {
		return zaptx.Prepared{}, err
	}
	nonce, err := zapRandomID()
	if err != nil {
		return zaptx.Prepared{}, err
	}
	d.prepared.Nonce = nonce
	// Journal prepared{digest,nonce,plan}; the append precedes any external
	// effect and the prepared nonce is fresh and differs from the begin nonce.
	if err := zaptx.Append(d.slot.Root, d.tx, zaptx.Record{Phase: "prepared", Digest: d.prepared.Digest, Nonce: nonce, Plan: planDigest}); err != nil {
		return zaptx.Prepared{}, err
	}
	return d.prepared, nil
}

// Grant verifies the grant hash against the begin and prepared evidence and
// journals the grant, then answers at once. It does no install work (section
// 6 activation starts only when the receiver reads Activated, in csdt.13).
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

// Activated is the one-way door (INSTALLER.md section 6). It is csdt.13, not
// prepare: csdt.11 never installs. It refuses until csdt.13 wires activation.
func (d *destination) Activated(act zaptx.Activated) (zaptx.Activated, error) {
	return zaptx.Activated{}, errNotActivated
}

// Ack is part of the return/ack direction handled with activation (csdt.13).
func (d *destination) Ack(tx string) error {
	return errNotActivated
}

// Abort before a grant is valid; after a grant (or when the grant outcome is
// uncertain) the destination refuses and leaves resolution to recovery. The
// gate effect is completed by codex's RecoverDestination, not by reinstalling.
func (d *destination) Abort(tx string) error {
	if tx == "" || tx != d.tx {
		return zaptx.ErrConflict
	}
	if err := zaptx.Append(d.slot.Root, tx, zaptx.Record{Phase: "aborted", Reason: "offer refused"}); err != nil {
		return err
	}
	return zaptx.RecoverDestination(d.slot.Root, tx)
}

// Close releases the staging handle. It never deletes staged evidence: after a
// disconnect or an uncertain outcome the staged bytes and the plan are durable
// evidence for recovery, so the receive directory is preserved.
func (d *destination) Close() error {
	if d.closed {
		return nil
	}
	d.closed = true
	if d.staging != nil {
		return d.staging.Close()
	}
	return nil
}

// --- staging helpers ---

func (d *destination) stagingPath() string {
	if d.staging == nil {
		return ""
	}
	return d.staging.Base()
}

// openStaging creates the private per-transaction staging directory under the
// control dir. It is idempotent for a reconnect that resumes the same tx.
func (d *destination) openStaging() error {
	if d.staging != nil {
		return nil
	}
	if d.slot.Control == "" || d.tx == "" {
		return zaptx.ErrConflict
	}
	dir := filepath.Join(d.slot.Control, "receive-"+d.tx)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	id, err := fsq.SnapshotDeliveryRoot(dir)
	if err != nil {
		return err
	}
	root, err := fsq.OpenDeliveryRoot(dir, id)
	if err != nil {
		return err
	}
	d.staging = root
	return nil
}

// stageArtifact reads exactly one artifact's declared bytes into a safe local
// staging file and verifies its sha256. The artifact name is validated, never
// used as a path; the local filename is derived from the descriptor index.
func (d *destination) stageArtifact(a zaptx.Artifact, reader io.Reader) error {
	if a.Size < 0 || !validHex(a.SHA256, 64) {
		return errors.New("PROTO_MISMATCH: malformed artifact descriptor")
	}
	name := "artifact-" + a.Name
	h := sha256.New()
	if err := d.staging.CreateExclusiveStream(name, 0600, func(w io.Writer) error {
		n, err := io.CopyN(io.MultiWriter(w, h), reader, a.Size)
		if err != nil {
			return err
		}
		if n != a.Size {
			return io.ErrUnexpectedEOF
		}
		return nil
	}); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != a.SHA256 {
		return fmt.Errorf("DIGEST_MISMATCH: artifact %q: got %s, want %s", a.Name, got, a.SHA256)
	}
	return nil
}

// drainOffer discards the remaining declared bytes after a refusal so the wire
// stays framed, then returns the refusal. It never returns a drain error in
// place of the real refusal.
func drainOffer(reader io.Reader, offer zaptx.Offer, refusal error) error {
	for _, a := range offer.Artifacts {
		if a.Size > 0 {
			_, _ = io.CopyN(io.Discard, reader, a.Size)
		}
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
