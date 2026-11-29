package board

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

// Store-gate review: equality and projection are read-only. Trusting an
// observation stamp must not erase native retention clocks or race readers.
func TestQuietUsageDigestAndProjectionLeaveStoredFactsUnchanged(t *testing.T) {
	store := noticeStore(t)
	initial, err := store.ReadContext(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	at := initial.PublishedAt
	rows := func() []Usage { return []Usage{{Label: "last 5 h", Fresh: 11, WindowFrom: at}} }
	view := &UsageView{
		Fleet:       rows(),
		FleetModels: []ModelUsage{{Model: "m", Usage: rows()}},
		Accounts: []AccountUsage{{
			Key: "agent", Limits: []usage.Limit{{Source: "app_server", Kind: "window", AsOf: at}},
			Other: rows(), Models: []ModelUsage{{Model: "m", Usage: rows()}},
			Workers: []WorkerUsage{{Handle: "worker", Usage: rows()}},
		}},
	}
	state, err := store.CommitState(context.Background(), Acquisition{ProjectID: initial.ProjectID, Input: Input{Now: at}, Usage: view})
	if err != nil {
		t.Fatal(err)
	}
	usageFacts(view)
	if !view.Accounts[0].Limits[0].AsOf.Equal(at) {
		t.Fatalf("fact comparison erased app_server limit time: %s", view.Accounts[0].Limits[0].AsOf)
	}
	later := at.Add(31 * time.Minute)
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				got := state.ProjectFresh(DefaultConfig(), later, "test", Freshness{}).Usage
				for _, rows := range [][]Usage{got.Fleet, got.FleetModels[0].Usage, got.Accounts[0].Workers[0].Usage, got.Accounts[0].Models[0].Usage} {
					if rows[0].WindowFrom != later.Add(-5*time.Hour) {
						t.Errorf("trailing window not projected at read: %s", rows[0].WindowFrom)
					}
				}
			}
		}()
	}
	wg.Wait()
	if !state.Usage.Accounts[0].Workers[0].Usage[0].WindowFrom.Equal(at) {
		t.Fatal("a read mutated the stored native observation clock")
	}
}

// Store-gate review: a newer publication invalidates the quiet stamp.
func TestQuietFreshnessRejectsAConcurrentPublication(t *testing.T) {
	store := noticeStore(t)
	ctx := context.Background()
	initial, err := store.ReadContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	held, err := store.CommitState(ctx, Acquisition{ProjectID: initial.ProjectID, Input: Input{Now: initial.PublishedAt}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CommitState(ctx, Acquisition{ProjectID: initial.ProjectID, Input: Input{Now: initial.PublishedAt}}); err != nil {
		t.Fatal(err)
	}
	if err := store.WriteFreshness(held, initial.PublishedAt); err == nil {
		t.Fatal("older generation received a fresh stamp")
	}
	if got := store.Freshness(); got.Generation != 0 {
		t.Fatalf("stale stamp retained: %+v", got)
	}
	if err := os.Symlink(filepath.Join(store.BaseRoot, "other.json"), filepath.Join(store.Dir, FreshnessFile)); err != nil {
		t.Fatal(err)
	}
	if got := store.Freshness(); got.Generation != 0 {
		t.Fatalf("symlink accepted as stamp: %+v", got)
	}
}
