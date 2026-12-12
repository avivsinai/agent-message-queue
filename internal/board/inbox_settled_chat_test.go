package board

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func TestStoreInboxPublishesOnlySettledInChatState(t *testing.T) {
	store, project := acquisitionTestStore(t)
	question := thread.Entry{ID: "question", Thread: "p2p/lead__user", From: "lead", To: []string{reservedHuman},
		Kind: format.KindQuestion, Subject: "Which path?", Created: requestNow.Add(-3 * time.Hour).Format(time.RFC3339Nano)}
	chat := thread.Entry{ID: "chat", Thread: "terminal-chat", From: reservedHuman, To: []string{"lead"},
		Kind: format.KindStatus, Subject: "Path", Body: "Use the existing path.", Created: requestNow.Add(-2 * time.Hour).Format(time.RFC3339Nano)}
	settlement := thread.Entry{ID: "settlement", Thread: question.Thread, From: reservedHuman, To: []string{reservedHuman},
		Kind: format.KindDecision, Priority: format.PriorityLow, Notify: format.NotifyPassive, Labels: []string{thread.SettledThrough},
		Refs: []string{question.ID}, Body: "Owner settled in chat: private owner reason", Created: requestNow.Add(-time.Hour).Format(time.RFC3339Nano),
		Context: map[string]any{thread.SettledForContextKey: "lead", "settlement_reason": "private owner reason", thread.SettledInChat: chat.ID}}
	acquisition := Acquisition{ProjectID: project, Input: Input{Dir: store.BaseRoot}}
	for _, entry := range []thread.Entry{question, chat, settlement} {
		raw, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		message := MessageFromEntry(store.BaseRoot, store.BaseRoot, "", entry, evidenceDigest(raw))
		message.Copies = []MessageCopy{{Root: store.BaseRoot, Agents: append([]string{entry.From}, entry.To...)}}
		acquisition.Messages = append(acquisition.Messages, message)
		acquisition.Evidence = append(acquisition.Evidence, raw)
	}
	if err := store.Commit(t.Context(), acquisition); err != nil {
		t.Fatal(err)
	}
	state, err := store.ReadView(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	model := state.ProjectFresh(DefaultConfig(), requestNow, "test", Freshness{})
	if _, err := SelectView(t.Context(), "inbox", state, &model, true); err != nil {
		t.Fatal(err)
	}
	if len(model.Inbox.Answered) != 1 {
		t.Fatalf("answered rows = %+v", model.Inbox.Answered)
	}
	row := model.Inbox.Answered[0]
	if row.Answer != "settled in chat" {
		t.Fatalf("public answer = %q", row.Answer)
	}
	raw, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "private owner reason") {
		t.Fatalf("public row leaked settlement reason: %s", raw)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	wantKeys := []string{"answer", "answered_at", "from", "id", "read", "title"}
	if got := slices.Sorted(maps.Keys(fields)); !slices.Equal(got, wantKeys) {
		t.Fatalf("public answered keys = %v, want %v", got, wantKeys)
	}
}
