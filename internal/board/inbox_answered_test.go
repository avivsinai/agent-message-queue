package board

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

func TestInboxShowsQuestionSettledInChat(t *testing.T) {
	question := requestMessage("ask-chat", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "owner", requestNow.Add(-3*time.Hour))
	chat := requestMessage("owner-chat", "status", "terminal-chat", reservedHuman, []string{"lead"}, "owner", requestNow.Add(-2*time.Hour))
	chat.Copies = []MessageCopy{{Root: t.TempDir(), Session: "owner", Agents: []string{reservedHuman, "lead"}}}
	writeOwnerChatFile(t, chat.Copies[0].Root, format.Header{ID: chat.ID, To: chat.To, Thread: chat.Thread, Kind: chat.Kind, Created: chat.Created})
	settlement := recordEnvelope(requestMessage("settle-chat", "decision", question.Thread, reservedHuman, []string{reservedHuman}, "owner", requestNow.Add(-time.Hour), question.ID))
	settlement.Labels = []string{"settled-through"}
	settlement.Context = map[string]any{"settled_for": "lead", "settlement_reason": "answered in the terminal", "settled_in_chat": chat.ID}
	m := requestSnapshot(question, chat, settlement).Project(DefaultConfig(), requestNow, "test")
	if len(m.Inbox.Items) != 0 {
		t.Fatalf("settled question still waits: %+v", m.Inbox.Items)
	}
	if len(m.Inbox.Answered) != 1 {
		t.Fatalf("settled chat rows = %+v", m.Inbox.Answered)
	}
	got := m.Inbox.Answered[0]
	if got.Answer != "settled in chat" || got.Read == nil || !strings.Contains(got.Read.Command, "terminal-chat") {
		t.Fatalf("settled chat = %+v", got)
	}
	text, page := renderFaces(t, m, "inbox")
	for face, out := range map[string]string{"text": text, "html": page} {
		if out = strings.ToLower(out); !strings.Contains(out, "settled in chat") || strings.Contains(out, "not read yet") {
			t.Errorf("%s settled chat rendering:\n%s", face, out)
		}
	}
}

func TestInboxKeepsOwnerAnswersAndTheirReadReceipt(t *testing.T) {
	question := requestMessage("ask", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "owner", requestNow.Add(-3*time.Hour))
	answer := requestMessage("answer", "answer", "p2p/lead__user", reservedHuman, []string{"lead"}, "owner", requestNow.Add(-2*time.Hour), "ask")
	answer.Body = "Take the second option"
	oldQuestion := requestMessage("old-ask", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "owner", requestNow.Add(-30*time.Hour))
	oldAnswer := requestMessage("old-answer", "answer", "p2p/lead__user", reservedHuman, []string{"lead"}, "owner", requestNow.Add(-13*time.Hour), "old-ask")
	state := requestSnapshot(question, answer, oldQuestion, oldAnswer)
	state.AnswerReceipts = map[string]AnswerReceipt{
		"/base#answer": {Asker: "lead", ReadAt: requestNow.Add(-time.Hour)},
	}
	m := state.Project(DefaultConfig(), requestNow, "test")
	if len(m.Inbox.Items) != 0 {
		t.Fatalf("answered questions still wait: %+v", m.Inbox.Items)
	}
	if len(m.Inbox.Answered) != 1 {
		t.Fatalf("answered rows = %+v, want only the last 12 hours", m.Inbox.Answered)
	}
	got := m.Inbox.Answered[0]
	if got.ID != publicMessageKey("/base#answer", testLabelKey) || got.Answer != "Take the second option" || got.ReadBy != "lead" || !got.ReadAt.Equal(requestNow.Add(-time.Hour)) {
		t.Fatalf("answered = %+v", got)
	}
	var page strings.Builder
	if err := WriteHTML(&page, m, ""); err != nil {
		t.Fatal(err)
	}
	html := withoutEmbeddedAssets(page.String())
	rows := regexp.MustCompile(`(?s)<article class="answered-row".*?</article>`).FindAllString(html, -1)
	if len(rows) != 1 {
		t.Fatalf("answered rows on the page = %d, want 1", len(rows))
	}
	// The row says the answer and its read receipt, and opens on the thread:
	// the question and the answer as text, with no terminal command to run.
	for _, want := range []string{"subject ask", "You answered <b>Take the second option</b>", `Read by lead <time datetime="2026-11-01T11:00:00Z">1 h ago</time>`,
		`<details class="item-details row-open"`, `<p class="question-text">body ask</p>`, `<p class="question-text">Take the second option</p>`} {
		if !strings.Contains(rows[0], want) {
			t.Errorf("the answered row lacks %q:\n%s", want, rows[0])
		}
	}
	if visible := regexp.MustCompile(`(?s)<[^>]*>`).ReplaceAllString(rows[0], " "); strings.Contains(visible, "amq ") {
		t.Errorf("the answered row shows a command: %s", visible)
	}
	// Nothing waits: the lead fact says so with the age of the last answer,
	// and Waiting shows the last answers under it.
	if !strings.Contains(html, `<p class="lead"><b>Nothing waits on you.</b> Your last answer was 2 h ago.</p>`) || !strings.Contains(html, `Your last answers <span class="inbox-group-count" data-inbox-rows-count>1</span>`) {
		t.Error("the quiet Inbox lacks its lead fact or the last answers")
	}
	runServedPage(t, page.String(), `
  const part = name => document.querySelectorAll("[data-inbox-panel]").find(p => p.dataset.inboxPanel === name);
  go("#inbox");
  assert.ok(!part("waiting").hidden && !part("answered").hidden, "a quiet Waiting does not show the last answers");
  go("#inbox/between");
  assert.ok(part("waiting").hidden && part("answered").hidden, "the last answers show on another tab");
`)
	var text strings.Builder
	if err := WriteText(&text, m); err != nil {
		t.Fatal(err)
	}
	if out := text.String(); !strings.Contains(out, "Answered · 1 in the last 12h") || strings.Contains(out, "Take the second option") {
		t.Fatalf("default text did not summarize the answered question:\n%s", out)
	}
	text.Reset()
	if err := WriteViewText(&text, m, "inbox"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Answered · last 12h", "Take the second option", "read by lead at 2026-11-01T11:00:00Z"} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("text lacks %q:\n%s", want, text.String())
		}
	}
}
