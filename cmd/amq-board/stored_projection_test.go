package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// The live board can retain verified public facts while one message's evidence
// is unavailable. That degradation must not suppress every stored projection.
func TestStoredCopyKeepsVerifiedFactsWhenEvidenceDegraded(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	identity, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	store, err := board.NewStore(base, identity, "host-test")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Init(ctx); err != nil {
		t.Fatal(err)
	}
	initial, err := store.ReadContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	entry := thread.Entry{ID: "missing", Thread: "work", From: "worker", To: []string{"user"}, Kind: "question", Subject: "Review", Created: now.Format(time.RFC3339Nano)}
	raw, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(raw)
	message := board.MessageFromEntry(store.BaseRoot, store.BaseRoot, "", entry, hex.EncodeToString(digest[:]))
	state, err := store.CommitState(ctx, board.Acquisition{ProjectID: initial.ProjectID, Input: board.Input{Now: now}, Messages: []board.Message{message}, Evidence: [][]byte{raw}})
	if err != nil {
		t.Fatal(err)
	}
	store.ProjectID = state.ProjectID
	if err := os.Remove(filepath.Join(store.Dir, "evidence", message.EvidenceHash+".json")); err != nil {
		t.Fatal(err)
	}
	cache := &serveSnapshot{store: &store, now: time.Now, skipRetro: true, storedCopy: true}
	model := cache.load(ctx, board.DefaultFileConfig(), t.Logf, func() { t.Fatal("unexpected stop") })
	if model.Generation != state.Generation || !hasDegradedBoardSource(model) {
		t.Fatalf("stored model generation=%d, want %d with a degraded source", model.Generation, state.Generation)
	}
	if err := store.WriteStoredProjection(ctx, state, model, board.DefaultFileConfig()); err != nil {
		t.Fatal(err)
	}
	stored, found, err := store.ReadStoredProjection(ctx, board.DefaultFileConfig())
	if err != nil || !found || stored.Generation != state.Generation {
		t.Fatalf("stored projection generation=%d, found=%v, err=%v", stored.Generation, found, err)
	}
}
