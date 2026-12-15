package board

import (
	"maps"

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
		if message.Body == "" && message.Derived != nil && picture.ContextCount(message.Context) > 0 && s.evidence != nil {
			message.Body = s.verifiedMessage(key).Body
		}
		body := picture.RedactBody(message.Body)
		context := picture.PublicContext(message.Context)
		derivedDirty := message.Derived != nil && picture.RedactText(message.Derived.Summary) != message.Derived.Summary
		if body == message.Body && len(context) == len(message.Context) && !derivedDirty {
			continue
		}
		if messages == nil {
			messages = maps.Clone(s.Messages)
		}
		message.Body = body
		message.Context = context
		message.Derived = publicPictureDerived(message)
		messages[key] = message
	}
	if messages != nil {
		s.Messages = messages
	}
	return s
}

func publicPictureDerived(message Message) *MessageDerived {
	if message.Derived == nil {
		return nil
	}
	if message.Body != "" {
		return derivedFromEntry(thread.Entry{Subject: message.Subject, Body: message.Body, Refs: message.Refs})
	}
	derived := *message.Derived
	derived.Summary = picture.RedactText(derived.Summary)
	return &derived
}
