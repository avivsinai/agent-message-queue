package board

import (
	"sort"
	"time"
)

// InboxBetweenRow is one request between agents. It is never counted as
// owner work: the owner is absent from both the sender and every recipient.
type InboxBetweenRow struct {
	ID         string
	Title      string
	Summary    string
	Kind       string
	From       string
	To         string
	Session    string
	TeamLink   string
	Age        string
	AgeAt      string
	Deadline   string
	DeadlineAt string
	DeadlineIn string
	Overdue    bool
	Status     string
	Read       *Action
	created    string
	key        string
}

// buildInboxBetween partitions requests by exact per-recipient reply evidence.
// Direct replies take precedence over closure. Expiry and unassessed history
// stay unknown rather than claiming closure. Within each
// partition, newest requests come first, with message keys breaking ties.
func buildInboxBetween(requests []Request, now time.Time) (open, replied, closed, unknown []InboxBetweenRow) {
	open, replied, closed, unknown = []InboxBetweenRow{}, []InboxBetweenRow{}, []InboxBetweenRow{}, []InboxBetweenRow{}
	for _, request := range requests {
		message := request.Message
		if message.From == reservedHuman || len(request.Recipients) == 0 {
			continue
		}
		ownerRecipient := false
		for _, recipient := range request.Recipients {
			ownerRecipient = ownerRecipient || recipient.Handle == reservedHuman
		}
		if ownerRecipient {
			continue
		}

		row := InboxBetweenRow{
			ID: message.ID, Title: cleanTitle(message.Subject), Summary: clean(request.Summary),
			Kind: inboxBetweenKind(message.Kind, request.Ruling), From: clean(message.From),
			Session: clean(message.Session), Age: "time unknown", Status: "no reply yet",
			created: message.Created, key: message.Key,
		}
		if row.Title == "" {
			row.Title = "(no subject)"
		}
		row.TeamLink = "#" + teamSessionID(message.Session)
		for _, recipient := range request.Recipients {
			if recipient.Handle != "" {
				if row.To != "" {
					row.To += ", "
				}
				row.To += clean(recipient.Handle)
			}
		}
		if created, ok := messageTime(message); ok {
			row.Age = age(now.Sub(created)) + " ago"
			row.AgeAt = created.UTC().Format(time.RFC3339)
		}
		if !request.ReplyBy.IsZero() {
			row.Deadline = clockWords(request.ReplyBy)
			row.DeadlineAt = request.ReplyBy.UTC().Format(time.RFC3339)
			row.DeadlineIn = deadlineDistance(request.ReplyBy, now)
			row.Overdue = request.ReplyBy.Before(now)
		}

		unknownScope := false
		allReplied := true
		for _, recipient := range request.Recipients {
			unknownScope = unknownScope || !recipient.Scoped
			allReplied = allReplied && len(recipient.DirectReplies) > 0
		}
		if allReplied && !unknownScope {
			row.Status = "replied"
			row.Overdue = false
			replied = append(replied, row)
			continue
		}
		if request.ObligationState == ObligationClosed {
			row.Status = "closed"
			row.Overdue = false
			closed = append(closed, row)
			continue
		}
		unknownState := request.ObligationState == ObligationExpired || !request.Open || unknownScope
		if unknownState {
			row.Status = "reply state unknown"
			if request.ObligationState == ObligationExpired {
				row.Status = "expired"
			}
			row.Overdue = false
			unknown = append(unknown, row)
			continue
		}
		row.Read = request.read
		open = append(open, row)
	}
	for _, rows := range [][]InboxBetweenRow{open, replied, closed, unknown} {
		sort.SliceStable(rows, func(i, j int) bool {
			return askNewer(Message{Created: rows[i].created, Key: rows[i].key}, Message{Created: rows[j].created, Key: rows[j].key})
		})
	}
	return open, replied, closed, unknown
}

func inboxBetweenKind(kind string, ruling bool) string {
	if ruling {
		return "Ruling"
	}
	switch kind {
	case "question":
		return "Question"
	case "review_request":
		return "Review"
	case "todo":
		return "To-do"
	default:
		return kindWord(kind, false)
	}
}
