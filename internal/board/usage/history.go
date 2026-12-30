package usage

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/usage/edge"
)

// HistoryBucket is one deduplicated response group. Time is the UTC hour.
type HistoryBucket struct {
	Time     time.Time
	Model    string
	Cwd      string
	Session  string
	Harness  string
	Subagent bool
	Prompt   int64
	Counts   Counts
	CostKind string
}

// HistoryMergeStats makes a merge's cache and memory cost observable.
type HistoryMergeStats struct {
	Elapsed  time.Duration
	CacheHit bool
	Rows     int
	// Pending means the index is not ready. Show the last good buckets when
	// CacheHit is true, otherwise show collecting instead of an empty total.
	Pending bool
	// Revision and More describe the durable index behind this result,
	// including a pending index whose buckets are the last good merge.
	Revision uint64
	More     bool
	// Full marks a readable capacity-limited subset, never a complete zero.
	Full           bool
	UnindexedFiles int
}

// HistoryMerge is a machine-wide merged view of retained local records.
// HistoryWindow is one half-open native-response interval [Since, Until).
// A zero boundary is unbounded. An empty-but-non-nil filter retains no rows.
type HistoryWindow struct {
	Since, Until time.Time
}

// HistoryResponseFilter bounds the exact response rows retained by a merge.
// Ordinary bucket merges remain machine-wide. Response-only merges do not
// build buckets. Native IDs stay in memory and never enter persisted JSON.
type HistoryResponseFilter struct {
	Windows map[SessionRef][]HistoryWindow
}

func (f *HistoryResponseFilter) includes(ref SessionRef, at time.Time) bool {
	if f == nil {
		return true
	}
	for _, window := range f.Windows[ref] {
		if (window.Since.IsZero() || !at.Before(window.Since)) && (window.Until.IsZero() || at.Before(window.Until)) {
			return true
		}
	}
	return false
}

// HistoryResponseFilterHash identifies a response selection across the
// background publisher and the read-only models command.
func HistoryResponseFilterHash(filter HistoryResponseFilter) string {
	return historyResponseFilterHash(&filter)
}

