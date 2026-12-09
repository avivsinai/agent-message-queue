package format

import (
	"crypto/sha256"
	"encoding/hex"
)

// Dispatch move successors carry their predecessor and original reason in message context.
const (
	DispatchPredecessor = "predecessor"
	DispatchMoveReason  = "move_reason"
	DispatchFinish      = "dispatch_finish"
)

// DispatchThreadID returns the reserved work thread for an item.
func DispatchThreadID(item string) string {
	sum := sha256.Sum256([]byte(item))
	return "work/" + hex.EncodeToString(sum[:])
}
