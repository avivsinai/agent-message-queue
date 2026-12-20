package board

import (
	"context"
	"encoding/json"
	"fmt"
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
			openBoardDialog(t, dir, dialog.Request{ID: goodID, Harness: "claude", Kind: dialog.HistoryKindQuestion, Text: "Choose one", OpenedAt: now, FreeText: true, QuestionCount: 1,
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
		Text: "Which database?", OpenedAt: now.Add(-10 * time.Minute), PromptID: "p-0123456789abcdef0123456789abcdef", FreeText: true, QuestionCount: 1,
		Options: []dialog.Option{{N: 1, Label: "Postgres"}, {N: 2, Label: "SQLite"}}}
	model := Model{GeneratedAt: now, Config: DefaultConfig(), Inbox: Inbox{Items: []OwnerItem{{
		ID: "dialog//agent", Kind: "prompt", Title: "old prompt", dialogPromptID: question.PromptID,
	}}}}
	route := dialog.BoardBinding{RootID: "private-root-id", Target: "private-target", Incarnation: "private-incarnation"}
	AttachDialogs(&model, []DialogItem{{ID: question.ID, Binding: "private-binding", Route: route, SeatHandle: "agent", Request: question, Digest: "sha256:private-request-digest"}})
	if len(model.Inbox.Items) != 1 || model.Inbox.Items[0].Title != "Which database?" || model.Inbox.Items[0].From != "agent" || model.Inbox.Items[0].dialog == nil || model.Inbox.Items[0].NoAnswer != "" {
		t.Fatalf("dialog cards = %+v; want one actionable question replacing its prompt", model.Inbox.Items)
	}
	encoded, err := json.Marshal(model.Inbox)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"private-binding", "private-request-digest", "private-root-id", "private-target", "private-incarnation", "dialogPromptID"} {
		if strings.Contains(string(encoded), private) {
			t.Fatalf("Inbox JSON exposed %q: %s", private, encoded)
		}
	}
	var page strings.Builder
	if err := writeLiveHTML(&page, model, "fixture", ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(page.String(), `data-dialog-item="agent-dialog/`+question.ID+`"`) ||
		!strings.Contains(page.String(), `data-dialog-option="2"`) ||
		!strings.Contains(page.String(), `data-dialog-digest="`+dialog.BoardActionDigest("sha256:private-request-digest", route)+`"`) ||
		strings.Contains(page.String(), "private-request-digest") || strings.Contains(page.String(), "private-root-id") || strings.Contains(page.String(), "private-target") || strings.Contains(page.String(), "private-incarnation") {
		t.Fatalf("question controls or privacy are wrong: %s", page.String())
	}
}

func TestAttachDialogsQuestionShowsFullText(t *testing.T) {
	now := time.Now().UTC()
	ending := "drop the users table?"
	req := dialog.Request{ID: dialog.NewID(), Harness: "claude", Kind: dialog.HistoryKindQuestion,
		Text: strings.Repeat("a", 340) + ending, OpenedAt: now.Add(-10 * time.Minute), FreeText: true, QuestionCount: 1,
		Options: []dialog.Option{{N: 1, Label: "Yes"}, {N: 2, Label: "No"}}}
	model := Model{GeneratedAt: now, Config: DefaultConfig()}
	AttachDialogs(&model, []DialogItem{{ID: req.ID, Request: req, Digest: "sha256:private-request-digest"}})
	var page strings.Builder
	if err := writeLiveHTML(&page, model, "fixture", ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(page.String(), ending) {
		t.Fatalf("page hid the end of the question: %s", page.String())
	}
}

func TestAttachDialogsPermissionShowsDenyWithoutToolInput(t *testing.T) {
	now := time.Now().UTC()
	req := dialog.Request{ID: dialog.NewID(), Harness: "claude", Kind: dialog.HistoryKindPermission,
		Text: "$ gh pr merge 42 --repo /private/project", OpenedAt: now.Add(-10 * time.Minute), Tool: "Bash",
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
	if !strings.Contains(page.String(), `data-dialog-deny="2"`) || strings.Contains(page.String(), `data-dialog-option="Allow`) {
		t.Fatalf("permission controls = %s; want Deny only", page.String())
	}
}

func TestAttachDialogsGatedPermissionShowsSignedAllow(t *testing.T) {
	// The signed card shows all real multiline hook text without clipping.
	now := time.Now().UTC()
	requestID := "g-0123456789abcdef0123456789abcdef"
	requestText, complete := dialog.BashPermissionText("/repo", json.RawMessage(`{"command":"printf `+strings.Repeat("x", 300)+`","description":"run checks"}`))
	if !complete {
		t.Fatal("real Bash renderer did not mark the request complete")
	}
	req := dialog.Request{ID: dialog.NewID(), Harness: "claude", Kind: dialog.HistoryKindPermission,
		Text: requestText, OpenedAt: now.Add(-10 * time.Minute), Tool: "Bash", Complete: complete,
		ApprovalRequest: requestID, ToolCallID: "tool-call-one",
		Options: []dialog.Option{{N: 1, Label: "Allow once", Value: "allow", Scope: dialog.ScopeOnce},
			{N: 3, Label: "Deny", Deny: true, Scope: dialog.ScopeOnce}}}
	route := dialog.BoardBinding{RootID: "private-root-id", Target: "private-target", Incarnation: "private-incarnation"}
	model := Model{GeneratedAt: now, Config: DefaultConfig(), ToolApprovals: &ToolApprovals{Records: []ToolApproval{{
		ID: requestID, toolCallID: "tool-call-one", Status: "pending", requestedChannel: "terminal",
		Route: &ToolApprovalRoute{RootID: "root-one"},
	}}}}
	AttachDialogs(&model, []DialogItem{{ID: req.ID, Binding: "private-binding", Route: route, Request: req, Digest: "sha256:private-request-digest"}})
	selected, ok := SelectDialog(model, "agent-dialog/"+req.ID)
	if !ok || selected.ApprovalOption != "1" || selected.ApprovalLabel != "Allow once" || selected.ApprovalRoute == nil {
		t.Fatalf("signed route = %+v, %t", selected, ok)
	}
	var page strings.Builder
	if err := writeLiveHTML(&page, model, "fixture", ""); err != nil {
		t.Fatal(err)
	}
	text := page.String()
	if !strings.Contains(text, `data-dialog-signoff="true"`) || !strings.Contains(text, `data-dialog-option="1"`) ||
		!strings.Contains(text, `data-dialog-deny="3"`) || !strings.Contains(text, dialog.BoardActionDigest("sha256:private-request-digest", route)) {
		t.Fatalf("signed dialog controls = %s", text)
	}
	if !strings.Contains(text, "Tool: <code>Bash</code>") || !strings.Contains(text, `<pre class="order-body">`+requestText+"</pre>") {
		t.Fatalf("signed card does not show the exact request: %s", text)
	}
	encoded, err := json.Marshal(model.Inbox)
	if err != nil {
		t.Fatal(err)
	}
	var publicPage strings.Builder
	if err := WriteLiveHTML(&publicPage, model); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), req.Text) || strings.Contains(publicPage.String(), req.Text) {
		t.Fatal("request text escaped the write-token display path")
	}
}

func TestAttachDialogsIncompleteGatedPermissionKeepsAllowInTerminal(t *testing.T) {
	now := time.Now().UTC()
	requestID := "g-0123456789abcdef0123456789abcdef"
	req := dialog.Request{ID: dialog.NewID(), Harness: "claude", Kind: dialog.HistoryKindPermission,
		Text: "incomplete tool input", OpenedAt: now.Add(-10 * time.Minute), Tool: "Edit", Complete: false,
		ApprovalRequest: requestID, ToolCallID: "tool-call-one",
		Options: []dialog.Option{{N: 1, Label: "Allow once", Value: "allow", Scope: dialog.ScopeOnce},
			{N: 3, Label: "Deny", Deny: true, Scope: dialog.ScopeOnce}}}
	model := Model{GeneratedAt: now, Config: DefaultConfig(), ToolApprovals: &ToolApprovals{Records: []ToolApproval{{
		ID: requestID, toolCallID: "tool-call-one", Status: "pending", requestedChannel: "terminal", Route: &ToolApprovalRoute{RootID: "root-one"},
	}}}}
	AttachDialogs(&model, []DialogItem{{ID: req.ID, Request: req, Digest: "sha256:private-request-digest"}})
	selected, ok := SelectDialog(model, "agent-dialog/"+req.ID)
	if ok && selected.ApprovalOption != "" {
		t.Fatalf("incomplete request has signed Allow: %+v", selected)
	}
	var page strings.Builder
	if err := writeLiveHTML(&page, model, "fixture", ""); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(page.String(), `data-dialog-signoff="true"`) || !strings.Contains(page.String(), `data-dialog-deny="3"`) {
		t.Fatalf("incomplete request controls = %s; want Deny only", page.String())
	}
}

func TestAttachDialogsInvisibleGatedTextKeepsAllowInTerminal(t *testing.T) {
	// Invisible bytes are not eligible for signed approval.
	for _, invisible := range []string{"\u200d", "\u00ad"} {
		t.Run(fmt.Sprintf("U+%04X", []rune(invisible)[0]), func(t *testing.T) {
			now := time.Now().UTC()
			requestID := "g-0123456789abcdef0123456789abcdef"
			req := dialog.Request{ID: dialog.NewID(), Harness: "claude", Kind: dialog.HistoryKindPermission,
				Text: "$ printf 'left" + invisible + "right'\nin /repo", OpenedAt: now.Add(-10 * time.Minute), Tool: "Bash", Complete: true,
				ApprovalRequest: requestID, ToolCallID: "tool-call-one",
				Options: []dialog.Option{{N: 1, Label: "Allow once", Value: "allow", Scope: dialog.ScopeOnce},
					{N: 3, Label: "Deny", Deny: true, Scope: dialog.ScopeOnce}}}
			model := Model{GeneratedAt: now, Config: DefaultConfig(), ToolApprovals: &ToolApprovals{Records: []ToolApproval{{
				ID: requestID, toolCallID: "tool-call-one", Status: "pending", requestedChannel: "terminal", Route: &ToolApprovalRoute{RootID: "root-one"},
			}}}}
			AttachDialogs(&model, []DialogItem{{ID: req.ID, Request: req, Digest: "sha256:private-request-digest"}})
			selected, ok := SelectDialog(model, "agent-dialog/"+req.ID)
			if ok && selected.ApprovalOption != "" {
				t.Fatalf("invisible request has signed Allow: %+v", selected)
			}
			var page strings.Builder
			if err := writeLiveHTML(&page, model, "fixture", ""); err != nil {
				t.Fatal(err)
			}
			text := page.String()
			if strings.Contains(text, `data-dialog-signoff="true"`) || !strings.Contains(text, `data-dialog-deny="3"`) || !strings.Contains(text, "Answer in the terminal") {
				t.Fatalf("invisible request controls = %s; want Deny and terminal reason", text)
			}
		})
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
	if len(model.Inbox.Items) != 2 {
		t.Fatalf("empty prompt IDs were deduped: %+v", model.Inbox.Items)
	}
	var blockingSeat bool
	for _, card := range model.Inbox.Items {
		blockingSeat = blockingSeat || card.ID == "dialog/session/agent" && card.Blocking
	}
	if !blockingSeat {
		t.Fatalf("terminal-only dialog replaced the blocking seat card: %+v", model.Inbox.Items)
	}
}

func TestLiveDialogOverlayDoesNotMutateCachedBase(t *testing.T) {
	now := time.Now().UTC()
	req := dialog.Request{ID: dialog.NewID(), Harness: "claude", Kind: dialog.HistoryKindQuestion, Text: "Choose", FreeText: true, QuestionCount: 1, OpenedAt: now.Add(-10 * time.Minute),
		Options: []dialog.Option{{N: 1, Label: "One"}}}
	open := true
	base := Model{Generation: 1, GeneratedAt: now, PublishedAt: now, Config: DefaultConfig(), Inbox: Inbox{Items: []OwnerItem{
		{ID: "dialog/session/agent", Kind: "prompt", Title: "agent waits on a prompt", Blocking: true},
		{ID: "unrelated", Kind: "todo", Title: "keep this row"},
	}}}
	live := &Live{Ctx: t.Context(), Now: func() time.Time { return now }, Logf: func(string, ...any) {},
		Load:  func() (FileConfig, []string) { return DefaultFileConfig(), nil },
		Build: func(context.Context, FileConfig, bool) Model { return base },
		Dialogs: func(_ context.Context, model *Model, _ time.Time) error {
			if !open {
				AttachDialogs(model, nil)
				FoldDialogOverlayRevision(model)
				return nil
			}
			AttachDialogs(model, []DialogItem{{ID: req.ID, SeatSession: "session", SeatHandle: "agent", Request: req, Digest: "sha256:digest"}})
			FoldDialogOverlayRevision(model)
			return nil
		}}
	for request := 0; request < 2; request++ {
		live.Refresh(t.Context(), false)
		if len(base.Inbox.Items) != 2 || base.Inbox.Items[0].Title != "agent waits on a prompt" || base.Inbox.Items[1].Title != "keep this row" {
			t.Fatalf("request %d mutated cached base: %+v", request+1, base.Inbox.Items)
		}
		if live.model.Inbox.Items[0].NoAnswer != "" {
			t.Fatalf("answerable card retained terminal-only note: %+v", live.model.Inbox.Items[0])
		}
	}
	openRevision := live.model.OverlayRevision
	open = false
	live.Refresh(t.Context(), false)
	if openRevision == "" || live.model.OverlayRevision == openRevision {
		t.Fatalf("closed dialog did not change overlay revision: %q -> %q", openRevision, live.model.OverlayRevision)
	}
	pane, err := PaneJSON(live.model)
	if err != nil || !strings.Contains(string(pane), `"overlay_revision":"`+live.model.OverlayRevision+`"`) {
		t.Fatalf("pane did not carry dialog overlay revision: %s, %v", pane, err)
	}
}

func TestLiveDialogSignoffUnavailableAfterOverlays(t *testing.T) {
	// Post-merge audit of #2769: overlays attach signed Allow after Build.
	now := time.Now().UTC()
	requestID := "g-0123456789abcdef0123456789abcdef"
	requestText, complete := dialog.BashPermissionText("/repo", json.RawMessage(`{"command":"make test","description":"run checks"}`))
	req := dialog.Request{ID: dialog.NewID(), Harness: "claude", Kind: dialog.HistoryKindPermission,
		Text: requestText, OpenedAt: now.Add(-10 * time.Minute), Tool: "Bash", Complete: complete,
		ApprovalRequest: requestID, ToolCallID: "tool-call-one",
		Options: []dialog.Option{{N: 1, Label: "Allow once", Value: "allow", Scope: dialog.ScopeOnce},
			{N: 3, Label: "Deny", Deny: true, Scope: dialog.ScopeOnce}}}
	base := Model{Generation: 1, GeneratedAt: now, PublishedAt: now, Config: DefaultConfig(), ToolApprovals: &ToolApprovals{Records: []ToolApproval{{
		ID: requestID, toolCallID: "tool-call-one", Status: "pending", requestedChannel: "terminal",
		Route: &ToolApprovalRoute{RootID: "root-one"},
	}}}}
	live := &Live{Ctx: t.Context(), Now: func() time.Time { return now }, Logf: func(string, ...any) {},
		Load:  func() (FileConfig, []string) { return DefaultFileConfig(), nil },
		Build: func(context.Context, FileConfig, bool) Model { return base },
		Dialogs: func(_ context.Context, model *Model, _ time.Time) error {
			AttachDialogs(model, []DialogItem{{ID: req.ID, Request: req, Digest: "sha256:private-request-digest"}})
			FoldDialogOverlayRevision(model)
			return nil
		},
		ApplySignoff: SetSignoffUnavailable, SignoffReason: SignoffIPv4OnlyReason,
		WriteToken: "fixture-write-authority",
	}
	live.Refresh(t.Context(), false)
	text := string(live.page)
	if strings.Contains(text, `data-dialog-signoff="true"`) {
		t.Error("signed Allow survived sign-off unavailability")
	}
	if !strings.Contains(text, `data-dialog-deny="1"`) {
		t.Error("Deny did not survive sign-off unavailability")
	}
}

func TestFoldDialogOverlayRevisionTracksDigestAndNote(t *testing.T) {
	model := Model{OverlayRevision: "owner", Inbox: Inbox{Items: []OwnerItem{{
		ID: "agent-dialog/d-0123456789abcdef0123456789abcdef", NoAnswer: "", dialog: &InboxDialog{Digest: "sha256:one"},
	}}}}
	FoldDialogOverlayRevision(&model)
	first := model.OverlayRevision
	FoldDialogOverlayRevision(&model)
	if model.OverlayRevision != first {
		t.Fatalf("identical fold changed revision: %q -> %q", first, model.OverlayRevision)
	}
	model.Inbox.Items[0].dialog.Digest = "sha256:two"
	FoldDialogOverlayRevision(&model)
	if model.OverlayRevision == first {
		t.Fatal("digest-only change did not advance revision")
	}
	second := model.OverlayRevision
	model.Inbox.Items[0].NoAnswer = DialogTerminalReason
	FoldDialogOverlayRevision(&model)
	if model.OverlayRevision == second {
		t.Fatal("NoAnswer-only change did not advance revision")
	}
}

func TestAttachDialogsKeepsUnmatchedParentPrompt(t *testing.T) {
	now := time.Now().UTC()
	model := Model{GeneratedAt: now, Config: DefaultConfig(), Inbox: Inbox{Items: []OwnerItem{{
		ID: "dialog/parent/agent", Kind: "prompt", Title: "agent waits on a prompt", Blocking: true, dialogPromptID: "p-parent",
	}}}}
	req := dialog.Request{ID: dialog.NewID(), Harness: "claude", Kind: dialog.HistoryKindQuestion, Text: "Subagent question", FreeText: true, QuestionCount: 1,
		OpenedAt: now.Add(-10 * time.Minute), PromptID: "p-child", Options: []dialog.Option{{N: 1, Label: "One"}}}
	AttachDialogs(&model, []DialogItem{{ID: req.ID, SeatSession: "parent", SeatHandle: "agent", Request: req, Digest: "sha256:digest"}})
	if len(model.Inbox.Items) != 2 {
		t.Fatalf("subagent dialog replaced its parent prompt: %+v", model.Inbox.Items)
	}
	var parent bool
	for _, item := range model.Inbox.Items {
		parent = parent || item.ID == "dialog/parent/agent" && item.Blocking
	}
	if !parent {
		t.Fatalf("parent prompt missing: %+v", model.Inbox.Items)
	}
}

func TestAttachDialogsDedupesOnlyExactScopedPrompt(t *testing.T) {
	now := time.Now().UTC()
	question := func(id, prompt string) DialogItem {
		req := dialog.Request{ID: dialog.NewID(), Harness: "claude", Kind: dialog.HistoryKindQuestion, Text: id, FreeText: true, QuestionCount: 1,
			OpenedAt: now.Add(-10 * time.Minute), PromptID: prompt, Options: []dialog.Option{{N: 1, Label: "One"}}}
		return DialogItem{ID: req.ID, SeatSession: "scope", SeatHandle: "agent", Request: req, Digest: "sha256:digest"}
	}
	terminal := func(id, prompt string) DialogItem {
		item := question(id, prompt)
		item.Request.Kind = ""
		return item
	}
	seat := func(session, prompt string) OwnerItem {
		return OwnerItem{ID: "dialog/" + session + "/agent", Kind: "prompt", Title: "terminal " + session, Blocking: true, dialogPromptID: prompt}
	}
	t.Run("different prompt IDs on one seat", func(t *testing.T) {
		model := Model{GeneratedAt: now, Config: DefaultConfig(), Inbox: Inbox{Items: []OwnerItem{seat("scope", "p-one")}}}
		AttachDialogs(&model, []DialogItem{terminal("terminal", "p-one"), question("question", "p-two")})
		if len(model.Inbox.Items) != 2 {
			t.Fatalf("different prompt IDs were deduped: %+v", model.Inbox.Items)
		}
	})
	t.Run("missing prompt ID keeps both", func(t *testing.T) {
		model := Model{GeneratedAt: now, Config: DefaultConfig(), Inbox: Inbox{Items: []OwnerItem{seat("scope", "p-one")}}}
		AttachDialogs(&model, []DialogItem{terminal("terminal", ""), question("question", "p-one")})
		if len(model.Inbox.Items) != 2 {
			t.Fatalf("missing prompt ID hid a card: %+v", model.Inbox.Items)
		}
	})
	t.Run("same prompt ID on two seats", func(t *testing.T) {
		model := Model{GeneratedAt: now, Config: DefaultConfig(), Inbox: Inbox{Items: []OwnerItem{seat("one", "p-same"), seat("two", "p-same")}}}
		first := terminal("terminal", "p-same")
		first.SeatSession = "one"
		second := question("question", "p-same")
		second.SeatSession = "two"
		AttachDialogs(&model, []DialogItem{first, second})
		if len(model.Inbox.Items) != 2 {
			t.Fatalf("same prompt ID on different seats was deduped: %+v", model.Inbox.Items)
		}
		var terminalKept, answerable bool
		for _, item := range model.Inbox.Items {
			terminalKept = terminalKept || item.ID == "dialog/one/agent"
			answerable = answerable || item.dialog != nil
		}
		if !terminalKept || !answerable {
			t.Fatalf("scoped prompts missing: %+v", model.Inbox.Items)
		}
	})
}

func TestAttachDialogsShowsSessionForRepeatedHandles(t *testing.T) {
	now := time.Now().UTC()
	model := Model{GeneratedAt: now, Config: DefaultConfig()}
	var items []DialogItem
	for _, session := range []string{"one", "two"} {
		req := dialog.Request{ID: dialog.NewID(), Harness: "claude", Kind: dialog.HistoryKindQuestion, Text: "Choose " + session, FreeText: true, QuestionCount: 1,
			OpenedAt: now.Add(-10 * time.Minute), Options: []dialog.Option{{N: 1, Label: "One"}}}
		items = append(items, DialogItem{ID: req.ID, SeatSession: session, SeatHandle: "agent", Request: req, Digest: "sha256:digest"})
	}
	AttachDialogs(&model, items)
	origins := map[string]string{}
	for _, item := range model.Inbox.Items {
		origins[item.Title] = item.From
	}
	for _, session := range []string{"one", "two"} {
		if origins["Choose "+session] != "agent ("+session+")" {
			t.Fatalf("repeated handle origin = %+v; want session qualifier", model.Inbox.Items)
		}
	}
}

func TestAttachDialogsHonorsDialogWait(t *testing.T) {
	now := time.Now().UTC()
	promptID := "11111111-1111-4111-8111-111111111111"
	req := dialog.Request{ID: dialog.NewID(), Harness: "claude", Kind: dialog.HistoryKindQuestion, Text: "Choose", OpenedAt: now.Add(-time.Minute), FreeText: true, QuestionCount: 1, PromptID: promptID,
		Options: []dialog.Option{{N: 1, Label: "One"}}}
	item := DialogItem{ID: req.ID, SeatHandle: "agent", Request: req, Digest: "sha256:private-request-digest"}
	model := Model{GeneratedAt: now, Config: DefaultConfig(), Inbox: Inbox{Items: []OwnerItem{{ID: "dialog//agent", Kind: "prompt", Title: "existing prompt", dialogPromptID: promptID}}}}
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
