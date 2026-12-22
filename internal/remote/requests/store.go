// Package requests is the single-writer durable store for remote request
// records. One record is one atomic JSON file; every change is a new revision
// written with the repository's tmp, fsync, rename primitives. The store
// enforces the request state graph and revision monotonicity; it does not
// dispatch, publish, or talk to a harness.
package requests

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/remote/protocol"
)

// Layout under the companion state directory.
const (
	layoutVersion = "v1"
	requestsDir   = "requests"
	ownerLockFile = "owner.lock"
	recordSuffix  = ".json"
	fileMode      = 0o600
	dirMode       = 0o700
)

// MaxRecordBytes bounds one record on disk. It delegates to the protocol
// budget so the store, the wire bound, and the result/input limits are one
// coherent set: a record always holds a full-size result plus input and
// overhead (see protocol.MaxRecordBytes). It is a var, not a const, only so
// tests can shrink it; production never reassigns it.
var MaxRecordBytes = protocol.MaxRecordBytes

var hostSegmentRe = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)

// Record is the durable request record: the public snapshot plus the
// bookkeeping only the endpoint reads.
type Record struct {
	protocol.Snapshot

	// RefusalReason is the reason of an end the machine decided: the
	// adapter's refusal text for a rejected record, or why a failed record
	// that a session grant dispatched holds no answer. It stays on the
	// durable record and is never copied onto Snapshot, so a published
	// revision stays byte-identical. Replies surface it as Outcome.Message.
	RefusalReason string `json:"refusal_reason,omitempty"`

	// Input is the exact submit input, kept until compaction so recovery can
	// show what was asked. It is never re-dispatched from here.
	Input *protocol.SubmitInput `json:"input,omitempty"`

	// NativeSession is the native session a session-bound request may run
	// in: the session a link request was signed for, or the session a Buzz
	// share approved. It is written with the record and compared with the
	// attached session again right before the task is handed to the
	// harness. Empty on requests no session binds (local, mailbox); a
	// session-bound record without one runs nowhere. ConsentCredential is
	// the consent key that signed a link request, empty on every other one.
	NativeSession     string `json:"signed_native_session,omitempty"`
	ConsentCredential string `json:"consent_credential,omitempty"`
	// GrantDigest is the digest of the session grant that admitted a link
	// request with no signature of its own; empty on every other request.
	// The grant is checked again right before the handoff. It stays on the
	// durable record and is never published.
	GrantDigest string `json:"grant_digest,omitempty"`
	// Binding is the name of the share a link request was signed for, the
	// name of its dialog directory; empty on every other request. A record
	// without it takes no link dialog work.
	Binding string `json:"binding,omitempty"`
	// DialogsBefore holds the dialog ids open in the binding's dialog
	// directory at the moment the request entered running, written once
	// with the running transition and kept on recovery. A dialog whose id
	// is in the list is not of the run. A nil list (written before this
	// ships, recovered with none, or an unlistable directory) publishes
	// nothing; an empty list is a real baseline.
	DialogsBefore []string `json:"dialogs_before,omitzero"`
	// LinkDialogs lists the interaction ids this endpoint selected from the
	// binding's dialog directory: the link-published interactions. Their
	// dispositions travel the owed-outcome mechanism, and a missing read
	// retires as unknown instead of delivery_unknown (R2). Kept until the
	// record compacts.
	LinkDialogs []string `json:"link_dialogs,omitzero"`
	// GrantAtPrompt marks a granted request that was dispatched as a stub:
	// its text is given at the prompt the stub raises, and the endpoint, not
	// the adapter, judges its completion. It is set in the write that makes
	// the record dispatching and never changes. GrantTextGiven records that
	// the endpoint gave the text to the session's hook; a record that holds
	// it gives no text again. Neither is published.
	GrantAtPrompt  bool `json:"grant_at_prompt,omitempty"`
	GrantTextGiven bool `json:"grant_text_given,omitempty"`

	// PublishedRevision is the last revision known to have left through AMQ.
	PublishedRevision int64 `json:"published_revision"`

	// NativeDispatches counts native submit attempts. The design allows at
	// most one; the store refuses a second.
	NativeDispatches int `json:"native_dispatches"`

	// Answered is the interaction ids this endpoint has already delivered an
	// answer for, with the option sent. It is written before the native call
	// so a replay after a crash cannot answer the same interaction twice.
	Answered map[string]string `json:"answered,omitempty"`

	// OwedOutcomes is the interaction ids whose pending interaction a
	// terminal transition cleared before their outcome was recorded, for an
	// attachment that records outcomes itself. Reconcile asks it for each
	// one and a late exact resolution settles it; the terminal state never
	// changes. Compaction waits for it.
	OwedOutcomes []string `json:"owed_outcomes,omitempty"`

	// RetiredOutcomes is the interaction ids whose owed outcome the
	// retention horizon retired: no resolver produced it, so
	// the record shows the explicit uncertain delivery_unknown resolution
	// and compaction does not wait for it. A retired outcome stays
	// correctable until the record compacts: an exact native resolution
	// replaces the uncertain one, and recovery keeps asking the resolver for
	// retired ids. Compaction clears it.
	RetiredOutcomes []string `json:"retired_outcomes,omitempty"`

	// AckDigest is the evidence digest of the last acknowledgement sent to the
	// native attachment for a terminal record, written BEFORE the native
	// AcknowledgeResult call. It is the digest of the retained evidence being
	// released (protocol.EvidenceDigest of the bound result), never the input
	// digest, so a replay after a crash can re-send exactly the matching ack
	// and the attachment can refuse one that names different evidence.
	// Empty on non-terminal records and on terminal records whose outcome
	// retained no evidence (nothing to release).
	AckDigest string `json:"ack_digest,omitempty"`

	// Acknowledged records that the native AcknowledgeResult call for this
	// record RETURNED, written AFTER the call — the durable half of ack
	// replay convergence. AckDigest alone means "intent memoed";
	// Acknowledged means "returned" (the call has no error to prove
	// delivery). Bookkeeping-only, written in place with no revision bump
	// (mirrors PublishedRevision), so replayTerminalAck short-circuits already-acked terminal records
	// instead of re-Lookuping them every tick forever. Zero-value false for
	// pre-upgrade stores: the first post-upgrade Reconcile replays each
	// terminal record once (Lookup reports EvidenceNone after the runtime
	// released the result on ack, the replay returns nil, MarkAcknowledged
	// fires) and then converges permanently.
	Acknowledged bool `json:"acknowledged,omitempty"`

	// Tombstone marks a record that exists only to block a later submit or
	// to remember a compacted result.
	Tombstone bool `json:"tombstone,omitempty"`

	// Origin is carrier-specific routing for publication (for example the
	// AMQ handle and thread the command arrived in). It is never authority.
	Origin map[string]string `json:"origin,omitempty"`

	// UpdatedAt is the store write time, distinct from ObservedAt.
	UpdatedAt string `json:"updated_at"`
}

