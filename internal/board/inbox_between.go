package board

import (
	"net/url"
	"sort"
	"time"
)

// InboxBetweenRow is one request between agents. It is never counted as
// owner work: the owner is absent from both the sender and every recipient.
type InboxBetweenRow struct {
	ID         string  `json:"id"`
	Title      string  `json:"title"`
	Summary    string  `json:"summary,omitempty"`
	Kind       string  `json:"kind"`
	From       string  `json:"from"`
	To         string  `json:"to"`
	Session    string  `json:"session"`
	TeamLink   string  `json:"team_link,omitempty"`
	Age        string  `json:"age"`
	AgeAt      string  `json:"age_at,omitempty"`
	Deadline   string  `json:"deadline,omitempty"`
	DeadlineAt string  `json:"deadline_at,omitempty"`
	DeadlineIn string  `json:"deadline_in,omitempty"`
	Overdue    bool    `json:"overdue"`
	Status     string  `json:"status"`
	Read       *Action `json:"read,omitempty"`
	created    string
	key        string
}

// BuildInboxBetween partitions requests by exact per-recipient reply evidence.
// Unscoped recipients and unassessed later history stay unknown. Within each
// partition, newest requests come first, with message keys breaking ties.
func BuildInboxBetween(requests []Request, now time.Time) (open, replied, unknown []InboxBetweenRow) {
	open, replied, unknown = []InboxBetweenRow{}, []InboxBetweenRow{}, []InboxBetweenRow{}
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
		if row.Session != "" {
			row.TeamLink = "#teams/" + url.PathEscape(message.Session)
		}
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
			row.DeadlineAt = request.ReplyBy.Format(time.RFC3339)
			row.DeadlineIn = deadlineDistance(request.ReplyBy, now)
			row.Overdue = request.ReplyBy.Before(now)
		}

		state := "open"
		for _, recipient := range request.Recipients {
			switch {
			case !recipient.Scoped || !recipient.LaterAssessed:
				state = "unknown"
			case len(recipient.DirectReplies) == 0 && state != "unknown":
				state = "open"
			}
		}
		if state == "unknown" {
			row.Status = "reply state unknown"
			row.Overdue = false
			unknown = append(unknown, row)
			continue
		}
		allReplied := true
		for _, recipient := range request.Recipients {
			allReplied = allReplied && len(recipient.DirectReplies) > 0
		}
		if allReplied {
			row.Status = "replied"
			row.Overdue = false
			replied = append(replied, row)
			continue
		}
		row.Read = progressReadAction(message)
		open = append(open, row)
	}
	for _, rows := range [][]InboxBetweenRow{open, replied, unknown} {
		sort.SliceStable(rows, func(i, j int) bool {
			return askNewer(Message{Created: rows[i].created, Key: rows[i].key}, Message{Created: rows[j].created, Key: rows[j].key})
		})
	}
	return open, replied, unknown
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
