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

// historyMaxRetainedBloomBits caps the retained row filter at 4 MiB.
const historyMaxRetainedBloomBits = 1 << 25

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
	// dupHashes maps every row hash that occurred more than once (confirmed
	// repeats only, not Bloom candidates) to the paths of the records that
	// hold it.
	dupHashes map[uint64][]string
	rows      int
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
// the changed records, every other record of their sessions, and every record
// that shares a repeated row with them. previous must be the hash-verified view
// of the last Commit. It arms only when the selection provably yields the same
// view as a full merge: no row of the selection is in a record left out, and
// no row left the store. It reports whether it armed.
//
// A declined preparation hands the index it read to the next merge, which
// reuses it while the revision is unchanged. ReleaseBuckets drops it.
func (m *HistoryMerger) PrepareIncrementalListPrices(prices Prices, previous HistoryMerge) (armed bool, err error) {
	if m == nil {
		return false, nil
	}
	m.pendingIncremental, m.preparedIndex = nil, nil
	state := m.incremental
	if !m.committed || state == nil || m.responseFilterHash != "" || previous.Stats.Pending || previous.Stats.Revision != state.revision {
		return false, nil
	}
	index, err := m.store.LoadIndex()
	if errors.Is(err, edge.ErrHistoryPending) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() {
		if !armed && err == nil {
			m.preparedIndex = &index
		}
	}()
	priceHash, err := historyPriceHash(prices)
	if err != nil {
		return false, err
	}
	if index.Revision == state.revision || priceHash != state.priceHash || len(index.Files) < len(state.files) {
		return false, nil
	}
	changed := map[string]struct{}{}
	for path, file := range index.Files {
		old, ok := state.files[path]
		if ok && (old.missing != file.Missing || old.fingerprint != file.Fingerprint) {
			return false, nil
		}
		if !ok || old.size != file.RecordSize || old.mtimeNS != file.RecordMtimeNS {
			changed[path] = struct{}{}
		}
	}
	for path := range state.files {
		if _, ok := index.Files[path]; !ok {
			return false, nil
		}
	}
	if len(changed) == 0 {
		return false, nil
	}
	selected := make(map[string]struct{}, len(changed))
	sessions := map[SessionRef]struct{}{}
	loaded := make(map[string]edge.HistoryRecord, len(changed))
	selectPath := func(path string) {
		selected[path] = struct{}{}
		for _, ref := range state.files[path].sessions {
			sessions[ref] = struct{}{}
		}
	}
	for path := range changed {
		record, found, err := m.store.LoadRecord(path)
		if err != nil {
			return false, err
		}
		if !found {
			return false, nil
		}
		loaded[path] = record
		selectPath(path)
		for _, row := range record.Rows {
			sessions[historyRowSession(record, row)] = struct{}{}
			// A changed record that now repeats a known duplicate brings
			// that duplicate's holders along.
			for _, holder := range state.dupHashes[row.Hash] {
				if _, ok := state.files[holder]; ok {
					selectPath(holder)
				}
			}
		}
	}
	// Close the selection over sessions and duplicate links: an added record
	// can carry rows of a further session or a further repeated row.
	affected := func(ref SessionRef) bool { _, ok := sessions[ref]; return ok }
	for grew := true; grew; {
		grew = false
		for path, facts := range state.files {
			if _, ok := selected[path]; !ok && slices.ContainsFunc(facts.sessions, affected) {
				selectPath(path)
				grew = true
			}
		}
		for _, holders := range state.dupHashes {
			if !slices.ContainsFunc(holders, func(path string) bool { _, ok := selected[path]; return ok }) {
				continue
			}
			for _, holder := range holders {
				if _, ok := selected[holder]; !ok {
					selectPath(holder)
					grew = true
				}
			}
		}
	}
	result := &historyIncrementalResult{revision: index.Revision, priceHash: priceHash, previous: previous, sessions: sessions,
		retained: state, selectedFiles: make(map[string]edge.HistoryFile, len(selected)),
		selectedState: make(map[string]historyRetainedFile, len(selected))}
	for path := range selected {
		old, existed := state.files[path]
		result.oldRows += old.rows
		result.selectedFiles[path] = index.Files[path]
		record, isChanged := loaded[path]
		if !isChanged {
			// An unchanged record keeps its retained facts.
			continue
		}
		var kept []uint64
		for _, row := range record.Rows {
			if existed && row.Line <= old.maxLine {
				kept = append(kept, row.Hash)
				continue
			}
			// A new row may repeat only a duplicate whose holders are all
			// selected; any other possible repeat needs a full merge.
			if _, linked := state.dupHashes[row.Hash]; !linked && state.seen.has(row.Hash) {
				return false, nil
			}
			result.newHashes = append(result.newHashes, row.Hash)
		}
		if existed && historyHashDigest(kept) != old.digest {
			return false, nil
		}
		result.selectedState[path] = historyRecordFacts(index.Files[path], record)
	}
	// Rows repeated across selected records were counted once per record.
	for _, holders := range state.dupHashes {
		if _, ok := selected[holders[0]]; ok {
			result.oldRows -= len(holders) - 1
		}
	}
	m.pendingIncremental = result
	return true, nil
}

// finishIncremental folds a merged selection into the previous view and the
// retained state. It fails only before it changes anything.
func (m *HistoryMerger) finishIncremental(incremental *historyIncrementalResult, buckets []HistoryBucket, uniqueRows int, confirmed map[uint64][]string) ([]HistoryBucket, error) {
	for _, bucket := range buckets {
		if _, ok := incremental.sessions[SessionRef{Harness: bucket.Harness, ID: bucket.Session}]; !ok {
			return nil, errHistoryIncrementalLimit
		}
	}
	state := incremental.retained
	added := 0
	for hash := range confirmed {
		if _, ok := state.dupHashes[hash]; !ok {
			added++
		}
	}
	if len(state.dupHashes)+added > historyMaxDupCandidates {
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
	// Every holder of a selected row was selected, so the subset's holder
	// lists are complete for its hashes.
	for hash, holders := range confirmed {
		state.dupHashes[hash] = holders
	}
	state.rows += uniqueRows - incremental.oldRows
	state.revision = incremental.revision
	return out, nil
}
