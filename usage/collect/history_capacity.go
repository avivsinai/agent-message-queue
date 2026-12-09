package collect

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"

	"github.com/avivsinai/agent-message-queue/usage/edge"
)

const (
	historyHighWater = edge.HistoryIndexLimit * 9 / 10
	historyLowWater  = edge.HistoryIndexLimit * 3 / 4
)

type historyIndexEntry struct {
	path string
	file edge.HistoryFile
	size int
	old  bool
}

// fitHistoryIndex applies capacity selection at 90% and leaves a 75%
// low-water checkpoint. New paths are omitted first, followed by known paths
// in oldest transcript-modification order. Only index entries are omitted;
// retained record bodies are never deleted by fitting.
func fitHistoryIndex(ctx context.Context, index edge.HistoryIndex, known map[string]edge.HistoryFile) (edge.HistoryIndex, error) {
	allFiles := index.Files
	entries := make([]historyIndexEntry, 0, len(allFiles))
	for path, file := range allFiles {
		key, err := json.Marshal(path)
		if err != nil {
			return edge.HistoryIndex{}, err
		}
		value, err := json.Marshal(file)
		if err != nil {
			return edge.HistoryIndex{}, err
		}
		_, old := known[path]
		entries = append(entries, historyIndexEntry{path: path, file: file, size: len(key) + len(value) + 1, old: old})
	}
	slices.SortFunc(entries, func(a, b historyIndexEntry) int {
		if a.old != b.old {
			if a.old {
				return 1
			}
			return -1
		}
		if !a.old {
			return cmp.Compare(b.path, a.path)
		}
		if order := cmp.Compare(a.file.Cursor.MtimeNS, b.file.Cursor.MtimeNS); order != 0 {
			return order
		}
		return cmp.Compare(a.path, b.path)
	})
	index.Schema = 1
	index.Full, index.Pending, index.Recovery = true, false, nil
	index.Files = map[string]edge.HistoryFile{}
	revision, unindexed := index.Revision, index.UnindexedFiles
	index.Revision = ^uint64(0)
	index.UnindexedFiles += len(entries)
	base, err := json.Marshal(index)
	if err != nil {
		return edge.HistoryIndex{}, err
	}
	index.Revision, index.UnindexedFiles = revision, unindexed
	size := len(base) + 1
	for i, entry := range entries {
		if i%1024 == 0 {
			if err := ctx.Err(); err != nil {
				return edge.HistoryIndex{}, err
			}
		}
		size += entry.size
	}
	if len(entries) > 0 {
		size += len(entries) - 1
	}
	if size <= historyHighWater {
		index.Files = allFiles
		return index, nil
	}
	drop := map[string]bool{}
	kept := len(entries)
	for i, entry := range entries {
		if size <= historyLowWater {
			break
		}
		if i%1024 == 0 {
			if err := ctx.Err(); err != nil {
				return edge.HistoryIndex{}, err
			}
		}
		drop[entry.path] = true
		size -= entry.size
		kept--
		if kept > 0 {
			size--
		}
	}
	for path, file := range allFiles {
		if !drop[path] {
			index.Files[path] = file
		}
	}
	return index, nil
}
