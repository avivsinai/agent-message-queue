package cli

import (
	"fmt"
	"sort"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

const (
	wakeDialogGenericHoldReason = "Mail waits behind an unconfirmed harness dialog (age unknown)."
)

func wakeSeatAddress(handle, project, session string) string {
	address := handle + "@" + project
	if session != "" {
		address += ":" + session
	}
	return address
}

// wakeHumanNotice is the notice a person reads for new mail. It is built from
// the messages alone, so the harness input never changes it, and message
// priority alone decides the word urgent.
func wakeHumanNotice(address string, messages []wakeMsgInfo, previewLen int) (title, body string) {
	title = "AMQ: " + address
	urgent := 0
	for _, message := range messages {
		if message.priority == format.PriorityUrgent {
			urgent++
		}
	}
	if len(messages) == 1 {
		subject := messages[0].subject
		if subject == "" {
			subject = "(no subject)"
		}
		label := "Mail"
		if urgent == 1 {
			label = "Urgent mail"
		}
		return title, fmt.Sprintf("%s from %s: %s", label, messages[0].from, truncateSubject(subject, previewLen))
	}
	senderCounts := make(map[string]int)
	for _, message := range messages {
		senderCounts[message.from]++
	}
	senders := make([]string, 0, len(senderCounts))
	for sender := range senderCounts {
		senders = append(senders, sender)
	}
	sort.Strings(senders)
	count := fmt.Sprintf("%d messages", len(messages))
	switch {
	case urgent == len(messages):
		count = fmt.Sprintf("%d urgent messages", len(messages))
	case urgent > 0:
		count = fmt.Sprintf("%d messages, %d urgent", len(messages), urgent)
	}
	return title, count + ": " + strings.Join(buildWakeSenderClauses(senders, senderCounts), ", ")
}

// wakeHumanHeldNotice is the notice a person reads while mail waits behind a
// hold: the number of pending messages and the reason.
func wakeHumanHeldNotice(address string, pending int, reason string) (title, body string) {
	noun := "messages wait."
	if pending == 1 {
		noun = "message waits."
	}
	return "AMQ: " + address, fmt.Sprintf("%d %s %s", pending, noun, reason)
}

// wakeHumanOwnerWaitNotice is the notice a person reads when a seat waits on
// them: the number of new requests the seat asked them.
func wakeHumanOwnerWaitNotice(address string, requests int) (title, body string) {
	noun := "requests wait"
	if requests == 1 {
		noun = "request waits"
	}
	return "AMQ: " + address, fmt.Sprintf("%d %s on you.", requests, noun)
}
