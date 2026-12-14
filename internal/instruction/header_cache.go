package instruction

import (
	"encoding/json"
	"path/filepath"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const (
	instructionHeaderCacheVersion = 2
	maxInstructionHeaderEntries   = 50000
	maxInstructionHeaderCacheSize = 2 << 20
)

// instructionHeaderFlags is derived from immutable message files. Lifecycle
// also marks standing-order withdrawals because they affect the projection.
type instructionHeaderFlags struct {
	Lifecycle bool  `json:"lifecycle,omitempty"`
	Capture   bool  `json:"capture,omitempty"`
	Size      int64 `json:"size"`
	MTimeNS   int64 `json:"mtime_ns"`
}

type instructionHeaderCache struct {
	Version int                               `json:"version"`
	Entries map[string]instructionHeaderFlags `json:"entries"`
	Changed bool                              `json:"-"`
}

func instructionHeaderCachePath(root string) string {
	return filepath.Join(root, "extensions", "instructions", "instruction-headers.json")
}

func emptyInstructionHeaderCache() *instructionHeaderCache {
	return &instructionHeaderCache{Version: instructionHeaderCacheVersion,
		Entries: map[string]instructionHeaderFlags{}, Changed: true}
}

func loadInstructionHeaderCache(root string) *instructionHeaderCache {
	data, err := fsq.ReadRegularNoFollowBounded(instructionHeaderCachePath(root), maxInstructionHeaderCacheSize)
	if err != nil {
		return emptyInstructionHeaderCache()
	}
	var cache instructionHeaderCache
	if err := json.Unmarshal(data, &cache); err != nil || cache.Version != instructionHeaderCacheVersion || cache.Entries == nil {
		return emptyInstructionHeaderCache()
	}
	return &cache
}

func (cache *instructionHeaderCache) put(id string, flags instructionHeaderFlags) {
	if current, found := cache.Entries[id]; found && current == flags {
		return
	}
	cache.Entries[id] = flags
	cache.Changed = true
}

func (cache *instructionHeaderCache) save(root string, seen map[string]bool) {
	for id := range cache.Entries {
		if !seen[id] {
			delete(cache.Entries, id)
			cache.Changed = true
		}
	}
	hasEvidence := false
	for _, flags := range cache.Entries {
		hasEvidence = hasEvidence || flags.Lifecycle || flags.Capture
	}
	if !hasEvidence || !cache.Changed || len(cache.Entries) > maxInstructionHeaderEntries {
		return
	}
	data, err := json.Marshal(cache)
	if err != nil || len(data) > maxInstructionHeaderCacheSize {
		return
	}
	path := instructionHeaderCachePath(root)
	// A cache failure never changes the projection. The next run scans again.
	if _, err := fsq.WriteStateFile(filepath.Dir(path), filepath.Base(path), data, 0o600); err == nil {
		cache.Changed = false
	}
}
