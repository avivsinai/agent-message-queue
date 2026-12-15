package board

import (
	"github.com/avivsinai/agent-message-queue/internal/picture"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// publicPictureView makes a render-only copy. Private snapshots and immutable
// evidence keep the original body and context for upgrade and downgrade reads.
func (s Snapshot) publicPictureView() Snapshot {
	if len(s.Messages) == 0 {
		return s
	}
	messages := make(map[string]Message, len(s.Messages))
	for key, message := range s.Messages {
		message.Body = picture.RedactBody(message.Body)
		message.Context = picture.PublicContext(message.Context)
		if message.Derived != nil {
			message.Derived = derivedFromEntry(thread.Entry{Subject: message.Subject, Body: message.Body, Refs: message.Refs})
		}
		messages[key] = message
	}
	s.Messages = messages
	return s
}
