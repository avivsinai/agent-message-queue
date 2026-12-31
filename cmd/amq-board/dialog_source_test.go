package main

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/actiongate"
	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/launch"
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
	bound := boardBinding{queueSession: "sess", record: binding.Binding{Harness: "claude", NativeSession: "native"}}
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

// launchedSeat is the queue seat alice of session sess under base, with the
// mailbox binding alice-seat whose holder is the live parent of this process.
func launchedSeat(t *testing.T) (base string, bound binding.Binding) {
	t.Helper()
	ancestors := launch.Ancestors()
	if len(ancestors) == 0 {
		t.Skip("no process ancestry on this platform")
	}
	base = t.TempDir()
	store, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(binding.EnvPath, filepath.Join(store, "binding.json"))
	bound = binding.Binding{Name: "alice-seat", Carrier: binding.CarrierMailbox, Root: filepath.Join(base, "sess"), Handle: "alice",
		Harness: "claude", HarnessSession: "s-1", Holder: ancestors[0], BoundAt: "2026-12-15T00:00:00Z"}
	if err := os.Mkdir(bound.Root, 0o700); err != nil {
		t.Fatal(err)
	}
	return base, bound
}

// launchedSeatModel is a board whose roster has alice with the prompt marker.
func launchedSeatModel(base string, marker *board.RosterDialog, now time.Time) board.Model {
	model := board.Build(board.Input{Config: board.DefaultConfig(), Now: now, Results: []board.NamedResult{{Name: "amq", Result: board.Result{
		Status: board.StatusOK, ObservedAt: now,
		AMQ:    &board.AMQContext{BaseRoot: base, Sessions: []board.SessionInfo{{Name: "sess", Path: filepath.Join(base, "sess")}}},
		Roster: []board.RosterEntry{{Session: "sess", Handle: "alice", ValidHandle: true, Counted: true, Dialog: marker}},
	}}}})
	model.BaseRoot = base
	return model
}

func agentDialogs(model board.Model) (cards []board.OwnerItem) {
	for _, item := range model.Inbox.Items {
		if strings.HasPrefix(item.ID, "agent-dialog/") {
			cards = append(cards, item)
		}
	}
	return cards
}

// A launched seat's prompt that the board cannot answer has no answer route. It
// has a terminal-only card when the seat has no prompt card, and no card when
// its hook is dead, its approval is decided or it has no terminal prompt.
func TestDialogCardsLaunchedSeatPromptWithoutAnswerRoute(t *testing.T) {
	gated := func(_ *binding.Binding, req *dialog.Request) {
		req.ApprovalRequest, req.ToolCallID = "g-0123456789abcdef0123456789abcdef", "call-1"
	}
	for _, tc := range []struct {
		name     string
		change   func(*binding.Binding, *dialog.Request)
		hidden   bool
		refusal  error
		approval actiongate.Status
	}{
		{"holder gone", func(b *binding.Binding, _ *dialog.Request) { b.Holder.ProcessStart = "1" }, false, dialog.ErrBoardDialogChanged, ""},
		{"holder unknown", func(b *binding.Binding, _ *dialog.Request) { b.Holder = launch.HolderIdentity{} }, false, dialog.ErrBoardDialogChanged, ""},
		{"request outside the holder", func(b *binding.Binding, req *dialog.Request) {
			req.PID = b.Holder.PID
			b.Holder, _ = launch.HolderOf(os.Getpid())
		}, false, dialog.ErrBoardDialogChanged, ""},
		{"codex seat", func(b *binding.Binding, req *dialog.Request) {
			b.Harness, req.Harness, req.Tool = "codex", "codex", "exec"
		}, false, dialog.ErrBoardDialogChanged, ""},
		{"gated request without its approval", gated, false, dialog.ErrBoardApprovalRequired, ""},
		{"gated request with an expired approval", gated, false, dialog.ErrBoardApprovalRequired, actiongate.Expired},
		{"gated request with a decided approval", gated, true, dialog.ErrBoardApprovalRequired, actiongate.Denied},
		{"signed-owner request without its approval", func(_ *binding.Binding, req *dialog.Request) {
			req.ApprovalRequest, req.ToolCallID, req.PID = "g-0123456789abcdef0123456789abcdef", "call-1", 0
			req.Text = dialog.ExternalCommandText(*req, "run ls")
		}, true, dialog.ErrBoardApprovalRequired, ""},
		{"hook gone", func(_ *binding.Binding, req *dialog.Request) { req.PID = math.MaxInt32 }, true, dialog.ErrBoardDialogChanged, ""},
		// Review finding: a dead native hook still offered a Deny that the write refuses.
		{"native hook gone", func(b *binding.Binding, req *dialog.Request) {
			*b = binding.Binding{Name: b.Name, Root: b.Root, Target: "claude:alice", Harness: "claude", NativeSession: req.Session, BoundAt: b.BoundAt}
			req.PID = math.MaxInt32
		}, true, dialog.ErrBoardDialogGone, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, bound := launchedSeat(t)
			now := time.Now().UTC()
			req := dialog.Request{ID: dialog.NewID(), Harness: "claude", Session: "s-1", Kind: dialog.HistoryKindPermission, Tool: "Bash", Text: "run ls",
				OpenedAt: now.Add(-10 * time.Minute), PID: os.Getpid(),
				Options: []dialog.Option{{N: 1, Label: "Allow once", Value: "allow", Scope: dialog.ScopeOnce}, {N: 2, Label: "Deny", Deny: true, Scope: dialog.ScopeOnce}}}
			tc.change(&bound, &req)
			if err := binding.WriteNamed(bound); err != nil {
				t.Fatal(err)
			}
			dir, err := dialog.DirFor(bound.Name)
			if err != nil {
				t.Fatal(err)
			}
			if err := dialog.Open(dir, req); err != nil {
				t.Fatal(err)
			}
			attachApproval := func(m *board.Model) {
				if tc.approval != "" {
					records := board.CanonicalToolApprovals([]actiongate.Request{{ID: req.ApprovalRequest, ToolCallID: req.ToolCallID, Status: tc.approval}})
					board.AttachToolApprovals(m, board.ReadToolApprovals(func(time.Time) ([]board.ToolApproval, error) { return records, nil }, now))
				}
			}
			model := launchedSeatModel(base, &board.RosterDialog{State: "open", What: "Bash", OpenedAt: now.Add(-10 * time.Minute).Format(time.RFC3339)}, now)
			attachApproval(&model)
			if err := dialogCards(t.Context(), &model, now); err != nil {
				t.Fatal(err)
			}
			if len(model.Inbox.Items) != 1 || model.Inbox.Items[0].ID != "dialog/sess/alice" {
				t.Fatalf("items = %+v; want the seat's prompt card only", model.Inbox.Items)
			}
			model = launchedSeatModel(base, nil, now)
			attachApproval(&model)
			if err := dialogCards(t.Context(), &model, now); err != nil {
				t.Fatal(err)
			}
			cards := agentDialogs(model)
			if tc.hidden {
				if len(cards) != 0 {
					t.Fatalf("cards = %+v; want none", cards)
				}
			} else if len(cards) != 1 || cards[0].From != "alice" || cards[0].NoAnswer != board.DialogTerminalReason || len(cards[0].Options) != 0 {
				t.Fatalf("cards = %+v; want one terminal-only card from alice", cards)
			}
			if _, ok := board.SelectDialog(model, "agent-dialog/"+req.ID); ok {
				t.Fatal("a prompt that the board cannot answer has a board write route")
			}
			items, _, err := board.OpenDialogs(dir, now)
			if err != nil || len(items) != 1 {
				t.Fatalf("OpenDialogs = %+v, %v", items, err)
			}
			proof, _, err := dialog.ReadBoardBinding(bound.Name)
			if err != nil {
				t.Fatal(err)
			}
			if err := dialog.WriteBoardAnswer(dir, dialog.BoardActionDigest(items[0].Digest, proof), dialog.Answer{ID: req.ID, Option: 2}, now); !errors.Is(err, tc.refusal) {
				t.Fatalf("WriteBoardAnswer = %v; want %v", err, tc.refusal)
			}
		})
	}
}

