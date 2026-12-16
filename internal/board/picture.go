package board

import (
	"maps"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/picture"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// publicPictureView makes a render-only copy. Private snapshots and immutable
// evidence keep the original body and context for upgrade and downgrade reads.
func (s Snapshot) publicPictureView() Snapshot {
	if len(s.Messages) == 0 {
		return s
	}
	var messages map[string]Message
	for key, message := range s.Messages {
		if message.Body == "" && message.Derived != nil && (picture.ContextCount(message.Context) > 0 || strings.Contains(message.Derived.Summary, "[image: ")) && s.evidence != nil {
			message.Body = s.verifiedMessage(key).Body
		}
		originalBody, originalDerived, originalContextLen := message.Body, message.Derived, len(message.Context)
		message.Body = picture.RedactBody(message.Body)
		message.Context = picture.PublicContext(message.Context)
		derived := publicPictureDerived(message)
		unchanged := message.Body == originalBody && len(message.Context) == originalContextLen
		if originalDerived == nil || derived == nil {
			unchanged = unchanged && originalDerived == nil && derived == nil
		} else {
			unchanged = unchanged && originalDerived.Summary == derived.Summary
		}
		if unchanged {
			continue
		}
		if messages == nil {
			messages = maps.Clone(s.Messages)
		}
		message.Derived = derived
		messages[key] = message
	}
	if messages != nil {
		s.Messages = messages
	}
	return s
}

func publicPictureDerived(message Message) *MessageDerived {
	hasPicture := strings.Contains(message.Body, "[picture attached]")
	var original *MessageDerived
	if message.Derived != nil {
		original = message.Derived
		hasPicture = hasPicture || strings.Contains(original.Summary, "[picture attached]") || picture.RedactText(original.Summary) != original.Summary
	}
	if original == nil && !hasPicture {
		return nil
	}
	if original != nil && !hasPicture {
		return original
	}
	var derived *MessageDerived
	if message.Body != "" {
		derived = derivedFromEntry(thread.Entry{Subject: message.Subject, Body: message.Body, Refs: message.Refs})
	} else {
		derived = &MessageDerived{}
		if original != nil {
			*derived = *original
			derived.Summary = picture.RedactText(derived.Summary)
		}
	}
	if hasPicture && !strings.Contains(derived.Summary, "[picture attached]") {
		if derived.Summary != "" {
			derived.Summary += " "
		}
		derived.Summary += "[picture attached]"
	}
	return derived
}
