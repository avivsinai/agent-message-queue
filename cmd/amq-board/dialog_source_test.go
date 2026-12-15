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

func verifiedDialogSourceModel(base string, now time.Time) board.Model {
	model := board.Build(board.Input{Config: board.DefaultConfig(), Now: now, Results: []board.NamedResult{{Name: "amq", Result: board.Result{
		Status: board.StatusOK, ObservedAt: now, AMQ: &board.AMQContext{BaseRoot: base, Sessions: []board.SessionInfo{}},
	}}}})
	model.BaseRoot = base
	return model
}

func writeNativeDialogBinding(t *testing.T, name, root string) {
	t.Helper()
	if err := binding.WriteNamed(binding.Binding{Name: name, Root: root, Target: "claude:" + name, Harness: "claude", NativeSession: "session-" + name, BoundAt: "2026-12-15T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
}

// One unreadable binding hides neither a healthy sibling nor the reading warning.
func TestDialogCardsSkipsUnreadableBinding(t *testing.T) {
	base := t.TempDir()
	t.Setenv(binding.EnvPath, filepath.Join(t.TempDir(), "binding.json"))
	for _, name := range []string{"a-bad", "z-good"} {
		writeNativeDialogBinding(t, name, base)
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
	if err := dialog.Open(goodDir, dialog.Request{ID: dialog.NewID(), Harness: "claude", Session: "session-z-good", Kind: dialog.HistoryKindQuestion,
		Text: "Good question", OpenedAt: now.Add(-10 * time.Minute), FreeText: true, Options: []dialog.Option{{N: 1, Label: "Yes"}}}); err != nil {
		t.Fatal(err)
	}
	model := verifiedDialogSourceModel(base, now)
	if err := dialogCards(t.Context(), &model, now); err != nil {
		t.Fatalf("dialogCards failed the whole read: %v", err)
	}
	if len(model.Inbox.Items) != 1 || model.Inbox.Items[0].Title != "Good question" || !model.Inbox.DialogsUnavailable {
		t.Fatalf("cards or reading warning = %+v; want healthy question and incomplete notice", model.Inbox)
	}
}

func TestDialogCardsBindingIdentityMismatchIsTerminalOnly(t *testing.T) {
	for _, mismatch := range []string{"harness", "session"} {
		t.Run(mismatch, func(t *testing.T) {
			base := t.TempDir()
			t.Setenv(binding.EnvPath, filepath.Join(t.TempDir(), "binding.json"))
			writeNativeDialogBinding(t, "bound", base)
			dir, err := dialog.DirFor("bound")
			if err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			req := dialog.Request{ID: dialog.NewID(), Harness: "claude", Session: "session-bound", Kind: dialog.HistoryKindQuestion,
				Text: "Wrong identity", OpenedAt: now.Add(-10 * time.Minute), FreeText: true, Options: []dialog.Option{{N: 1, Label: "Yes"}}}
			if mismatch == "harness" {
				req.Harness = "codex"
				req.Tool = "request_user_input"
			} else {
				req.Session = "other-session"
			}
			if err := dialog.Open(dir, req); err != nil {
				t.Fatal(err)
			}
			model := verifiedDialogSourceModel(base, now)
			if err := dialogCards(t.Context(), &model, now); err != nil {
				t.Fatal(err)
			}
			if len(model.Inbox.Items) != 1 || model.Inbox.Items[0].NoAnswer != board.DialogTerminalReason {
				t.Fatalf("identity mismatch produced an answerable card: %+v", model.Inbox.Items)
			}
			if _, ok := board.SelectDialog(model, model.Inbox.Items[0].ID); ok {
				t.Fatal("identity mismatch has a board write route")
			}
		})
	}
}

func TestDialogCardsRejectsCleanedPathMembershipFallback(t *testing.T) {
	base := t.TempDir()
	t.Setenv(binding.EnvPath, filepath.Join(t.TempDir(), "binding.json"))
	writeNativeDialogBinding(t, "forged", base+string(os.PathSeparator)+"missing"+string(os.PathSeparator)+"..")
	dir, err := dialog.DirFor("forged")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := dialog.Open(dir, dialog.Request{ID: dialog.NewID(), Harness: "claude", Kind: dialog.HistoryKindQuestion,
		Text: "Forged question", OpenedAt: now.Add(-10 * time.Minute), FreeText: true, Options: []dialog.Option{{N: 1, Label: "Yes"}}}); err != nil {
		t.Fatal(err)
	}
	model := verifiedDialogSourceModel(base, now)
	if err := dialogCards(t.Context(), &model, now); err != nil {
		t.Fatal(err)
	}
	if len(model.Inbox.Items) != 0 {
		t.Fatalf("unverified binding produced a card: %+v", model.Inbox.Items)
	}
}
