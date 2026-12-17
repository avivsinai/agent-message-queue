package usage

import (
	"cmp"
	"errors"
	"sort"

	edge "github.com/avivsinai/agent-message-queue/usage/edge"
)

var errHistoryIncrementalLimit = errors.New("incremental history merge requires full limits")

type historyRetainedFile struct {
	file     edge.HistoryFile
	sessions map[SessionRef]struct{}
	rows     int
	maxLine  int64
}

type historyRetained struct {
	revision   uint64
	priceHash  string
	files      map[string]historyRetainedFile
	seen       *historyBloom
	dupHashes  map[uint64]struct{}
	rows       int
	generation int
}

func newHistoryRetained(index edge.HistoryIndex, priceHash string) *historyRetained {
	return &historyRetained{revision: index.Revision, priceHash: priceHash,
		files: make(map[string]historyRetainedFile, len(index.Files)), rows: 0,
		seen: newHistoryBloom(historyBloomBits(len(index.Files))), dupHashes: map[uint64]struct{}{}}
}

func (r *historyRetained) clone() *historyRetained {
	out := *r
	out.seen = cloneHistoryBloom(r.seen)
	out.dupHashes = make(map[uint64]struct{}, len(r.dupHashes))
	for hash := range r.dupHashes {
		out.dupHashes[hash] = struct{}{}
	}
	return &out
}

func (r *historyRetained) noteRecord(path string, record edge.HistoryRecord) {
	facts := r.files[path]
	// Preserve the index file metadata (RecordSize, RecordMtimeNS).
	// The loaded record may have zero values because omitempty drops them.
	facts.file.Harness = record.File.Harness
	facts.file.Session = record.File.Session
	facts.file.Cwd = record.File.Cwd
	facts.file.Fingerprint = record.File.Fingerprint
	facts.file.Missing = record.File.Missing
	facts.file.Verified = record.File.Verified
	facts.file.AtEOF = record.File.AtEOF
	facts.file.Cursor = record.File.Cursor
	if facts.sessions == nil {
		facts.sessions = map[SessionRef]struct{}{}
	}
	unique := make(map[uint64]struct{}, len(record.Rows))
	for _, row := range record.Rows {
		unique[row.Hash] = struct{}{}
		ref := SessionRef{Harness: record.File.Harness, ID: resolveString(record.Strings, row.Refs[0])}
		facts.sessions[ref] = struct{}{}
		if row.Line > facts.maxLine {
			facts.maxLine = row.Line
		}
	}
	facts.rows = len(unique)
	r.files[path] = facts
}

type historyIncrementalResult struct {
	revision           uint64
	priceHash          string
	selectedFiles      map[string]edge.HistoryFile
	previous           HistoryMerge
	sessions           map[SessionRef]struct{}
	retained           *historyRetained
	selectedFilesState map[string]historyRetainedFile
	selectedHashes     []uint64
	selectedRows       int
	selectedDuplicates map[uint64]struct{}
}

func cloneHistoryBloom(in *historyBloom) *historyBloom {
	out := &historyBloom{words: append([]uint64(nil), in.words...), mask: in.mask}
	return out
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

func mergeIncrementalBuckets(previous, affected []HistoryBucket, sessions map[SessionRef]struct{}) []HistoryBucket {
	out := make([]HistoryBucket, 0, len(previous)+len(affected))
	for _, bucket := range previous {
		if _, ok := sessions[SessionRef{Harness: bucket.Harness, ID: bucket.Session}]; !ok {
			out = append(out, bucket)
		}
	}
	return append(out, affected...)
}

// PrepareIncrementalListPrices returns selected paths for the ordinary merge
// engine. The previous view must be the hash-verified result of the last Commit.
func (m *HistoryMerger) PrepareIncrementalListPrices(prices Prices, previous HistoryMerge) (edge.HistoryIndex, bool, error) {
	if m == nil || !m.committed || !m.cacheValid || m.incremental == nil || m.responseFilterHash != "" {
		return edge.HistoryIndex{}, false, nil
	}
	index, err := m.store.LoadIndex()
	if err != nil {
		return edge.HistoryIndex{}, false, err
	}
	priceHash, err := historyPriceHash(prices)
	if err != nil {
		return edge.HistoryIndex{}, false, err
	}
	state := m.incremental
	if index.Revision == state.revision || priceHash != state.priceHash || state.generation >= 36 {
		return edge.HistoryIndex{}, false, nil
	}
	changed := map[string]struct{}{}
	for path, file := range index.Files {
		old, ok := state.files[path]
		if ok && (old.file.Missing != file.Missing || old.file.Fingerprint != file.Fingerprint) {
			return edge.HistoryIndex{}, false, nil
		}
		if !ok || old.file.RecordSize != file.RecordSize || old.file.RecordMtimeNS != file.RecordMtimeNS {
			changed[path] = struct{}{}
		}
	}
	if len(changed) == 0 || len(changed) > 200 || len(index.Files) < len(state.files) {
		return edge.HistoryIndex{}, false, nil
	}
	selected := map[string]struct{}{}
	sessions := map[SessionRef]struct{}{}
	for path := range changed {
		for ref := range state.files[path].sessions {
			sessions[ref] = struct{}{}
		}
		selected[path] = struct{}{}
	}
	for path, facts := range state.files {
		if _, ok := index.Files[path]; !ok {
			return edge.HistoryIndex{}, false, nil
		}
		for ref := range facts.sessions {
			if _, affected := sessions[ref]; affected {
				selected[path] = struct{}{}
			}
		}
	}
	selectedFilesState := map[string]historyRetainedFile{}
	var selectedHashes []uint64
	selectedRows := 0
	for path := range selected {
		record, found, err := m.store.LoadRecord(path)
		if err != nil || !found {
			return edge.HistoryIndex{}, false, err
		}
		// Index metadata is authoritative; compact record bodies may omit size
		// and mtime even when the corresponding index entry carries them.
		facts := historyRetainedFile{file: index.Files[path], sessions: map[SessionRef]struct{}{}}
		unique := make(map[uint64]struct{}, len(record.Rows))
		old := state.files[path]
		selectedRows += old.rows
		for _, row := range record.Rows {
			unique[row.Hash] = struct{}{}
			selectedHashes = append(selectedHashes, row.Hash)
			facts.sessions[SessionRef{Harness: record.File.Harness, ID: resolveString(record.Strings, row.Refs[0])}] = struct{}{}
			if _, duplicate := state.dupHashes[row.Hash]; duplicate {
				return edge.HistoryIndex{}, false, nil
			}
			if row.Line > old.maxLine && state.seen.has(row.Hash) {
				return edge.HistoryIndex{}, false, nil
			}
			if row.Line > facts.maxLine {
				facts.maxLine = row.Line
			}
		}
		facts.rows = len(unique)
		selectedFilesState[path] = facts
	}
	selectedIndex := edge.HistoryIndex{Revision: index.Revision, More: index.More, Full: index.Full, UnindexedFiles: index.UnindexedFiles,
		Files: make(map[string]edge.HistoryFile, len(selected))}
	for path := range selected {
		selectedIndex.Files[path] = index.Files[path]
	}
	m.pendingIncremental = &historyIncrementalResult{revision: index.Revision,
		priceHash: priceHash, selectedFiles: selectedIndex.Files, previous: previous, sessions: sessions,
		retained: state, selectedFilesState: selectedFilesState, selectedHashes: selectedHashes, selectedRows: selectedRows}
	return selectedIndex, true, nil
}
