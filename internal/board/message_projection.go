package board

import (
	"context"

	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// The publisher that writes Derived also verifies and restores optional
// envelope fields. Older references can have timers or notify only in evidence.
func (s Snapshot) messageEnvelope(key string) Message {
	m, _ := s.messageEnvelopeResult(key)
	return m
}

// messageEnvelopeResult preserves the projection's error reporting while
// letting a retained reader distinguish evidence from a failed read.
func (s Snapshot) messageEnvelopeResult(key string) (Message, error) {
	m, ok := s.Messages[key]
	if !ok && s.watch != nil {
		ctx := context.Background()
		if s.evidence != nil {
			ctx = s.evidence.ctx
		}
		m, err := s.HistoryLoad(ctx, key)
		if err != nil {
			if s.evidence != nil && s.evidence.err == nil {
				s.evidence.err = err
			}
			return Message{}, err
		}
		// Project the same bodyless row and saved summary as a retained
		// full publication. Text reads open their own verified evidence.
		m.Body = ""
		return m, nil
	}
	if s.evidence != nil && m.Derived == nil {
		m, ok := s.verifiedMessageStatus(key)
		if !ok {
			return m, s.evidence.err
		}
		return m, nil
	}
	return m, nil
}

func (s Snapshot) messageDerived(key string) MessageDerived {
	return s.messageEnvelope(key).derivedFields()
}

func (m Message) derivedFields() MessageDerived {
	if m.Derived != nil {
		return *m.Derived
	}
	return *derivedFromEntry(thread.Entry{Subject: m.Subject, Body: m.Body, Refs: m.Refs})
}

func (s Snapshot) messageSummary(key string) string { return s.messageDerived(key).Summary }

// HoldEvidence makes this view keep the evidence it decodes in hold. Call it
// before the view reads evidence.
func (s Snapshot) HoldEvidence(hold *EvidenceHold) Snapshot {
	if s.evidence != nil {
		source := *s.evidence
		source.store.evidenceHold = hold
		s.evidence = &source
	}
	return s
}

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
