package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

// Dialog source review: one unreadable binding must not hide another binding's cards.
func TestDialogCardsSkipsUnreadableBinding(t *testing.T) {
	base := t.TempDir()
	t.Setenv(binding.EnvPath, filepath.Join(t.TempDir(), "binding.json"))
	for _, name := range []string{"a-bad", "z-good"} {
		if err := binding.WriteNamed(binding.Binding{Name: name, Carrier: binding.CarrierMailbox, Root: base, Handle: name, BoundAt: "2026-12-15T00:00:00Z"}); err != nil {
			t.Fatal(err)
		}
	}
	badDir, err := dialog.DirFor("a-bad")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(badDir, "requests")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(badDir, "requests"), []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	goodDir, err := dialog.DirFor("z-good")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := dialog.Open(goodDir, dialog.Request{ID: dialog.NewID(), Harness: "claude", Kind: dialog.HistoryKindQuestion,
		Text: "Good question", OpenedAt: now.Add(-10 * time.Minute), Options: []dialog.Option{{N: 1, Label: "Yes"}}}); err != nil {
		t.Fatal(err)
	}
	model := board.Model{BaseRoot: base, GeneratedAt: now, Config: board.DefaultConfig()}
	if err := dialogCards(t.Context(), &model, now); err != nil {
		t.Fatalf("dialogCards failed the whole read: %v", err)
	}
	if len(model.Inbox.Items) != 1 || model.Inbox.Items[0].Title != "Good question" {
		t.Fatalf("cards = %+v; want only the healthy binding's question", model.Inbox.Items)
	}
}
