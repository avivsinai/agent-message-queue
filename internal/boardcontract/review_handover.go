package boardcontract

import (
	"slices"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// ReviewHandoverState is the latest exact-head builder handover for one item.
// Requests without a commit do not supersede an earlier exact-head request.
type ReviewHandoverState struct {
	HandedOver        bool
	Repair            bool
	Invalid           bool
	LatestRequestFrom string
	Holder            string
	Commit            string
	RequestID         string
}

type reviewHandoverRequest struct {
	index  int
	from   string
	commit string
	id     string
	to     []string
}

// ReduceReviewHandover derives handover from message evidence alone. A newer
// assignment supersedes an older request; only a matching repair verdict
// revokes a current handover. Non-verdict responses do not change the result.
func ReduceReviewHandover(entries []thread.Entry, item string) ReviewHandoverState {
	var state ReviewHandoverState
	latestAssignment := -1
	var request *reviewHandoverRequest
	for i := range entries {
		entry := &entries[i]
		if entry.ContextError != "" {
			continue
		}
		ref, present, err := format.ParseTaskRef(entry.Context)
		if err != nil || !present || ref != item {
			continue
		}
		switch entry.Kind {
		case format.KindTodo:
			if entry.Thread == format.DispatchThreadID(item) {
				latestAssignment = i
			}
		case format.KindReviewRequest:
			state.LatestRequestFrom = entry.From
			commit, present, err := ParseHandoffCommit(entry.Context)
			if err != nil || !present {
				continue
			}
			request = &reviewHandoverRequest{index: i, from: entry.From, commit: commit, id: entry.ID, to: slices.Clone(entry.To)}
		}
	}
	if request == nil {
		return state
	}
	state.Holder = request.from
	state.Commit = request.commit
	state.RequestID = request.id
	if latestAssignment > request.index {
		return state
	}
	state.HandedOver = true
	for i := request.index + 1; i < len(entries); i++ {
		response := &entries[i]
		if response.Kind != format.KindReviewResponse || response.ContextError != "" ||
			!slices.Contains(request.to, response.From) || len(response.Refs) == 0 || response.Refs[len(response.Refs)-1] != request.id {
			continue
		}
		verdict, present, err := ParseReviewVerdict(response.Context)
		if !present {
			continue
		}
		if err != nil {
			state.Invalid = true
			state.HandedOver = false
			continue
		}
		if verdict.Commit == request.commit && verdict.Verdict == ReviewVerdictChangesRequested {
			state.Repair = true
			state.HandedOver = false
		}
	}
	return state
}