// Key identifies one record. The creator host is the authenticated source of
// the command, never a claimed handle.
type Key struct {
	CreatorHost string
	TargetID    string
	RequestID   string
}

// Store is the single-writer record store. Open acquires the owner lock;
// Close releases it and marks the store closed so every subsequent mutation
// refuses. A closed store is not writable even if a stale reference survives
// after a replacement endpoint has taken ownership.
type Store struct {
	dir  string
	lock *ownerLock
	now  func() time.Time
	// closed is atomic: Close may run on any goroutine (endpoint shutdown)
	// while bookkeeping writes such as MarkAcknowledged may run
	// on an async native-event goroutine. A plain bool tore under -race.
	closed atomic.Bool
	// mu serializes every durable mutation (Create, Update, WriteMemo, the
	// markers, CompactOne). The endpoint's e.mu does not cover the async ack markers,
	// so without this lock a raw Get->mutate->write lets MarkAcknowledged and
	// MarkPublished lose each other's update. Revision CAS
	// alone cannot close marker-vs-marker races: markers do not bump the
	// revision, so two same-revision marker writes are indistinguishable
	// under compare-and-retry — only mutual exclusion closes it.
	mu       sync.Mutex
	readOnly bool
	// maxStoreBytes is the aggregate quota across every record in this store.
	// Zero disables the aggregate quota; production sets it
	// via WithMaxStoreBytes. used is the sum of record file sizes on disk,
	// computed once at Open and maintained on every write/compact. A write
	// that would exceed the quota refuses storage_full BEFORE dispatch; local
	// native harness work never reaches this store, so quota pressure cannot
	// stop it. Tombstones for active epochs are never deleted to make space:
	// the quota refuses rather than evicting dedup identity, and compaction
	// (which shrinks records to tombstones) frees space without losing the
	// identity for an active epoch.
	maxStoreBytes int64
	used          int64
	// reserved is the sum of MaxRecordBytes reservations held for
	// admitted-but-not-yet-terminal records. A real
	// reservation, not a point-in-time check: Reserve increments it and
	// tracks the per-key amount; a write that leaves the record terminal on
	// disk releases it. The quota invariant is
	// used+reserved <= maxStoreBytes, so a result write for an admitted
	// record is never quota-refused — the reservation already paid for it.
	// Fail closed at the door, never after the work ran.
	reserved     int64
	reservedKeys map[Key]int64
	// The sweep index holds the records the endpoint's per-tick paths may act
	// on, so a sweep reads those files and
	// not every retained record. The record files stay the truth: Open
	// rebuilds the index from them, and persist, the only path that changes
	// a record, reclassifies it under mu.
	//
	// sweep is the records Record.NeedsSweep selects. compactable is the
	// records Record.compactCandidate selects, with their UpdatedAt;
	// compaction reads its candidates from it, so neither set grows with
	// the tombstones nothing deletes. indexed is the file name
	// (<host>/<name>) of every record read or written here, so a listing
	// can tell the files this store has not read without reading them.
	sweep       map[Key]struct{}
	compactable map[Key]string
	indexed     map[string]struct{}
	// syncedHosts is the creator hosts whose directory ancestry this process
	// has synced. The first write to a host syncs it even when the directory
	// exists, because an earlier process may have created it and died before
	// the sync. A failed write forgets the host so the next one syncs again.
	syncedHosts map[string]struct{}
	// cache holds the decoded record of each file read here, valid only
	// while the file's stat identity is unchanged.
	cache recordCache
}

// Option configures Open.
type Option func(*Store)

// WithMaxStoreBytes sets the aggregate quota across every record in this
// store. Zero disables the aggregate quota. Production sets
// protocol.DefaultMaxStoreBytes; tests shrink it. The quota is enforced on
// every write and reservation: a write that would exceed it refuses
// storage_full before dispatch, while local native work (which does not pass
// through this store) is unaffected. Tombstones for active epochs are never
// deleted to make space.
func WithMaxStoreBytes(n int64) Option {
	return func(s *Store) { s.maxStoreBytes = n }
}

// Open prepares <stateDir>/v1 and takes the owner lock. A second opener on the
// same directory is refused with endpoint_already_running before it can read
// or write any record.
func Open(stateDir string, opts ...Option) (*Store, error) {
	if stateDir == "" {
		return nil, protocol.Refuse(protocol.CodeInvalid, "state directory is required")
	}
	dir := filepath.Join(stateDir, layoutVersion)
	// The state directory's own entry is synced too: Open may be the call
	// that created it.
	if err := fsq.MkdirAllSynced(filepath.Join(dir, requestsDir), filepath.Dir(filepath.Clean(stateDir))); err != nil {
		return nil, fmt.Errorf("create request store: %w", err)
	}
	lock, err := acquireOwnerLock(filepath.Join(dir, ownerLockFile))
	if err != nil {
		return nil, err
	}
	s := &Store{dir: dir, lock: lock, now: time.Now, reservedKeys: map[Key]int64{}, syncedHosts: map[string]struct{}{}}
	for _, o := range opts {
		o(s)
	}
	// One walk over the record files seeds the quota usage, reseeds the
	// reservations, and builds the sweep index. A store that cannot be read
	// does not open: counting unread records as empty admits work into room
	// it does not have, and an incomplete index leaves an open record
	// unreconciled.
	if err := s.loadRecords(); err != nil {
		_ = s.Close()
		return nil, fmt.Errorf("load request store: %w", err)
	}
	return s, nil
}

