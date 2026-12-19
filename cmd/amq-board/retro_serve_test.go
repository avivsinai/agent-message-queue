package main

import (
	"context"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestServeLoadSyncsAndRendersStoredRetro(t *testing.T) {
	base := t.TempDir()
	identity, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	store, err := board.NewStore(base, identity, "host-test")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := store.Init(ctx); err != nil {
		t.Fatal(err)
	}
	initial, err := store.ReadContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	mail := &retroScheduleFakeMail{labels: map[string]bool{}}
	cache := &serveSnapshot{store: &store, now: time.Now, generation: initial.Generation, state: initial,
		retroEnabled: true, retro: retroScheduleTestScheduler(newRetroScheduleStore(store.Dir), mail, nil)}
	model := cache.load(ctx, board.DefaultFileConfig(), t.Logf, func() {})
	if model.Retro == nil || model.Retro.View == nil || model.Retro.View.Requests != 1 || !model.RetroRunEnabled {
		t.Fatalf("served Retro = %+v", model.Retro)
	}
	stored, err := newRetroScheduleStore(store.Dir).Load()
	if err != nil || stored.Result == nil || stored.Result.View == nil {
		t.Fatalf("stored Retro = %+v, %v", stored, err)
	}
	if len(mail.sent()) != 1 {
		t.Fatalf("scheduled mail = %v, want one slot", mail.sent())
	}
}
