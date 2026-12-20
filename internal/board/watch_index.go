package board

import (
	"cmp"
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

type watchRowKey struct {
	prefix uint32
	suffix string
}

type watchRow struct {
	keySuffix                                    string
	hash                                         [sha256.Size]byte
	rowHash                                      [sha256.Size]byte
	createdNS                                    int64
	firstSeenNS                                  int64
	baseSpan                                     watchSpan
	keyPrefix                                    uint32
	thread, from, kind, root, session, namespace uint32
	copies                                       uint32
	hasHash, hashRaw                             bool
	hasRowHash                                   bool
	createdCanonical                             bool
	hasObservation, firstSeenZero, firstSeenRaw  bool
	bootstrap                                    bool
}

func splitWatchKey(key string) (prefix, suffix string) {
	if i := strings.LastIndexByte(key, '#'); i >= 0 {
		return key[:i+1], key[i+1:]
	}
	return "", key
}

func compareConcat(p1, s1, p2, s2 string) int {
	n1 := len(p1) + len(s1)
	n2 := len(p2) + len(s2)
	n := min(n1, n2)
	for i := 0; i < n; i++ {
		var c1, c2 byte
		if i < len(p1) {
			c1 = p1[i]
		} else {
			c1 = s1[i-len(p1)]
		}
		if i < len(p2) {
			c2 = p2[i]
		} else {
			c2 = s2[i-len(p2)]
		}
		if c1 != c2 {
			if c1 < c2 {
				return -1
			}
			return 1
		}
	}
	return cmp.Compare(n1, n2)
}

func decodeLowerHexSHA256(s string, out *[sha256.Size]byte) bool {
	if len(s) != 2*sha256.Size {
		return false
	}
	for i := range sha256.Size {
		hi, ok1 := lowerHexNibble(s[2*i])
		lo, ok2 := lowerHexNibble(s[2*i+1])
		if !ok1 || !ok2 {
			return false
		}
		out[i] = hi<<4 | lo
	}
	return true
}

func lowerHexNibble(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	default:
		return 0, false
	}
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
	byKey               map[watchRowKey]uint32
	pages               []*[watchPageSize]watchRow
	ordered             []uint32
	byThread            map[string][]uint32
	missingObservations []uint32
	messageCount        int
	observationCount    int
	texts               []string
	textIDs             map[string]uint32
	nsPrefixes          map[uint32]uint32
	copySeed            maphash.Seed
	copyIDs             map[uint64][]uint32
	copySets            [][]MessageCopy
	fingerprints        map[uint32]string
	rawHashes           map[uint32]string
	rawCreated          map[uint32]string
	rawFirstSeen        map[uint32]time.Time
	contextErrors       map[uint32]string
	reviews             watchReviewIndex
}

func newWatchIndex() *watchIndex {
	return &watchIndex{cold: &watchLinks{rows: make(map[string]watchLink)}, byKey: make(map[watchRowKey]uint32), textIDs: make(map[string]uint32),
		copySeed: maphash.MakeSeed(), copyIDs: make(map[uint64][]uint32),
		copySets: [][]MessageCopy{nil}, fingerprints: make(map[uint32]string)}
}