func historyResponseFilterHash(filter *HistoryResponseFilter) string {
	if filter == nil {
		return ""
	}
	refs := make([]SessionRef, 0, len(filter.Windows))
	for ref := range filter.Windows {
		refs = append(refs, ref)
	}
	sort.Slice(refs, func(i, j int) bool {
		if refs[i].Harness != refs[j].Harness {
			return refs[i].Harness < refs[j].Harness
		}
		return refs[i].ID < refs[j].ID
	})
	hash := sha256.New()
	for _, ref := range refs {
		_, _ = fmt.Fprintf(hash, "%s\x00%s\x00%d", ref.Harness, ref.ID, len(filter.Windows[ref]))
		windows := append([]HistoryWindow(nil), filter.Windows[ref]...)
		sort.Slice(windows, func(i, j int) bool {
			if !windows[i].Since.Equal(windows[j].Since) {
				return windows[i].Since.Before(windows[j].Since)
			}
			return windows[i].Until.Before(windows[j].Until)
		})
		for _, window := range windows {
			_, _ = fmt.Fprintf(hash, "\x00%d\x00%d", window.Since.UnixNano(), window.Until.UnixNano())
		}
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// HistoryMergeDelta replaces the buckets and any retained response rows of
// the named sessions in a verified previous view. Buckets is sorted in the
// same total order as a full merge.
type HistoryMergeDelta struct {
	Replaced map[SessionRef]struct{}
	Buckets  []HistoryBucket
	// PreviousRawHash is the publisher's last verified digest of the exact
	// source bytes. SpliceHistoryView re-hashes the reopened source and
	// refuses to splice a different file.
	PreviousRawHash [32]byte
}

type HistoryMerge struct {
	Buckets []HistoryBucket
	// Delta is set only for an incremental list-price merge. The publisher
	// splices it into the verified previous view instead of decoding that view.
	Delta *HistoryMergeDelta `json:"-"`
	// Responses is the same deduplicated evidence before hour bucketing. For
	// an incremental merge it covers only Delta.Replaced; the publisher
	// splices those rows into its verified previous response document.
	// The compact index has no response or request IDs, so those fields stay
	// empty. Native session IDs stay in memory and never enter persisted JSON.
	Responses map[SessionRef][]edge.HistoryLine `json:"-"`
	Stats     HistoryMergeStats
}

// HistoryMerger caches the merged result by durable index revision and the
// complete effective price configuration. Calls on one merger must be
// serialized, and returned buckets must be treated as read-only.
type HistoryMerger struct {
	store              edge.HistoryPersistence
	revision           uint64
	priceHash          string
	buckets            []HistoryBucket
	cacheValid         bool
	responses          map[SessionRef][]edge.HistoryLine
	responseFilterHash string
	listPrices         bool
	rows               int
	more               bool
	full               bool
	unindexed          int
	committed          bool
	pendingIncremental *historyIncrementalResult
	incremental        *historyRetained
	// preparedIndex is the index a declined PrepareIncrementalListPrices
	// read. The next merge takes it when the index revision is unchanged.
	preparedIndex *edge.HistoryIndex
}

func NewHistoryMerger(store edge.HistoryPersistence) *HistoryMerger {
	return &HistoryMerger{store: store}
}

type historySelection struct {
	path, harness  string
	strings        [3]string // session, cwd, model
	at, prompt     int64
	counts         [5]int64
	subagent       bool
	unknownVersion bool
	cost           float64
	hasCost        bool
	costKind       uint8
}

// Merge resolves one newest row per id before any hour is constructed. An
// equal-time tie goes to the greater path, independent of disk insertion order.
func (m *HistoryMerger) Merge(prices Prices) (HistoryMerge, error) {
	return m.merge(prices, false, nil)
}

// MergeResponsesReadOnly retains only response rows inside filter, without
// filesystem writes. Its cache includes the filter. The two-pass record
// signature rejects a snapshot that changes during the read.
func (m *HistoryMerger) MergeResponsesReadOnly(prices Prices, filter HistoryResponseFilter) (HistoryMerge, error) {
	return m.mergeLocked(prices, false, &filter)
}

// MergeListPrices prices every deduplicated response from the effective
// table. Recorded provider costs and their cost kinds never enter this view.
func (m *HistoryMerger) MergeListPrices(prices Prices) (HistoryMerge, error) {
	return m.merge(prices, true, nil)
}

// MergeListPricesLocked runs MergeListPrices when the caller already holds
// m.store.TryLock() for a serialized read/merge/publish cycle.
func (m *HistoryMerger) MergeListPricesLocked(prices Prices) (HistoryMerge, error) {
	return m.mergeLocked(prices, true, nil)
}

// MergeListPricesWithResponsesLocked also retains exact response rows for the
// background model-cost publication. Ordinary list-price merges stay bounded.
func (m *HistoryMerger) MergeListPricesWithResponsesLocked(prices Prices, filter HistoryResponseFilter) (HistoryMerge, error) {
	return m.mergeLockedRetain(prices, true, &filter, true)
}

// Commit records that the view of the merge at revision is written and
// hash-verified, so the next list-price merge may start from it. Every
// retained record needs a captured identity. An identity sampled while
// unsettled is read once more before it can authenticate unchanged reuse.
func (m *HistoryMerger) Commit(revision uint64) bool {
	if m == nil || m.incremental == nil || m.incremental.revision != revision {
		return false
	}
	for _, file := range m.incremental.files {
		if !file.versionCaptured {
			m.incremental, m.committed = nil, false
			return false
		}
	}
	m.committed = true
	return true
}

// ReleaseBuckets drops the merged buckets and responses, the merger's result
// cache, and an armed selection that holds a previous view, so the next merge
// is a full one.
func (m *HistoryMerger) ReleaseBuckets() {
	if m == nil {
		return
	}
	m.cacheValid = false
	m.buckets, m.responses = nil, nil
	m.pendingIncremental, m.preparedIndex = nil, nil
}

var (
	// ErrHistoryBusy reports that another history collector or merger currently
	// holds the history store lock.
	ErrHistoryBusy = errors.New("history store is busy")
	// ErrHistoryMergeLimit reports that duplicate candidates still exceeded the
	// hard per-partition memory ceiling after reaching the maximum radix split.
	ErrHistoryMergeLimit = errors.New("history merge duplicate candidate limit exceeded")
)

// HistoryPriceHash returns the stable digest of an effective price table.
func HistoryPriceHash(prices Prices) (string, error) {
	return historyPriceHash(prices)
}

const (
	historyMinBloomBits         = 1 << 16 // 8 KiB per bitset
	historyMaxBloomBits         = 1 << 24 // 2 MiB per bitset (4 MiB peak across seen+maybeDup)
	historyMaxDupCandidates     = 32768   // ~5 MiB ceiling before hash-partitioned fallback
	historyMaxBareBuffer        = 16384   // ~2.5 MiB ceiling before bare-alias rescan
	historyMaxResponseReuse     = 16384   // bounded selected-session rows retained for response-only reuse
	historyMaxResponseReuseRows = 4000000 // bounded compact rows retained for response-only reuse
	historyResponseBloomBits    = 1 << 26 // bounds false duplicate candidates for the compact path
	historyMaxPartitionMod      = 1024
)

// historyMergeBloomProbes is the probe count of the short-lived bitsets of one
// merge, which can hold few bits per row.
const historyMergeBloomProbes = 3

type historyBloom struct {
	words  []uint64
	mask   uint64
	probes int
}

func newHistoryBloom(bits uint64, probes int) *historyBloom {
	return &historyBloom{
		words:  make([]uint64, bits/64),
		mask:   bits - 1,
		probes: probes,
	}
}

func historyBloomBits(fileCount int) uint64 {
	target := uint64(fileCount) * 1024
	if target < historyMinBloomBits {
		return historyMinBloomBits
	}
	if target >= historyMaxBloomBits {
		return historyMaxBloomBits
	}
	bits := uint64(historyMinBloomBits)
	for bits < target && bits < historyMaxBloomBits {
		bits <<= 1
	}
	return bits
}

func splitmix64(x uint64) uint64 {
	x += 0x9e3779b97f4a7c15
	x = (x ^ (x >> 30)) * 0xbf58476d1ce4e5b9
	x = (x ^ (x >> 27)) * 0x94d049bb133111eb
	return x ^ (x >> 31)
}

// bit returns the position of one probe. Each hash state serves two probes, one
// from each half.
func (b *historyBloom) bit(state uint64, probe int) uint64 {
	return (state >> (32 * uint(probe&1))) & b.mask
}

func (b *historyBloom) has(h uint64) bool {
	state := h
	for probe := range b.probes {
		if probe&1 == 0 {
			state = splitmix64(state)
		}
		if bit := b.bit(state, probe); b.words[bit>>6]&(1<<(bit&63)) == 0 {
			return false
		}
	}
	return true
}

func (b *historyBloom) add(h uint64) {
	state := h
	for probe := range b.probes {
		if probe&1 == 0 {
			state = splitmix64(state)
		}
		bit := b.bit(state, probe)
		b.words[bit>>6] |= 1 << (bit & 63)
	}
}

type historyPassSig struct {
	files   int
	rows    int
	hashXOR uint64
	hashSum uint64
	timeSum uint64
}

func (s *historyPassSig) add(other historyPassSig) {
	s.files += other.files
	s.rows += other.rows
	s.hashXOR ^= other.hashXOR
	s.hashSum += other.hashSum
	s.timeSum += other.timeSum
}

func mixString(acc uint64, s string) uint64 {
	for i := 0; i < len(s); i++ {
		acc = splitmix64(acc ^ uint64(s[i]))
	}
	return splitmix64(acc ^ uint64(len(s)))
}

func (s *historyPassSig) noteRecord(path string, rec edge.HistoryRecord) {
	s.files++
	s.rows += len(rec.Rows)
	pMix := mixString(uint64(len(rec.Rows))<<32|uint64(len(rec.Strings)), path)
	pMix = mixString(pMix, rec.Fingerprint)
	pMix = mixString(pMix, rec.File.Harness)
	s.hashSum += pMix
	for _, row := range rec.Rows {
		s.hashXOR ^= row.Hash
		rowMix := splitmix64(row.Hash ^ uint64(row.Prompt) ^ uint64(row.Counts[0]) ^ uint64(row.Counts[1])<<13 ^ uint64(row.Counts[2])<<27 ^ uint64(row.Counts[3]+row.Counts[4])<<41)
		s.hashSum += rowMix
		s.timeSum += uint64(row.At)
	}
}

type historyFamilyLookup struct {
	harness, session, family string
}

type historyFamilyCandidate struct {
	model, path string
	at          int64
}

type historyBucketKey struct {
	hour     int64
	model    string
	cwd      string
	session  string
	harness  string
	costKind string
	subagent bool
}

type historyHashPartition struct {
	mod uint64
	rem uint64
}

func rowToSelection(path, harness string, stringsTable []string, row edge.HistoryRow) historySelection {
	selection := historySelection{
		path:    path,
		harness: harness,
		strings: [3]string{
			resolveString(stringsTable, row.Refs[0]),
			resolveString(stringsTable, row.Refs[1]),
			resolveString(stringsTable, row.Refs[2]),
		},
		at:             row.At,
		prompt:         row.Prompt,
		counts:         row.Counts,
		subagent:       row.Subagent,
		unknownVersion: row.UnknownVersion,
		costKind:       row.CostKind,
	}
	if row.Cost != nil {
		selection.hasCost, selection.cost = true, *row.Cost
	}
	return selection
}

func (m *HistoryMerger) merge(prices Prices, listPrices bool, responseFilter *HistoryResponseFilter) (HistoryMerge, error) {
	release, locked, err := m.store.TryLock()
	if err != nil {
		return HistoryMerge{}, fmt.Errorf("history lock: %w", err)
	}
	if !locked {
		return HistoryMerge{}, ErrHistoryBusy
	}
	defer func() {
		if release != nil {
			release()
		}
	}()
	return m.mergeLocked(prices, listPrices, responseFilter)
}

type historyPathEntry struct {
	path    string
	missing bool
}

// historyResponseRow keeps global duplicate evidence without the record body.
// Selection is a one-based index into the file's selected-session rows.
type historyResponseRow struct {
	hash      uint64
	at        int64
	selection int32
}

type historyResponseReuse struct {
	signature  historyPassSig
	version    edge.HistoryRecordVersion
	selections []historySelection
	start      int
	rowCount   int
	complete   bool
	reused     bool
}

type historyIndexMetaLoader interface {
	LoadIndexMeta() (edge.HistoryIndex, error)
}

func loadHistoryIndexMeta(store edge.HistoryPersistence) (edge.HistoryIndex, error) {
	if loader, ok := store.(historyIndexMetaLoader); ok {
		return loader.LoadIndexMeta()
	}
	return store.LoadIndex()
}

// mergeLocked runs one merge. An armed incremental selection that exceeds the
// ordinary merge limits is retried as a full merge, so callers never see
// errHistoryIncrementalLimit.
func (m *HistoryMerger) mergeLocked(prices Prices, listPrices bool, responseFilter *HistoryResponseFilter) (HistoryMerge, error) {
	return m.mergeLockedRetain(prices, listPrices, responseFilter, false)
}

func (m *HistoryMerger) mergeLockedRetain(prices Prices, listPrices bool, responseFilter *HistoryResponseFilter, retainResponses bool) (HistoryMerge, error) {
	store := m.store
	if rooter, ok := store.(edge.HistoryRecordRooter); ok {
		rooted, release, err := rooter.OpenRecordRoot()
		if err != nil {
			return HistoryMerge{}, fmt.Errorf("history record root: %w", err)
		}
		defer release()
		store = rooted
	}
	merged, err := m.mergeOnceRetain(store, prices, listPrices, responseFilter, retainResponses)
	if !errors.Is(err, errHistoryIncrementalLimit) {
		return merged, err
	}
	m.pendingIncremental, m.preparedIndex = nil, nil
	// The previous delta has no full bucket cache. Do not serve it as a full
	// result when the new index revision happens to be unchanged.
	m.cacheValid = false
	m.buckets, m.responses = nil, nil
	return m.mergeOnceRetain(store, prices, listPrices, responseFilter, retainResponses)
}

// loadMergeIndex reads the index for one merge. A merge that runs an armed
// selection needs only the index metadata; a merge after a declined
// preparation reuses that preparation's index. Both compare the revision
// with a fresh metadata read. Every other merge reads the full index.
func (m *HistoryMerger) loadMergeIndex(store edge.HistoryPersistence, priceHash string, listPrices bool, responseFilter *HistoryResponseFilter) (edge.HistoryIndex, error) {
	filterHash := historyResponseFilterHash(responseFilter)
	prepared := m.preparedIndex
	m.preparedIndex = nil
	armed := m.pendingIncremental != nil && listPrices && m.pendingIncremental.priceHash == priceHash && m.pendingIncremental.responseFilterHash == filterHash
	if prepared == nil && !armed {
		return store.LoadIndex()
	}
	meta, err := loadHistoryIndexMeta(store)
	if err != nil {
		return meta, err
	}
	if armed && meta.Revision == m.pendingIncremental.revision {
		return meta, nil
	}
	if prepared != nil && prepared.Revision == meta.Revision {
		return *prepared, nil
	}
	return store.LoadIndex()
}

func (m *HistoryMerger) mergeOnceRetain(store edge.HistoryPersistence, prices Prices, listPrices bool, responseFilter *HistoryResponseFilter, retainResponses bool) (HistoryMerge, error) {
	filterHash := historyResponseFilterHash(responseFilter)
	priceHash, priceErr := historyPriceHash(prices)
	index, err := m.loadMergeIndex(store, priceHash, listPrices, responseFilter)
	if errors.Is(err, edge.ErrHistoryPending) {
		cached := m.cacheValid && m.listPrices == listPrices && m.responseFilterHash == filterHash
		out := HistoryMerge{Stats: HistoryMergeStats{Pending: true, Revision: index.Revision, More: index.More, Full: index.Full, UnindexedFiles: index.UnindexedFiles}}
		if cached {
			out.Buckets, out.Responses, out.Stats.Rows, out.Stats.CacheHit = m.buckets, m.responses, m.rows, true
		}
		return out, nil
	}
	if err != nil {
		return HistoryMerge{}, err
	}
	revision, more, full, unindexed := index.Revision, index.More, index.Full, index.UnindexedFiles
	if priceErr != nil {
		return HistoryMerge{}, priceErr
	}
	if m.pendingIncremental != nil {
		if m.pendingIncremental.revision != revision || m.pendingIncremental.priceHash != priceHash || m.pendingIncremental.responseFilterHash != filterHash || !listPrices {
			m.pendingIncremental = nil
		}
	}
	if m.pendingIncremental == nil && m.cacheValid && m.listPrices == listPrices && m.revision == revision && m.priceHash == priceHash && m.responseFilterHash == filterHash {
		return HistoryMerge{Buckets: m.buckets, Responses: m.responses, Stats: HistoryMergeStats{CacheHit: true, Rows: m.rows, Revision: m.revision, More: m.more, Full: m.full, UnindexedFiles: m.unindexed}}, nil
	}
	start := time.Now()
	var incremental *historyIncrementalResult
	if m.pendingIncremental != nil {
		incremental = m.pendingIncremental
		m.pendingIncremental = nil
		index.Files = incremental.selectedFiles
	}
	// A full list-price merge rebuilds the retained state; other merges keep
	// none. A full merge drops the old state first, so it never holds both.
	var retained *historyRetained
	if incremental == nil {
		m.incremental, m.committed = nil, false
	}
	if incremental == nil && listPrices {
		retained = &historyRetained{revision: revision, priceHash: priceHash,
			files: make(map[string]historyRetainedFile, len(index.Files))}
	}
	paths := make([]historyPathEntry, 0, len(index.Files))
	for path, file := range index.Files {
		paths = append(paths, historyPathEntry{path: path, missing: file.Missing})
		if retained != nil {
			retained.files[path] = historyFileFacts(file)
		}
	}
	indexFiles := index.Files
	// Release the full HistoryIndex file map before allocating blooms and bucket maps.
	index = edge.HistoryIndex{}
	totalRows := 0
	sort.Slice(paths, func(i, j int) bool { return paths[i].path < paths[j].path })

	versioner, versioned := store.(edge.HistoryRecordVersioner)
	versionLoader, openVersioned := store.(edge.HistoryRecordVersionLoader)
	loadRecord := func(entry historyPathEntry) (edge.HistoryRecord, bool, edge.HistoryRecordVersion, error) {
		var record edge.HistoryRecord
		var found bool
		var version edge.HistoryRecordVersion
		var err error
		if responseFilter != nil && openVersioned {
			record, found, version, err = versionLoader.LoadRecordVersion(entry.path)
		} else {
			record, found, err = store.LoadRecord(entry.path)
		}
		if err != nil {
			return edge.HistoryRecord{}, false, edge.HistoryRecordVersion{}, fmt.Errorf("history record: %w", err)
		}
		if !found {
			if entry.missing {
				return edge.HistoryRecord{}, false, edge.HistoryRecordVersion{}, nil
			}
			return edge.HistoryRecord{}, false, edge.HistoryRecordVersion{}, fmt.Errorf("history record missing")
		}
		return record, true, version, nil
	}

	var responseReuse []historyResponseReuse
	var responseCompact []historyResponseRow
	responseReuseBudget := historyMaxResponseReuse
	responseReuseRowBudget := historyMaxResponseReuseRows
	if responseFilter != nil && !retainResponses {
		responseReuse = make([]historyResponseReuse, len(paths))
		responseCompact = make([]historyResponseRow, 0, min(historyMaxResponseReuseRows, len(paths)*64))
	}

	// Pass 1: stream all records once through two compact Bloom bitsets to
	// identify every repeated row hash with zero false negatives. A response-only
	// merge also retains bounded compact row metadata plus full selected-session
	// rows for stable files. Pass 2 resolves global duplicates from that metadata;
	// incomplete caches and changed versions take the original reread path.
	bloomBits := historyBloomBits(len(paths))
	if responseFilter != nil && bloomBits < historyResponseBloomBits {
		bloomBits = historyResponseBloomBits
	}
	seen := newHistoryBloom(bloomBits, historyMergeBloomProbes)
	maybeDup := newHistoryBloom(bloomBits, historyMergeBloomProbes)
	var pass1Sig historyPassSig
	anyMaybeDup := false
	for fileIndex, entry := range paths {
		record, found, openedVersion, err := loadRecord(entry)
		if err != nil {
			return HistoryMerge{}, err
		}
		if !found {
			continue
		}
		if retained != nil {
			retained.files[entry.path] = historyRecordFacts(indexFiles[entry.path], record)
			totalRows += len(record.Rows)
		}
		var reuse *historyResponseReuse
		if responseReuse != nil {
			reuse = &responseReuse[fileIndex]
			if openVersioned {
				reuse.version = openedVersion
			}
			reuse.start = len(responseCompact)
			reuse.rowCount = len(record.Rows)
			reuse.complete = responseReuseRowBudget >= len(record.Rows)
			if reuse.complete {
				responseReuseRowBudget -= len(record.Rows)
			}
			reuse.signature.noteRecord(entry.path, record)
			pass1Sig.add(reuse.signature)
		} else {
			pass1Sig.noteRecord(entry.path, record)
		}
		for _, row := range record.Rows {
			if seen.has(row.Hash) {
				maybeDup.add(row.Hash)
				anyMaybeDup = true
			} else {
				seen.add(row.Hash)
			}
			if reuse != nil && reuse.complete {
				selected := int32(0)
				ref := SessionRef{Harness: record.File.Harness, ID: resolveString(record.Strings, row.Refs[0])}
				if len(responseFilter.Windows[ref]) > 0 {
					if responseReuseBudget == 0 {
						reuse.complete = false
						reuse.selections = nil
					} else {
						reuse.selections = append(reuse.selections, rowToSelection(entry.path, record.File.Harness, record.Strings, row))
						selected = int32(len(reuse.selections))
						responseReuseBudget--
					}
				}
				if reuse.complete {
					responseCompact = append(responseCompact, historyResponseRow{hash: row.Hash, at: row.At, selection: selected})
				}
			}
		}
	}
	seen = nil // release before Pass 2
	if retained != nil {
		retained.seen = newHistoryBloom(historyRetainedBloomBits(totalRows), historyRetainedBloomProbes)
	}
	// confirmed collects each row hash seen more than once, with the paths of
	// the records that hold it, for the retained duplicate links of a
	// list-price merge.
	var confirmed map[uint64][]string
	confirmedOverflow := false
	if listPrices {
		confirmed = map[uint64][]string{}
	}
	// The first holder of a hash is the winner when its second sighting
	// arrives, so the union of winner and sighting paths names every holder.
	confirm := func(hash uint64, winner, path string) {
		if confirmed == nil || confirmedOverflow {
			return
		}
		paths, ok := confirmed[hash]
		if !ok && len(confirmed) >= historyMaxDupCandidates {
			confirmedOverflow = true
			return
		}
		for _, holder := range [2]string{winner, path} {
			if !slices.Contains(paths, holder) {
				paths = append(paths, holder)
			}
		}
		confirmed[hash] = paths
	}

	latestFamily := map[historyFamilyLookup]historyFamilyCandidate{}
	familyNameCache := map[string]string{}
	cachedFamilyName := func(model string) string {
		if f, ok := familyNameCache[model]; ok {
			return f
		}
		f := historyFamilyName(model, prices)
		if len(familyNameCache) < 1024 {
			familyNameCache[model] = f
		}
		return f
	}
	responseOnly := responseFilter != nil && !retainResponses
	var groupIndex map[historyBucketKey]int
	var buckets []HistoryBucket
	// Bucket costs add exactly, so rows that reach a bucket in a different
	// order (duplicate resolution, Bloom candidates, an incremental subset)
	// still give the same total.
	var bucketCosts []historyCostSum
	var bucketHasCost []bool
	costCount := 0
	if !responseOnly {
		groupIndex = map[historyBucketKey]int{}
		buckets = []HistoryBucket{}
	}
	var bareRows []historySelection
	bareOverflow := false
	uniqueRows := 0

	noteFamily := func(sel historySelection) {
		model := baseModelID(sel.strings[2], sel.harness == "pi")
		if _, bare := prices.Families[model]; bare {
			return
		}
		family := cachedFamilyName(model)
		if _, known := prices.lookup(model); family == "" || !known {
			return
		}
		key := historyFamilyLookup{harness: sel.harness, session: sel.strings[0], family: family}
		current := historyFamilyCandidate{model: model, path: sel.path, at: sel.at}
		previous, ok := latestFamily[key]
		if !ok || current.at > previous.at || current.at == previous.at && current.path > previous.path {
			latestFamily[key] = current
		}
	}

	var responses map[SessionRef][]edge.HistoryLine
	if responseFilter != nil || retainResponses {
		responses = map[SessionRef][]edge.HistoryLine{}
	}
	accumulate := func(sel historySelection, resolveAlias bool) {
		session, cwd, rawModel := sel.strings[0], sel.strings[1], sel.strings[2]
		harness := sel.harness
		baseModel := baseModelID(rawModel, harness == "pi")
		model := baseModel
		wasAlias := false
		if fallback, bare := prices.Families[baseModel]; bare {
			model, wasAlias = fallback, true
		}
		if wasAlias && resolveAlias {
			if resolved, ok := latestFamily[historyFamilyLookup{harness: harness, session: session, family: cachedFamilyName(baseModel)}]; ok {
				model = resolved.model
			}
		}
		counts := historyRowCounts(sel.counts)
		if sel.unknownVersion {
			// Keep the same unpriced-token accounting as the live reader.
			counts.Unpriced = counts.In + counts.CacheRead + counts.CacheWrite + counts.Out
		} else {
			if sel.hasCost && !listPrices {
				cost := sel.cost
				counts.Cost = &cost
				switch sel.costKind {
				case 1:
					counts.CostKind = "catalog estimate"
				case 2:
					counts.CostKind = "provider-billed"
				}
			}
			historyCosts := counts
			if listPrices {
				historyCosts.Cost, historyCosts.CostKind = nil, ""
			}
			counts, _ = prices.price(event{model: model, prompt: sel.prompt, Counts: historyCosts})
		}
		at := time.Unix(0, sel.at).UTC()
		if responses != nil {
			responseCounts := counts
			if listPrices && sel.hasCost && !sel.unknownVersion {
				cost := sel.cost
				responseCounts.Cost = &cost
				switch sel.costKind {
				case 1:
					responseCounts.CostKind = "catalog estimate"
				case 2:
					responseCounts.CostKind = "provider-billed"
				}
			}
			ref := SessionRef{Harness: harness, ID: session}
			if responseFilter == nil || responseFilter.includes(ref, at) {
				responses[ref] = append(responses[ref], edge.HistoryLine{Session: session, At: at, Model: model,
					Counts: historyCounts(responseCounts), UnknownVersion: sel.unknownVersion})
			}
		}
		if responseOnly {
			return
		}
		at = at.Truncate(time.Hour)
		key := historyBucketKey{
			hour:     at.Unix(),
			model:    model,
			cwd:      cwd,
			session:  session,
			harness:  harness,
			costKind: counts.CostKind,
			subagent: sel.subagent,
		}
		idx, ok := groupIndex[key]
		if !ok {
			idx = len(buckets)
			groupIndex[key] = idx
			bucket := HistoryBucket{Time: at, Model: model, Cwd: cwd, Session: session, Harness: harness, Subagent: sel.subagent, CostKind: counts.CostKind}
			bucket.Counts.CostKind = counts.CostKind
			buckets = append(buckets, bucket)
			bucketCosts = append(bucketCosts, historyCostSum{})
			bucketHasCost = append(bucketHasCost, false)
		}
		bucket := &buckets[idx]
		bucket.Prompt += sel.prompt
		bucket.Counts.In += counts.In
		bucket.Counts.Out += counts.Out
		bucket.Counts.CacheRead += counts.CacheRead
		bucket.Counts.CacheWrite += counts.CacheWrite
		bucket.Counts.CacheWrite1h += counts.CacheWrite1h
		bucket.Counts.Unpriced += counts.Unpriced
		if counts.Cost != nil {
			if !bucketHasCost[idx] {
				bucketHasCost[idx] = true
				costCount++
			}
			bucketCosts[idx].add(*counts.Cost)
		}
	}

	consumeWinner := func(sel historySelection) {
		uniqueRows++
		noteFamily(sel)
		baseModel := baseModelID(sel.strings[2], sel.harness == "pi")
		if _, bare := prices.Families[baseModel]; bare {
			if !bareOverflow {
				if len(bareRows) < historyMaxBareBuffer {
					bareRows = append(bareRows, sel)
				} else {
					bareOverflow = true
					bareRows = nil
				}
			}
			return
		}
		accumulate(sel, false)
	}

	// Pass 2: guaranteed-unique rows stream straight into latestFamily/groups;
	// maybeDup candidates collect into a bounded map (falling back to bounded
	// hash partitions if candidates exceed historyMaxDupCandidates).
	var dupSelected map[uint64]historySelection
	// An omitted response-only winner is outside the requested sessions: it
	// contributes to Stats.Rows but has no selected body to price.
	var dupOmit map[uint64]bool
	if anyMaybeDup {
		dupSelected = map[uint64]historySelection{}
		if responseOnly {
			dupOmit = map[uint64]bool{}
		}
	}
	dupOverflow := false
	dupMasks := make([]uint64, len(paths))
	pass2Sigs := make([]historyPassSig, len(paths))
	pass2Versions := make([]edge.HistoryRecordVersion, len(paths))
	pass2Present := make([]bool, len(paths))
	if versioned && responseFilter == nil {
		for i, entry := range paths {
			version, err := versioner.VersionRecord(entry.path)
			if err != nil {
				return HistoryMerge{}, err
			}
			pass2Versions[i] = version
		}
	}
	var pass2Sig historyPassSig
	for fileIndex, entry := range paths {
		if responseReuse != nil {
			reuse := &responseReuse[fileIndex]
			compactEnd := reuse.start + reuse.rowCount
			if reuse.complete && compactEnd >= reuse.start && compactEnd <= len(responseCompact) && reuse.version.Present && reuse.version.Versioned {
				pass2Versions[fileIndex] = reuse.version
				reuse.reused = true
				pass2Present[fileIndex] = true
				pass2Sigs[fileIndex] = reuse.signature
				pass2Sig.add(reuse.signature)
				for _, row := range responseCompact[reuse.start:compactEnd] {
					selected := row.selection > 0
					selection := historySelection{path: entry.path, at: row.at}
					if selected {
						selection = reuse.selections[row.selection-1]
					}
					if anyMaybeDup && maybeDup.has(row.hash) {
						dupMasks[fileIndex] |= uint64(1) << (splitmix64(row.hash) % 64)
						if dupOverflow {
							continue
						}
						previous, ok := dupSelected[row.hash]
						if ok {
							confirm(row.hash, previous.path, entry.path)
							if row.at > previous.at || row.at == previous.at && entry.path > previous.path {
								dupSelected[row.hash] = selection
								if responseOnly {
									dupOmit[row.hash] = !selected
								}
							}
							continue
						}
						if len(dupSelected) < historyMaxDupCandidates {
							dupSelected[row.hash] = selection
							if responseOnly {
								dupOmit[row.hash] = !selected
							}
						} else {
							dupOverflow = true
							dupSelected = nil
							dupOmit = nil
						}
						continue
					}
					if selected {
						consumeWinner(selection)
					} else {
						uniqueRows++
					}
				}
				continue
			}
		}
		if versioned && responseFilter != nil {
			version, err := versioner.VersionRecord(entry.path)
			if err != nil {
				return HistoryMerge{}, err
			}
			pass2Versions[fileIndex] = version
		}
		record, found, _, err := loadRecord(entry)
		if err != nil {
			return HistoryMerge{}, err
		}
		pass2Present[fileIndex] = found
		if !found {
			continue
		}
		path := entry.path
		pass2Sig.noteRecord(path, record)
		pass2Sigs[fileIndex].noteRecord(path, record)
		if retained != nil {
			facts := retained.files[entry.path]
			facts.version, facts.versionCaptured = pass2Versions[fileIndex], true
			retained.files[entry.path] = facts
		}
		for _, row := range record.Rows {
			if retained != nil {
				retained.seen.add(row.Hash)
			}
			if anyMaybeDup && maybeDup.has(row.Hash) {
				dupMasks[fileIndex] |= uint64(1) << (splitmix64(row.Hash) % 64)
				if dupOverflow {
					continue
				}
				previous, ok := dupSelected[row.Hash]
				if ok {
					confirm(row.Hash, previous.path, path)
					if row.At > previous.at || row.At == previous.at && path > previous.path {
						dupSelected[row.Hash] = rowToSelection(path, record.File.Harness, record.Strings, row)
						delete(dupOmit, row.Hash)
					}
					continue
				}
				if len(dupSelected) < historyMaxDupCandidates {
					dupSelected[row.Hash] = rowToSelection(path, record.File.Harness, record.Strings, row)
					delete(dupOmit, row.Hash)
				} else {
					dupOverflow = true
					dupSelected = nil
					dupOmit = nil
				}
				continue
			}
			consumeWinner(rowToSelection(path, record.File.Harness, record.Strings, row))
		}
	}
	if pass2Sig != pass1Sig {
		return HistoryMerge{}, fmt.Errorf("history records changed during merge")
	}

	// Resolve maybeDup candidates either from the in-memory map or via bounded
	// hash-partitioned scans when candidate volume exceeded the memory cap.
	resolvePartitioned := func(onlyBare bool) error {
		queue := []historyHashPartition{{mod: 4, rem: 0}, {mod: 4, rem: 1}, {mod: 4, rem: 2}, {mod: 4, rem: 3}}
		for len(queue) > 0 {
			part := queue[0]
			queue = queue[1:]
			partSelected := map[uint64]historySelection{}
			overflowed := false
			loaded := make([]bool, len(paths))
			for fileIndex, entry := range paths {
				mask := dupMasks[fileIndex]
				possible := false
				if part.mod < 64 {
					for rem := part.rem; rem < 64; rem += part.mod {
						possible = possible || mask&(uint64(1)<<rem) != 0
					}
				} else {
					possible = mask&(uint64(1)<<(part.rem%64)) != 0
				}
				if !possible {
					continue
				}
				loaded[fileIndex] = true
				if versioned && pass2Versions[fileIndex].Versioned {
					current, err := versioner.VersionRecord(entry.path)
					if err != nil || current != pass2Versions[fileIndex] {
						return fmt.Errorf("history records changed during merge")
					}
				}
				record, found, _, err := loadRecord(entry)
				if err != nil {
					return err
				}
				if versioned && pass2Versions[fileIndex].Versioned {
					current, err := versioner.VersionRecord(entry.path)
					if err != nil || current != pass2Versions[fileIndex] {
						return fmt.Errorf("history records changed during merge")
					}
				}
				if !found {
					if pass2Present[fileIndex] {
						return fmt.Errorf("history records changed during merge")
					}
					continue
				}
				path := entry.path
				var current historyPassSig
				current.noteRecord(path, record)
				if current != pass2Sigs[fileIndex] {
					return fmt.Errorf("history records changed during merge")
				}
				if overflowed {
					continue
				}
				for _, row := range record.Rows {
					// Partition on the bijective splitmix64 of row.Hash so strided
					// hash sequences (e.g. k*1024) distribute uniformly across splits.
					if !maybeDup.has(row.Hash) || splitmix64(row.Hash)%part.mod != part.rem {
						continue
					}
					previous, ok := partSelected[row.Hash]
					if ok {
						confirm(row.Hash, previous.path, path)
						if row.At > previous.at || row.At == previous.at && path > previous.path {
							partSelected[row.Hash] = rowToSelection(path, record.File.Harness, record.Strings, row)
						}
						continue
					}
					if len(partSelected) < historyMaxDupCandidates {
						partSelected[row.Hash] = rowToSelection(path, record.File.Harness, record.Strings, row)
					} else {
						overflowed = true
						partSelected = nil
						break
					}
				}
			}
			for fileIndex, entry := range paths {
				if loaded[fileIndex] {
					continue
				}
				if versioned && pass2Versions[fileIndex].Versioned {
					current, err := versioner.VersionRecord(entry.path)
					if err != nil || current != pass2Versions[fileIndex] {
						return fmt.Errorf("history records changed during merge")
					}
					continue
				}
				record, found, _, err := loadRecord(entry)
				if err != nil || found != pass2Present[fileIndex] {
					return fmt.Errorf("history records changed during merge")
				}
				if found {
					var current historyPassSig
					current.noteRecord(entry.path, record)
					if current != pass2Sigs[fileIndex] {
						return fmt.Errorf("history records changed during merge")
					}
				}
			}
			if overflowed {
				if part.mod >= historyMaxPartitionMod {
					return ErrHistoryMergeLimit
				}
				nextMod := part.mod * 4
				if nextMod > historyMaxPartitionMod {
					nextMod = historyMaxPartitionMod
				}
				for k := uint64(0); k < nextMod/part.mod; k++ {
					queue = append(queue, historyHashPartition{mod: nextMod, rem: part.rem + k*part.mod})
				}
				continue
			}
			for _, sel := range partSelected {
				if onlyBare {
					baseModel := baseModelID(sel.strings[2], sel.harness == "pi")
					if _, bare := prices.Families[baseModel]; bare {
						accumulate(sel, true)
					}
				} else {
					consumeWinner(sel)
				}
			}
		}
		return nil
	}

	if dupOverflow {
		if err := resolvePartitioned(false); err != nil {
			return HistoryMerge{}, err
		}
	} else {
		for hash, sel := range dupSelected {
			if dupOmit[hash] {
				uniqueRows++
				continue
			}
			consumeWinner(sel)
		}
	}

	// Resolve bare-alias rows only after all winners have populated latestFamily.
	if bareOverflow {
		var sig historyPassSig
		for _, entry := range paths {
			record, found, _, err := loadRecord(entry)
			if err != nil {
				return HistoryMerge{}, err
			}
			if !found {
				continue
			}
			path := entry.path
			sig.noteRecord(path, record)
			for _, row := range record.Rows {
				if anyMaybeDup && maybeDup.has(row.Hash) {
					continue
				}
				sel := rowToSelection(path, record.File.Harness, record.Strings, row)
				baseModel := baseModelID(sel.strings[2], sel.harness == "pi")
				if _, bare := prices.Families[baseModel]; bare {
					accumulate(sel, true)
				}
			}
		}
		if sig != pass1Sig {
			return HistoryMerge{}, fmt.Errorf("history records changed during merge")
		}
		if dupOverflow {
			if err := resolvePartitioned(true); err != nil {
				return HistoryMerge{}, err
			}
		} else {
			for hash, sel := range dupSelected {
				if dupOmit[hash] {
					continue
				}
				baseModel := baseModelID(sel.strings[2], sel.harness == "pi")
				if _, bare := prices.Families[baseModel]; bare {
					accumulate(sel, true)
				}
			}
		}
	} else {
		for _, sel := range bareRows {
			accumulate(sel, true)
		}
		bareRows = nil
	}
	maybeDup = nil
	latestFamily = nil
	familyNameCache = nil
	groupIndex = nil

	if costCount > 0 {
		costPool := make([]float64, costCount)
		nextCost := 0
		for i := range buckets {
			if bucketHasCost[i] {
				costPool[nextCost] = bucketCosts[i].total()
				buckets[i].Counts.Cost = &costPool[nextCost]
				nextCost++
			}
		}
	}
	bucketCosts = nil
	bucketHasCost = nil

	if incremental != nil && (bareOverflow || dupOverflow || confirmedOverflow) {
		return HistoryMerge{}, errHistoryIncrementalLimit
	}
	for i, reuse := range responseReuse {
		if !reuse.reused {
			continue
		}
		version, err := versioner.VersionRecord(paths[i].path)
		if err != nil {
			return HistoryMerge{}, err
		}
		if version != pass2Versions[i] {
			return HistoryMerge{}, fmt.Errorf("history records changed during merge")
		}
	}
	paths = nil
	// Re-check index revision after all passes so concurrent un-locked mutations
	// cannot publish a torn merge.
	afterIndex, err := loadHistoryIndexMeta(store)
	if err != nil || afterIndex.Revision != revision {
		return HistoryMerge{}, fmt.Errorf("history index changed during merge")
	}

	var delta *HistoryMergeDelta
	if incremental != nil {
		delta, err = m.finishIncremental(incremental, buckets, uniqueRows, confirmed)
		if err != nil {
			return HistoryMerge{}, err
		}
		buckets = nil
		uniqueRows = incremental.retained.rows
		retained = incremental.retained
	} else {
		sortHistoryBuckets(buckets)
		if retained != nil && !confirmedOverflow {
			retained.dupHashes = confirmed
			retained.rows = uniqueRows
		} else {
			retained = nil
		}
	}
	// A delta has no full bucket cache: the publisher splices the verified
	// on-disk view. The full retry above supplies a full result when needed.
	m.revision, m.priceHash, m.buckets, m.responses, m.rows, m.listPrices = revision, priceHash, buckets, responses, uniqueRows, listPrices
	m.cacheValid = delta == nil
	m.responseFilterHash = filterHash
	m.more, m.full, m.unindexed = more, full, unindexed
	m.committed = false
	m.incremental = retained
	return HistoryMerge{Buckets: buckets, Delta: delta, Responses: responses, Stats: HistoryMergeStats{Elapsed: time.Since(start), Rows: uniqueRows, Revision: revision, More: more, Full: full, UnindexedFiles: unindexed}}, nil
}

func resolveString(values []string, ref uint32) string {
	if int(ref) >= len(values) {
		return ""
	}
	return values[ref]
}

func historyRowCounts(row [5]int64) Counts {
	return Counts{In: row[0], Out: row[1], CacheRead: row[2], CacheWrite: row[3] + row[4], CacheWrite1h: row[4]}
}

func historyPriceHash(prices Prices) (string, error) {
	data, err := json.Marshal(prices)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

func historyFamilyName(model string, prices Prices) string {
	if _, ok := prices.Families[model]; ok {
		return model
	}
	best := ""
	for bare := range prices.Families {
		if model != bare && strings.Contains("-"+model+"-", "-"+bare+"-") &&
			(len(bare) > len(best) || len(bare) == len(best) && bare < best) {
			best = bare
		}
	}
	return best
}
