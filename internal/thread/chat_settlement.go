package thread

import (
	"slices"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// SettledInChat links an owner withdrawal to the owner's later chat message.
// It is separate from SupersededBy, which links one request to another.
const SettledInChat = "settled_in_chat"

// ValidChatSettlement reports whether ownerMessage can settle opener as an
// owner question answered in chat. Mailbox copies, not the From text alone,
// establish the owner's identity.
func ValidChatSettlement(opener, ownerMessage *Entry) bool {
	if opener == nil || ownerMessage == nil || opener.ID == ownerMessage.ID ||
		opener.Kind != format.KindQuestion || !slices.Contains(opener.To, HumanHandle) ||
		opener.RawTime.IsZero() || !ownerMessage.RawTime.After(opener.RawTime) ||
		len(opener.Occurrences) == 0 || len(ownerMessage.Occurrences) == 0 || ownerMessage.From != HumanHandle {
		return false
	}
	ownerSent := slices.ContainsFunc(ownerMessage.Occurrences, func(copy Occurrence) bool {
		return copy.Agent == HumanHandle && copy.Dir == fsq.MailboxOutboxSent
	})
	return ownerSent && slices.Contains(ownerMessage.To, requesterOf(opener).Handle)
}

// ChatSettlementID returns the owner chat message cited by a valid owner
// withdrawal marker. Other decisions cannot manufacture this display state.
func ChatSettlementID(marker *Entry) (string, bool) {
	if marker == nil || marker.ContextError != "" {
		return "", false
	}
	if _, ok := OwnerWithdrawalFrom(marker); !ok {
		return "", false
	}
	id, ok := marker.Context[SettledInChat].(string)
	if !ok || fsq.ValidateMessageFilename(id+".md") != nil {
		return "", false
	}
	return id, true
}
