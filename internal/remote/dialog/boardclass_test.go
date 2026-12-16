package dialog_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

// These request shapes are the producers' native fixtures: Claude's single
// AskUserQuestion and permission hook, Codex's app-server dialogs, ACP's
// permission options, Pi's gate prompt, and its older untyped mail prompt.
func TestBoardProducerShapesShareCardAndWriterClassification(t *testing.T) {
	allow := dialog.Option{N: 1, Label: "Allow once", Value: "allow", Scope: dialog.ScopeOnce}
	deny := dialog.Option{N: 2, Label: "Deny", Value: "deny", Deny: true, Scope: dialog.ScopeOnce}
	rows := []struct {
		name  string
		req   dialog.Request
		class string
	}{
		{name: "claude question", class: "question", req: dialog.Request{Harness: "claude", Kind: dialog.HistoryKindQuestion, Text: "Which database?", FreeText: true, QuestionCount: 1,
			Options: []dialog.Option{{N: 1, Label: "Postgres", Value: "Postgres"}, {N: 2, Label: "SQLite", Value: "SQLite"}}}},
		{name: "claude permission", class: "deny", req: dialog.Request{Harness: "claude", Kind: dialog.HistoryKindPermission, Tool: "Bash", Text: "run ls", Options: []dialog.Option{allow, deny}}},
		{name: "codex question", class: "question", req: dialog.Request{Harness: "codex", Kind: dialog.HistoryKindQuestion, Tool: "request_user_input", Text: "Branch: Which branch?", FreeText: true, QuestionCount: 1}},
		{name: "codex mcp form", class: "terminal", req: dialog.Request{Harness: "codex", Kind: dialog.HistoryKindQuestion, Tool: "mcp_elicitation", Text: "MCP server db asks: Log in\nform: private schema", FreeText: true,
			Options: []dialog.Option{{N: 1, Label: "Accept", Scope: dialog.ScopeOnce}, {N: 2, Label: "Decline", Deny: true, Scope: dialog.ScopeOnce}, {N: 3, Label: "Cancel"}}}},
		{name: "codex multi question", class: "terminal", req: dialog.Request{Harness: "codex", Kind: dialog.HistoryKindQuestion, Tool: "request_user_input", Text: "First question\nSecond question\nReply with one line per question, in order.", FreeText: true, QuestionCount: 2}},
		{name: "codex long multi question", class: "terminal", req: dialog.Request{Harness: "codex", Kind: dialog.HistoryKindQuestion, Tool: "request_user_input", Text: strings.Repeat("q", 65<<10), FreeText: true, QuestionCount: 2}},
		{name: "claude multi question", class: "terminal", req: dialog.Request{Harness: "claude", Kind: dialog.HistoryKindQuestion, Text: "First?\nSecond?", FreeText: false, QuestionCount: 2}},
		{name: "claude multiselect", class: "terminal", req: dialog.Request{Harness: "claude", Kind: dialog.HistoryKindQuestion, Text: "Many?\n(more than one choice)", FreeText: false, QuestionCount: 1}},
		{name: "claude cut question", class: "terminal", req: dialog.Request{Harness: "claude", Kind: dialog.HistoryKindQuestion, Text: strings.Repeat("q", 4000) + "drop the users table?", FreeText: true, QuestionCount: 1, Truncated: true}},
		{name: "codex cut question", class: "terminal", req: dialog.Request{Harness: "codex", Kind: dialog.HistoryKindQuestion, Tool: "request_user_input", Text: strings.Repeat("q", 65<<10), FreeText: true, QuestionCount: 1, Truncated: true}},
		{name: "missing question count", class: "terminal", req: dialog.Request{Harness: "claude", Kind: dialog.HistoryKindQuestion, Text: "Single?", FreeText: true}},
		{name: "codex cancel without decline", class: "terminal", req: dialog.Request{Harness: "codex", Kind: dialog.HistoryKindPermission, Tool: "exec", Text: "$ ls", Options: []dialog.Option{allow, {N: 2, Label: "Cancel turn", Value: "cancel", Deny: true}}}},
		{name: "acp reject once", class: "deny", req: dialog.Request{Harness: "acp", Kind: dialog.HistoryKindPermission, Text: "private tool body", Tool: "private call title", Options: []dialog.Option{allow, {N: 2, Label: "private reject label", Deny: true, Scope: dialog.ScopeOnce}}}},
		{name: "acp reject always", class: "terminal", req: dialog.Request{Harness: "acp", Kind: dialog.HistoryKindPermission, Text: "build", Tool: "build", Options: []dialog.Option{allow, {N: 2, Label: "Reject always", Deny: true, Scope: dialog.ScopeAlways}}}},
		{name: "acp cancel", class: "terminal", req: dialog.Request{Harness: "acp", Kind: dialog.HistoryKindPermission, Text: "build", Tool: "build", Options: []dialog.Option{allow, {N: 2, Label: "Cancel"}}}},
		{name: "pi prompt id gate", class: "terminal", req: dialog.Request{Harness: "pi", Kind: dialog.HistoryKindPermission, Text: "allow this?", PromptID: "p-0123456789abcdef0123456789abcdef", Options: []dialog.Option{{N: 1, Label: "Allow"}, {N: 2, Label: "Deny", Deny: true}}}},
		{name: "mail prompt", class: "terminal", req: dialog.Request{Harness: "pi", Text: "continue?", Options: []dialog.Option{{N: 1, Label: "Yes"}, {N: 2, Label: "No", Deny: true}}}},
		{name: "ambiguous display labels", class: "terminal", req: dialog.Request{Harness: "claude", Kind: dialog.HistoryKindQuestion, Text: "Pick", FreeText: true, QuestionCount: 1,
			Options: []dialog.Option{{N: 1, Label: "A\nB"}, {N: 2, Label: "A?B"}}}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			req := row.req
			wantClass := map[string]dialog.BoardAnswerClass{"terminal": dialog.BoardAnswerTerminal, "question": dialog.BoardAnswerQuestion, "deny": dialog.BoardAnswerDeny}[row.class]
			if got := dialog.ClassifyBoardRequest(req); got != wantClass {
				t.Fatalf("ClassifyBoardRequest = %v, want %v", got, wantClass)
			}
			req.ID, req.OpenedAt, req.PID = dialog.NewID(), time.Now().UTC().Add(-time.Hour), os.Getpid()
			dir := t.TempDir()
			openBoardAnswerDialog(t, dir, req)
			raw, err := os.ReadFile(filepath.Join(dir, "requests", req.ID+".json"))
			if err != nil {
				t.Fatal(err)
			}
			model := board.Model{GeneratedAt: time.Now().UTC(), Config: board.DefaultConfig()}
			board.AttachDialogs(&model, []board.DialogItem{{ID: req.ID, Request: req, Digest: dialog.RequestDigest(raw)}})
			selected, answerable := board.SelectDialog(model, "agent-dialog/"+req.ID)
			if want := row.class != "terminal"; answerable != want {
				t.Fatalf("answerable = %v, want %v; card = %+v", answerable, want, model.Inbox.Items)
			}
			if row.class == "deny" {
				card := model.Inbox.Items[0]
				if card.Title != "Permission request" || len(card.Options) != 1 || card.Options[0].Label != "Deny" || strings.Contains(card.Title+card.Options[0].Label, "private") {
					t.Fatalf("permission card exposes producer text: %+v", card)
				}
			}
			answer := dialog.Answer{ID: req.ID}
			switch row.class {
			case "question":
				if len(req.Options) > 0 {
					answer.Option = req.Options[0].N
				} else {
					answer.Text = "main"
				}
			case "deny":
				answer.Option = 2
			default:
				answer.Option = 2
				if req.FreeText && len(req.Options) == 0 {
					answer.Option, answer.Text = 0, "main"
				}
			}
			err = dialog.WriteBoardAnswer(dir, dialog.BoardActionDigest(dialog.RequestDigest(raw), boardBindingForTest(t, dir)), answer, time.Now().UTC())
			if row.class == "terminal" {
				if !errors.Is(err, dialog.ErrBoardApprovalRequired) {
					t.Fatalf("terminal-only write error = %v, want approval required", err)
				}
				if _, statErr := os.Stat(filepath.Join(dir, "answers", req.ID+".json")); !errors.Is(statErr, os.ErrNotExist) {
					t.Fatalf("terminal-only answer file exists or stat failed: %v", statErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("WriteBoardAnswer: %v", err)
			}
			if selected.ID != req.ID {
				t.Fatalf("selected ID = %q, want %q", selected.ID, req.ID)
			}
		})
	}
}

func TestBoardAnswerEnforcesEncodedFileLimit(t *testing.T) {
	req := dialog.Request{ID: dialog.NewID(), Harness: "claude", Kind: dialog.HistoryKindQuestion, Text: "Why?", FreeText: true, QuestionCount: 1, OpenedAt: time.Now().UTC(), PID: os.Getpid()}
	dir := t.TempDir()
	openBoardAnswerDialog(t, dir, req)
	raw, err := os.ReadFile(filepath.Join(dir, "requests", req.ID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	err = dialog.WriteBoardAnswer(dir, dialog.BoardActionDigest(dialog.RequestDigest(raw), boardBindingForTest(t, dir)), dialog.Answer{ID: req.ID, Text: strings.Repeat("<", 44000)}, time.Now().UTC())
	if !errors.Is(err, dialog.ErrBoardNoSuchChoice) {
		t.Fatalf("escaped answer error = %v, want invalid choice", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "answers", req.ID+".json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("oversize answer file exists or stat failed: %v", err)
	}
}
