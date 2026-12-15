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
	dir := t.TempDir()
	now := time.Now().UTC()
	badID, goodID := dialog.NewID(), dialog.NewID()
	openBoardDialog(t, dir, dialog.Request{ID: goodID, Kind: dialog.HistoryKindQuestion, Text: "Choose one", OpenedAt: now,
		Options: []dialog.Option{{N: 1, Label: "One"}, {N: 2, Label: "Two"}}})
	if err := os.WriteFile(filepath.Join(dir, "requests", badID+".json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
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
}

// Dialog reader review: corrupt answer/resolution state is never actionable or silently skipped.
func TestOpenDialogsMarksCorruptPhaseTerminalOnly(t *testing.T) {
	for _, sub := range []string{"answers", "resolved"} {
		t.Run(sub, func(t *testing.T) {
			dir := t.TempDir()
			id := dialog.NewID()
			openBoardDialog(t, dir, dialog.Request{ID: id, Kind: dialog.HistoryKindQuestion, OpenedAt: time.Now().UTC()})
			if err := os.WriteFile(filepath.Join(dir, sub, id+".json"), []byte("not json"), 0o600); err != nil {
				t.Fatal(err)
			}
			items, err := OpenDialogs(dir, time.Now().UTC())
			if err != nil || len(items) != 1 || items[0].TerminalReason != "answer in terminal" || items[0].Digest != "" {
				t.Fatalf("OpenDialogs = %+v, %v; want one fixed terminal-only item", items, err)
			}
		})
	}
}

func TestOpenDialogsOmitsAnsweredAndResolvedRequests(t *testing.T) {
	for _, phase := range []string{"answered", "resolved"} {
		t.Run(phase, func(t *testing.T) {
			dir := t.TempDir()
			id := dialog.NewID()
			openBoardDialog(t, dir, dialog.Request{ID: id, OpenedAt: time.Now().UTC()})
			var err error
			if phase == "answered" {
				_, err = dialog.WriteAnswer(dir, dialog.Answer{ID: id, Text: "done", By: dialog.ByBuzz})
			} else {
				_, err = dialog.Resolve(dir, dialog.Resolved{ID: id, Outcome: dialog.OutcomeTerminal, By: dialog.ByTerminal})
			}
			if err != nil {
				t.Fatal(err)
			}
			items, err := OpenDialogs(dir, time.Now().UTC())
			if err != nil || len(items) != 0 {
				t.Fatalf("OpenDialogs = %+v, %v; want no open items", items, err)
			}
		})
	}
}

func TestOpenDialogsReturnsDirectoryReadFailure(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "requests"), []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenDialogs(dir, time.Now().UTC()); err == nil {
		t.Fatal("OpenDialogs accepted an unreadable requests directory")
	}
}

// Dialog privacy review: DialogItem and its tool input never enter a public model.
func TestAttachDialogsProjectsOnlyMinimalCardFacts(t *testing.T) {
	now := time.Now().UTC()
	question := dialog.Request{ID: dialog.NewID(), Harness: "claude", Kind: dialog.HistoryKindQuestion,
		Text: "Which database?", OpenedAt: now, PromptID: "p-0123456789abcdef0123456789abcdef",
		Options: []dialog.Option{{N: 1, Label: "Postgres"}, {N: 2, Label: "SQLite"}}}
	model := Model{GeneratedAt: now, Config: DefaultConfig(), Inbox: Inbox{Items: []OwnerItem{{
		ID: "dialog//agent", Kind: "prompt", Title: "old prompt", dialogPromptID: question.PromptID,
	}}}}
	AttachDialogs(&model, []DialogItem{{ID: question.ID, Binding: "private-binding", SeatHandle: "agent", Request: question, Digest: "sha256:private-request-digest"}})
	if len(model.Inbox.Items) != 1 || model.Inbox.Items[0].Title != "Which database?" || model.Inbox.Items[0].dialog == nil {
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
		Text: "$ gh pr merge 42 --repo /private/project", OpenedAt: now,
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
	AttachDialogs(&model, []DialogItem{
		{ID: dialog.NewID(), TerminalReason: "parser: /private/request.json: secret request text"},
		{ID: dialog.NewID(), Request: dialog.Request{Kind: dialog.HistoryKindQuestion, ApprovalRequest: "g-0123456789abcdef0123456789abcdef"}},
	})
	if len(model.Inbox.Items) != 1 || model.Inbox.Items[0].NoAnswer != "answer in terminal" || model.Inbox.Items[0].dialog != nil {
		t.Fatalf("terminal/one-way cards = %+v", model.Inbox.Items)
	}
	encoded, _ := json.Marshal(model.Inbox)
	if strings.Contains(string(encoded), "/private") || strings.Contains(string(encoded), "secret request") {
		t.Fatalf("terminal card leaked parser detail: %s", encoded)
	}
}
