package board

import (
	"context"
	"fmt"

	"github.com/avivsinai/agent-message-queue/internal/picture"
)

// FillInbox verifies the answers and replies printed by a detailed inbox.
// The compact text face prints only counts. Detailed text bounds decisions,
// while HTML and JSON include the entire window.
func (s Snapshot) FillInbox(inbox *Inbox, bounded bool) error {
	if s.evidence == nil {
		return nil
	}
	if !bounded {
		fillBodies := func(items []OwnerItem) {
			for i := range items {
				item := &items[i]
				if item.bodyKey != "" {
					item.Body, item.BodyCut = ownerQuestionBody(s.verifiedMessage(item.bodyKey).Body)
				}
				for j := range item.Thread {
					if key := item.Thread[j].key; key != "" {
						item.Thread[j].Body, item.Thread[j].BodyCut = ownerQuestionBody(s.verifiedMessage(key).Body)
					}
				}
			}
		}
		fillBodies(inbox.Items)
		if inbox.Older != nil {
			fillBodies(inbox.Older.Owner)
		}
		for _, messages := range [][]OwnerMessage{inbox.messages, inbox.dismissed} {
			for i := range messages {
				message := &messages[i]
				message.Body, message.BodyCut = ownerQuestionBody(s.verifiedMessage(message.bodyKey).Body)
			}
		}
	}
	for i := range inbox.Answered {
		row := &inbox.Answered[i]
		if row.settledInChat || row.journalOnly {
			continue
		}
		answer := s.verifiedMessage(row.ID)
		answer.Body = picture.RedactBody(answer.Body)
		row.Answer = answerText(answer)
		row.answerNote = answeredNote(answer)
		if !bounded {
			if row.bodyKey != "" {
				row.body, row.bodyCut = ownerQuestionBody(s.verifiedMessage(row.bodyKey).Body)
			}
			for j := range row.thread {
				if key := row.thread[j].key; key != "" {
					row.thread[j].Body, row.thread[j].BodyCut = ownerQuestionBody(s.verifiedMessage(key).Body)
				}
			}
		}
	}
	rows := inbox.Decided
	if bounded {
		rows = rows[:min(len(rows), decidedViewLimit)]
	}
	for i := range rows {
		if key := rows[i].replyKey; key != "" {
			rows[i].Replied = firstLine(picture.RedactBody(s.verifiedMessage(key).Body))
		}
	}
	return s.EvidenceError()
}

// FillCard checks every adopted quote against its recorded byte span. A JSON
// card additionally exposes complete attached messages.
func (s Snapshot) FillCard(card *Card, bodies bool) error {
	defer publicMessageCard(card, s.labelKey)
	if s.evidence == nil {
		return nil
	}
	if err := s.CheckQuotes(card.ModelAttachments); err != nil {
		return err
	}
	if bodies {
		for i := range card.Attachments {
			a := &card.Attachments[i]
			a.Message = s.verifiedMessage(a.Message.Key)
			a.Message.Derived = nil
		}
	}
	return s.EvidenceError()
}

// FillModel prepares the complete HTML or JSON publication before rendering.
// The context bounds companion reads. Only JSON includes the full request and
// attachment bodies.
func (s Snapshot) FillModel(ctx context.Context, m *Model, bodies bool) error {
	if bodies && s.evidence != nil {
		if err := s.evidence.preload(s, modelMessageKeys(*m)); err != nil {
			return err
		}
	}
	defer publicMessageReferences(m)
	// Each registered view prepares its publication once. The Inbox keeps
	// its existing evidence verification; Decisions needs this same read.
	// An old snapshot is not an evidence failure: it stays readable as STALE.
	for _, view := range boardViews {
		if view.prepare != nil && !view.selectionOnly {
			if err := view.prepare(ctx, s, m, false); err != nil {
				return err
			}
		}
	}
	// Links are a presentation concern. Resolve them after preparation from
	// the views this publication renders.
	if m.Coders != nil {
		linkCoders(m.Coders, viewsForConfig(m.Config).HasView)
	}
	if s.evidence == nil {
		return nil
	}
	if bodies {
		for _, rows := range [][]Request{m.Requests.Recent, m.Requests.Older, m.Requests.Undated} {
			for i := range rows {
				rows[i].Message = s.verifiedMessage(rows[i].Message.Key)
				rows[i].Message.Derived = nil
			}
		}
	}
	lists := [][]Card{m.Historical, m.Forge}
	for _, col := range m.Columns {
		lists = append(lists, col.Cards)
	}
	for _, cards := range lists {
		for i := range cards {
			if err := s.FillCard(&cards[i], bodies); err != nil {
				return err
			}
		}
	}
	return s.EvidenceError()
}

func modelMessageKeys(m Model) []string {
	keys := make(map[string]bool)
	add := func(key string) { keys[key] = true }
	for _, rows := range [][]Request{m.Requests.Recent, m.Requests.Older, m.Requests.Undated} {
		for _, row := range rows {
			add(row.Message.Key)
		}
	}
	addOwnerBodies := func(items []OwnerItem) {
		for _, item := range items {
			add(item.bodyKey)
			for _, message := range item.Thread {
				add(message.key)
			}
		}
	}
	addOwnerBodies(m.Inbox.Items)
	if m.Inbox.Older != nil {
		addOwnerBodies(m.Inbox.Older.Owner)
	}
	for _, messages := range [][]OwnerMessage{m.Inbox.messages, m.Inbox.dismissed} {
		for _, message := range messages {
			add(message.bodyKey)
		}
	}
	for _, row := range m.Inbox.Decided {
		add(row.replyKey)
	}
	for _, row := range m.Inbox.Answered {
		if !row.journalOnly {
			add(row.ID)
			add(row.bodyKey)
		}
	}
	for _, row := range m.Orders {
		add(row.Key)
	}
	lists := [][]Card{m.Historical, m.Forge}
	for _, col := range m.Columns {
		lists = append(lists, col.Cards)
	}
	for _, cards := range lists {
		for _, card := range cards {
			for _, attachment := range card.ModelAttachments {
				add(attachment.Unit.MessageKey)
			}
			for _, attachment := range card.Attachments {
				add(attachment.Message.Key)
			}
		}
	}
	out := make([]string, 0, len(keys))
	for key := range keys {
		if key != "" {
			out = append(out, key)
		}
	}
	return out
}

// CheckQuotes verifies the adopted spans selected for a card or catalogue row.
func (s Snapshot) CheckQuotes(bindings []ModelAttachment) error {
	for _, binding := range bindings {
		unit := binding.Unit
		body := s.verifiedMessage(unit.MessageKey).Body
		if err := s.EvidenceError(); err != nil {
			return err
		}
		if !unitMatchesBody(unit, body) {
			return fmt.Errorf("model attachment evidence invalid for %s; recovery required", unit.MessageKey)
		}
	}
	return s.EvidenceError()
}
