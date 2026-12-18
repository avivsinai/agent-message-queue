package usage

import (
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"slices"
	"sort"

	edge "github.com/avivsinai/agent-message-queue/usage/edge"
)

var errHistoryIncrementalLimit = errors.New("incremental history merge requires full limits")

const (
	// historyMaxIncrementalGenerations bounds how long Bloom growth and stale
	// duplicate entries accumulate before a full merge rebuilds them: about six
	// hours at the ten-minute collection cadence.
	historyMaxIncrementalGenerations = 36
	// historyMaxIncrementalChanges is the changed-record count beyond which a
	// selection costs about as much as the full merge it replaces.
	historyMaxIncrementalChanges = 200
	// historyMaxRetainedBloomBits caps the retained row filter at 4 MiB.
	historyMaxRetainedBloomBits = 1 << 25
)

// historyRetainedFile holds what a later pass needs to prove that one record is
// unchanged, or changed only by appended rows.
type historyRetainedFile struct {
	size, mtimeNS int64
	fingerprint   string
	missing       bool
	sessions      []SessionRef
	rows          int
	maxLine       int64
	// digest covers the sorted row hashes, so a rewritten or removed row is
	// detected even when it keeps its line number.
	digest [32]byte
}

// historyRetained is the compact state of the last verified merge. It never
// holds buckets: the verified view on disk supplies those.
type historyRetained struct {
	revision  uint64
	priceHash string
	files     map[string]historyRetainedFile
	// seen holds every row hash merged since the last full merge, with no false
	// negatives; a false positive only costs a full merge.
	seen *historyBloom
	// dupHashes holds every row hash that occurred more than once, and only
	// confirmed repeats, not Bloom candidates.
	dupHashes  map[uint64]struct{}
	rows       int
	generation int
}

type historyIncrementalResult struct {
	revision      uint64
	priceHash     string
	selectedFiles map[string]edge.HistoryFile
	previous      HistoryMerge
	sessions      map[SessionRef]struct{}
	retained      *historyRetained
	selectedState map[string]historyRetainedFile
	newHashes     []uint64
	oldRows       int
}

func historyRetainedBloomBits(rows int) uint64 {
	// 16 bits per row with three probes keeps the false-positive rate near 0.2%.
	bits := uint64(historyMinBloomBits)
	for bits < uint64(rows)*16 && bits < historyMaxRetainedBloomBits {
		bits <<= 1
	}
	return bits
}

func historyRowSession(record edge.HistoryRecord, row edge.HistoryRow) SessionRef {
	return SessionRef{Harness: record.File.Harness, ID: resolveString(record.Strings, row.Refs[0])}
}

func historyHashDigest(hashes []uint64) [32]byte {
	slices.Sort(hashes)
	buf := make([]byte, 8*len(hashes))
	for i, hash := range hashes {
		binary.LittleEndian.PutUint64(buf[8*i:], hash)
	}
	return sha256.Sum256(buf)
}

func historyFileFacts(file edge.HistoryFile) historyRetainedFile {
	return historyRetainedFile{size: file.RecordSize, mtimeNS: file.RecordMtimeNS, fingerprint: file.Fingerprint, missing: file.Missing}
}

// historyRecordFacts takes identity from the index entry, which is
// authoritative: compact record bodies omit size and mtime.
func historyRecordFacts(file edge.HistoryFile, record edge.HistoryRecord) historyRetainedFile {
	facts := historyFileFacts(file)
	hashes := make([]uint64, 0, len(record.Rows))
	unique := make(map[uint64]struct{}, len(record.Rows))
	for _, row := range record.Rows {
		hashes = append(hashes, row.Hash)
		unique[row.Hash] = struct{}{}
		if ref := historyRowSession(record, row); !slices.Contains(facts.sessions, ref) {
			facts.sessions = append(facts.sessions, ref)
		}
		facts.maxLine = max(facts.maxLine, row.Line)
	}
	facts.rows = len(unique)
	facts.digest = historyHashDigest(hashes)
	return facts
}

func sortHistoryBuckets(buckets []HistoryBucket) {
	sort.Slice(buckets, func(i, j int) bool {
		a, b := buckets[i], buckets[j]
		if order := a.Time.Compare(b.Time); order != 0 {
			return order < 0
		}
		for _, pair := range [][2]string{{a.Model, b.Model}, {a.Cwd, b.Cwd}, {a.Session, b.Session}, {a.Harness, b.Harness}, {a.CostKind, b.CostKind}} {
			if order := cmp.Compare(pair[0], pair[1]); order != 0 {
				return order < 0
			}
		}
		if a.Subagent != b.Subagent {
			return !a.Subagent
		}
		return false
	})
}

