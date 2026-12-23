package board

import (
	"slices"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// settledInChatItems projects only closures verified by obligation reduction
// and a newer owner message. The settlement is history, never an answer.
func settledInChatItems(s Snapshot, obligations map[string][]*thread.Obligation, now time.Time, identities projectIdentityCache) []AnsweredItem {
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
			roots := make([]thread.ScanRoot, 0, len(chat.Copies))
			for _, copy := range chat.Copies {
				if slices.Contains(copy.Agents, reservedHuman) {
					roots = append(roots, thread.ScanRoot{Root: copy.Root, Session: copy.Session})
				}
			}
			chatEntry, err := thread.ReadOwnerChatMessage(roots, chatID)
			if err != nil || !thread.ValidChatSettlement(ob.Opener, &chatEntry) {
				continue
			}
			chat.Thread = chatEntry.Thread
			it := AnsweredItem{
				ID: question.Namespace + "#" + ob.ClosedBy.ID, Title: cleanTitle(question.Subject),
				From: question.From, Answer: "settled in chat", AnsweredAt: ob.ClosedBy.RawTime.UTC(), settledInChat: true,
			}
			if it.Title == "" {
				it.Title = "Question settled in chat"
			}
			if actions := messageActionsCached(chat, identities); len(actions) > 0 {
				read := actions[0]
				it.Read = &read
			}
			out = append(out, it)
		}
	}
	return out
}
