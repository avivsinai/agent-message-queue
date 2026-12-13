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
	"github.com/avivsinai/agent-message-queue/internal/workspace"
	"github.com/avivsinai/agent-message-queue/internal/zapslot"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
	"github.com/avivsinai/agent-message-queue/internal/zapwire"
)

// destinationPreparer is the prepare seam. It runs
// only when the receiver reads the Prepared request, never during Offer. Given
// the private staged bytes it builds every staged entry and worktree, proves
// free space and path safety, fsyncs bottom-up, writes the canonical plan to
// <control>/plans/<tx>.json, and returns the plan digest. It makes no content,
// compatibility or placement decision that activation would re-make: activation
// later only moves the verified bytes and refs into place.
// prepareIdentity carries the once-generated prepared evidence the plan must
// embed so the durable plan, the prepared journal record, and activation all
// agree on the same nonce, digest, epoch and transaction. It is passed to the
// preparer before the plan is written.
type prepareIdentity struct {
	Tx     string
	Digest string // manifest digest
	Nonce  string // prepared nonce, generated once before the plan is written
	Epoch  uint64
}

type destinationPreparer interface {
	// Prepare builds the staged generation and the canonical plan for the
	// transaction from the private staging directory. The plan embeds id's
	// nonce, digest and epoch. Prepare returns the sha256 of the canonical plan
	// bytes written to <control>/plans/<tx>.json. A refusal means no prepared
	// record is ever journaled and the staged evidence is preserved.
	Prepare(ctx context.Context, id prepareIdentity, staging string, artifacts []zaptx.Artifact) (planDigest string, err error)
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
// under control.lock; the handler never fences separately. A reused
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
	// AuthorizedHistory authorizes the hello against read-only journal evidence
	// (it does not take control.lock) and returns the history, including the
	// pending begin for an exact reconnect. Start's authority callback runs
	// under control.lock, re-validates the slot, and repeats authorization.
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
	// On a reconnect after prepare, restore the durable prepared evidence so a
	// duplicate Prepared is idempotent and the original Grant still verifies.
	// A mismatch between the restored begin and this hello is rejected.
	_, begin, prepared, _, err := zaptx.DestinationEvidence(d.slot.Root, request.Tx)
	if err != nil {
		return err
	}
	if begin != d.begin {
		return zaptx.ErrConflict
	}
	if prepared.Tx != "" {
		d.prepared = prepared
	}
	return nil
}

// PreflightOffer validates the offer before offer_ok: the transaction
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
	// Validate the exact manifest digest before offer_ok. The digest is the
	// lowercase-hex sha256 of json.Marshal of the artifact descriptors; it must
	// be present and match, so a missing or wrong digest is refused here rather
	// than after the bytes are read.
	manifest, err := json.Marshal(offer.Artifacts)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(manifest)
	digest := hex.EncodeToString(sum[:])
	if offer.ManifestDigest == "" || offer.ManifestDigest != digest {
		return errors.New("PROTO_MISMATCH: manifest digest missing or does not match the artifact descriptors")
	}
	// A new offer is valid only from the begin phase. Read the durable phase
	// under lock so an aborted (by this or another handler) or already-prepared
	// transaction refuses rather than re-staging or clobbering evidence.
	phase, begin, _, _, err := zaptx.DestinationEvidence(d.slot.Root, d.tx)
	if err != nil {
		return err
	}
	if begin != d.begin || phase != "begin" {
		return zaptx.ErrConflict
	}
	d.artifacts = offer.Artifacts
	d.prepared = zaptx.Prepared{Tx: d.tx, Digest: digest}
	return nil
}

// Offer performs only the offer checks and reads the declared chunks into
// the private staging directory, verifying each artifact's digest. It does no
// building: building starts only when the receiver reads the Prepared request.
// On any failure it keeps draining the declared bytes so the wire can discard
// them, then returns the refusal.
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
	// PreflightOffer already validated the manifest digest and recorded the
	// artifacts and prepared digest. Offer only stages the verified bytes.
	return nil
}

