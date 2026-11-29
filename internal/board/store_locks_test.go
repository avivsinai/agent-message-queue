package board

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

// newLockTestStore builds an initialized store with one committed task.
func newLockTestStore(t *testing.T) Store {
	t.Helper()
	ctx := context.Background()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(base, identity, "host-test")
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Init(ctx); err != nil {
		t.Fatal(err)
	}
	return store
}

// A reader waits on the publish lock (writer.lock, shared) only. A writer
// holding the commit lock for its whole update — source reads, diff, fsync
// outside the swap — must not block it. On main, where the reader took
// writer.lock exclusive, this read waited for the whole commit and timed out.
func TestReaderDoesNotWaitForACommitLockHolder(t *testing.T) {
	ctx := context.Background()
	store := newLockTestStore(t)

	f, err := os.OpenFile(filepath.Join(store.Dir, "writer.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if ok, lerr := lock.TryLockShared(f); lerr != nil || !ok {
		t.Fatalf("shared publish lock: (%v, %v)", ok, lerr)
	}
	defer func() { _ = lock.Unlock(f); _ = f.Close() }()

	waiting, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if _, err = store.ReadContext(waiting); err != nil {
		t.Fatalf("read while a shared publish lock is held: %v", err)
	}
}

// Two readers hold the publish lock at once: the shared take lets both copy
// the published bytes concurrently.
func TestTwoReadersHoldThePublishLockTogether(t *testing.T) {
	ctx := context.Background()
	store := newLockTestStore(t)

	firstDone := make(chan error, 1)
	go func() {
		firstDone <- lock.WithSharedFileLock(filepath.Join(store.Dir, "writer.lock"), func() error {
			time.Sleep(100 * time.Millisecond)
			return nil
		})
	}()
	// The first reader is inside its read when the second starts.
	time.Sleep(50 * time.Millisecond)
	second, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if _, err := store.ReadContext(second); err != nil {
		t.Fatalf("second concurrent read: %v", err)
	}
	if err := <-firstDone; err != nil {
		t.Fatalf("first concurrent read: %v", err)
	}
}

// A reader that overlaps the publish swap never sees a mix of old and new
// bytes: the writer holds writer.lock exclusive across the swap, so the
// reader's shared take waits out the swap and reads one committed pair.
func TestReaderDuringSwapSeesOneCommittedPair(t *testing.T) {
	store := newLockTestStore(t)
	ctx := context.Background()

	release, ok, err := lock.TryExclusive(filepath.Join(store.Dir, "writer.lock"))
	if err != nil || !ok {
		t.Fatalf("publish lock: %v", err)
	}
	if err = os.WriteFile(filepath.Join(store.Dir, "write-pending"), []byte("pending"), 0o600); err != nil {
		release()
		t.Fatal(err)
	}
	waiting, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	_, err = store.ReadContext(waiting)
	cancel()
	release()
	if !errors.Is(err, lock.ErrStopped) && !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("reader overlapping an exclusive swap returned %v", err)
	}
	// The swap ends: the marker goes, the reader sees the committed pair.
	if err = os.Remove(filepath.Join(store.Dir, "write-pending")); err != nil {
		t.Fatal(err)
	}
	if _, err = store.Read(); err != nil {
		t.Fatalf("read after the swap: %v", err)
	}
}

// A writer that read the published state under the commit lock, and then
// watched another writer publish in between, refuses its own swap and lets
// Commit retry: the other writer's change survives and the retried commit
// publishes on top of it. On the pre-change code the swap went ahead and
// reverted the other writer's task (x36b.16 round-2 review hole).
func TestCommitRefusesStaleSwapAfterAConcurrentPublication(t *testing.T) {
	ctx := context.Background()
	store := newLockTestStore(t)
	initial, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}

	acq := func(alias string, title string) Acquisition {
		return Acquisition{ProjectID: initial.ProjectID, Input: Input{Dir: store.BaseRoot, Results: []NamedResult{{Name: "beads", Result: Result{Status: StatusOK, Namespace: store.BaseRoot, Items: []Item{{Ref: Ref{Kind: "bead", ID: alias}, Namespace: store.BaseRoot, Title: title, Structural: true}}}}}}}
	}

	// Generation N+1: the base task, committed the new way.
	if err = store.Commit(ctx, acq("zz-first-1", "from-first-writer")); err != nil {
		t.Fatal(err)
	}

	// A new-style writer reads the published state under its commit lock.
	var staleState Snapshot
	var staleDoc document
	if err = store.withCommitLock(ctx, func() error {
		var err error
		staleState, staleDoc, err = store.readUnlocked(ctx)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// A second writer publishes generation N+2 while the first holds only
	// its stale read: its change lands after staleState was captured.
	if err = store.Commit(ctx, acq("zz-second-2", "from-second-writer")); err != nil {
		t.Fatal(err)
	}

	// The stale writer publishes its stale diff: the swap must refuse
	// instead of reverting the second writer's task.
	data, err := stamp(&staleState)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.write(&staleState, data, staleDoc); !errors.Is(err, errPublishedConcurrently) {
		t.Fatalf("stale swap: got %v, want errPublishedConcurrently", err)
	}

	// The stale writer's Commit retries from a fresh read: both tasks and
	// the retried writer's own task survive, in one published generation.
	if err = store.Commit(ctx, acq("zz-stale-3", "from-stale-writer")); err != nil {
		t.Fatalf("commit after a concurrent publication: %v", err)
	}
	state, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	for _, alias := range []string{"beads:" + store.BaseRoot + ":zz-second-2", "beads:" + store.BaseRoot + ":zz-stale-3"} {
		id, ok := state.Aliases[alias]
		if !ok {
			t.Fatalf("alias %s missing after the retry", alias)
		}
		if _, ok = state.Tasks[id]; !ok {
			t.Fatalf("task %s (%s) missing after the retry", id, alias)
		}
	}
}
