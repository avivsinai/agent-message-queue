package cli

import (
	"fmt"
	"sort"
	"strings"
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

// wakeHumanNotice builds human-facing text separately from the harness input.
func wakeHumanNotice(address string, messages []wakeMsgInfo, urgent bool, previewLen int, held string) (title, body string) {
	title = "AMQ: " + address
	if held != "" {
		noun := "messages"
		if len(messages) == 1 {
			noun = "message"
		}
		return title, fmt.Sprintf("%d %s wait. %s", len(messages), noun, held)
	}
	if len(messages) == 1 {
		subject := messages[0].subject
		if subject == "" {
			subject = "(no subject)"
		}
		label := "Mail"
		if urgent {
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
	urgency := ""
	if urgent {
		urgency = "urgent "
	}
	return title, fmt.Sprintf("%d %smessages: %s", len(messages), urgency,
		strings.Join(buildWakeSenderClauses(senders, senderCounts), ", "))
}

func wakeHumanNoticeForDelivery(cfg *wakeConfig, output wakePayload) (title, body string) {
	if output.held == "" && len(output.messages) == 0 {
		return "", ""
	}
	return wakeHumanNotice(cfg.humanAddress, output.messages, output.urgent, cfg.settings.previewLen, output.held)
}