// Review finding: after a Deny, the item of a second prompt that opened 1 s
// later went too, although its hook ended with no decision and it still waits.
func TestDialogCardsKeepsUndecidedPromptAfterDenyOfAnother(t *testing.T) {
	now := time.Now().UTC()
	for name, end := range map[string]func(*dialog.Request){
		"hook gone": func(req *dialog.Request) { req.PID = math.MaxInt32 },
		"expired":   func(req *dialog.Request) { req.ExpiresAt = now.Add(-time.Minute) },
		"timed out": nil,
	} {
		t.Run(name, func(t *testing.T) {
			base, bound := launchedSeat(t)
			if err := binding.WriteNamed(bound); err != nil {
				t.Fatal(err)
			}
			dir, err := dialog.DirFor(bound.Name)
			if err != nil {
				t.Fatal(err)
			}
			denied := dialog.Request{ID: dialog.NewID(), Harness: "claude", Session: "s-1", Kind: dialog.HistoryKindPermission, Tool: "Bash", Text: "run ls",
				OpenedAt: now.Add(-10 * time.Minute), PID: os.Getpid(),
				Options: []dialog.Option{{N: 1, Label: "Allow once", Value: "allow", Scope: dialog.ScopeOnce}, {N: 2, Label: "Deny", Deny: true, Scope: dialog.ScopeOnce}}}
			if err := dialog.Open(dir, denied); err != nil {
				t.Fatal(err)
			}
			model := launchedSeatModel(base, nil, now)
			if err := dialogCards(t.Context(), &model, now); err != nil {
				t.Fatal(err)
			}
			selected, ok := board.SelectDialog(model, "agent-dialog/"+denied.ID)
			if !ok {
				t.Fatalf("items = %+v; want a Deny card", model.Inbox.Items)
			}
			if err := dialog.WriteBoardAnswer(dir, selected.Digest, dialog.Answer{ID: denied.ID, Option: 2}, now); err != nil {
				t.Fatal(err)
			}
			waiting := denied
			waiting.ID, waiting.OpenedAt = dialog.NewID(), denied.OpenedAt.Add(time.Second)
			if end != nil {
				end(&waiting)
			}
			if err := dialog.Open(dir, waiting); err != nil {
				t.Fatal(err)
			}
			if end == nil {
				if _, err := dialog.Resolve(dir, dialog.Resolved{ID: waiting.ID, Outcome: dialog.OutcomeExpired, By: dialog.ByTimeout, At: now}); err != nil {
					t.Fatal(err)
				}
			}
			model = launchedSeatModel(base, &board.RosterDialog{State: "open", What: "Bash", OpenedAt: waiting.OpenedAt.Format(time.RFC3339)}, now)
			if err := dialogCards(t.Context(), &model, now); err != nil {
				t.Fatal(err)
			}
			if len(model.Inbox.Items) != 1 || model.Inbox.Items[0].ID != "dialog/sess/alice" {
				t.Fatalf("items = %+v; want the seat's prompt card", model.Inbox.Items)
			}
		})
	}
}