func (x *watchIndex) intern(s string) uint32 {
	if n, ok := x.textIDs[s]; ok {
		return n
	}
	s = strings.Clone(s)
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

func (x *watchIndex) lookupKey(key string) (uint32, bool) {
	prefix, suffix := splitWatchKey(key)
	prefixID, ok := x.textIDs[prefix]
	if !ok {
		return 0, false
	}
	n, ok := x.byKey[watchRowKey{prefix: prefixID, suffix: suffix}]
	return n, ok
}

func (x *watchIndex) lookupNamespaceID(ns uint32, id string) (uint32, bool) {
	if prefixID, ok := x.nsPrefixes[ns]; ok {
		n, found := x.byKey[watchRowKey{prefix: prefixID, suffix: id}]
		return n, found
	}
	if int(ns) >= len(x.texts) {
		return 0, false
	}
	return x.lookupKey(x.texts[ns] + "#" + id)
}

func (x *watchIndex) rowKey(r *watchRow) string {
	p := x.texts[r.keyPrefix]
	if p == "" {
		return r.keySuffix
	}
	return p + r.keySuffix
}

func (x *watchIndex) compareRows(a, b *watchRow) int {
	if a.keyPrefix == b.keyPrefix {
		return cmp.Compare(a.keySuffix, b.keySuffix)
	}
	return compareConcat(x.texts[a.keyPrefix], a.keySuffix, x.texts[b.keyPrefix], b.keySuffix)
}

func (x *watchIndex) compareRowToKey(r *watchRow, key string) int {
	return compareConcat(x.texts[r.keyPrefix], r.keySuffix, key, "")
}

func (x *watchIndex) rowHash(n uint32, r *watchRow) string {
	if !r.hasHash {
		return ""
	}
	if r.hashRaw {
		return x.rawHashes[n]
	}
	return hex.EncodeToString(r.hash[:])
}

func (x *watchIndex) rowCreated(n uint32, r *watchRow) string {
	if r.createdCanonical {
		return time.Unix(0, r.createdNS).UTC().Format(time.RFC3339Nano)
	}
	return x.rawCreated[n]
}

func (x *watchIndex) rowFirstSeen(n uint32, r *watchRow) time.Time {
	if r.firstSeenZero {
		return time.Time{}
	}
	if r.firstSeenRaw {
		return x.rawFirstSeen[n]
	}
	return time.Unix(0, r.firstSeenNS).UTC()
}

func (x *watchIndex) slot(key string) uint32 {
	prefix, suffix := splitWatchKey(key)
	prefixID := x.intern(prefix)
	rk := watchRowKey{prefix: prefixID, suffix: suffix}
	if n, ok := x.byKey[rk]; ok {
		return n
	}
	rk.suffix = strings.Clone(suffix)
	n := uint32(len(x.byKey))
	if n%watchPageSize == 0 {
		x.pages = append(x.pages, new([watchPageSize]watchRow))
	}
	*x.row(n) = watchRow{keyPrefix: prefixID, keySuffix: rk.suffix}
	x.byKey[rk] = n
	return n
}

func (x *watchIndex) putMessage(m Message) {
	n := x.putMessageMeta(m)
	if links := x.cold.rows; links != nil {
		review := watchReviewTask(m)
		if len(m.Refs) > 0 || review != "" {
			links[m.Key] = watchLink{refs: slices.Clone(m.Refs), reviewTask: review}
		} else {
			delete(links, m.Key)
		}
	}
	x.reviews.update(n, m)
}

func watchReviewTask(m Message) string {
	if m.Kind != format.KindReviewRequest {
		return ""
	}
	ref, _ := thread.ReviewTaskRef(&thread.Entry{Context: m.Context})
	return ref
}

func (x *watchIndex) putMessageMeta(m Message) uint32 {
	n := x.slot(m.Key)
	r := x.row(n)
	r.baseSpan = watchSpan{}
	if m.EvidenceHash == "" {
		r.hasHash, r.hashRaw, r.hash = false, false, [sha256.Size]byte{}
		delete(x.rawHashes, n)
	} else if decodeLowerHexSHA256(m.EvidenceHash, &r.hash) {
		r.hasHash, r.hashRaw = true, false
		delete(x.rawHashes, n)
	} else {
		r.hasHash, r.hashRaw, r.hash = true, true, [sha256.Size]byte{}
		if x.rawHashes == nil {
			x.rawHashes = make(map[uint32]string)
		}
		x.rawHashes[n] = strings.Clone(m.EvidenceHash)
	}
	if t, err := time.Parse(time.RFC3339Nano, m.Created); err == nil && t.Year() >= 1970 && t.Year() <= 2200 && t.UTC().Format(time.RFC3339Nano) == m.Created {
		r.createdNS, r.createdCanonical = t.UnixNano(), true
		delete(x.rawCreated, n)
	} else {
		r.createdNS, r.createdCanonical = 0, false
		if m.Created == "" {
			delete(x.rawCreated, n)
		} else {
			if x.rawCreated == nil {
				x.rawCreated = make(map[uint32]string)
			}
			x.rawCreated[n] = strings.Clone(m.Created)
		}
	}
	r.thread, r.from, r.kind = x.intern(m.Thread), x.intern(m.From), x.intern(m.Kind)
	r.root, r.session, r.namespace = x.intern(m.Root), x.intern(m.Session), x.intern(m.Namespace)
	if m.Key == m.Namespace+"#"+m.ID {
		if x.nsPrefixes == nil {
			x.nsPrefixes = make(map[uint32]uint32)
		}
		x.nsPrefixes[r.namespace] = r.keyPrefix
	}
	r.copies = x.internCopies(m.Copies)
	if m.ContextError == "" {
		delete(x.contextErrors, n)
	} else {
		if x.contextErrors == nil {
			x.contextErrors = make(map[uint32]string)
		}
		x.contextErrors[n] = strings.Clone(m.ContextError)
	}
	return n
}

func (x *watchIndex) setBaseSpan(key string, offset, length int64) {
	if n, ok := x.lookupKey(key); ok && offset >= 0 && length > 0 && offset+length <= snapshotLimit {
		x.row(n).baseSpan = watchSpan{int32(offset), int32(length)}
	}
}
func (x *watchIndex) baseLocation(key string) watchSpan {
	if n, ok := x.lookupKey(key); ok {
		return x.row(n).baseSpan
	}
	return watchSpan{}
}

// setRowHash records the SHA-256 of the exact canonical row bytes a verified
// read consumed. It is set only after verifyEntry passed and only for rows
// whose stored bytes already equal the verified canonical encoding, so a
// later replay can reuse the row without re-reading evidence.
func (x *watchIndex) setRowHash(key string, sum [sha256.Size]byte) {
	if n, ok := x.lookupKey(key); ok {
		r := x.row(n)
		r.rowHash, r.hasRowHash = sum, true
	}
}

// matchRowHash reports whether the held row for key carries a verified
// canonical-byte hash equal to sum. A false result means the caller must run
// the full evidence read. A nil index matches nothing.
func (x *watchIndex) matchRowHash(key string, sum [sha256.Size]byte) bool {
	if x == nil {
		return false
	}
	n, ok := x.lookupKey(key)
	if !ok {
		return false
	}
	r := x.row(n)
	if !r.hasRowHash {
		return false
	}
	return r.rowHash == sum
}

func (x *watchIndex) putObservation(key string, o MessageObservation) {
	n := x.slot(key)
	r := x.row(n)
	if !r.hasObservation {
		x.observationCount++
	}
	r.bootstrap, r.hasObservation = o.Bootstrap, true
	switch {
	case o.FirstSeen.IsZero():
		r.firstSeenZero, r.firstSeenRaw, r.firstSeenNS = true, false, 0
		delete(x.rawFirstSeen, n)
	case o.FirstSeen.Location() == time.UTC && o.FirstSeen.Year() >= 1970 && o.FirstSeen.Year() <= 2200:
		r.firstSeenZero, r.firstSeenRaw, r.firstSeenNS = false, false, o.FirstSeen.UnixNano()
		delete(x.rawFirstSeen, n)
	default:
		r.firstSeenZero, r.firstSeenRaw, r.firstSeenNS = false, true, 0
		if x.rawFirstSeen == nil {
			x.rawFirstSeen = make(map[uint32]time.Time)
		}
		x.rawFirstSeen[n] = o.FirstSeen
	}
	if o.AttemptFingerprint != "" {
		x.fingerprints[n] = strings.Clone(o.AttemptFingerprint)
	} else {
		delete(x.fingerprints, n)
	}
}

func (x *watchIndex) observation(key string) (MessageObservation, bool) {
	n, ok := x.lookupKey(key)
	if !ok || !x.row(n).hasObservation {
		return MessageObservation{}, false
	}
	r := x.row(n)
	return MessageObservation{FirstSeen: x.rowFirstSeen(n, r), Bootstrap: r.bootstrap, AttemptFingerprint: x.fingerprints[n]}, true
}

func (x *watchIndex) rangeObservations(yield func(string, MessageObservation) bool) {
	for _, n := range x.ordered {
		r := x.row(n)
		if r.hasObservation && !yield(x.rowKey(r), MessageObservation{FirstSeen: x.rowFirstSeen(n, r), Bootstrap: r.bootstrap, AttemptFingerprint: x.fingerprints[n]}) {
			return
		}
	}
}

func (x *watchIndex) finish() {
	x.ordered = make([]uint32, len(x.byKey))
	for i := range len(x.byKey) {
		x.ordered[i] = uint32(i)
	}
	sort.Slice(x.ordered, func(i, j int) bool { return x.compareRows(x.row(x.ordered[i]), x.row(x.ordered[j])) < 0 })
	x.byThread = make(map[string][]uint32)
	x.messageCount = 0
	x.missingObservations = nil
	for _, n := range x.ordered {
		r := x.row(n)
		if r.hasHash {
			x.messageCount++
			if !r.hasObservation {
				x.missingObservations = append(x.missingObservations, n)
			}
			t := x.texts[r.thread]
			x.byThread[t] = append(x.byThread[t], n)
		}
	}
	for t, rows := range x.byThread {
		x.byThread[t] = slices.Clip(rows)
	}
}

func (x *watchIndex) meta(n uint32) Message {
	r := x.row(n)
	ns := x.texts[r.namespace]
	key := x.rowKey(r)
	return Message{Key: key, ID: key[len(ns)+1:], Namespace: ns, Thread: x.texts[r.thread],
		From: x.texts[r.from], Kind: x.texts[r.kind], Root: x.texts[r.root], Session: x.texts[r.session],
		Created: x.rowCreated(n, r), EvidenceHash: x.rowHash(n, r), Copies: x.copySets[r.copies],
		ContextError: x.contextErrors[n]}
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
		if n, ok := s.watch.lookupKey(key); ok && s.watch.row(n).hasHash {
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
	hasDropped := len(s.droppedMessages) > 0
	hasMessages := len(s.Messages) > 0
	for _, n := range rows {
		r := s.watch.row(n)
		if !r.hasHash {
			continue
		}
		if hasDropped && s.droppedMessages[s.watch.rowKey(r)] {
			continue
		}
		for len(keys) > 0 && s.watch.compareRowToKey(r, keys[0]) > 0 {
			if !yield(s.Messages[keys[0]]) {
				return
			}
			keys = keys[1:]
		}
		if hasMessages {
			if _, replaced := s.Messages[s.watch.rowKey(r)]; replaced {
				// A matching replacement is yielded by the next merge step.
				continue
			}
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
	hasMessages := len(s.Messages) > 0
	hasDropped := len(s.droppedMessages) > 0
	for thread, rows := range s.watch.byThread {
		if changed[thread] {
			continue
		}
		for _, n := range rows {
			if hasMessages || hasDropped {
				key := s.watch.rowKey(s.watch.row(n))
				if _, replaced := s.Messages[key]; replaced || s.droppedMessages[key] {
					continue
				}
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

// openWatchEvidence is the bounded, no-follow evidence descriptor.
var openWatchEvidence = fsq.OpenRegularNoFollowBounded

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
	f, info, err := openWatchEvidence(filepath.Join(s.Dir, "evidence", m.EvidenceHash+".json"), snapshotLimit)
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
		n, existed := x.lookupKey(key)
		hadMessage := existed && x.row(n).hasHash
		x.putMessage(m)
		n, _ = x.lookupKey(key)
		if !existed {
			x.insertOrdered(n)
		}
		if !hadMessage {
			x.messageCount++
			list := x.byThread[m.Thread]
			at := sort.Search(len(list), func(i int) bool { return x.compareRowToKey(x.row(list[i]), key) >= 0 })
			x.byThread[m.Thread] = slices.Insert(list, at, n)
		}
	}
	for key, o := range obs {
		_, exists := x.lookupKey(key)
		x.putObservation(key, o)
		if !exists {
			n, _ := x.lookupKey(key)
			x.insertOrdered(n)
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

func moveUint32Map[V any](m map[uint32]V, dst, src uint32) {
	if m == nil {
		return
	}
	delete(m, dst)
	if dst == src {
		return
	}
	if v, ok := m[src]; ok {
		m[dst] = v
		delete(m, src)
	}
}

// Repack only row descriptors. A prune does not decode the surviving
// envelopes, and no dead key, fingerprint or row page stays pinned.
func (x *watchIndex) dropRows(keys map[string]bool) {
	if len(keys) == 0 {
		return
	}
	for key := range keys {
		n, ok := x.lookupKey(key)
		if !ok {
			continue
		}
		last := uint32(len(x.byKey) - 1)
		r := x.row(n)
		if r.hasObservation {
			x.observationCount--
		}
		delete(x.byKey, watchRowKey{prefix: r.keyPrefix, suffix: r.keySuffix})
		delete(x.cold.rows, key)
		x.reviews.drop(n, last)
		moveUint32Map(x.fingerprints, n, last)
		moveUint32Map(x.rawHashes, n, last)
		moveUint32Map(x.rawCreated, n, last)
		moveUint32Map(x.rawFirstSeen, n, last)
		moveUint32Map(x.contextErrors, n, last)
		if n != last {
			*r = *x.row(last)
			x.byKey[watchRowKey{prefix: r.keyPrefix, suffix: r.keySuffix}] = n
		}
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
	x.nsPrefixes = nil
	x.copyIDs = make(map[uint64][]uint32)
	x.copySets = [][]MessageCopy{nil}
	x.byKey = make(map[watchRowKey]uint32, len(old.byKey))
	for i := range len(old.byKey) {
		n := uint32(i)
		r := x.row(n)
		var m Message
		if r.hasHash {
			m = old.meta(n)
		}
		prefix := old.texts[r.keyPrefix]
		r.keyPrefix = x.intern(prefix)
		x.byKey[watchRowKey{prefix: r.keyPrefix, suffix: r.keySuffix}] = n
		if r.hasHash {
			span := r.baseSpan
			x.putMessageMeta(m)
			r.baseSpan = span
		}
	}
	x.finish()
}

func (x *watchIndex) insertOrdered(n uint32) {
	r := x.row(n)
	at := sort.Search(len(x.ordered), func(i int) bool { return x.compareRows(x.row(x.ordered[i]), r) >= 0 })
	x.ordered = slices.Insert(x.ordered, at, n)
}

func (s *Snapshot) observeWatchUpdates(now time.Time) {
	for _, n := range s.watch.missingObservations {
		s.Observations[s.watch.rowKey(s.watch.row(n))] = MessageObservation{FirstSeen: now}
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
			r.baseSpan = state.compactSpans[state.watch.rowKey(r)]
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
