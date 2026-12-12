package thread

import (
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestValidChatSettlement(t *testing.T) {
	now := time.Now().UTC()
	opener := &Entry{ID: "question", From: "alpha", To: []string{HumanHandle}, Kind: format.KindQuestion,
		RawTime: now, Occurrences: []Occurrence{{Agent: "alpha", Dir: fsq.MailboxOutboxSent}}}
	chat := &Entry{ID: "chat", From: HumanHandle, To: []string{"alpha"}, Kind: format.KindStatus,
		RawTime: now.Add(time.Second), Occurrences: []Occurrence{{Agent: HumanHandle, Dir: fsq.MailboxOutboxSent}}}
	tests := []struct {
		name   string
		mutate func(*Entry, *Entry)
		want   bool
	}{
		{name: "newer owner message", want: true},
		{name: "older owner message", mutate: func(_, msg *Entry) { msg.RawTime = now }, want: false},
		{name: "not a question", mutate: func(op, _ *Entry) { op.Kind = format.KindTodo }, want: false},
		{name: "not owed to owner", mutate: func(op, _ *Entry) { op.To = []string{"beta"} }, want: false},
		{name: "not addressed to requester", mutate: func(_, msg *Entry) { msg.To = []string{"beta"} }, want: false},
		{name: "inbox copy cannot claim owner", mutate: func(_, msg *Entry) {
			msg.Occurrences = []Occurrence{{Agent: "alpha", Dir: fsq.MailboxInboxNew}}
		}, want: false},
		{name: "agent outbox cannot claim owner", mutate: func(_, msg *Entry) {
			msg.Occurrences = []Occurrence{{Agent: "alpha", Dir: fsq.MailboxOutboxSent}}
		}, want: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			op, msg := *opener, *chat
			op.Occurrences, msg.Occurrences = append([]Occurrence(nil), opener.Occurrences...), append([]Occurrence(nil), chat.Occurrences...)
			if test.mutate != nil {
				test.mutate(&op, &msg)
			}
			if got := ValidChatSettlement(&op, &msg); got != test.want {
				t.Fatalf("ValidChatSettlement() = %t, want %t", got, test.want)
			}
		})
	}
}

func TestChatSettlementIDRequiresOwnerMarker(t *testing.T) {
	marker := &Entry{From: HumanHandle, Kind: format.KindDecision, Labels: []string{SettledThrough},
		Context:     map[string]any{SettledForContextKey: "alpha", SettledInChat: "chat"},
		Occurrences: []Occurrence{{Agent: HumanHandle, Dir: fsq.MailboxOutboxSent}}}
	if id, ok := ChatSettlementID(marker); !ok || id != "chat" {
		t.Fatalf("ChatSettlementID() = %q, %t", id, ok)
	}
	marker.Occurrences[0].Agent = "alpha"
	if _, ok := ChatSettlementID(marker); ok {
		t.Fatal("agent-written marker claimed owner chat settlement")
	}
}
