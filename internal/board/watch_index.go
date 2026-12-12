package board

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/maphash"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// A watch retains the published locations and immutable evidence identity.
// Full envelopes live in evidence files. Row numbers are private to one load.
type watchSpan struct{ off, length int32 }

type watchRow struct {
	baseSpan                                     watchSpan
	key, created, hash                           string
	thread, from, kind, root, session, namespace uint32
	copies                                       uint32
	firstSeen                                    time.Time
	hasObservation, bootstrap                    bool
}

// Cold grouping only needs the verified links until the first reduction.
// Subsequent resets can rediscover links through the normal dirty-thread path.
type watchLinks struct {
	once sync.Once
	rows map[string]watchLink
}

type watchLink struct {
	refs       []string
	reviewTask string
}

func (l *watchLinks) take() (rows map[string]watchLink) {
	l.once.Do(func() {
		rows, l.rows = l.rows, nil
	})
	return rows
}

type watchIndex struct {
	cold                *watchLinks
	byKey               map[string]uint32
	pages               []*[watchPageSize]watchRow
	ordered             []uint32
	byThread            map[string][]uint32
	missingObservations []uint32
	messageCount        int
	observationCount    int
	texts               []string
	textIDs             map[string]uint32
	copySeed            maphash.Seed
	copyIDs             map[uint64][]uint32
	copySets            [][]MessageCopy
	fingerprints        map[uint32]string
	reviews             watchReviewIndex
}

func newWatchIndex() *watchIndex {
	return &watchIndex{cold: &watchLinks{rows: make(map[string]watchLink)}, byKey: make(map[string]uint32), textIDs: make(map[string]uint32),
		copySeed: maphash.MakeSeed(), copyIDs: make(map[uint64][]uint32),
		copySets: [][]MessageCopy{nil}, fingerprints: make(map[uint32]string)}
}

func (x *watchIndex) intern(s string) uint32 {
	if n, ok := x.textIDs[s]; ok {
		return n
	}
	n := uint32(len(x.texts))
	x.textIDs[s] = n
	x.texts = append(x.texts, s)
	return n
}

func equalCopies(a, b []MessageCopy) bool {
	return (a == nil) == (b == nil) && slices.EqualFunc(a, b, func(x, y MessageCopy) bool {
		return x.Root == y.Root && x.Session == y.Session && (x.Agents == nil) == (y.Agents == nil) && slices.Equal(x.Agents, y.Agents)
	})
}

func (x *watchIndex) internCopies(copies []MessageCopy) uint32 {
	if copies == nil {
		return 0
	}
	var h maphash.Hash
	h.SetSeed(x.copySeed)
	for _, c := range copies {
		h.WriteString(c.Root)
		h.WriteString(c.Session)
		for _, a := range c.Agents {
			h.WriteString(a)
		}
	}
	k := h.Sum64()
	for _, n := range x.copyIDs[k] {
		if equalCopies(copies, x.copySets[n]) {
			return n
		}
	}
	n := uint32(len(x.copySets))
	owned := slices.Clone(copies)
	for i := range owned {
		owned[i].Agents = slices.Clone(owned[i].Agents)
	}
	x.copySets = append(x.copySets, owned)
	x.copyIDs[k] = append(x.copyIDs[k], n)
	return n
}

// Appending one message never copies the resident history.
const watchPageSize = 128

func (x *watchIndex) row(n uint32) *watchRow {
	return &x.pages[n/watchPageSize][n%watchPageSize]
}

func (x *watchIndex) slot(key string) uint32 {
	if n, ok := x.byKey[key]; ok {
		return n
	}
	n := uint32(len(x.byKey))
	if n%watchPageSize == 0 {
		x.pages = append(x.pages, new([watchPageSize]watchRow))
	}
	*x.row(n) = watchRow{key: key}
	x.byKey[key] = n
	return n
}

func (x *watchIndex) putMessage(m Message) {
	x.putMessageMeta(m)
	if links := x.cold.rows; links != nil {
		review := watchReviewTask(m)
		if len(m.Refs) > 0 || review != "" {
			links[m.Key] = watchLink{refs: slices.Clone(m.Refs), reviewTask: review}
		} else {
			delete(links, m.Key)
		}
	}
	x.reviews.update(m)
}

