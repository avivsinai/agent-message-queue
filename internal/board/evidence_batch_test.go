package board

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// PR 2803 r1 B1: batching deferred the on-disk duplicate check, so a repeated
// evidence blob inflated the persisted budget and caused premature pruning.
func TestSaveEvidenceCountsRepeatedBlobOnce(t *testing.T) {
	dir := t.TempDir()
	identity, err := fsq.StableTreeIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	store := Store{Dir: dir, BaseRoot: dir, BaseRootID: identity, evidenceBudget: &evidenceBudget{}}
	blob := []byte("repeatable evidence blob")
	written, err := store.saveEvidence(context.Background(), [][]byte{blob, blob}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(written) != 1 {
		t.Fatalf("written = %d files, want 1", len(written))
	}
	if store.evidenceBudget.used != int64(len(blob)) {
		t.Fatalf("budget.used = %d, want %d", store.evidenceBudget.used, len(blob))
	}
	entries, err := os.ReadDir(filepath.Join(store.Dir, "evidence"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("evidence files = %d, want 1", len(entries))
	}
	info, err := entries[0].Info()
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != int64(len(blob)) {
		t.Fatalf("evidence size = %d, want %d", info.Size(), len(blob))
	}
}
