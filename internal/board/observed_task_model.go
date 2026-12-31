package board

import (
	"slices"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

// The two causes of a report row that has no model.
const (
	// modelReasonNoUse: the seat's conversation is known, but no use of it is
	// recorded in the task's time.
	modelReasonNoUse = "no_use_recorded"
	// modelReasonNoConversation: no record says which conversation the seat
	// had in the task's time.
	modelReasonNoConversation = "conversation_unknown"
)

// modelsUsed lists, sorted, the models that seat itself used between from and
// to, and apart from them the models of its subagents. A zero from asks for
// the moment to. An own use whose model has no name that a report may print
// gives "", so it never makes another model the only one.
func (s Snapshot) modelsUsed(seat usage.RosterKey, from, to time.Time) (own, helpers []string) {
	if from.IsZero() || from.After(to) {
		from = to
	}
	for _, use := range s.ModelUses[seat.UseKey()] {
		if use.From.After(to) || use.To.Before(from) {
			continue
		}
		model := NormalizeModelID(use.Model)
		switch safe := SafePublicModel(model); {
		case use.Subagent && safe:
			helpers = append(helpers, model)
		case !use.Subagent && safe:
			own = append(own, model)
		case !use.Subagent:
			own = append(own, "")
		}
	}
	slices.Sort(own)
	slices.Sort(helpers)
	return slices.Compact(own), slices.Compact(helpers)
}

// reportModelAt is the model of a report row: the one model that the seat
// used between from and to, else the declaration in force at to, else unknown
// with its cause. An observed model wins over a different declaration. More
// than one model stays unknown and is listed, never weighted. ModelAt keeps
// its own contract, which dispatch land relies on.
func (s Snapshot) reportModelAt(ctx modelAttributionContext, seat usage.RosterKey, from, to time.Time) ModelAttribution {
	result, _ := s.declaredModelAt(ctx, seat, to)
	if to.IsZero() || seat.Handle == "" {
		return result
	}
	own, helpers := s.modelsUsed(seat, from, to)
	result.Helpers = helpers
	switch {
	case len(own) > 1:
		result.Model, result.Status, result.Reason = "", ModelUnknown, modelReasonMixed
		result.Models = slices.DeleteFunc(own, func(model string) bool { return model == "" })
	case len(own) == 1 && own[0] != "":
		status := ModelObserved
		if result.Status == ModelDeclaredUnconfirmed && SameModel(result.Model, own[0]) {
			status = ModelConfirmed
		}
		result.Model, result.Status, result.Reason = own[0], status, ""
	case result.Status == ModelDeclaredUnconfirmed, ctx.readErr != nil, result.Reason == "team_record_unreadable":
	case s.conversationKnown(ctx, seat, to):
		result.Reason = modelReasonNoUse
	default:
		result.Reason = modelReasonNoConversation
	}
	return result
}

// conversationKnown reports whether a conversation of seat that began by at
// is known. Only the usage history keeps the start of a conversation; one
// from another harness, or without a use, can have begun by then.
func (s Snapshot) conversationKnown(ctx modelAttributionContext, seat usage.RosterKey, at time.Time) bool {
	began := map[usage.SessionRef]bool{}
	for _, use := range s.ModelUses[seat.UseKey()] {
		if !use.From.After(at) {
			return true
		}
		began[usage.SessionRef{Harness: use.Harness, ID: use.ConversationID}] = true
	}
	for ref, mapped := range ctx.useMapping {
		if mapped == seat && (!began[ref] || !usage.HistoryHasAllUses(ref.Harness)) {
			return true
		}
	}
	return false
}
