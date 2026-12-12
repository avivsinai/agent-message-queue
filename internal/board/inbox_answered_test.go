package board

import (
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
		if !strings.Contains(out, "settled in chat") || strings.Contains(out, "delivered, not read yet") {
			t.Errorf("%s settled chat rendering:\n%s", face, out)
		}
	}
}

func TestInboxRejectsChatSettlementWithoutCitedMessage(t *testing.T) {
	question := requestMessage("ask-missing-chat", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "owner", requestNow.Add(-3*time.Hour))
	settlement := recordEnvelope(requestMessage("settle-missing-chat", "decision", question.Thread, reservedHuman, []string{reservedHuman}, "owner", requestNow.Add(-time.Hour), question.ID))
	settlement.Labels = []string{"settled-through"}
	settlement.Context = map[string]any{"settled_for": "lead", "settlement_reason": "answered in the terminal", "settled_in_chat": "missing-chat"}
	m := requestSnapshot(question, settlement).Project(DefaultConfig(), requestNow, "test")
	if len(m.Inbox.Items) != 0 || len(m.Inbox.Answered) != 0 {
		t.Fatalf("unproven chat settlement became public history: %+v", m.Inbox)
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
	if got.ID != publicMessageKey("/base#answer") || got.Answer != "Take the second option" || got.ReadBy != "lead" || !got.ReadAt.Equal(requestNow.Add(-time.Hour)) {
		t.Fatalf("answered = %+v", got)
	}
	var page strings.Builder
	if err := WriteHTML(&page, m, ""); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Answered (last 12h)", "Take the second option", "read by lead", "2026-11-01T11:00:00Z"} {
		if !strings.Contains(page.String(), want) {
			t.Errorf("page lacks %q", want)
		}
	}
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
