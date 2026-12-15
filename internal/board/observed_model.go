package board

import (
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

// ObservedModel is native provider evidence for board display. It is not a
// declaration and never participates in dispatch-land confirmation.
type ObservedModel struct {
	Model  string    `json:"model"`
	Source string    `json:"source"`
	At     time.Time `json:"at"`
}

// ObservedModel returns the latest model on a unique ready native binding.
// A missing/conflicting seat start, ambiguous binding, or same-time model
// conflict stays unknown. This method does not change ModelAt's contract.
func (s Snapshot) ObservedModel(seat usage.RosterKey, at time.Time) (ObservedModel, bool) {
	started, conflicting := seatStartTimes(s.Input.Results)
	if at.IsZero() || seat.Handle == "" || conflicting[seat] {
		return ObservedModel{}, false
	}
	if start, ok := started[seat]; !ok || start.IsZero() || at.Before(start) {
		return ObservedModel{}, false
	}
	type binding struct {
		harness string
		id      string
	}
	owners := map[usage.SessionRef]usage.RosterKey{}
	ambiguous := map[usage.SessionRef]bool{}
	current := map[binding]bool{}
	for _, conversation := range s.nativeConversations() {
		if conversation.State != "ready" || conversation.ID == "" {
			continue
		}
		owner := usage.RosterKey{Session: conversation.Session, Handle: conversation.Handle}
		ref := usage.SessionRef{Harness: conversation.Provider, ID: conversation.ID}
		if previous, ok := owners[ref]; ok && previous != owner {
			ambiguous[ref] = true
		}
		owners[ref] = owner
		if owner == seat {
			current[binding{harness: conversation.Provider, id: conversation.ID}] = true
		}
	}
	if len(current) != 1 {
		return ObservedModel{}, false
	}
	var latest time.Time
	var model string
	conflict := false
	for _, observation := range s.ModelObservations {
		ref := usage.SessionRef{Harness: observation.Harness, ID: observation.ConversationID}
		if !current[binding{harness: observation.Harness, id: observation.ConversationID}] || ambiguous[ref] || owners[ref] != seat {
			continue
		}
		if observation.Session != seat.Session || observation.Handle != seat.Handle {
			continue
		}
		if observation.At.IsZero() || observation.At.After(at) || observation.At.Before(started[seat]) {
			continue
		}
		observed := NormalizeModelID(observation.Model)
		if observation.At.Equal(latest) && observed != model {
			conflict = true
		}
		if observation.At.After(latest) {
			latest, model, conflict = observation.At, observed, false
		}
	}
	if latest.IsZero() || model == "" || conflict {
		return ObservedModel{}, false
	}
	return ObservedModel{Model: model, Source: "native_observation", At: latest.UTC()}, true
}

const modelLabelTextLimit = 80

func cleanModelLabel(value string) string {
	return clean(strings.TrimSpace(value))
}

func modelLabelText(value string) string {
	value = cleanModelLabel(value)
	runes := []rune(value)
	if len(runes) <= modelLabelTextLimit {
		return value
	}
	return string(runes[:modelLabelTextLimit-1]) + "…"
}

// DeclaredModelLabel distinguishes owner intent from the latest native model
// observation. Raw declaration and observation fields remain unchanged.
func DeclaredModelLabel(declared string, observed *ObservedModel) string {
	declared = cleanModelLabel(declared)
	observedModel := ""
	if observed != nil {
		observedModel = cleanModelLabel(observed.Model)
	}
	if declared == "" {
		return modelLabelText(observedModel)
	}
	if observedModel == "" {
		return modelLabelText(declared) + " requested · not yet reported"
	}
	if SameModel(declared, observedModel) {
		return modelLabelText(declared)
	}
	return modelLabelText(declared) + " requested · running " + modelLabelText(observedModel)
}

func observedModelText(observed *ObservedModel) string {
	if observed == nil || observed.Model == "" {
		return ""
	}
	return "observed " + modelLabelText(observed.Model) + " · " + observed.Source + " · " + observed.At.Local().Format("2006-01-02 15:04:05 MST")
}