// loadRecords walks the record files once at Open, before the store is
// shared, so it needs no lock. It sums their bytes into used (per-write
// deltas keep it current afterward; a vanished file contributes zero),
// reserves MaxRecordBytes for each non-terminal record with no result when
// a quota is set (after a restart, running records hold nothing in memory;
// without the reseed, fresh submits are admitted into their room and their
// results are refused after the work ran), and classifies every record
// into the sweep index.
//
// A file the bounded reader refuses (unreadable, not a regular file,
// oversized) is an error naming its path relative to the store, so Open
// stops. A file it reads but cannot decode is poison: counted
// in used, reported by ListWithPoison, skipped. Nothing indexes a poison record that
// an operator repairs while the companion runs; the next Open does.
func (s *Store) loadRecords() error {
	s.sweep, s.compactable, s.indexed = map[Key]struct{}{}, map[Key]string{}, map[string]struct{}{}
	var used int64
	err := filepath.Walk(filepath.Join(s.dir, requestsDir), func(path string, info os.FileInfo, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if info.IsDir() || !strings.HasSuffix(path, recordSuffix) {
			return nil
		}
		data, rErr := fsq.ReadRegularNoFollowBounded(path, int64(MaxRecordBytes))
		if errors.Is(rErr, os.ErrNotExist) {
			return nil
		}
		if rErr != nil {
			name, relErr := filepath.Rel(s.dir, path)
			if relErr != nil {
				name = path
			}
			return fmt.Errorf("read %s: %w", name, rErr)
		}
		used += info.Size()
		rec, dErr := decodeRecord(data)
		if dErr != nil {
			return nil // poison: counted above, reported by ListWithPoison
		}
		normalizeRecord(rec)
		if s.maxStoreBytes > 0 && !rec.State.Terminal() && rec.Result == nil {
			k := keyOf(rec)
			if _, exists := s.reservedKeys[k]; !exists {
				s.reserved += int64(MaxRecordBytes)
				s.reservedKeys[k] = int64(MaxRecordBytes)
			}
		}
		s.indexLocked(rec)
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	s.used = used
	return nil
}

// indexName is a record's <host>/<file name> in the indexed set.
func indexName(k Key) string {
	return k.CreatorHost + "/" + k.TargetID + "__" + k.RequestID + recordSuffix
}

// indexLocked reclassifies one record after it was read or durably written.
// The caller holds s.mu, or is Open before the store is shared.
func (s *Store) indexLocked(rec *Record) {
	k := keyOf(rec)
	s.indexed[indexName(k)] = struct{}{}
	if rec.NeedsSweep() {
		s.sweep[k] = struct{}{}
	} else {
		delete(s.sweep, k)
	}
	if rec.compactCandidate() {
		s.compactable[k] = rec.UpdatedAt
	} else {
		delete(s.compactable, k)
	}
}

// OpenReadOnly returns a store that reads records without taking the owner
// lock. Writes through it are refused; the CLI uses it for `requests`.
func OpenReadOnly(stateDir string) (*Store, error) {
	if stateDir == "" {
		return nil, protocol.Refuse(protocol.CodeInvalid, "state directory is required")
	}
	dir := filepath.Join(stateDir, layoutVersion)
	if _, err := os.Stat(filepath.Join(dir, requestsDir)); err != nil {
		return nil, protocol.Refuse(protocol.CodeNotFound, "no request store at %s", dir)
	}
	return &Store{dir: dir, now: time.Now, readOnly: true, reservedKeys: map[Key]int64{}}, nil
}

// Close releases the owner lock and marks the store closed. Every mutation
// after Close refuses with store_closed, so a stale reference cannot write
// once ownership has moved on. The records stay on disk.
//
// The owner lock is released only after s.mu is held. A settlement writer
// that already passed its closed check still holds s.mu through the durable
// write, so that write finishes before a replacement
// Open can take ownership. A writer that has not entered the mutex yet sees
// closed and refuses.
func (s *Store) Close() error {
	s.closed.Store(true)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lock == nil {
		return nil
	}
	err := s.lock.release()
	s.lock = nil
	return err
}

// Digest returns the protocol digest of exact submit input bytes.
func Digest(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func (s *Store) path(k Key) (string, error) {
	if !safeSegment(k.CreatorHost) || !safeSegment(k.TargetID) {
		return "", protocol.Refuse(protocol.CodeInvalid, "record key has an invalid segment")
	}
	if _, _, _, err := protocol.DecodeRef(protocol.EncodeRef(k.CreatorHost, k.TargetID, k.RequestID)); err != nil {
		return "", err
	}
	return filepath.Join(s.dir, requestsDir, k.CreatorHost, k.TargetID+"__"+k.RequestID+recordSuffix), nil
}

// safeSegment reports whether a key segment is a safe single path component.
// The dot segments are refused here rather than trusting every carrier to
// prefix its host string.
func safeSegment(seg string) bool {
	if seg == "." || seg == ".." {
		return false
	}
	return hostSegmentRe.MatchString(seg)
}

// Get reads one record. The boolean is false when no record exists. It uses
// the same read+normalize path as ListWithPoison so a live request and a
// recovery pass never disagree about a record's state. A
// present-but-undecodable file is returned as an error (poison), not as
// absent, so a caller does not create a conflicting revision-1 over a corrupt
// file.
//
// Creator hosts and target ids are case-sensitive protocol values, but on a
// case-insensitive filesystem two keys that differ only by case share one
// file. The record body carries its own key, so a file that holds a different
// key is a conflict, never this key's record.
// Create, Update, the markers, and compaction read through Get first, and
// WriteMemo writes only a record its caller just read through Get, so the
// conflict also stops every writer from overwriting the other key.
func (s *Store) Get(k Key) (*Record, bool, error) {
	p, err := s.path(k)
	if err != nil {
		return nil, false, err
	}
	rec, exists, err := s.readRecord(p)
	if err != nil {
		return nil, false, err
	}
	if exists && keyOf(rec) != k {
		return nil, false, protocol.Refuse(protocol.CodeRequestConflict,
			"record file for %s is held by %s", protocol.EncodeRef(k.CreatorHost, k.TargetID, k.RequestID), rec.RequestRef)
	}
	return rec, exists, nil
}

// Create writes revision 1 of a new record. It refuses if a record exists.
//
// A Create or Update that returns an error leaves the reservation matching
// the file on disk, so a caller never releases after calling them: no record
// or a terminal one releases it, a record still in flight keeps it.
func (s *Store) Create(rec *Record) (err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.settleOnErrorLocked(keyOf(rec), &err)

	if err := s.checkClosed(); err != nil {
		return err
	}
	if rec.Revision != 1 {
		return protocol.Refuse(protocol.CodeInvalid, "new record must be revision 1")
	}
	k := keyOf(rec)
	if _, exists, err := s.Get(k); err != nil {
		return err
	} else if exists {
		return protocol.Refuse(protocol.CodeRequestConflict, "record already exists")
	}
	switch rec.State {
	case protocol.StateReceived, protocol.StateRejected, protocol.StateCancelled:
	default:
		return protocol.Refuse(protocol.CodeInvalid, "a new record starts as received, rejected, or cancelled")
	}
	return s.persist(rec, admitWork)
}

// Update writes the next revision of an existing record after checking the
// state graph, the immutable fields, and the single-dispatch rule.
func (s *Store) Update(rec *Record) (err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.settleOnErrorLocked(keyOf(rec), &err)

	if err := s.checkClosed(); err != nil {
		return err
	}
	prev, exists, err := s.Get(keyOf(rec))
	if err != nil {
		return err
	}
	if !exists {
		return protocol.Refuse(protocol.CodeNotFound, "record does not exist")
	}
	if rec.Revision != prev.Revision+1 {
		return protocol.Refuse(protocol.CodeInvalid, "revision must be %d", prev.Revision+1)
	}
	if err := checkImmutable(prev, rec); err != nil {
		return err
	}
	if !allowed(prev.State, rec.State) {
		return protocol.Refuse(protocol.CodeInvalid, "state %s cannot become %s", prev.State, rec.State)
	}
	// An attachment that answers busy dispatched nothing natively, so its
	// busy tombstone carries no dispatch.
	busyAnswer := (prev.State == protocol.StateDispatching || prev.State == protocol.StateUncertain) &&
		rec.State == protocol.StateRejected && rec.Code == protocol.CodeBusy && rec.Tombstone && rec.NativeDispatches == 0
	if rec.NativeDispatches > 1 || rec.NativeDispatches < prev.NativeDispatches && !busyAnswer {
		return protocol.Refuse(protocol.CodeInvalid, "native dispatch count must be monotonic and at most 1")
	}
	if prev.State == protocol.StateRejected && rec.State != protocol.StateRejected {
		// Only a busy tombstone (Code == busy AND Tombstone) that never
		// dispatched may be re-admitted by an identical resubmit, or
		// cancelled before that. Expired, stale_epoch, unshared, storage_full
		// and dispatch-backed rejections are final; the caller retries with a
		// NEW request id.
		if prev.NativeDispatches != 0 || prev.Code != protocol.CodeBusy || !prev.Tombstone {
			return protocol.Refuse(protocol.CodeInvalid, "only a busy tombstone may be re-admitted or cancelled")
		}
	}
	if rec.PublishedRevision < prev.PublishedRevision || rec.PublishedRevision > rec.Revision {
		return protocol.Refuse(protocol.CodeInvalid, "published_revision must be monotonic and not ahead of revision")
	}
	return s.persist(rec, admitWork)
}

// MarkPublished records that revision left through the publisher. It rewrites
// the record in place without a revision bump: publication bookkeeping is not
// new evidence about the request.
func (s *Store) MarkPublished(k Key, revision int64) error {
	if err := s.checkClosed(); err != nil {
		return err
	}
	// The whole read-mutate-write runs under s.mu. The publish
	// arm runs under e.mu, but the ack markers run from async
	// goroutines — a raw Get->mutate->write here could revert a just-written
	// Acknowledged flag. The field-level merge (fresh Get inside the lock,
	// set only PublishedRevision, write) is what makes the update safe; a
	// revision CAS alone cannot (markers do not bump the revision, so two
	// same-revision marker writes are indistinguishable).
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, exists, err := s.Get(k)
	if err != nil {
		return err
	}
	if !exists {
		return protocol.Refuse(protocol.CodeNotFound, "record does not exist")
	}
	if revision > rec.Revision || revision < rec.PublishedRevision {
		return protocol.Refuse(protocol.CodeInvalid, "published revision %d is out of range", revision)
	}
	if rec.PublishedRevision == revision {
		return nil // already marked; nothing to write
	}
	rec.PublishedRevision = revision
	return s.persist(rec, settle)
}

// MarkAcknowledged records that the native AcknowledgeResult call RETURNED
// for this record (the adapter contract: AcknowledgeResult has no return
// value, so "returned" is all the flag can prove, not "delivered"). It
// rewrites the record in place without a revision bump: ack bookkeeping is
// not new evidence about the request (mirrors MarkPublished). Callers invoke
// it only after the call returned, and only for records whose ack digest is
// non-empty.
func (s *Store) MarkAcknowledged(k Key) error {
	if err := s.checkClosed(); err != nil {
		return err
	}
	// The whole read-mutate-write runs under s.mu, setting
	// ONLY Acknowledged on a FRESH read — see MarkPublished for why a
	// revision CAS alone cannot close marker-vs-marker races.
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, exists, err := s.Get(k)
	if err != nil {
		return err
	}
	if !exists {
		return protocol.Refuse(protocol.CodeNotFound, "record does not exist")
	}
	if rec.Acknowledged {
		return nil // already marked; nothing to write
	}
	rec.Acknowledged = true
	return s.persist(rec, settle)
}

// writeMemo rewrites one record in place without a revision bump or a state
// check, after the caller has applied a bookkeeping-only mutation (ack intent).
// It is the durable-write half of acknowledgement replay: the memo lands
// before the native AcknowledgeResult call so a crash in between leaves a
// record Reconcile can replay the ack from. It validates nothing about the
// record beyond what persist already enforces; callers must set the memo field
// on a freshly read record, never on a stale snapshot.
func (s *Store) WriteMemo(rec *Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.checkClosed(); err != nil {
		return err
	}
	return s.persist(rec, settle)
}

// Poison is one undecodable record ListWithPoison found. The key is
// recovered from the file path so the dedup identity survives even when the
// JSON does not: a later submit for the same request is still blocked by the
// on-disk file, and an operator can see which record to repair. A listing
// never aborts on a poison record; it isolates it here and continues.
type Poison struct {
	Key   Key
	Path  string
	Error string
}

// ListWithPoison returns every decodable record plus a diagnosed poison list.
// Read and decode errors are isolated per file: a bad record is skipped, its
// identity is recovered from the path, and the pass continues. The first
// filesystem error that is not per-record (a host directory that cannot be
// listed) is still returned, because that affects more than one record.
func (s *Store) ListWithPoison() ([]*Record, []Poison, error) {
	var out []*Record
	var poison []Poison
	base := filepath.Join(s.dir, requestsDir)
	hosts, err := os.ReadDir(base)
	if err != nil {
		return nil, nil, fmt.Errorf("list hosts: %w", err)
	}
	for _, h := range hosts {
		if !h.IsDir() {
			continue
		}
		if !safeSegment(h.Name()) {
			// A host directory that is not a valid segment cannot hold records
			// we could round-trip; skip it without aborting the pass.
			continue
		}
		hostDir := filepath.Join(base, h.Name())
		files, err := os.ReadDir(hostDir)
		if err != nil {
			// A directory listing failure is broader than one record; surface it.
			return nil, nil, fmt.Errorf("list %s: %w", h.Name(), err)
		}
		for _, f := range files {
			if f.IsDir() || !strings.HasSuffix(f.Name(), recordSuffix) {
				continue
			}
			path := filepath.Join(hostDir, f.Name())
			rec, exists, perr := s.readRecord(path)
			if perr != nil {
				poison = append(poison, Poison{
					Key:   keyFromPath(h.Name(), f.Name()),
					Path:  path,
					Error: perr.Error(),
				})
				continue
			}
			if !exists {
				// Race: the file vanished between ReadDir and ReadFile. Skip it;
				// it is not poison and it is not a record.
				continue
			}
			out = append(out, rec)
		}
	}
	sortRecords(out)
	return out, poison, nil
}

// ListReserving returns the records a reservation check needs: the records
// of the sweep index that match selects, read from disk (every record that
// is not terminal is among them), and every record file the store has not
// indexed, read from disk whatever its key: one that did not decode at
// Open, or one something other than this store wrote after Open. The other
// records were terminal when this store last read or wrote them, so they
// are not read. A record that does not read is poison, as in
// ListWithPoison; a host directory that cannot be listed is an error.
func (s *Store) ListReserving(match func(Key) bool) ([]*Record, []Poison, error) {
	base := filepath.Join(s.dir, requestsDir)
	hosts, err := os.ReadDir(base)
	if err != nil {
		return nil, nil, fmt.Errorf("list hosts: %w", err)
	}
	var names []string
	for _, h := range hosts {
		if !h.IsDir() || !safeSegment(h.Name()) {
			continue
		}
		files, err := os.ReadDir(filepath.Join(base, h.Name()))
		if err != nil {
			return nil, nil, fmt.Errorf("list %s: %w", h.Name(), err)
		}
		for _, f := range files {
			if !f.IsDir() && strings.HasSuffix(f.Name(), recordSuffix) {
				names = append(names, h.Name()+"/"+f.Name())
			}
		}
	}
	// persist writes a file and indexes it under mu, so a file the listing
	// saw is indexed by the time mu is taken here, or was not written here.
	s.mu.Lock()
	var keys []Key
	for k := range s.sweep {
		if match(k) {
			keys = append(keys, k)
		}
	}
	unread := names[:0]
	for _, n := range names {
		if _, ok := s.indexed[n]; !ok {
			unread = append(unread, n)
		}
	}
	s.mu.Unlock()

	var out []*Record
	var poison []Poison
	for _, k := range keys {
		rec, exists, err := s.Get(k)
		if err != nil {
			p, _ := s.path(k)
			poison = append(poison, Poison{Key: k, Path: p, Error: err.Error()})
			continue
		}
		if exists {
			out = append(out, rec)
		}
	}
	for _, n := range unread {
		host, name, _ := strings.Cut(n, "/")
		path := filepath.Join(base, host, name)
		rec, exists, err := s.readRecord(path)
		if err != nil {
			poison = append(poison, Poison{Key: keyFromPath(host, name), Path: path, Error: err.Error()})
			continue
		}
		if exists {
			out = append(out, rec)
		}
	}
	return out, poison, nil
}

// compareUpdatedAt orders two UpdatedAt strings by the parsed time, oldest
// first, then by the text as the tie-break. protocol.FormatTime is RFC3339Nano,
// which drops trailing zeros, so text order alone can place an earlier write
// after a later one. An unparseable value parses to the zero time and so sorts
// first; the text tie-break keeps the order total and stable.
func compareUpdatedAt(a, b string) int {
	ta, _ := protocol.ParseTime(a)
	tb, _ := protocol.ParseTime(b)
	return cmp.Or(ta.Compare(tb), cmp.Compare(a, b))
}

// sortRecords orders records oldest write first, then by request ref.
func sortRecords(recs []*Record) {
	sort.Slice(recs, func(i, j int) bool {
		if c := compareUpdatedAt(recs[i].UpdatedAt, recs[j].UpdatedAt); c != 0 {
			return c < 0
		}
		return recs[i].RequestRef < recs[j].RequestRef
	})
}

// ListSweep returns the records the reconcile sweep may act on
// (Record.NeedsSweep), in ListWithPoison's order, reading only those files. Every
// record that is not terminal is among them. Like ListWithPoison, it skips a record
// that does not read.
func (s *Store) ListSweep() []*Record {
	s.mu.Lock()
	keys := make([]Key, 0, len(s.sweep))
	for k := range s.sweep {
		keys = append(keys, k)
	}
	s.mu.Unlock()

	out := make([]*Record, 0, len(keys))
	for _, k := range keys {
		if rec, exists, err := s.Get(k); err == nil && exists {
			out = append(out, rec)
		}
	}
	sortRecords(out)
	return out
}

// CompactionCandidates returns the keys of terminal records that are not
// tombstones yet or still keep their input, oldest write first. CompactOne
// re-reads and re-gates each.
func (s *Store) CompactionCandidates() []Key {
	s.mu.Lock()
	defer s.mu.Unlock()
	keys := slices.Collect(maps.Keys(s.compactable))
	slices.SortFunc(keys, func(a, b Key) int {
		return cmp.Or(compareUpdatedAt(s.compactable[a], s.compactable[b]),
			cmp.Compare(protocol.EncodeRef(a.CreatorHost, a.TargetID, a.RequestID),
				protocol.EncodeRef(b.CreatorHost, b.TargetID, b.RequestID)))
	})
	return keys
}

// readRecord reads and decodes one record file, applying the shared
// state-normalization that both the event (Get) and recovery (ListWithPoison) paths
// use, so a record recovered during Reconcile is never silently stricter or
// looser than one read by a live request. The boolean is false only when the
// file does not exist; a present-but-undecodable file returns an error so a
// caller never mistakes poison for absence.
//
// The read is bounded and no-follow. A FIFO or an oversized file is an error
// for this record, never a block and never a
// missing record, so ListWithPoison can skip it and continue with the other targets.
func (s *Store) readRecord(path string) (*Record, bool, error) {
	// The identity is taken before the read, so a file replaced in between
	// leaves a stale identity that the next call refuses to match.
	id, idOK := fileStatIdentity(path)
	if idOK {
		if rec := s.cache.get(path, id); rec != nil {
			return rec, true, nil
		}
	}
	data, err := fsq.ReadRegularNoFollowBounded(path, int64(MaxRecordBytes))
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, true, fmt.Errorf("read %s: %w", filepath.Base(path), err)
	}
	rec, err := decodeRecord(data)
	if err != nil {
		return nil, true, fmt.Errorf("record %s: %w", filepath.Base(path), err)
	}
	normalizeRecord(rec)
	if idOK {
		s.cache.put(path, id, rec)
	}
	return rec, true, nil
}

// keyFromPath recovers a record key from its on-disk path segments so a poison
// record's dedup identity survives even when the JSON does not. The layout is
// <creatorHost>/<targetID>__<requestID>.json. A target id may contain "__"
// and a request id (a UUID) contains no "_", so the last "__" is the
// separator. A malformed name yields an empty key; the poison entry is still
// reported with the raw path for repair.
func keyFromPath(host, filename string) Key {
	name := strings.TrimSuffix(filename, recordSuffix)
	idx := strings.LastIndex(name, "__")
	if idx < 0 {
		return Key{CreatorHost: host}
	}
	targetID, requestID := name[:idx], name[idx+2:]
	if !safeSegment(targetID) || requestID == "" {
		return Key{CreatorHost: host}
	}
	return Key{CreatorHost: host, TargetID: targetID, RequestID: requestID}
}

// normalizeRecord is the single state-normalization shared by the event and
// recovery read paths. It clamps a decoded record's fields to the invariants
// the store guarantees on write, so Reconcile never acts on a looser reading
// than a live request would. It does not mutate identity (request_ref,
// request_id, creator_host, target_id, epoch, input_digest) or revision, which
// are immutable and already validated by decodeRecord.
func normalizeRecord(rec *Record) {
	if rec == nil {
		return
	}
	if rec.Schema == "" {
		rec.Schema = protocol.SchemaRequest
	}
	if rec.RequestRef == "" {
		rec.RequestRef = protocol.EncodeRef(rec.CreatorHost, rec.TargetID, rec.RequestID)
	}
	// A terminal record must not carry a pending interaction; clear a stale
	// one left by a crash between setting and clearing it.
	if rec.State.Terminal() {
		rec.Interaction = nil
	}
}

// CompactOne re-reads a single candidate under s.mu, re-gates (Compactable:
// terminal, not yet compacted, old, nothing owed to the runtime or the
// caller), and writes the tombstone. Returns true if the record was
// compacted. The endpoint's Reconcile sweep is the only production caller.
//
// The whole read-mutate-write runs under s.mu. The endpoint mutex (e.mu)
// does not serialize CompactOne against the async ack markers (the endpoint
// calls MarkAcknowledged after e.mu.Unlock on the native-event goroutine),
// and a lost += on s.used would drift the quota counter for the life of the
// process, so CompactOne takes s.mu like every other writer.
//
// The tombstone write is a settlement write, not new work, so it is
// quota-exempt (the settle policy). A terminal record with
// no result GROWS on compaction (tombstone flag + revision bump); refusing
// that growth at quota would deadlock the sweep forever, since key-ordered
// List means one refused record stops every later compaction too.
func (s *Store) CompactOne(key Key, before time.Time) (bool, error) {
	if err := s.checkClosed(); err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, exists, err := s.Get(key)
	if err != nil || !exists {
		return false, err
	}
	if !rec.Compactable(before) {
		return false, nil
	}
	rec.Revision++
	// Mark the tombstone as published. A compacted revision is not a new
	// publication: the tombstone is the record's final published state, and
	// leaving PublishedRevision behind would make the publish arm's
	// PublishedRevision < Revision test fire and republish the tombstone on
	// every Reconcile. This assignment is safe only because of the compaction
	// gate above: it refuses PublishedRevision < Revision, so every terminal
	// result has already reached the caller before compaction runs and the
	// assignment cannot bury an unpublished one.
	rec.PublishedRevision = rec.Revision
	rec.Result = nil
	rec.Input = nil
	rec.Interaction = nil
	// A retired outcome stays correctable only until the record compacts:
	// the tombstone keeps its delivery_unknown resolution, and nothing asks
	// the resolver about it again.
	rec.RetiredOutcomes = nil
	rec.Tombstone = true
	if rec.State == protocol.StateCompleted {
		rec.Code = protocol.CodeResultExpired
	}
	if err := s.persist(rec, settle); err != nil {
		return false, err
	}
	return true, nil
}

// checkClosed refuses every mutation on a closed store. Close sets closed
// and then waits for s.mu before releasing the owner lock, so a writer that
// already passed this check finishes its durable write before a replacement
// owner can open, and a writer that has not entered s.mu yet refuses.
// Reads (Get, ListWithPoison) are still permitted on a closed store for diagnosis.
func (s *Store) checkClosed() error {
	if s.closed.Load() {
		return protocol.Refuse(protocol.CodeStoreClosed, "store is closed")
	}
	return nil
}

// quotaPolicy says whether a write may be refused for the aggregate quota.
type quotaPolicy int

const (
	// admitWork is Create and Update: a write that may carry new work. A key
	// holding a reservation (admitted via Reserve before dispatch) grows up
	// to MaxRecordBytes unchecked, because the reservation already paid for
	// the work and its bounded result. A key without one must fit:
	// used+reserved+delta <= maxStoreBytes, or the write refuses
	// storage_full before the work is admitted. This is a refuse-before-write
	// gate, never an eviction: tombstones for active epochs are not deleted
	// to make space.
	admitWork quotaPolicy = iota
	// settle is compaction, the publish and ack markers, and the ack memo.
	// They never admit work, so they are quota-exempt: a terminal record
	// with no result grows on compaction, and refusing that growth would
	// stop the sweep that frees space.
	settle
)

// persist is the one path that writes a record. It serializes rec, applies
// the quota policy, writes the file atomically, and then brings used, the
// reservation, and the indexes into agreement with the file on disk. A
// record that is terminal on disk releases its reservation under either
// policy; the release is idempotent.
func (s *Store) persist(rec *Record, policy quotaPolicy) error {
	if s.closed.Load() {
		return protocol.Refuse(protocol.CodeStoreClosed, "store is closed")
	}
	if s.readOnly {
		return protocol.Refuse(protocol.CodeUnsupported, "store opened read-only")
	}
	if rec.Schema == "" {
		rec.Schema = protocol.SchemaRequest
	}
	if rec.Schema != protocol.SchemaRequest {
		return protocol.Refuse(protocol.CodeInvalid, "record schema must be %s", protocol.SchemaRequest)
	}
	if rec.RequestRef == "" {
		rec.RequestRef = protocol.EncodeRef(rec.CreatorHost, rec.TargetID, rec.RequestID)
	}
	if rec.ObservedAt == "" {
		rec.ObservedAt = protocol.FormatTime(s.now())
	}
	rec.UpdatedAt = protocol.FormatTime(s.now())
	key := keyOf(rec)
	p, err := s.path(key)
	if err != nil {
		return err
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("encode record: %w", err)
	}
	if len(data) > MaxRecordBytes {
		return protocol.Refuse(protocol.CodeStorageFull, "record exceeds %d bytes", MaxRecordBytes)
	}
	prevSize := fileSize(p)
	delta := int64(len(data)) - prevSize
	if _, hasRes := s.reservedKeys[key]; policy == admitWork && s.maxStoreBytes > 0 &&
		delta > 0 && !hasRes && s.used+s.reserved+delta > s.maxStoreBytes {
		return protocol.Refuse(protocol.CodeStorageFull,
			"store at quota: %d bytes used, %d reserved, %d requested, limit %d",
			s.used, s.reserved, delta, s.maxStoreBytes)
	}
	if err := s.writeRecordFile(key.CreatorHost, p, data); err != nil {
		// The write can fail after the rename (the directory sync), and then
		// the file already holds the new record. Every derived view follows
		// the file, never the attempted write.
		s.settleLocked(key, fileSize(p)-prevSize, nil)
		if errors.Is(err, os.ErrPermission) || isNoSpace(err) {
			return protocol.Refuse(protocol.CodeStorageFull, "cannot persist record: %v", err)
		}
		return fmt.Errorf("persist record: %w", err)
	}
	s.settleLocked(key, delta, rec)
	return nil
}

// writeRecordFile writes data at p in the host directory, after making the
// host directory's ancestry durable once per host in this process.
func (s *Store) writeRecordFile(host, p string, data []byte) error {
	hostDir := filepath.Dir(p)
	if _, ok := s.syncedHosts[host]; !ok {
		if err := fsq.MkdirAllSynced(hostDir, filepath.Join(s.dir, requestsDir)); err != nil {
			return err
		}
		s.syncedHosts[host] = struct{}{}
	}
	rel, err := filepath.Rel(s.dir, p)
	if err != nil {
		return err
	}
	s.cache.drop(p)
	defer s.cache.drop(p)
	if _, err := fsq.WriteStateFile(s.dir, rel, data, fileMode); err != nil {
		delete(s.syncedHosts, host)
		return err
	}
	return nil
}

// settleLocked applies a write's size change to used, then releases the
// reservation and reclassifies the key from rec, the record now on disk. A
// nil rec means the write failed and the file is read back: it holds the
// previous record, the new one after a failed post-rename sync, or nothing,
// and then nothing was admitted under key. The caller holds s.mu.
func (s *Store) settleLocked(key Key, delta int64, rec *Record) {
	s.used += delta
	if rec == nil {
		cur, ok, err := s.Get(key)
		if err != nil {
			// The file's record is unknown: the sweep reads it, and a
			// reservation check reads it as a file this store has not
			// indexed, until a later write or Open classifies it.
			s.sweep[key] = struct{}{}
			delete(s.indexed, indexName(key))
			return
		}
		if !ok {
			// Nothing was admitted under this key.
			s.releaseReservationLocked(key)
			return
		}
		rec = cur
	}
	if rec.State.Terminal() {
		s.releaseReservationLocked(key)
	}
	s.indexLocked(rec)
}

// settleOnErrorLocked reconciles key from disk when *err is set. The caller
// holds s.mu.
func (s *Store) settleOnErrorLocked(key Key, err *error) {
	if *err != nil {
		s.settleLocked(key, 0, nil)
	}
}

// fileSize is the size of the record file at p, zero when it is absent.
func fileSize(p string) int64 {
	if fi, err := os.Stat(p); err == nil {
		return fi.Size()
	}
	return 0
}

// releaseReservationLocked releases the reservation for key, if any. The
// caller holds s.mu.
func (s *Store) releaseReservationLocked(key Key) {
	if amt, ok := s.reservedKeys[key]; ok {
		s.reserved -= amt
		delete(s.reservedKeys, key)
	}
}

// Reserve reserves bytes of store capacity for key before dispatch.
// This is a REAL reservation, not a point-in-time check: it increments
// s.reserved and tracks the per-key amount so the result write for an
// admitted record is never quota-refused — the
// reservation already paid for the accepted work AND its bounded result.
// The quota invariant used+reserved <= maxStoreBytes is maintained. A zero
// maxStoreBytes store (quota disabled) always succeeds. Callers hold no
// lock; Reserve takes s.mu. The reservation is released automatically when
// a write leaves the record terminal on disk, or explicitly via
// ReleaseReservation if the dispatch is abandoned before a write.
func (s *Store) Reserve(key Key, bytes int64) error {
	if s.maxStoreBytes <= 0 || bytes <= 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// Idempotent: a re-Reserve for an already-reserved key (a retry that
	// re-enters the dispatch path) does not double-count.
	if _, ok := s.reservedKeys[key]; ok {
		return nil
	}
	if s.used+s.reserved+bytes > s.maxStoreBytes {
		return protocol.Refuse(protocol.CodeStorageFull,
			"store at quota: %d bytes used, %d reserved, %d requested, limit %d",
			s.used, s.reserved, bytes, s.maxStoreBytes)
	}
	s.reserved += bytes
	s.reservedKeys[key] = bytes
	return nil
}

// ReleaseReservation releases the reservation for key, if any. The endpoint
// calls it only when it abandons a dispatch before any write (a crash point,
// a handoff refusal). Create and Update settle the reservation themselves,
// on success and on error, so a caller never releases after calling them.
func (s *Store) ReleaseReservation(key Key) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.releaseReservationLocked(key)
}

func decodeRecord(data []byte) (*Record, error) {
	if len(data) > MaxRecordBytes {
		return nil, fmt.Errorf("record exceeds %d bytes", MaxRecordBytes)
	}
	var rec Record
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, err
	}
	if rec.Schema != protocol.SchemaRequest || rec.Revision < 1 || rec.RequestID == "" {
		return nil, errors.New("record is not a valid request snapshot")
	}
	return &rec, nil
}