// Prepared runs prepare and journals the durable
// prepared record. Building happens here, not during Offer. The plan digest is
// the sha256 of the canonical plan bytes the preparer wrote to
// <control>/plans/<tx>.json. The prepared record is fsync'd before it is
// returned. A refusal leaves the staged evidence in place for inspection.
func (d *destination) Prepared() (zaptx.Prepared, error) {
	if d.tx == "" || d.prepared.Tx == "" {
		return zaptx.Prepared{}, zaptx.ErrConflict
	}
	// Re-read the durable phase under lock before replaying or building rather
	// than trusting any in-memory phase, which goes stale if this or another
	// handler aborted the transaction. An aborted or otherwise terminal
	// transaction is refused before any preparer call.
	phase, begin, prepared, _, err := zaptx.DestinationEvidence(d.slot.Root, d.tx)
	if err != nil {
		return zaptx.Prepared{}, err
	}
	if begin != d.begin {
		return zaptx.Prepared{}, zaptx.ErrConflict
	}
	switch phase {
	case "prepared", "granted", "active", "acked":
		// Idempotent replay: the journal already records this transaction as
		// prepared (or beyond). Return the durable prepared evidence without
		// rebuilding, minting a new nonce, or overwriting the plan.
		if prepared.Nonce == "" {
			return zaptx.Prepared{}, zaptx.ErrConflict
		}
		d.prepared = prepared
		return d.prepared, nil
	case "begin":
		// A new build is allowed only from the begin phase with the staged bytes
		// already read by Offer.
		if d.prepared.Digest == "" || d.staging == nil {
			return zaptx.Prepared{}, zaptx.ErrConflict
		}
	default:
		// aborted, recovered, or any other terminal phase: refuse to build.
		return zaptx.Prepared{}, zaptx.ErrConflict
	}
	if d.prepare == nil {
		return zaptx.Prepared{}, errors.New("NOT_SUPPORTED: destination preparer is not configured")
	}
	// Generate the prepared nonce once, before the plan is written, so the plan
	// and the prepared journal record carry the same nonce. The nonce is fresh
	// and differs from the begin nonce.
	nonce, err := zapRandomID()
	if err != nil {
		return zaptx.Prepared{}, err
	}
	id := prepareIdentity{Tx: d.tx, Digest: d.prepared.Digest, Nonce: nonce, Epoch: d.begin.Epoch}
	planDigest, err := d.prepare.Prepare(d.ctx, id, d.stagingPath(), d.artifacts)
	if err != nil {
		return zaptx.Prepared{}, err
	}
	d.prepared.Nonce = nonce
	// Journal prepared{digest,nonce,plan}; the append precedes any external
	// effect and re-validates the phase transition under lock.
	if err := zaptx.Append(d.slot.Root, d.tx, zaptx.Record{Phase: "prepared", Digest: d.prepared.Digest, Nonce: nonce, Plan: planDigest}); err != nil {
		return zaptx.Prepared{}, err
	}
	return d.prepared, nil
}

// Grant verifies the grant hash against the begin and prepared evidence and
// journals the grant, then answers at once. It does no install work (section
// activation starts only when the receiver reads Activated).
func (d *destination) Grant(grant zaptx.Grant) error {
	if d.tx == "" || grant.Tx != d.tx || grant.Epoch != d.begin.Epoch {
		return zaptx.ErrConflict
	}
	// Verify against the durable prepared evidence under lock. A grant is valid
	// from the prepared phase, and replayed identically from granted or active
	// (a lost grant reply must not block recovery). An aborted, terminal or
	// never-prepared transaction is refused even on a fresh handler.
	phase, begin, prepared, _, err := zaptx.DestinationEvidence(d.slot.Root, d.tx)
	if err != nil {
		return err
	}
	if begin != d.begin || prepared.Nonce == "" {
		return zaptx.ErrConflict
	}
	switch phase {
	case "prepared", "granted", "active":
	default:
		return zaptx.ErrConflict
	}
	want := zaptx.GrantDigest(d.tx, begin, prepared)
	if grant.GrantHash != want {
		return zaptx.ErrConflict
	}
	// Append compares a duplicate grant and syncs; activation and gate
	// decisions stay with Activated, not here.
	return zaptx.Append(d.slot.Root, d.tx, zaptx.Record{Phase: "granted", GrantHash: grant.GrantHash})
}

// Activated is the one-way door (INSTALLER.md section 6). Durable evidence is
// re-read under the transaction lock before any prepared bytes are moved.
func (d *destination) Activated(act zaptx.Activated) (zaptx.Activated, error) {
	if d.tx == "" || act.Tx != d.tx || act.Epoch != d.begin.Epoch {
		return zaptx.Activated{}, zaptx.ErrConflict
	}
	phase, begin, prepared, _, err := zaptx.DestinationEvidence(d.slot.Root, d.tx)
	if err != nil {
		return zaptx.Activated{}, err
	}
	if begin != d.begin || prepared != d.prepared || phase != "granted" && phase != "active" {
		return zaptx.Activated{}, zaptx.ErrConflict
	}
	if err := zaptx.Activate(d.ctx, d.slot.Root, d.tx, zaptx.ActivationOptions{InstallWorktrees: workspace.InstallWorktrees}); err != nil {
		return zaptx.Activated{}, err
	}
	return act, nil
}

// Ack confirms that the source received activation. The source owns the acked
// transition; the destination retains its active record and open gate.
func (d *destination) Ack(tx string) error {
	if tx == "" || tx != d.tx {
		return zaptx.ErrConflict
	}
	phase, begin, _, _, err := zaptx.DestinationEvidence(d.slot.Root, tx)
	if err != nil {
		return err
	}
	if begin != d.begin || phase != "active" {
		return zaptx.ErrConflict
	}
	return nil
}

// Abort before a grant is valid; after a grant (or when the grant outcome is
// uncertain) the destination refuses and leaves resolution to recovery. The
// gate effect is completed by RecoverDestination, not by reinstalling.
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
