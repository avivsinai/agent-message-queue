package instruction

import (
	"encoding/json"
	"io"
	"log"
	"path/filepath"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const (
	instructionHeaderCacheVersion = 3
	maxInstructionHeaderEntries   = 50000
	maxInstructionHeaderCacheSize = 5 << 20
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

var instructionHeaderCacheRelative = filepath.Join("extensions", "instructions", "instruction-headers.json")

func instructionHeaderCachePath(root string) string {
	return filepath.Join(root, instructionHeaderCacheRelative)
}

func emptyInstructionHeaderCache() *instructionHeaderCache {
	return &instructionHeaderCache{Version: instructionHeaderCacheVersion,
		Entries: map[string]instructionHeaderFlags{}, Changed: true}
}

func loadInstructionHeaderCache(root *fsq.DeliveryRoot) *instructionHeaderCache {
	file, _, err := root.OpenRegularNoFollow(instructionHeaderCacheRelative)
	if err != nil {
		return emptyInstructionHeaderCache()
	}
	data, err := io.ReadAll(io.LimitReader(file, maxInstructionHeaderCacheSize+1))
	_ = file.Close()
	if err != nil || len(data) > maxInstructionHeaderCacheSize {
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
	if !hasEvidence || !cache.Changed {
		return
	}
	if len(cache.Entries) > maxInstructionHeaderEntries {
		log.Printf("amq instruction list: header cache entry cap reached; scanning cold")
		return
	}
	data, err := json.Marshal(cache)
	if err != nil {
		return
	}
	if len(data) > maxInstructionHeaderCacheSize {
		log.Printf("amq instruction list: header cache byte cap reached; scanning cold")
		return
	}
	path := instructionHeaderCachePath(root)
	// A cache failure never changes the projection. The next run scans again.
	if _, err := fsq.WriteStateFile(filepath.Dir(path), filepath.Base(path), data, 0o600); err == nil {
		cache.Changed = false
	}
}
