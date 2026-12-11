package board

import (
	"context"

	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// The publisher that writes Derived also verifies and restores optional
// envelope fields. Older references can have timers or notify only in evidence.
func (s Snapshot) messageEnvelope(key string) Message {
	m := s.Messages[key]
	if s.evidence != nil && m.Derived == nil {
		return s.verifiedMessage(key)
	}
	return m
}

func (s Snapshot) messageDerived(key string) MessageDerived {
	m := s.messageEnvelope(key)
	if m.Derived != nil {
		return *m.Derived
	}
	return *derivedFromEntry(thread.Entry{Subject: m.Subject, Body: m.Body, Refs: m.Refs})
}

func (s Snapshot) messageSummary(key string) string { return s.messageDerived(key).Summary }

// ViewContext starts a new rendering of retained publication facts. Its
// evidence results and deadline belong to this request.
func (s Snapshot) ViewContext(ctx context.Context) Snapshot {
	if s.evidence != nil {
		publicKeys := s.evidence.publicKeys
		if publicKeys == nil {
			publicKeys = publicMessageKeyIndex(s.Messages, s.labelKey)
		}
		s.evidence = newMessageSource(ctx, s.evidence.store)
		s.evidence.publicKeys = publicKeys
	}
	return s
}
