package board

import (
	"time"

	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// settledInChatItems projects only closures verified by obligation reduction
// and a newer owner message. The settlement is history, never an answer.
func settledInChatItems(s Snapshot, obligations map[string][]*thread.Obligation, now time.Time) []AnsweredItem {
	cutoff := now.Add(-answeredWindow)
	var out []AnsweredItem
	for key, rows := range obligations {
		question := s.messageEnvelope(key)
		for _, ob := range rows {
			if ob.Owner.Handle != reservedHuman || ob.ClosedBy == nil {
				continue
			}
			chatID, ok := thread.ChatSettlementID(ob.ClosedBy)
			if !ok || ob.ClosedBy.RawTime.Before(cutoff) || ob.ClosedBy.RawTime.After(now) {
				continue
			}
			chat, ok := s.Messages[question.Namespace+"#"+chatID]
			if !ok {
				continue
			}
			chatEntry := obligationEntry(chat, "")
			if !thread.ValidChatSettlement(ob.Opener, &chatEntry) {
				continue
			}
			it := AnsweredItem{
				ID: question.Namespace + "#" + ob.ClosedBy.ID, Title: cleanTitle(question.Subject),
				From: question.From, Answer: "settled in chat", AnsweredAt: ob.ClosedBy.RawTime.UTC(), settledInChat: true,
			}
			if it.Title == "" {
				it.Title = "Question settled in chat"
			}
			if actions := messageActions(chat); len(actions) > 0 {
				read := actions[0]
				it.Read = &read
			}
			out = append(out, it)
		}
	}
	return out
}