func watchReviewTask(m Message) string {
	if m.Kind != format.KindReviewRequest {
		return ""
	}
	ref, _ := thread.ReviewTaskRef(&thread.Entry{Context: m.Context})
	return ref
}

func (x *watchIndex) putMessageMeta(m Message) {
	n := x.slot(m.Key)
	r := x.row(n)
	r.baseSpan = watchSpan{}
	r.created, r.hash = m.Created, m.EvidenceHash
	r.thread, r.from, r.kind = x.intern(m.Thread), x.intern(m.From), x.intern(m.Kind)
	r.root, r.session, r.namespace = x.intern(m.Root), x.intern(m.Session), x.intern(m.Namespace)
	r.copies = x.internCopies(m.Copies)
}

func (x *watchIndex) setBaseSpan(key string, offset, length int64) {
	if n, ok := x.byKey[key]; ok && offset >= 0 && length > 0 && offset+length <= snapshotLimit {
		x.row(n).baseSpan = watchSpan{int32(offset), int32(length)}
	}
}
func (x *watchIndex) baseLocation(key string) watchSpan {
	if n, ok := x.byKey[key]; ok {
		return x.row(n).baseSpan
	}
	return watchSpan{}
}

func (x *watchIndex) putObservation(key string, o MessageObservation) {
	n := x.slot(key)
	r := x.row(n)
	if !r.hasObservation {
		x.observationCount++
	}
	r.firstSeen, r.bootstrap, r.hasObservation = o.FirstSeen, o.Bootstrap, true
	if o.AttemptFingerprint != "" {
		x.fingerprints[n] = o.AttemptFingerprint
	} else {
		delete(x.fingerprints, n)
	}
}

func (x *watchIndex) observation(key string) (MessageObservation, bool) {
	n, ok := x.byKey[key]
	if !ok || !x.row(n).hasObservation {
		return MessageObservation{}, false
	}
	r := x.row(n)
	return MessageObservation{FirstSeen: r.firstSeen, Bootstrap: r.bootstrap, AttemptFingerprint: x.fingerprints[n]}, true
}

func (x *watchIndex) rangeObservations(yield func(string, MessageObservation) bool) {
	for _, n := range x.ordered {
		r := x.row(n)
		if r.hasObservation && !yield(r.key, MessageObservation{FirstSeen: r.firstSeen, Bootstrap: r.bootstrap, AttemptFingerprint: x.fingerprints[n]}) {
			return
		}
	}
}

func (x *watchIndex) finish() {
	x.ordered = make([]uint32, len(x.byKey))
	for i := range len(x.byKey) {
		x.ordered[i] = uint32(i)
	}
	sort.Slice(x.ordered, func(i, j int) bool { return x.row(x.ordered[i]).key < x.row(x.ordered[j]).key })
	x.byThread = make(map[string][]uint32)
	x.messageCount = 0
	x.missingObservations = nil
	for _, n := range x.ordered {
		r := x.row(n)
		if r.hash != "" {
			x.messageCount++
			if !r.hasObservation {
				x.missingObservations = append(x.missingObservations, n)
			}
			t := x.texts[r.thread]
			x.byThread[t] = append(x.byThread[t], n)
		}
	}
}

func (x *watchIndex) meta(n uint32) Message {
	r := x.row(n)
	ns := x.texts[r.namespace]
	return Message{Key: r.key, ID: r.key[len(ns)+1:], Namespace: ns, Thread: x.texts[r.thread],
		From: x.texts[r.from], Kind: x.texts[r.kind], Root: x.texts[r.root], Session: x.texts[r.session],
		Created: r.created, EvidenceHash: r.hash, Copies: x.copySets[r.copies]}
}

// HistoryMeta returns read-only listing and digest fields for an exact private key.
func (s Snapshot) HistoryMeta(key string) (Message, bool) {
	if s.droppedMessages[key] {
		return Message{}, false
	}
	if m, ok := s.Messages[key]; ok {
		return m, true
	}
	if s.watch != nil {
		if n, ok := s.watch.byKey[key]; ok && s.watch.row(n).hash != "" {
			return s.watch.meta(n), true
		}
	}
	return Message{}, false
}

// HistoryRange visits published messages in bytewise key order.
func (s Snapshot) HistoryRange(yield func(Message) bool) {
	var rows []uint32
	if s.watch != nil {
		rows = s.watch.ordered
	}
	s.rangeHistory(rows, sortedKeys(s.Messages), yield)
}

