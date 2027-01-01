package boardcontract

import (
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// ReviewHandoverState is the shared dispatch and planner reduction of review
// evidence for one item. Invalid evidence never releases a builder.
type ReviewHandoverState struct {
	HandedOver        bool
	Repair            bool
	Invalid           bool
	LatestRequestFrom string
	Holder            string
	Commit            string
	RequestID         string
	RequestIDs        []string
}

type reviewHandoverRequest struct {
	index  int
	id     string
	from   string
	commit string
	to     []string
}

// ReduceReviewHandover derives review waiting and repair from already acquired
// messages. The newest valid request selects the holder and exact head. Every
// request from that holder for that head after the newest assignment counts:
// any matching reader can require a repair, and every reader remains visible
// to the planner. Later assignments supersede earlier waits. Invalid verdicts
// fail closed.
func ReduceReviewHandover(entries []thread.Entry, item string) ReviewHandoverState {
	var state ReviewHandoverState
	var requests []reviewHandoverRequest
	malformed := map[string]int{}
	latestAssignment := -1
	for index, entry := range entries {
		if entry.ContextError != "" {
			continue
		}
		task, present, err := format.ParseTaskRef(entry.Context)
		if err != nil || !present || task != item {
			continue
		}
		switch entry.Kind {
		case format.KindTodo:
			if entry.ContextError == "" && entry.Thread == format.DispatchThreadID(item) {
				latestAssignment = index
			}
		case format.KindReviewRequest:
			state.LatestRequestFrom = entry.From
			commit, present, err := ParseHandoffCommit(entry.Context)
			if err != nil {
				malformed[entry.From] = index
				continue
			}
			if !present {
				continue
			}
			requests = append(requests, reviewHandoverRequest{index: index, id: entry.ID, from: entry.From, commit: commit, to: append([]string(nil), entry.To...)})
		}
	}
	if len(requests) == 0 {
		return state
	}
	latest := requests[len(requests)-1]
	state.Holder, state.Commit, state.RequestID = latest.from, latest.commit, latest.id
	if latest.index < latestAssignment {
		return state
	}
	if index, present := malformed[state.Holder]; present && index > latest.index {
		state.Invalid = true
		return state
	}
	current := make([]reviewHandoverRequest, 0, len(requests))
	for _, request := range requests {
		if request.index < latestAssignment || request.from != state.Holder || request.commit != state.Commit {
			continue
		}
		current = append(current, request)
		state.RequestIDs = append(state.RequestIDs, request.id)
	}
	if len(current) == 0 {
		return state
	}
	state.HandedOver = true
	for _, request := range current {
		for index := request.index + 1; index < len(entries); index++ {
			entry := entries[index]
			if entry.Kind != format.KindReviewResponse || entry.ContextError != "" || !contains(request.to, entry.From) {
				continue
			}
			if len(entry.Refs) == 0 || entry.Refs[len(entry.Refs)-1] != request.id {
				continue
			}
			verdict, present, err := ParseReviewVerdict(entry.Context)
			if !present {
				continue
			}
			if err != nil {
				state.Invalid = true
				state.HandedOver = false
				continue
			}
			if verdict.Commit != state.Commit {
				continue
			}
			if verdict.Verdict == ReviewVerdictChangesRequested {
				state.Repair = true
				state.HandedOver = false
			}
		}
	}
	return state
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
