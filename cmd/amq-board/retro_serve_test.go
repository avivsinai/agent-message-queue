package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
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

func TestProductionRetroUsesCurrentStateAndProjectConfig(t *testing.T) {
	store, _ := retroServeStore(t)
	project := t.TempDir()
	if err := os.MkdirAll(filepath.Join(project, ".amq"), 0o700); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(project, ".amq", "board.json")
	if err := os.WriteFile(configPath, []byte(`{"pages":["home","decisions","inbox"],"landing_view":"home"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	mail := &retroScheduleFakeMail{labels: map[string]bool{}}
	scheduler := newProductionRetroScheduler(store, project, nil)
	scheduler.mail = mail
	first := time.Date(2026, 11, 9, 6, 30, 0, 0, time.UTC)
	result, attempted, err := scheduler.Sync(context.Background(), first, time.UTC)
	if err != nil || !attempted || result.Result == nil || result.Result.View == nil || result.Result.View.Requests != 0 {
		t.Fatalf("first Retro = %+v, attempted %t, %v", result.Result, attempted, err)
	}
	if len(mail.sent()) != 0 {
		t.Fatalf("default Retro mail = %v, want opt-in", mail.sent())
	}
	second := first.AddDate(0, 0, 14)
	publishRetroServeRequest(t, store, second.Add(-time.Hour))
	result, attempted, err = scheduler.Sync(context.Background(), second, time.UTC)
	if err != nil || !attempted || result.Result == nil || result.Result.View == nil || result.Result.View.Requests != 1 {
		t.Fatalf("second Retro = %+v, attempted %t, %v", result.Result, attempted, err)
	}
	open := 0
	for _, seat := range result.Result.View.Seats {
		open += seat.Open
	}
	if open != 1 {
		t.Fatalf("default open requests = %d, want 1", open)
	}
	if err := os.WriteFile(configPath, []byte(`{"obligation_max_age":"0","retro_mail":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	third := second.AddDate(0, 0, 14)
	result, attempted, err = scheduler.Sync(context.Background(), third, time.UTC)
	if err != nil || !attempted || result.Result == nil || result.Result.View == nil {
		t.Fatalf("project-config Retro = %+v, attempted %t, %v", result.Result, attempted, err)
	}
	open = 0
	for _, seat := range result.Result.View.Seats {
		open += seat.Open
	}
	if open != 0 {
		t.Fatalf("project obligation_max_age was ignored: %d open", open)
	}
	if len(mail.sent()) != 1 {
		t.Fatalf("opt-in Retro mail = %v, want one slot", mail.sent())
	}
	runner := &retroMailRunner{}
	production := newProductionRetroScheduler(store, project, runner)
	if err := store.Commit(context.Background(), board.Acquisition{ProjectID: store.ProjectID, NotifierHandle: "fresh-notifier"}); err != nil {
		t.Fatal(err)
	}
	if err := production.mail.SendRetro(context.Background(), "retro-slot-notifier"); err != nil {
		t.Fatal(err)
	}
	if len(runner.calls) != 1 || !strings.Contains(strings.Join(runner.calls[0], " "), "--me fresh-notifier") {
		t.Fatalf("runtime notifier argv = %v", runner.calls)
	}
	if err := os.WriteFile(configPath, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, attempted, err = scheduler.RunNow(context.Background(), third.Add(time.Hour), time.UTC)
	if !attempted || err == nil {
		t.Fatalf("broken project config run = attempted %t, %v", attempted, err)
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