// Merge sorted candidate rows with the published row numbers. A candidate
// overrides its previous value, including a change of thread.
func (s Snapshot) rangeHistory(rows []uint32, keys []string, yield func(Message) bool) {
	for _, n := range rows {
		r := s.watch.row(n)
		if r.hash == "" || s.droppedMessages[r.key] {
			continue
		}
		for len(keys) > 0 && keys[0] < r.key {
			if !yield(s.Messages[keys[0]]) {
				return
			}
			keys = keys[1:]
		}
		if _, replaced := s.Messages[r.key]; replaced {
			// A matching replacement is yielded by the next merge step.
			continue
		}
		if !yield(s.watch.meta(n)) {
			return
		}
	}
	for _, key := range keys {
		if !yield(s.Messages[key]) {
			return
		}
	}
}

// HistoryThreads visits each thread once. Thread names have no defined order.
func (s Snapshot) HistoryThreads(yield func(string) bool) {
	changed := make(map[string]bool)
	for _, m := range s.Messages {
		changed[m.Thread] = true
	}
	for thread := range changed {
		if !yield(thread) {
			return
		}
	}
	if s.watch == nil {
		return
	}
	for thread, rows := range s.watch.byThread {
		if changed[thread] {
			continue
		}
		for _, n := range rows {
			r := s.watch.row(n)
			if _, replaced := s.Messages[r.key]; replaced || s.droppedMessages[r.key] {
				continue
			}
			if !yield(thread) {
				return
			}
			break
		}
	}
}

