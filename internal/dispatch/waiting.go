package dispatch

import (
	"slices"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

type workWaitState struct {
	parked     bool
	handedOver bool
	repair     bool
	invalid    bool
}

func (s workWaitState) openBuild() bool { return s.repair || !s.parked }
func (s workWaitState) held() bool {
	return s.repair || s.invalid || (!s.parked && !s.handedOver)
}
func (s workWaitState) released() bool { return !s.held() }

func entryAfter(a, b *thread.Entry) bool {
	if c := a.RawTime.Compare(b.RawTime); c != 0 {
		return c > 0
	}
	return a.ID > b.ID
}

// workWaiting derives review waiting from the worker's newest exact-head
// request, independent of whether a non-verdict response closed the thread.
// A repair verdict always makes the item held again.
func workWaiting(entries []thread.Entry, item, worker string) workWaitState {
	park := boardcontract.ReduceDispatchPark(entries, item)
	state := workWaitState{parked: park.Parked, invalid: park.Invalid}
	var latest, assignment *thread.Entry
	for i := range entries {
		entry := &entries[i]
		if entry.ContextError != "" || (entry.From != worker && entry.Kind != format.KindTodo) {
			continue
		}
		ref, ok, err := format.ParseTaskRef(entry.Context)
		if err != nil || !ok || ref != item {
			continue
		}
		if entry.Kind == format.KindTodo && entry.Thread == format.DispatchThreadID(item) {
			if assignment == nil || entryAfter(entry, assignment) {
				assignment = entry
			}
			continue
		}
		if entry.Kind == format.KindReviewRequest && entry.From == worker && (latest == nil || entryAfter(entry, latest)) {
			latest = entry
		}
	}
	if latest == nil || (assignment != nil && entryAfter(assignment, latest)) {
		return state
	}
	commit, present, err := boardcontract.ParseHandoffCommit(latest.Context)
	if err != nil || !present {
		state.invalid = true
		return state
	}
	state.handedOver = true
	for i := range entries {
		response := &entries[i]
		if response.Kind != format.KindReviewResponse || response.ContextError != "" ||
			!slices.Contains(latest.To, response.From) || len(response.Refs) == 0 || response.Refs[len(response.Refs)-1] != latest.ID {
			continue
		}
		verdict, present, err := boardcontract.ParseReviewVerdict(response.Context)
		if !present {
			continue
		}
		if err != nil {
			state.invalid = true
			state.handedOver = false
			continue
		}
		if verdict.Commit != commit {
			continue
		}
		if verdict.Verdict == boardcontract.ReviewVerdictChangesRequested {
			state.repair = true
			state.handedOver = false
		}
	}
	return state
}