func keyOf(rec *Record) Key {
	return Key{CreatorHost: rec.CreatorHost, TargetID: rec.TargetID, RequestID: rec.RequestID}
}

func checkImmutable(prev, next *Record) error {
	switch {
	case prev.RequestID != next.RequestID, prev.CreatorHost != next.CreatorHost,
		prev.TargetID != next.TargetID, prev.Epoch != next.Epoch:
		return protocol.Refuse(protocol.CodeInvalid, "record identity is immutable")
	case prev.InputDigest != "" && next.InputDigest != prev.InputDigest:
		return protocol.Refuse(protocol.CodeRequestConflict, "input digest is immutable")
	}
	return nil
}

// allowed is the request state graph from the remote-control ADR. Terminal
// states never change; uncertain may resolve on exact native evidence.
func allowed(from, to protocol.State) bool {
	if from == to {
		return true
	}
	switch from {
	case protocol.StateReceived:
		return to == protocol.StateDispatching || to == protocol.StateRejected || to == protocol.StateCancelled
	case protocol.StateDispatching:
		switch to {
		case protocol.StateRunning, protocol.StateCompleted, protocol.StateFailed,
			protocol.StateRejected, protocol.StateCancelled, protocol.StateUncertain:
			return true
		}
	case protocol.StateRunning:
		switch to {
		case protocol.StateCompleted, protocol.StateFailed, protocol.StateCancelled,
			protocol.StateRejected, protocol.StateUncertain:
			return true
		}
	case protocol.StateUncertain:
		// Exact native evidence resolves an uncertain record to any outcome,
		// including a positive refusal that admission never happened.
		switch to {
		case protocol.StateRunning, protocol.StateCompleted, protocol.StateFailed,
			protocol.StateCancelled, protocol.StateRejected:
			return true
		}
	case protocol.StateRejected:
		// A busy-rejected tombstone may be re-admitted by an identical
		// resubmit: the caller was told the request was refused, and the
		// retry is a NEW admission decision, not a resurrection of a
		// dispatched request. Only re-admission (rejected -> dispatching) and
		// a cancel before it (rejected -> cancelled) are permitted; the
		// Code/Tombstone identity guard lives in Update, where the full
		// record is available, so expired/stale_epoch/unshared/storage_full
		// rejections are never resurrected even at NativeDispatches == 0.
		return to == protocol.StateDispatching || to == protocol.StateCancelled
	}
	return false
}

