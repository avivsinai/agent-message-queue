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
		body := picture.RedactBody(message.Body)
		context := picture.PublicContext(message.Context)
		if body == message.Body && len(context) == len(message.Context) {
			continue
		}
		if messages == nil {
			messages = maps.Clone(s.Messages)
		}
		message.Body = body
		message.Context = context
		if message.Derived != nil {
			message.Derived = derivedFromEntry(thread.Entry{Subject: message.Subject, Body: message.Body, Refs: message.Refs})
		}
		messages[key] = message
	}
	if messages != nil {
		s.Messages = messages
	}
	return s
}
