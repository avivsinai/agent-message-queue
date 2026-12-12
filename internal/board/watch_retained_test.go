package board

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// The long-running board previously retained every verified status payload
// even after releasing its body. Cold history must stay readable on disk.
func TestWatchStartupReleasesHistoricalContext(t *testing.T) {
	store, _ := acquisitionTestStore(t)
	const rows = 48
	const payloadSize = 64 << 10
	seed := func() {
		s, err := store.ReadContext(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(store.Dir, "evidence"), 0o700); err != nil {
			t.Fatal(err)
		}
		for i := range rows {
			id := fmt.Sprintf("row-%02d", i)
			entry := thread.Entry{ID: id, Thread: "work", From: "worker", Kind: "status", Context: map[string]any{"detail": id + strings.Repeat("x", payloadSize)}}
			wire, err := json.Marshal(entry)
			if err != nil {
				t.Fatal(err)
			}
			hash := evidenceDigest(wire)
			if err := os.WriteFile(filepath.Join(store.Dir, "evidence", hash+".json"), wire, 0o600); err != nil {
				t.Fatal(err)
			}
			msg := MessageFromEntry(store.BaseRoot, store.BaseRoot, "", entry, hash)
			s.Messages[msg.Key] = msg
		}
		b, err := snapshotBytes(&s)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(store.Dir, "snapshot.json"), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	seed()
	live := func() int64 {
		// Clear transient encoder pools from the fixture and the reader.
		runtime.GC()
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return int64(m.HeapAlloc)
	}
	before := live()
	state, err := store.ReadWatchState(t.Context(), Snapshot{})
	if err != nil {
		t.Fatal(err)
	}
	growth := live() - before
	const limit = 1 << 20
	if growth > limit {
		t.Fatalf("watch retained %d bytes after reading %d bytes of historical context, want <= %d", growth, rows*payloadSize, limit)
	}
	m, err := state.HistoryLoad(t.Context(), store.BaseRoot+"#row-47")
	if err != nil || m.Context["detail"] != "row-47"+strings.Repeat("x", payloadSize) {
		t.Fatal("retained history no longer resolves the original context", err)
	}
}