// PrepareIncrementalListPrices arms the next list-price merge to reread only
// the changed records and every other record of their sessions. previous must
// be the hash-verified view of the last Commit. It arms nothing unless the
// selection provably yields the same view as a full merge: every row of the
// selection is absent from the records left out, and no row left the store.
func (m *HistoryMerger) PrepareIncrementalListPrices(prices Prices, previous HistoryMerge) error {
	if m == nil {
		return nil
	}
	m.pendingIncremental = nil
	state := m.incremental
	if !m.committed || state == nil || m.responseFilterHash != "" || previous.Stats.Pending || previous.Stats.Revision != state.revision {
		return nil
	}
	index, err := m.store.LoadIndex()
	if errors.Is(err, edge.ErrHistoryPending) {
		return nil
	}
	if err != nil {
		return err
	}
	priceHash, err := historyPriceHash(prices)
	if err != nil {
		return err
	}
	if index.Revision == state.revision || priceHash != state.priceHash || state.generation >= historyMaxIncrementalGenerations ||
		len(index.Files) < len(state.files) {
		return nil
	}
	changed := map[string]struct{}{}
	for path, file := range index.Files {
		old, ok := state.files[path]
		if ok && (old.missing != file.Missing || old.fingerprint != file.Fingerprint) {
			return nil
		}
		if !ok || old.size != file.RecordSize || old.mtimeNS != file.RecordMtimeNS {
			changed[path] = struct{}{}
		}
	}
	for path := range state.files {
		if _, ok := index.Files[path]; !ok {
			return nil
		}
	}
	if len(changed) == 0 || len(changed) > historyMaxIncrementalChanges {
		return nil
	}
	loaded := make(map[string]edge.HistoryRecord, len(changed))
	sessions := map[SessionRef]struct{}{}
	for path := range changed {
		record, found, err := m.store.LoadRecord(path)
		if err != nil {
			return err
		}
		if !found {
			return nil
		}
		loaded[path] = record
		for _, ref := range state.files[path].sessions {
			sessions[ref] = struct{}{}
		}
		for _, row := range record.Rows {
			sessions[historyRowSession(record, row)] = struct{}{}
		}
	}
	// Close the selection over sessions: an unchanged record of an affected
	// session can carry rows of a further session.
	selected := make(map[string]struct{}, len(changed))
	for path := range changed {
		selected[path] = struct{}{}
	}
	affected := func(ref SessionRef) bool { _, ok := sessions[ref]; return ok }
	for grew := true; grew; {
		grew = false
		for path, facts := range state.files {
			if _, ok := selected[path]; ok || !slices.ContainsFunc(facts.sessions, affected) {
				continue
			}
			selected[path] = struct{}{}
			for _, ref := range facts.sessions {
				sessions[ref] = struct{}{}
			}
			grew = true
		}
	}
	result := &historyIncrementalResult{revision: index.Revision, priceHash: priceHash, previous: previous, sessions: sessions,
		retained: state, selectedFiles: make(map[string]edge.HistoryFile, len(selected)),
		selectedState: make(map[string]historyRetainedFile, len(selected))}
	for path := range selected {
		record, ok := loaded[path]
		if !ok {
			var found bool
			record, found, err = m.store.LoadRecord(path)
			if err != nil {
				return err
			}
			if !found {
				return nil
			}
		}
		old, existed := state.files[path]
		_, isChanged := changed[path]
		var kept []uint64
		for _, row := range record.Rows {
			if _, duplicate := state.dupHashes[row.Hash]; duplicate {
				return nil
			}
			if !isChanged {
				continue
			}
			if existed && row.Line <= old.maxLine {
				kept = append(kept, row.Hash)
				continue
			}
			if state.seen.has(row.Hash) {
				return nil
			}
			result.newHashes = append(result.newHashes, row.Hash)
		}
		if isChanged && existed && historyHashDigest(kept) != old.digest {
			return nil
		}
		result.oldRows += old.rows
		result.selectedFiles[path] = index.Files[path]
		result.selectedState[path] = historyRecordFacts(index.Files[path], record)
	}
	m.pendingIncremental = result
	return nil
}

// finishIncremental folds a merged selection into the previous view and the
// retained state. It fails only before it changes anything.
func (m *HistoryMerger) finishIncremental(incremental *historyIncrementalResult, buckets []HistoryBucket, uniqueRows int, confirmed map[uint64]struct{}) ([]HistoryBucket, error) {
	for _, bucket := range buckets {
		if _, ok := incremental.sessions[SessionRef{Harness: bucket.Harness, ID: bucket.Session}]; !ok {
			return nil, errHistoryIncrementalLimit
		}
	}
	state := incremental.retained
	if len(state.dupHashes)+len(confirmed) > historyMaxDupCandidates {
		return nil, errHistoryIncrementalLimit
	}
	out := make([]HistoryBucket, 0, len(incremental.previous.Buckets)+len(buckets))
	for _, bucket := range incremental.previous.Buckets {
		if _, ok := incremental.sessions[SessionRef{Harness: bucket.Harness, ID: bucket.Session}]; !ok {
			out = append(out, bucket)
		}
	}
	out = append(out, buckets...)
	sortHistoryBuckets(out)
	for path, facts := range incremental.selectedState {
		state.files[path] = facts
	}
	for _, hash := range incremental.newHashes {
		state.seen.add(hash)
	}
	for hash := range confirmed {
		state.dupHashes[hash] = struct{}{}
	}
	state.rows += uniqueRows - incremental.oldRows
	state.revision = incremental.revision
	state.generation++
	return out, nil
}
