package board

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// A degraded history read cannot prove read evidence vanished: observed
// drained receipts survive until one complete read replaces them.
func TestDegradedHistoryPreservesAnswerReceipts(t *testing.T) {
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
	initial, err := store.ReadContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	key := base + "#ask"
	evidence := map[string]AnswerReceipt{key: {Asker: "lead", ReadAt: now}}
	pass1 := Acquisition{
		ProjectID:      initial.ProjectID,
		AnswerReceipts: evidence,
		Input: Input{Dir: base, Results: []NamedResult{
			{Name: "amq-history", Result: Result{Status: StatusOK, ObservedAt: now}},
		}},
	}
	if err = store.Commit(ctx, pass1); err != nil {
		t.Fatal(err)
	}
	pass2 := Acquisition{
		ProjectID: initial.ProjectID,
		// nil receipts: the acquisition didn't get any data this time
		Input: Input{Dir: base, Results: []NamedResult{
			{Name: "amq-history", Result: Result{Status: StatusDegraded, ReadFailed: true, ObservedAt: now.Add(time.Second)}},
		}},
	}
	if err = store.Commit(ctx, pass2); err != nil {
		t.Fatal(err)
	}
	state, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	got := state.AnswerReceipts[key]
	if got.Asker != "lead" || !got.ReadAt.Equal(now) {
		t.Fatalf("degraded read wiped receipt: %+v", got)
	}
}