// Compactable is the compaction gate CompactOne applies: the record is
// terminal, not a tombstone yet or a tombstone that still keeps its input,
// owes nothing, and was observed before the cutoff. A busy tombstone stays
// re-admittable until its not_after, so it waits for that to pass the cutoff
// as well. The gate includes settlement: never reap a record we still owe the
// runtime (bound run, unacked result). Two obligations gate compaction and
// they are different: OwesAck is what we owe the RUNTIME (release its
// retained result); an unpublished revision is what we owe the CALLER.
// Compaction erases the only retained result, so a revision the caller has
// not received yet must survive it. A retired outcome does not gate
// compaction: the record already shows the explicit uncertain resolution,
// and a late exact native resolution still corrects it while the record
// lives.
func (r *Record) Compactable(before time.Time) bool {
	if !r.compactCandidate() || r.OwesAck() || r.PublishedRevision < r.Revision || len(r.OwedOutcomes) > 0 {
		return false
	}
	if r.Tombstone && r.State == protocol.StateRejected {
		notAfter, err := protocol.ParseTime(r.NotAfter)
		if err != nil || !notAfter.Before(before) {
			return false
		}
	}
	observed, err := protocol.ParseTime(r.ObservedAt)
	return err == nil && observed.Before(before)
}

// compactCandidate is the time-free half of Compactable that the compaction
// index keeps: a terminal record that is not a tombstone yet, or a tombstone
// that still holds its input.
func (r *Record) compactCandidate() bool {
	return r.State.Terminal() && (!r.Tombstone || r.Input != nil)
}

