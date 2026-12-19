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

func retroServeStore(t *testing.T) (board.Store, board.Snapshot) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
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
	store.ProjectID = initial.ProjectID
	return store, initial
}

func publishRetroServeRequest(t *testing.T, store board.Store, now time.Time) {
	t.Helper()
	entry := thread.Entry{ID: "retro-request", Thread: "retro", Kind: "question", From: "user", To: []string{"lead"}, Body: "Question?", Created: now.Format(time.RFC3339Nano)}
	raw, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	message := board.MessageFromEntry(store.BaseRoot, store.BaseRoot, "", entry, hex.EncodeToString(sum[:]))
	if err := store.Commit(context.Background(), board.Acquisition{ProjectID: store.ProjectID, Messages: []board.Message{message}, Evidence: [][]byte{raw}}); err != nil {
		t.Fatal(err)
	}
}

func TestProductionRetroUsesCurrentSnapshotAndRefusesBrokenConfig(t *testing.T) {
	store, _ := retroServeStore(t)
	mail := &retroScheduleFakeMail{labels: map[string]bool{}}
	scheduler := newProductionRetroScheduler(store, "", nil)
	scheduler.mail = mail
	first := time.Date(2026, 11, 23, 6, 30, 0, 0, time.UTC)
	result, attempted, err := scheduler.Sync(context.Background(), first, time.UTC)
	if err != nil || !attempted || result.Result == nil || result.Result.View == nil || result.Result.View.Requests != 0 {
		t.Fatalf("first Retro = %+v, attempted %t, %v", result.Result, attempted, err)
	}
	second := first.AddDate(0, 0, 14)
	publishRetroServeRequest(t, store, second.Add(-time.Hour))
	result, attempted, err = scheduler.Sync(context.Background(), second, time.UTC)
	if err != nil || !attempted || result.Result == nil || result.Result.View == nil || result.Result.View.Requests != 1 {
		t.Fatalf("second Retro = %+v, attempted %t, %v", result.Result, attempted, err)
	}
	if err := os.MkdirAll(filepath.Join(store.Dir, ".amq"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store.Dir, ".amq", "board.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, attempted, err = scheduler.RunNow(context.Background(), second.Add(time.Hour), time.UTC)
	if !attempted || err == nil {
		t.Fatalf("broken config run = attempted %t, %v", attempted, err)
	}
}

func TestServeLoadSyncsAndRendersStoredRetro(t *testing.T) {
	store, initial := retroServeStore(t)
	mail := &retroScheduleFakeMail{labels: map[string]bool{}}
	cache := &serveSnapshot{store: &store, now: time.Now, generation: initial.Generation, state: initial,
		retroEnabled: true, retro: retroScheduleTestScheduler(newRetroScheduleStore(store.Dir), mail, nil)}
	model := cache.load(context.Background(), board.DefaultFileConfig(), t.Logf, func() {})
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
