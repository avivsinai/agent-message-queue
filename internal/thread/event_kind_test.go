package thread

import (
	"slices"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

// TestEventKindNeverOpensObligation pins the contract that untrusted
// timeline events (kind: event, label untrusted-data) never open a reply
// obligation or clutter "Needs you" on amq-board.
func TestEventKindNeverOpensObligation(t *testing.T) {
	if slices.Contains(OpenerKinds, format.KindEvent) {
		t.Fatalf("kind %q must be excluded from OpenerKinds", format.KindEvent)
	}
	// Default priority is low (timeline mail never outranks peer work).
	if got := format.DefaultPriority(format.KindEvent); got != format.PriorityLow {
		t.Errorf("DefaultPriority(event) = %q, want %q", got, format.PriorityLow)
	}
	// Event is a valid kind on a message.
	if !format.IsValidKind(format.KindEvent) {
		t.Errorf("kind %q should be valid", format.KindEvent)
	}
}
