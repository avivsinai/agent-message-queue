package board

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestSaveEvidenceBoundCountsQueuedBlobOnce(t *testing.T) {
	// PR 2803 r2 N1: a queued blob repeated after the bound was counted in
	// both the running usage and the remaining excess, inflating pruning.
	dir := t.TempDir()
	identity, err := fsq.StableTreeIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	store := Store{Dir: dir, BaseRoot: dir, BaseRootID: identity, evidenceBudget: &evidenceBudget{}}
	a := []byte("repeatable evidence blob")
	big := make([]byte, snapshotLimit+1)
	_, err = store.saveEvidence(context.Background(), [][]byte{a, big, a}, nil)
	var bound evidenceBoundError
	if !errors.As(err, &bound) {
		t.Fatalf("error = %T %v, want evidenceBoundError", err, err)
	}
	want := int64(len(a)) - evidenceLimit + int64(len(big))
	if bound.excess != want {
		t.Fatalf("excess = %d, want %d", bound.excess, want)
	}
}

func TestSaveEvidenceNoWriteRetrySyncsEvidence(t *testing.T) {
	// PR 2803 r3: an earlier pass committed a blob but failed its last
	// directory sync. A retry with no new files must still provide the barrier.
	dir := t.TempDir()
	identity, err := fsq.StableTreeIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	store := Store{Dir: dir, BaseRoot: dir, BaseRootID: identity, evidenceBudget: &evidenceBudget{}}
	blob := []byte("already committed evidence")
	sum := sha256.Sum256(blob)
	published := filepath.Join(dir, "evidence", hex.EncodeToString(sum[:])+".json")
	calls := 0
	fail := true
	restore := fsq.SetPackageSyncDirFaultForTest(func(path string) error {
		if path != filepath.Dir(published) {
			return nil
		}
		calls++
		_, statErr := os.Stat(published)
		if fail && statErr == nil {
			fail = false
			return errors.New("injected evidence sync failure")
		}
		return nil
	})
	defer restore()
	if _, err := store.saveEvidence(context.Background(), [][]byte{blob}, nil); err == nil {
		t.Fatal("first save error = nil, want sync failure")
	}
	before := calls
	written, err := store.saveEvidence(context.Background(), [][]byte{blob}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(written) != 0 {
		t.Fatalf("retry wrote %d files, want 0", len(written))
	}
	if calls != before+1 {
		t.Fatalf("retry evidence syncs = %d, want 1", calls-before)
	}
}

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
