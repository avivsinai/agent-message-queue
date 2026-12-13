package board

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// The 83n7 watch profile found that staging one new message copied the base
// snapshot and statted every immutable file left by earlier passes.
func TestEvidenceStagingBoundsOneMessagePass(t *testing.T) {
	store, project := acquisitionTestStore(t)
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	held, err := store.ReadWatchState(t.Context(), Snapshot{})
	if err != nil {
		t.Fatal(err)
	}
	publish := func(id, subject string) []byte {
		t.Helper()
		entry := thread.Entry{ID: id, Thread: "history", Kind: "status", Subject: subject, Created: now.Format(time.RFC3339)}
		raw, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		msg := MessageFromEntry(store.BaseRoot, store.BaseRoot, "", entry, evidenceDigest(raw))
		acq := Acquisition{ProjectID: project, Messages: []Message{msg}, Evidence: [][]byte{raw}}
		previous := held.Generation
		held, err = store.PublishWatchPass(t.Context(), acq, held, func() time.Time { return now })
		if err != nil || held.Generation != previous+1 {
			t.Fatalf("publish %s: generation %d, want %d, err %v", id, held.Generation, previous+1, err)
		}
		return raw
	}
	publish("seed", strings.Repeat("x", 512<<10))
	// Unreferenced staged evidence also counts toward the quota.
	dir := filepath.Join(store.Dir, "evidence")
	for i := range 512 {
		raw := []byte(fmt.Sprintf(`{"id":"leftover-%d"}`, i))
		if err := os.WriteFile(filepath.Join(dir, evidenceDigest(raw)+".json"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	n := 0
	var latest []byte
	got := measureAllocBytes(func() {
		n++
		latest = publish(fmt.Sprintf("message-%d", n), "new message")
	})
	data, err := os.ReadFile(filepath.Join(dir, evidenceDigest(latest)+".json"))
	if err != nil || !bytes.Equal(data, latest) {
		t.Fatalf("latest message evidence differs from the published entry: %v", err)
	}
	const limit = 512 << 10
	t.Logf("one-message watch pass allocated %d bytes", got)
	if got > limit {
		t.Fatalf("one-message watch pass allocated %d bytes, want <= %d", got, limit)
	}
}