// HistoryThread visits a single thread in key order, including pending rows.
func (s Snapshot) HistoryThread(thread string, yield func(Message) bool) {
	var keys []string
	for k, m := range s.Messages {
		if m.Thread == thread {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	var rows []uint32
	if s.watch != nil {
		rows = s.watch.byThread[thread]
	}
	s.rangeHistory(rows, keys, yield)
}

// HistoryLoad reads the immutable envelope named by a previously verified row.
func (s Snapshot) HistoryLoad(ctx context.Context, key string) (Message, error) {
	return s.historyMessage(ctx, key, true)
}

// HistoryEnvelope returns the verified envelope fields used to reduce an
// obligation. Body text and its display summary stay out of the reduction.
func (s Snapshot) HistoryEnvelope(ctx context.Context, key string) (Message, error) {
	m, err := s.historyMessage(ctx, key, false)
	m.Body, m.Derived = "", nil
	return m, err
}

func (s Snapshot) historyMessage(ctx context.Context, key string, derive bool) (Message, error) {
	if err := ctx.Err(); err != nil {
		return Message{}, err
	}
	m, ok := s.HistoryMeta(key)
	if !ok {
		return Message{}, fmt.Errorf("message not found: %s", key)
	}
	if s.watch == nil && !m.bodyReleased && s.evidence == nil {
		return m, nil
	}
	store := Store{Dir: s.publication.directory, BaseRoot: s.BaseRoot}
	if s.evidence != nil {
		store = s.evidence.store
	}
	if full, ok := s.Messages[key]; ok {
		return store.verifyResolvedMessage(ctx, map[string]Message{key: full}, key, key, nil)
	}
	if !strings.HasPrefix(key, s.BaseRoot+"#") {
		return Message{}, fmt.Errorf("invalid watch message key: %s", key)
	}
	entry, err := store.readWatchEntry(ctx, m, nil, derive)
	if err != nil {
		return Message{}, err
	}
	return messageFromEvidence(store.BaseRoot, m, entry, derive), nil
}

// A row admitted at startup already matched its complete evidence. Envelope
// reads check the same bytes against the hash without allocating the body.
type discardedBody struct{}

func (*discardedBody) UnmarshalJSON([]byte) error { return nil }

// Keep short evidence reads from allocating a fresh file-sized buffer for
// every row in a thread. Larger records never increase the pool's block size.
var watchEvidenceBuffers = sync.Pool{New: func() any { return new([8192]byte) }}

// readWatchEntry checks the complete immutable record with a buffer shared by
// successive reads. The extra byte detects growth after the descriptor stat.
func (s Store) readWatchEntry(ctx context.Context, m Message, buf *[]byte, includeBody bool) (thread.Entry, error) {
	var e thread.Entry
	if err := ctx.Err(); err != nil {
		return e, err
	}
	var want [sha256.Size]byte
	if len(m.EvidenceHash) != 2*len(want) {
		return e, fmt.Errorf("message evidence identity invalid: %s", m.Key)
	}
	if _, err := hex.Decode(want[:], []byte(m.EvidenceHash)); err != nil {
		return e, fmt.Errorf("message evidence identity invalid: %s", m.Key)
	}
	f, info, err := fsq.OpenRegularNoFollowBounded(filepath.Join(s.Dir, "evidence", m.EvidenceHash+".json"), snapshotLimit)
	if err != nil {
		return e, fmt.Errorf("message evidence recovery required for %s: %w", m.Key, err)
	}
	defer func() { _ = f.Close() }()
	size := int(info.Size())
	var data []byte
	switch {
	case buf != nil:
		if cap(*buf) < size+1 {
			*buf = make([]byte, max(size+1, 64<<10))
		}
		data = (*buf)[:size+1]
	case size < 8192:
		small := watchEvidenceBuffers.Get().(*[8192]byte)
		defer watchEvidenceBuffers.Put(small)
		data = small[:size+1]
	default:
		data = make([]byte, size+1)
	}
	n, err := io.ReadFull(f, data)
	if n != size || (err != io.EOF && err != io.ErrUnexpectedEOF) {
		return e, fmt.Errorf("message evidence size changed: %s", m.Key)
	}
	data = data[:size]
	sum := sha256.Sum256(data)
	if sum != want || strings.ToLower(m.EvidenceHash) != m.EvidenceHash {
		return e, fmt.Errorf("message evidence hash mismatch: %s", m.Key)
	}
	var dst any = &e
	if !includeBody {
		dst = &struct {
			*thread.Entry
			Body discardedBody `json:"body"`
		}{Entry: &e}
	}
	if err := json.Unmarshal(data, dst); err != nil {
		return e, fmt.Errorf("message evidence unreadable: %w", err)
	}
	return e, ctx.Err()
}

func (s Store) verifyWatchRow(ctx context.Context, m Message, buf *[]byte) (Message, error) {
	e, err := s.readWatchEntry(ctx, m, buf, true)
	if err != nil {
		return Message{}, err
	}
	return s.verifyEntry(m, e, m.Key)
}

// The persisted map is updated only after the publication and its directory
// entry are durable. Deltas stay private to the candidate, including on retry.
func (x *watchIndex) publishRows(changed map[string]Message, obs map[string]MessageObservation) {
	for key, m := range changed {
		n, existed := x.byKey[key]
		hadMessage := existed && x.row(n).hash != ""
		x.putMessage(m)
		n = x.byKey[key]
		if !existed {
			x.insertOrdered(n)
		}
		if !hadMessage {
			x.messageCount++
			list := x.byThread[m.Thread]
			at := sort.Search(len(list), func(i int) bool { return x.row(list[i]).key >= key })
			x.byThread[m.Thread] = slices.Insert(list, at, n)
		}
	}
	for key, o := range obs {
		_, exists := x.byKey[key]
		x.putObservation(key, o)
		if !exists {
			x.insertOrdered(x.byKey[key])
		}
	}
}

func (s Snapshot) historyObservation(key string) (MessageObservation, bool) {
	if s.droppedMessages[key] {
		return MessageObservation{}, false
	}
	o, ok := s.Observations[key]
	if !ok && s.watch != nil {
		return s.watch.observation(key)
	}
	return o, ok
}

type watchRetention interface {
	pruneWatchHistory(context.Context, int, func(Message) int) (bool, error)
}

func (s Snapshot) watchHistoryActive() bool { return s.watch != nil }

func (s *Snapshot) dropWatchMessage(key string) {
	if s.watchHistoryActive() {
		if s.droppedMessages == nil {
			s.droppedMessages = make(map[string]bool)
		}
		s.droppedMessages[key] = true
	}
	delete(s.Messages, key)
	delete(s.Observations, key)
}

// Repack only row descriptors. A prune does not decode the surviving
// envelopes, and no dead key, fingerprint or row page stays pinned.
func (x *watchIndex) dropRows(keys map[string]bool) {
	if len(keys) == 0 {
		return
	}
	for key := range keys {
		n, ok := x.byKey[key]
		if !ok {
			continue
		}
		last := uint32(len(x.byKey) - 1)
		if x.row(n).hasObservation {
			x.observationCount--
		}
		delete(x.byKey, key)
		delete(x.cold.rows, key)
		delete(x.reviews.parents, key)
		delete(x.reviews.requests, key)
		delete(x.reviews.responses, key)
		delete(x.fingerprints, n)
		if n != last {
			*x.row(n) = *x.row(last)
			x.byKey[x.row(n).key] = n
			if fp := x.fingerprints[last]; fp != "" {
				x.fingerprints[n] = fp
			}
		}
		delete(x.fingerprints, last)
		*x.row(last) = watchRow{}
		if last%watchPageSize == 0 {
			x.pages[len(x.pages)-1] = nil
			x.pages = x.pages[:len(x.pages)-1]
		}
	}
	// Drop interned strings and copy sets that only the retired rows
	// named. The descriptors stay in their pages during the rebuild.
	old := *x
	x.texts = nil
	x.textIDs = make(map[string]uint32)
	x.copyIDs = make(map[uint64][]uint32)
	x.copySets = [][]MessageCopy{nil}
	x.byKey = make(map[string]uint32, len(old.byKey))
	for i := range len(old.byKey) {
		n := uint32(i)
		r := x.row(n)
		x.byKey[r.key] = n
		if r.hash != "" {
			m := old.meta(n)
			span := r.baseSpan
			x.putMessageMeta(m)
			r.baseSpan = span
		}
	}
	x.finish()
}

func (x *watchIndex) insertOrdered(n uint32) {
	key := x.row(n).key
	at := sort.Search(len(x.ordered), func(i int) bool { return x.row(x.ordered[i]).key >= key })
	x.ordered = slices.Insert(x.ordered, at, n)
}

func (s *Snapshot) observeWatchUpdates(now time.Time) {
	for _, n := range s.watch.missingObservations {
		s.Observations[s.watch.row(n).key] = MessageObservation{FirstSeen: now}
	}
	for key := range s.Messages {
		if _, seen := s.watch.observation(key); !seen {
			s.Observations[key] = MessageObservation{FirstSeen: now}
		}
	}
	if s.HistoryBaseline.IsZero() && historyComplete(*s) {
		s.HistoryBaseline = now
		s.watch.rangeObservations(func(key string, o MessageObservation) bool {
			if !o.Bootstrap {
				o.Bootstrap = true
				s.Observations[key] = o
			}
			return true
		})
		for k, o := range s.Observations {
			o.Bootstrap = true
			s.Observations[k] = o
		}
	}
}

func (s Store) publishWatchChange(ctx context.Context, held Snapshot, state *Snapshot, doc document, fresh *passFreshness) error {
	var err error
	if len(state.droppedMessages) == 0 && len(state.RetiredEvidence) == 0 && !state.newBase && held.layout.canonical && held.layout.encodedSize > 0 && held.watch.messageCount > 0 && held.watch.observationCount > 0 {
		// Only a delta journal needs the previous values of changed members.
		// A new base streams its rows directly from the candidate.
		before := held
		before.Messages = make(map[string]Message, len(state.Messages))
		before.Observations = make(map[string]MessageObservation, len(state.Observations))
		for key := range state.Messages {
			if _, ok := held.HistoryMeta(key); ok {
				old, err := held.HistoryLoad(ctx, key)
				if err != nil {
					return err
				}
				before.Messages[key] = old
			}
		}
		for key := range state.Observations {
			if old, ok := held.historyObservation(key); ok {
				before.Observations[key] = old
			}
		}
		release, err := s.stageAcquisition(ctx, before, *state, &doc)
		if err != nil {
			return err
		}
		defer release()
	}
	if doc.record == nil || doc.encodedSize > snapshotLimit-snapshotReserve || doc.journalBytes+doc.record.Size() > doc.baseBytes/4 {
		stage := func() (int64, error) {
			var size int64
			doc.baseFile, doc.baseHash, size, err = s.watchBaseFile(ctx, state)
			if err != nil && !errors.Is(err, errSnapshotBound) {
				return 0, err
			}
			return size, nil
		}
		size, stageErr := stage()
		if stageErr != nil {
			return stageErr
		}
		if doc.baseFile != "" {
			defer func(path string) { _ = os.Remove(path) }(doc.baseFile)
		}
		changed := false
		if size-1 > snapshotLimit-snapshotReserve {
			policy, ok := any(state).(watchRetention)
			if !ok {
				return s.publishFullWatchAtCapacity(ctx, state, doc, fresh)
			}
			changed, err = policy.pruneWatchHistory(ctx, int(size-1)-pruneTarget, nil)
			if err != nil {
				return err
			}
			if !changed {
				return s.publishCapacityNotice(ctx, held, doc)
			}
		}
		for hash, gen := range state.RetiredEvidence {
			if gen == 0 {
				state.RetiredEvidence[hash] = state.Generation
				changed = true
			} else if gen <= doc.base.Generation {
				delete(state.RetiredEvidence, hash)
				changed = true
			}
		}
		if changed {
			size, stageErr = stage()
			if stageErr != nil {
				return stageErr
			}
			if doc.baseFile != "" {
				defer func(path string) { _ = os.Remove(path) }(doc.baseFile)
			}
			if size-1 > snapshotLimit-snapshotReserve {
				return s.publishCapacityNotice(ctx, held, doc)
			}
		}
		doc.encodedSize = int(size - 1)
	}
	s.pruneOwnerActions(state.PublishedAt)
	if err := s.writeAndStamp(state, nil, doc, fresh); err != nil {
		return err
	}
	state.watch.dropRows(state.droppedMessages)
	state.droppedMessages = nil
	state.watch.publishRows(state.Messages, state.Observations)
	state.watch.missingObservations = nil
	if doc.baseFile != "" {
		for i := range len(state.watch.byKey) {
			r := state.watch.row(uint32(i))
			r.baseSpan = state.compactSpans[r.key]
		}
		state.compactSpans = nil
	}
	state.Messages, state.Observations, state.changedMessages = nil, nil, nil
	state.bodyless = true
	state.newBase = false
	return nil
}

// Retain the previous facts when protected history alone fills the store.
// The reserve is available for this capacity notice.
func (s Store) publishCapacityNotice(ctx context.Context, held Snapshot, doc document) error {
	prior := held.acquisitionCopy()
	prior.Messages = nil
	prior.Observations = nil
	// markCapacity edits a source result in place.
	prior.Input.Results = slices.Clone(prior.Input.Results)
	markCapacity(&prior, "board-capacity", errSnapshotBound.Error())
	prior.Generation++
	prior.PublishedAt = time.Now().UTC()
	path, digest, size, err := s.watchBaseFile(ctx, &prior)
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(path) }()
	doc.baseFile, doc.baseHash, doc.encodedSize = path, digest, int(size-1)
	if err := s.writeAndStamp(&prior, nil, doc, nil); err != nil {
		return err
	}
	return errSnapshotBound
}

// History retention is the existing full-state operation. Capacity pressure is
// exceptional; it must see old messages, attachments and observations as well
// as the current acquisition before choosing anything to retire.
func (s Store) publishFullWatchAtCapacity(ctx context.Context, state *Snapshot, prev document, fresh *passFreshness) error {
	full, doc, err := s.readUnlocked(ctx)
	if err != nil {
		return err
	}
	if doc.content != prev.content {
		return errPublishedConcurrently
	}
	for k, m := range state.Messages {
		full.Messages[k] = m
	}
	if full.Observations == nil {
		full.Observations = map[string]MessageObservation{}
	}
	for k, o := range state.Observations {
		full.Observations[k] = o
	}
	state.Messages, state.Observations = full.Messages, full.Observations
	state.watch, state.changedMessages = nil, nil
	data, err := snapshotBytes(state)
	if err != nil {
		return err
	}
	if len(data) > snapshotLimit-snapshotReserve && state.pruneHistory(len(data)-pruneTarget, nil) {
		if data, err = snapshotBytes(state); err != nil {
			return err
		}
	}
	if len(data) > snapshotLimit-snapshotReserve {
		prior, priorDoc, err := s.readUnlocked(ctx)
		if err != nil {
			return err
		}
		markCapacity(&prior, "board-capacity", errSnapshotBound.Error())
		if err := s.publish(&prior, priorDoc); err != nil {
			return err
		}
		return errSnapshotBound
	}
	return s.writeAndStamp(state, data, doc, fresh)
}
