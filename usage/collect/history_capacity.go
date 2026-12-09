package collect

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/avivsinai/agent-message-queue/usage/edge"
)

// fitHistoryIndex computes a bounded preferred subset before one atomic write.
// It never omits a previously indexed path for a newly recovered path.
func fitHistoryIndex(ctx context.Context, index edge.HistoryIndex, known map[string]edge.HistoryFile) (edge.HistoryIndex, error) {
	allFiles := index.Files
	index.Schema = 1
	index.Full = true
	index.Pending = false
	index.Recovery = nil
	index.UnindexedFiles = int(^uint(0) >> 1)
	revision := index.Revision
	index.Revision = ^uint64(0)
	index.Files = make(map[string]edge.HistoryFile, len(known))
	for path := range known {
		if current, ok := allFiles[path]; ok {
			index.Files[path] = current
		}
	}
	base, err := json.Marshal(index)
	if err != nil {
		return edge.HistoryIndex{}, err
	}
	index.Revision = revision
	if len(base)+1 > edge.HistoryIndexLimit {
		return edge.HistoryIndex{}, fmt.Errorf("%w: previously indexed paths no longer fit", edge.ErrHistoryLimit)
	}
	paths := make([]string, 0, len(allFiles)-len(index.Files))
	for path := range allFiles {
		if _, ok := index.Files[path]; !ok {
			paths = append(paths, path)
		}
	}
	slices.Sort(paths)
	size := len(base) + 1
	for i, path := range paths {
		if i%1024 == 0 {
			if err := ctx.Err(); err != nil {
				return edge.HistoryIndex{}, err
			}
		}
		key, err := json.Marshal(path)
		if err != nil {
			return edge.HistoryIndex{}, err
		}
		value, err := json.Marshal(allFiles[path])
		if err != nil {
			return edge.HistoryIndex{}, err
		}
		entrySize := len(key) + len(value) + 1 // Key, value, and colon.
		if len(index.Files) > 0 {
			entrySize++ // Comma before this map entry.
		}
		if size+entrySize > edge.HistoryIndexLimit {
			break
		}
		index.Files[path] = allFiles[path]
		size += entrySize
	}
	return index, nil
}
