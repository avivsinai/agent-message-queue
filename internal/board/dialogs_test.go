package board

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

func openBoardDialog(t *testing.T, dir string, req dialog.Request) {
	t.Helper()
	for _, sub := range []string{"requests", "answers", "resolved"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if req.ID == "" {
		req.ID = dialog.NewID()
	}
	if err := dialog.Open(dir, req); err != nil {
		t.Fatal(err)
	}
}

// Dialog reader review: one corrupt dialog stays terminal-only without hiding a good sibling.
func TestOpenDialogsKeepsGoodSiblingWhenOneRequestIsCorrupt(t *testing.T) {
	for _, corruption := range []string{"request", "answer", "resolution"} {
		t.Run(corruption, func(t *testing.T) {
			dir := t.TempDir()
			now := time.Now().UTC()
			badID, goodID := dialog.NewID(), dialog.NewID()
			openBoardDialog(t, dir, dialog.Request{ID: goodID, Kind: dialog.HistoryKindQuestion, Text: "Choose one", OpenedAt: now,
				Options: []dialog.Option{{N: 1, Label: "One"}, {N: 2, Label: "Two"}}})
			switch corruption {
			case "request":
				if err := os.WriteFile(filepath.Join(dir, "requests", badID+".json"), []byte("{"), 0o600); err != nil {
					t.Fatal(err)
				}
			default:
				openBoardDialog(t, dir, dialog.Request{ID: badID, Kind: dialog.HistoryKindQuestion, OpenedAt: now})
				sub := map[string]string{"answer": "answers", "resolution": "resolved"}[corruption]
				if err := os.WriteFile(filepath.Join(dir, sub, badID+".json"), []byte("not json"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			items, err := OpenDialogs(dir, now)
			if err != nil || len(items) != 2 {
				t.Fatalf("OpenDialogs = %+v, %v; want two items", items, err)
			}
			byID := map[string]DialogItem{}
			for _, item := range items {
				byID[item.ID] = item
			}
			bad, good := byID[badID], byID[goodID]
			if bad.TerminalReason != "answer in terminal" || bad.Digest != "" {
				t.Fatalf("corrupt item = %+v; want fixed terminal reason and no digest", bad)
			}
			if good.TerminalReason != "" || good.Digest == "" || good.Request.ID != goodID {
				t.Fatalf("good item = %+v; want actionable request and digest", good)
			}
		})
	}
}

// Dialog privacy review: DialogItem and its tool input never enter a public model.
func TestAttachDialogsProjectsOnlyMinimalCardFacts(t *testing.T) {
	now := time.Now().UTC()
	question := dialog.Request{ID: dialog.NewID(), Harness: "claude", Kind: dialog.HistoryKindQuestion,
		Text: "Which database?", OpenedAt: now.Add(-10 * time.Minute), PromptID: "p-0123456789abcdef0123456789abcdef",
		Options: []dialog.Option{{N: 1, Label: "Postgres"}, {N: 2, Label: "SQLite"}}}
	model := Model{GeneratedAt: now, Config: DefaultConfig(), Inbox: Inbox{Items: []OwnerItem{{
		ID: "dialog//agent", Kind: "prompt", Title: "old prompt", dialogPromptID: question.PromptID,
	}}}}
	AttachDialogs(&model, []DialogItem{{ID: question.ID, Binding: "private-binding", SeatHandle: "agent", Request: question, Digest: "sha256:private-request-digest"}})
	if len(model.Inbox.Items) != 1 || model.Inbox.Items[0].Title != "Which database?" || model.Inbox.Items[0].From != "agent" || model.Inbox.Items[0].dialog == nil {
		t.Fatalf("dialog cards = %+v; want one actionable question replacing its prompt", model.Inbox.Items)
	}
	encoded, err := json.Marshal(model.Inbox)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"private-binding", "private-request-digest", "dialogPromptID"} {
		if strings.Contains(string(encoded), private) {
			t.Fatalf("Inbox JSON exposed %q: %s", private, encoded)
		}
	}
	var page strings.Builder
	if err := writeLiveHTML(&page, model, "fixture", ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(page.String(), `data-dialog-item="agent-dialog/`+question.ID+`"`) ||
		!strings.Contains(page.String(), `data-dialog-option="SQLite"`) ||
		!strings.Contains(page.String(), `data-dialog-digest="sha256:private-request-digest"`) {
		t.Fatalf("question controls or privacy are wrong: %s", page.String())
	}
}

func TestAttachDialogsPermissionShowsDenyWithoutToolInput(t *testing.T) {
	now := time.Now().UTC()
	req := dialog.Request{ID: dialog.NewID(), Harness: "claude", Kind: dialog.HistoryKindPermission,
		Text: "$ gh pr merge 42 --repo /private/project", OpenedAt: now.Add(-10 * time.Minute),
		Options: []dialog.Option{{N: 1, Label: "Allow this session: Bash(gh pr merge 42)", Scope: dialog.ScopeSession},
			{N: 2, Label: "Deny", Deny: true, Scope: dialog.ScopeOnce}}}
	model := Model{GeneratedAt: now, Config: DefaultConfig()}
	AttachDialogs(&model, []DialogItem{{ID: req.ID, Request: req, Digest: "sha256:private-request-digest"}})
	encoded, err := json.Marshal(model.Inbox)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"gh pr merge", "/private/project", "Allow this session", "private-request-digest"} {
		if strings.Contains(string(encoded), private) {
			t.Fatalf("permission JSON exposed %q: %s", private, encoded)
		}
	}
	var page strings.Builder
	if err := writeLiveHTML(&page, model, "fixture", ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(page.String(), `data-dialog-deny="Deny"`) || strings.Contains(page.String(), `data-dialog-option="Allow`) {
		t.Fatalf("permission controls = %s; want Deny only", page.String())
	}
}

func TestAttachDialogsTerminalReasonIsFixedAndOneWayIsSkipped(t *testing.T) {
	now := time.Now().UTC()
	model := Model{GeneratedAt: now, Config: DefaultConfig()}
	items := []DialogItem{
		{ID: dialog.NewID(), TerminalReason: "parser: /private/request.json: secret request text"},
		{ID: dialog.NewID(), Request: dialog.Request{Kind: dialog.HistoryKindQuestion, ApprovalRequest: "g-0123456789abcdef0123456789abcdef"}},
	}
	AttachDialogs(&model, items)
	AttachDialogs(&model, items)
	if len(model.Inbox.Items) != 1 || model.Inbox.Items[0].NoAnswer != "answer in terminal" || model.Inbox.Items[0].dialog != nil {
		t.Fatalf("terminal/one-way cards = %+v", model.Inbox.Items)
	}
	encoded, _ := json.Marshal(model.Inbox)
	if strings.Contains(string(encoded), "/private") || strings.Contains(string(encoded), "secret request") {
		t.Fatalf("terminal card leaked parser detail: %s", encoded)
	}
}

func TestAttachDialogsTerminalOnlyRequestKeepsBlockingSeatCard(t *testing.T) {
	now := time.Now().UTC()
	model := Model{GeneratedAt: now, Config: DefaultConfig(), Inbox: Inbox{Items: []OwnerItem{{
		ID: "dialog/session/agent", Kind: "prompt", Title: "agent waits on a prompt", Since: now.Add(-10 * time.Minute), Blocking: true,
	}}}}
	item := DialogItem{ID: dialog.NewID(), SeatSession: "session", SeatHandle: "agent", Digest: "sha256:private-request-digest",
		Request: dialog.Request{Kind: "", OpenedAt: now.Add(-10 * time.Minute), Options: []dialog.Option{{N: 1, Label: "Yes"}, {N: 2, Label: "No", Deny: true}}}}
	AttachDialogs(&model, []DialogItem{item})
	if len(model.Inbox.Items) != 1 || model.Inbox.Items[0].Title != "agent waits on a prompt" || !model.Inbox.Items[0].Blocking {
		t.Fatalf("terminal-only dialog replaced the blocking seat card: %+v", model.Inbox.Items)
	}
}

func TestAttachDialogsHonorsDialogWait(t *testing.T) {
	now := time.Now().UTC()
	req := dialog.Request{ID: dialog.NewID(), Harness: "claude", Kind: dialog.HistoryKindQuestion, Text: "Choose", OpenedAt: now.Add(-time.Minute),
		Options: []dialog.Option{{N: 1, Label: "One"}}}
	item := DialogItem{ID: req.ID, SeatHandle: "agent", Request: req, Digest: "sha256:private-request-digest"}
	model := Model{GeneratedAt: now, Config: DefaultConfig(), Inbox: Inbox{Items: []OwnerItem{{ID: "dialog//agent", Kind: "prompt", Title: "existing prompt"}}}}
	AttachDialogs(&model, []DialogItem{item})
	if len(model.Inbox.Items) != 1 || model.Inbox.Items[0].Title != "existing prompt" || model.Inbox.Items[0].dialog != nil {
		t.Fatalf("young dialog replaced the delayed prompt: %+v", model.Inbox.Items)
	}
	item.Request.OpenedAt = now.Add(-10 * time.Minute)
	AttachDialogs(&model, []DialogItem{item})
	if len(model.Inbox.Items) != 1 || model.Inbox.Items[0].dialog == nil || !model.Inbox.Items[0].Blocking {
		t.Fatalf("old dialog did not replace the prompt: %+v", model.Inbox.Items)
	}
}
