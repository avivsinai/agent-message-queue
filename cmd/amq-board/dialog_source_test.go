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
		Text: "Good question", OpenedAt: now.Add(-10 * time.Minute), FreeText: true, QuestionCount: 1, Options: []dialog.Option{{N: 1, Label: "Yes"}}}); err != nil {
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
				Text: "Wrong identity", OpenedAt: now.Add(-10 * time.Minute), FreeText: true, QuestionCount: 1, Options: []dialog.Option{{N: 1, Label: "Yes"}}}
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

func TestDialogCardsUsesVerifiedRosterSeat(t *testing.T) {
	base := t.TempDir()
	sessionRoot := filepath.Join(base, "sess")
	if err := os.MkdirAll(sessionRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(binding.EnvPath, filepath.Join(t.TempDir(), "binding.json"))
	if err := binding.WriteNamed(binding.Binding{Name: "alice-native", Root: sessionRoot, Target: "claude:alice", Harness: "claude", NativeSession: "native-alice", BoundAt: "2026-12-15T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	dir, err := dialog.DirFor("alice-native")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	open := func(text, prompt string) {
		t.Helper()
		if err := dialog.Open(dir, dialog.Request{ID: dialog.NewID(), Harness: "claude", Session: "native-alice", Kind: dialog.HistoryKindQuestion,
			Text: text, PromptID: prompt, OpenedAt: now.Add(-10 * time.Minute), FreeText: true, QuestionCount: 1, Options: []dialog.Option{{N: 1, Label: "Yes"}}}); err != nil {
			t.Fatal(err)
		}
	}
	open("First question", "p-one")
	model := func() board.Model {
		m := board.Build(board.Input{Config: board.DefaultConfig(), Now: now, Results: []board.NamedResult{{Name: "amq", Result: board.Result{
			Status: board.StatusOK, ObservedAt: now,
			AMQ:    &board.AMQContext{BaseRoot: base, Sessions: []board.SessionInfo{{Name: "sess", Path: sessionRoot}}, Conversations: []board.Conversation{{Session: "sess", Handle: "alice", Provider: "claude", ID: "native-alice", State: "ready"}}},
			Roster: []board.RosterEntry{{Session: "sess", Handle: "alice", ValidHandle: true, Counted: true, Dialog: &board.RosterDialog{State: "open", OpenedAt: now.Add(-10 * time.Minute).Format(time.RFC3339), PromptID: "p-one"}}},
		}}}})
		m.BaseRoot = base
		return m
	}
	first := model()
	if err := dialogCards(t.Context(), &first, now); err != nil {
		t.Fatal(err)
	}
	if len(first.Inbox.Items) != 1 || first.Inbox.Items[0].Title != "First question" || first.Inbox.Items[0].From != "alice" {
		t.Fatalf("exact prompt did not replace its roster seat: %+v", first.Inbox.Items)
	}
	open("Second question", "p-two")
	second := model()
	if err := dialogCards(t.Context(), &second, now); err != nil {
		t.Fatal(err)
	}
	if len(second.Inbox.Items) != 2 {
		t.Fatalf("second prompt restored the replaced seat card: %+v", second.Inbox.Items)
	}
	for _, item := range second.Inbox.Items {
		if item.ID == "dialog/sess/alice" {
			t.Fatalf("replaced seat card returned: %+v", second.Inbox.Items)
		}
	}
}

func TestDialogCardsEmptyPromptIDsKeepRosterSeat(t *testing.T) {
	base := t.TempDir()
	sessionRoot := filepath.Join(base, "sess")
	if err := os.MkdirAll(sessionRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(binding.EnvPath, filepath.Join(t.TempDir(), "binding.json"))
	if err := binding.WriteNamed(binding.Binding{Name: "alice-native", Root: sessionRoot, Target: "claude:alice", Harness: "claude", NativeSession: "native-alice", BoundAt: "2026-12-15T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	dir, err := dialog.DirFor("alice-native")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := dialog.Open(dir, dialog.Request{ID: dialog.NewID(), Harness: "claude", Session: "native-alice", Kind: dialog.HistoryKindQuestion,
		Text: "Question without prompt ID", OpenedAt: now.Add(-10 * time.Minute), FreeText: true, QuestionCount: 1, Options: []dialog.Option{{N: 1, Label: "Yes"}}}); err != nil {
		t.Fatal(err)
	}
	model := board.Build(board.Input{Config: board.DefaultConfig(), Now: now, Results: []board.NamedResult{{Name: "amq", Result: board.Result{
		Status: board.StatusOK, ObservedAt: now,
		AMQ:    &board.AMQContext{BaseRoot: base, Sessions: []board.SessionInfo{{Name: "sess", Path: sessionRoot}}, Conversations: []board.Conversation{{Session: "sess", Handle: "alice", Provider: "claude", ID: "native-alice", State: "ready"}}},
		Roster: []board.RosterEntry{{Session: "sess", Handle: "alice", ValidHandle: true, Counted: true, Dialog: &board.RosterDialog{State: "open", OpenedAt: now.Add(-10 * time.Minute).Format(time.RFC3339)}}},
	}}}})
	model.BaseRoot = base
	if err := dialogCards(t.Context(), &model, now); err != nil {
		t.Fatal(err)
	}
	if len(model.Inbox.Items) != 2 {
		t.Fatalf("empty prompt IDs hid the roster seat: %+v", model.Inbox.Items)
	}
	var seat bool
	for _, item := range model.Inbox.Items {
		seat = seat || item.ID == "dialog/sess/alice" && item.Blocking
	}
	if !seat {
		t.Fatalf("blocking roster seat missing: %+v", model.Inbox.Items)
	}
}

func TestDialogSeatHandleRequiresReadyUniqueConversation(t *testing.T) {
	agent := func(handle string) board.RosterAgent {
		return board.RosterAgent{RosterEntry: board.RosterEntry{Session: "sess", Handle: handle, ValidHandle: true}, HasReadyRecord: true, ReadyProvider: "claude", ReadySessionID: "native"}
	}
	conversation := func(handle, state string) board.Conversation {
		return board.Conversation{Session: "sess", Handle: handle, Provider: "claude", ID: "native", State: state}
	}
	bound := nativeGateBinding{queueSession: "sess", harness: "claude", session: "native"}
	model := board.Model{Roster: []board.RosterSession{{Session: "sess", Agents: []board.RosterAgent{agent("alice"), agent("bob")}}},
		Conversations: []board.Conversation{conversation("alice", "ready")}}
	if got := dialogSeatHandle(&model, bound); got != "alice" {
		t.Fatalf("ready unique handle = %q, want alice", got)
	}
	model.Conversations[0].State = "revoked"
	if got := dialogSeatHandle(&model, bound); got != "" {
		t.Fatalf("revoked conversation supplied handle %q", got)
	}
	model.Conversations = append(model.Conversations[:0], conversation("alice", "ready"), conversation("bob", "ready"))
	if got := dialogSeatHandle(&model, bound); got != "" {
		t.Fatalf("shared native session supplied first-match handle %q", got)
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
		Text: "Forged question", OpenedAt: now.Add(-10 * time.Minute), FreeText: true, QuestionCount: 1, Options: []dialog.Option{{N: 1, Label: "Yes"}}}); err != nil {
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
