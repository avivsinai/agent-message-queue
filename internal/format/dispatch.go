package format

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// Dispatch obligation context keys read by the bus obligation reducer.
const (
	DispatchPredecessor = "predecessor"
	DispatchFinish      = "dispatch_finish"
	DispatchParkEvent   = "dispatch_park"
)

// DispatchThreadID returns the reserved work thread for an item.
func DispatchThreadID(item string) string {
	sum := sha256.Sum256([]byte(item))
	return "work/" + hex.EncodeToString(sum[:])
}

// DispatchPullRequester names the lead that owns work a seat pulled for itself.
const DispatchPullRequester = "dispatch_pull_requester"

// DispatchPark is one explicit wait interval on a work thread. EndedAt is
// zero while the wait is active.
type DispatchPark struct {
	Reason    string
	StartedAt time.Time
	EndedAt   time.Time
}

// ParseDispatchPark decodes a typed dispatch_park context.
func ParseDispatchPark(ctx map[string]any) (DispatchPark, bool, error) {
	if ctx["event"] != DispatchParkEvent {
		return DispatchPark{}, false, nil
	}
	var event DispatchPark
	reason, _ := ctx["reason"].(string)
	started, _ := ctx["started_at"].(string)
	ended := ""
	if rawEnded, present := ctx["ended_at"]; present {
		var ok bool
		ended, ok = rawEnded.(string)
		if !ok {
			return event, true, fmt.Errorf("dispatch_park has an invalid ended_at")
		}
	}
	reason = strings.TrimSpace(reason)
	if reason == "" || len(reason) > 1024 {
		return event, true, fmt.Errorf("dispatch_park requires a reason of at most 1024 bytes")
	}
	start, err := time.Parse(time.RFC3339Nano, started)
	if err != nil || start.IsZero() {
		return event, true, fmt.Errorf("dispatch_park requires started_at")
	}
	event.Reason, event.StartedAt = reason, start.UTC()
	if ended != "" {
		end, err := time.Parse(time.RFC3339Nano, ended)
		if err != nil || end.Before(start) {
			return DispatchPark{}, true, fmt.Errorf("dispatch_park has an invalid ended_at")
		}
		event.EndedAt = end.UTC()
	}
	return event, true, nil
}

// RequesterHandle returns the sender, except for an explicitly marked local
// dispatch pull. Its author is the seat and its requester is the recorded lead.
func (h Header) RequesterHandle() string {
	lead, marked := h.Context[DispatchPullRequester].(string)
	if !marked || h.ContextError != "" || h.Kind != KindTodo || len(h.Refs) != 0 ||
		len(h.To) != 1 || h.To[0] != h.From || lead == h.From ||
		h.ReplyTo != "" || h.ReplyProject != "" || h.FromProject != "" ||
		fsq.ValidateHandle(h.From) != nil || fsq.ValidateHandle(lead) != nil {
		return h.From
	}
	item, present, err := ParseTaskRef(h.Context)
	if !present || err != nil || h.Thread != DispatchThreadID(item) {
		return h.From
	}
	return lead
}