// OwesAck reports whether this record has a result we have not released.
// A result we have not acknowledged must not be erased. Terminal && Result !=
// nil && AckDigest == "" refuses compaction, REGARDLESS of NativeRun. It is
// the one ack predicate.
func (r *Record) OwesAck() bool {
	return r.State.Terminal() && r.Result != nil && r.AckDigest == ""
}

// OwesCancel reports whether we asked the runtime to stop this run and it
// has not confirmed.
func (r *Record) OwesCancel() bool {
	return r.Cancel != nil && r.Cancel.Disposition == protocol.CancelRequested && r.NativeRun != nil
}

// OwesResult reports whether the record is closed with a run bound but no
// result persisted: a late result whose write failed. A tombstone owes
// nothing; compaction erased its result on purpose.
func (r *Record) OwesResult() bool {
	return r.State.Terminal() && !r.Tombstone && r.NativeRun != nil && r.Result == nil
}

// NeedsSweep reports whether the endpoint's reconcile sweep may act on this
// record. It is the union of what Reconcile (internal/remote/core) does
// with a record: a record that is not terminal; an unpublished revision;
// an owed interaction outcome, or a retired one before compaction (a
// tombstone an older binary compacted with retired outcomes still set
// owes nothing); a cancel or a result the runtime owes; or an acknowledgement
// replay, which replayTerminalAck skips only when the ack was delivered
// (AckDigest set and Acknowledged) or there is no digest to send (no memoed
// digest and no result). A change to what Reconcile acts on changes this
// predicate in the same commit.
func (r *Record) NeedsSweep() bool {
	switch {
	case !r.State.Terminal(), r.PublishedRevision < r.Revision,
		len(r.OwedOutcomes) > 0, len(r.RetiredOutcomes) > 0 && !r.Tombstone,
		r.OwesCancel(), r.OwesResult():
		return true
	case r.AckDigest != "":
		return !r.Acknowledged
	}
	return r.Result != nil
}
