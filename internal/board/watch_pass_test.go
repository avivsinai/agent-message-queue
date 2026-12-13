package board

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// A watch publishes only changed history rows. Ordinary board readers must
// still recover every previously published envelope and its observation.
func TestWatchPublishesHistoryDeltas(t *testing.T) {
	store, project := acquisitionTestStore(t)
	ctx := t.Context()
	held, err := store.ReadWatchState(ctx, Snapshot{})
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, id := range []string{"first", "second"} {
		e := thread.Entry{ID: id, Thread: "work", From: "builder", To: []string{"lead"}, Kind: "status", Subject: id, Body: "progress\n"}
		wire, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		m := MessageFromEntry(store.BaseRoot, store.BaseRoot, "", e, evidenceDigest(wire))
		held, err = store.PublishWatchPass(ctx, Acquisition{ProjectID: project, Messages: []Message{m}, Evidence: [][]byte{wire}, Input: Input{Results: []NamedResult{{Name: "amq-history", Result: Result{Status: StatusOK}}}}}, held, time.Now)
		if err != nil {
			t.Fatal(err)
		}
		keys = append(keys, m.Key)
	}
	full, err := store.ReadContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(full.Messages) != len(keys) || full.Generation != held.Generation {
		t.Fatalf("published %d messages at generation %d; watch generation %d", len(full.Messages), full.Generation, held.Generation)
	}
	for _, key := range keys {
		m, err := held.HistoryLoad(ctx, key)
		if err != nil || !reflect.DeepEqual(m, full.Messages[key]) {
			t.Fatalf("envelope %s differs from publication: %v", key, err)
		}
		obs, ok := held.watch.observation(key)
		if !ok || obs != full.Observations[key] || obs.FirstSeen.IsZero() {
			t.Fatalf("missing or inconsistent observation for %s", key)
		}
	}
}

func TestReadHeldViewReusesGeneration(t *testing.T) {
	store, project := acquisitionTestStore(t)
	ctx := t.Context()
	held, err := store.ReadWatchState(ctx, Snapshot{})
	if err != nil {
		t.Fatal(err)
	}
	first, err := store.ReadHeldView(ctx, held)
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.ReadHeldView(ctx, first)
	if err != nil {
		t.Fatal(err)
	}
	if first.evidence == nil || second.evidence == nil || second.evidence == first.evidence {
		t.Fatal("same-generation view retained the earlier call's evidence reader")
	}
	if reflect.ValueOf(second.Messages).UnsafePointer() != reflect.ValueOf(first.Messages).UnsafePointer() {
		t.Fatal("same-generation view decoded a new message map")
	}
	verified, err := store.ReadPublication(ctx, first)
	if err != nil {
		t.Fatal(err)
	}
	if verified.evidence != nil {
		t.Fatal("verified publication retained an unchecked evidence reader")
	}
	e := thread.Entry{ID: "next", Thread: "work", From: "builder", To: []string{"lead"}, Kind: "status", Body: "next\n"}
	wire, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	message := MessageFromEntry(store.BaseRoot, store.BaseRoot, "", e, evidenceDigest(wire))
	published, err := store.PublishWatchPass(ctx, Acquisition{ProjectID: project, Messages: []Message{message}, Evidence: [][]byte{wire}, Input: Input{Results: []NamedResult{{Name: "amq-history", Result: Result{Status: StatusOK}}}}}, held, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	third, err := store.ReadHeldView(ctx, second)
	if err != nil {
		t.Fatal(err)
	}
	if third.Generation != published.Generation || third.Generation == second.Generation || third.evidence == second.evidence {
		t.Fatalf("new generation did not read again: old %d new %d", second.Generation, third.Generation)
	}
	ctx1, cancel1 := context.WithCancel(ctx)
	old, err := store.ReadHeldView(ctx1, third)
	if err != nil {
		t.Fatal(err)
	}
	cancel1()
	reused, err := store.ReadHeldView(ctx, old)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := reused.verifiedMessageStatus(message.Key); !ok || got.Body != e.Body {
		t.Fatalf("reuse after cancel returned body %q, readable %v", got.Body, ok)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			view, err := store.ReadHeldView(ctx, old)
			if err == nil {
				got, ok := view.verifiedMessageStatus(message.Key)
				if !ok || got.Body != e.Body {
					err = fmt.Errorf("body %q, readable %v", got.Body, ok)
				}
			}
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent reuse: %v", err)
		}
	}
}

// Review found that the compact watch lost a PR verdict linked by its parent.
func TestWatchIncludesParentLinkedPRVerdict(t *testing.T) {
	store, project := acquisitionTestStore(t)
	head := "4d1bfdf2d59a20fe58c9992fba32930c1d722bc5"
	a := Acquisition{ProjectID: project}
	for _, e := range []thread.Entry{
		{ID: "review", Thread: "work", From: "builder", Kind: "review_request", Subject: "Review demo/project#1965"},
		{ID: "answer", Thread: "work", From: "reviewer", Kind: "review_response", Refs: []string{"review"}, Body: "GO on " + head},
	} {
		wire, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		a.Messages = append(a.Messages, MessageFromEntry(store.BaseRoot, store.BaseRoot, "", e, evidenceDigest(wire)))
		a.Evidence = append(a.Evidence, wire)
	}
	held, err := store.ReadWatchState(t.Context(), Snapshot{})
	if err != nil {
		t.Fatal(err)
	}
	held, err = store.PublishWatchPass(t.Context(), a, held, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	// Review found a plain watch retained grouping links with no notifier to consume them.
	if len(held.watch.cold.rows) != 0 {
		t.Fatal("watch without notifications retained cold grouping links")
	}
	view, err := store.readPublication(t.Context(), held, false)
	if err != nil {
		t.Fatal(err)
	}
	model := Model{Forge: []Card{radarCard(head, "REVIEW_REQUIRED", "SUCCESS")}}
	view.attachAMQPRReviews(&model)
	if err := view.EvidenceError(); err != nil {
		t.Fatal(err)
	}
	review := model.reviewedPRs["github.com/demo/project#1965"]
	if !review.reviewedHead || review.bySeat[Participant{Handle: "reviewer"}].verdict != "go" {
		t.Fatalf("watch lost the current-head verdict: %+v", review)
	}
}
