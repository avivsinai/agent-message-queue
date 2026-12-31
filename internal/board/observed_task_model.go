package board

import (
	"slices"
	"sort"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

// observedModelIndex holds the published native model transitions of each
// seat: one list for each mapped conversation, oldest first.
type observedModelIndex map[usage.RosterKey][][]usage.ModelObservation

func newObservedModelIndex(observations []usage.ModelObservation, mapping map[usage.SessionRef]usage.RosterKey) observedModelIndex {
	index := observedModelIndex{}
	transitions := map[usage.SessionRef][]usage.ModelObservation{}
	for _, observation := range observations {
		ref := usage.SessionRef{Harness: observation.Harness, ID: observation.ConversationID}
		if seat, ok := mapping[ref]; ok && seat.Handle != "" && !observation.At.IsZero() {
			transitions[ref] = append(transitions[ref], observation)
		}
	}
	for ref, rows := range transitions {
		sort.SliceStable(rows, func(i, j int) bool { return rows[i].At.Before(rows[j].At) })
		index[mapping[ref]] = append(index[mapping[ref]], rows)
	}
	return index
}

// modelsUsed lists, sorted, each model that seat used between from and to:
// per conversation the transition in force at from, and each later one up to
// to. A zero from asks for the model in force at to. The list holds "" for a
// use whose model has no name that a report may print, so such a use never
// makes another model the only one.
//
// Transitions do not say when a conversation ended, so each conversation that
// began by to can have been in use and counts.
func (index observedModelIndex) modelsUsed(seat usage.RosterKey, from, to time.Time) []string {
	if from.IsZero() || from.After(to) {
		from = to
	}
	var models []string
	for _, rows := range index[seat] {
		later := sort.Search(len(rows), func(i int) bool { return rows[i].At.After(from) })
		end := sort.Search(len(rows), func(i int) bool { return rows[i].At.After(to) })
		// Same-time transitions have no order, so each one is in force.
		first := later
		for first > 0 && rows[first-1].At.Equal(rows[later-1].At) {
			first--
		}
		for _, row := range rows[first:end] {
			model := NormalizeModelID(row.Model)
			if !SafePublicModel(model) {
				model = ""
			}
			models = append(models, model)
		}
	}
	slices.Sort(models)
	return slices.Compact(models)
}

// reportModelAt is the model of a report row: the one model that the seat
// used between from and to, else the declaration in force at to, else unknown
// with its reason. An observed model wins over a different declaration. More
// than one model stays unknown and is listed, never weighted. ModelAt keeps
// its own contract, which dispatch land relies on.
func (s Snapshot) reportModelAt(ctx modelAttributionContext, seat usage.RosterKey, from, to time.Time) ModelAttribution {
	result := s.modelAtWithContext(ctx, seat, to)
	if to.IsZero() || seat.Handle == "" {
		return result
	}
	used := ctx.observed.modelsUsed(seat, from, to)
	switch {
	case len(used) > 1:
		result.Model, result.Status, result.Reason = "", ModelUnknown, modelReasonMixed
		result.Models = slices.DeleteFunc(used, func(model string) bool { return model == "" })
	case len(used) == 1 && used[0] != "":
		// A declaration that the same evidence confirms keeps that status.
		if result.Status != ModelConfirmed || result.Model != used[0] {
			result.Model, result.Status, result.Reason = used[0], ModelObserved, ""
		}
	}
	return result
}
