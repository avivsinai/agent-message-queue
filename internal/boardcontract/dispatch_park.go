package boardcontract

import (
	"slices"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// DispatchParkState is the reduced explicit wait evidence for one work item.
// Invalid evidence never releases a worker.
type DispatchParkState struct {
	Parked  bool
	Invalid bool
	Reason  string
	Since   time.Time
	EndedAt time.Time
	EventID string
}

// ReduceDispatchPark reduces park intervals on the item's reserved work
// thread. A newer assignment clears earlier wait evidence. A valid start
// recovers malformed history; an end still requires a matching active start.
func ReduceDispatchPark(entries []thread.Entry, item string) DispatchParkState {
	var state DispatchParkState
	threadID := format.DispatchThreadID(item)
	for _, entry := range entries {
		if entry.Thread != threadID {
			continue
		}
		if entry.Kind == format.KindTodo && entry.ContextError == "" {
			task, present, err := format.ParseTaskRef(entry.Context)
			if err == nil && present && task == item {
				state = DispatchParkState{}
				continue
			}
		}
		if entry.Context["event"] != format.DispatchParkEvent {
			continue
		}
		task, _ := entry.Context["task"].(string)
		if task != item || !slices.Contains(entry.Labels, "task:"+item) || entry.ContextError != "" {
			state = DispatchParkState{Invalid: true}
			continue
		}
		event, _, err := format.ParseDispatchPark(entry.Context)
		if err != nil {
			state = DispatchParkState{Invalid: true}
			continue
		}
		if event.EndedAt.IsZero() {
			state = DispatchParkState{Parked: true, Reason: event.Reason, Since: event.StartedAt, EventID: entry.ID}
			continue
		}
		if !state.Parked || state.Invalid || state.Reason != event.Reason || !state.Since.Equal(event.StartedAt) {
			state = DispatchParkState{Invalid: true}
			continue
		}
		state.Parked = false
		state.EndedAt = event.EndedAt
		state.EventID = entry.ID
	}
	return state
}
