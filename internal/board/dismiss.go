package board

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

const (
	// ActionDismissMessages hides plain messages from the Messages tab, and
	// ActionRestoreMessages brings them back.
	ActionDismissMessages = "message.dismiss"
	ActionRestoreMessages = "message.restore"

	// messageKeysMax is how many messages one row dismisses or brings back at
	// once. A longer row keeps its older messages for the next press.
	messageKeysMax = 500
	// dismissedViewLimit is how many dismissed messages the page shows.
	dismissedViewLimit = 20
)

// ErrMessageNotPlain refuses to dismiss a message that can still need the
// owner.
var ErrMessageNotPlain = errors.New("a message here can still need an answer; nothing was dismissed")

// asksNothing is the one rule for a message that the owner can dismiss on the
// page: a plain report to the owner. It names what is allowed, so a new or
// unknown kind is refused. The floor notice of a waiting prompt is a status,
// but it stands for a permission prompt.
func asksNothing(m Message) bool {
	switch m.Kind {
	case format.KindStatus, format.KindAnswer, format.KindReviewResponse:
	default:
		return false
	}
	_, decision := m.Context[format.DecisionKey]
	_, prompt := m.Context[floorIncidentKey]
	return m.From != reservedHuman && slices.Contains(m.To, reservedHuman) &&
		!decision && !prompt && m.ContextError == "" && m.ReplyBy == "" && m.NewsBy == "" &&
		m.Subject != floorNoticeSubject(ProblemSeatWaitsOnDialog)
}

type messageKeys struct {
	Keys []string `json:"keys"`
}

// MessageKeys reads the payload of a dismiss or restore request: the exact
// messages that one row showed.
func (q AnswerRequest) MessageKeys() ([]string, bool) {
	var fields map[string]json.RawMessage
	var payload messageKeys
	raw := []byte(q.Payload)
	if !uniqueJSONKeys(raw) || json.Unmarshal(raw, &fields) != nil || len(fields) != 1 || fields["keys"] == nil ||
		json.Unmarshal(raw, &payload) != nil || len(payload.Keys) == 0 || len(payload.Keys) > messageKeysMax {
		return nil, false
	}
	seen := map[string]bool{}
	for _, key := range payload.Keys {
		if key == "" || seen[key] {
			return nil, false
		}
		seen[key] = true
	}
	return payload.Keys, true
}

// setDismissed applies one dismissal, or its undo, to every named message or
// to none. A dismissal reads each message back from its evidence, because a
// dismissed request also leaves the overdue checks. An undo can only show
// more, so it takes every kind.
func (s Store) setDismissed(ctx context.Context, state *Snapshot, a OwnerAction) error {
	keys := a.MessageKeys
	if len(keys) == 0 {
		keys = []string{a.MessageKey}
	}
	resolved := make([]string, 0, len(keys))
	seen := map[string]bool{}
	for _, public := range keys {
		key, ok := state.ResolvePublicMessageKey(public)
		if !ok {
			return state.PublicMessageKeyError(public)
		}
		if seen[key] {
			return fmt.Errorf("message named twice: %s", public)
		}
		seen[key] = true
		if a.Kind == "dismiss" && !a.AnyKind {
			message, err := s.verifyResolvedMessage(ctx, state.Messages, key, public, nil)
			if err != nil {
				return err
			}
			if !asksNothing(message) {
				return ErrMessageNotPlain
			}
		}
		resolved = append(resolved, key)
	}
	for _, key := range resolved {
		if a.Kind == "dismiss" {
			state.Dismissed[key] = true
		} else {
			delete(state.Dismissed, key)
		}
	}
	return nil
}
