package format

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// Dispatch move successors carry their predecessor and original reason in message context.
const (
	DispatchPredecessor = "predecessor"
	DispatchMoveReason  = "move_reason"
	DispatchFinish      = "dispatch_finish"
	DispatchPullRequest = "dispatch_pr"
)

// DispatchThreadID returns the reserved work thread for an item.
func DispatchThreadID(item string) string {
	sum := sha256.Sum256([]byte(item))
	return "work/" + hex.EncodeToString(sum[:])
}

// DispatchPullRequester names the lead that owns work a seat pulled for itself.
const DispatchPullRequester = "dispatch_pull_requester"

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
