package buzzdirect

import "testing"

// agent-message-queue-ogfz: a write in flight is busy, while durable outbox
// state by itself is not.
func TestBusyReportsWriteNotDurableOutbox(t *testing.T) {
	component := &Port{}
	component.inFlightWrites.Add(1)
	if busy, text := component.Busy(); !busy || text != "a write in progress" {
		t.Fatalf("active write Busy() = %t, %q", busy, text)
	}
	component.inFlightWrites.Add(-1)
	if busy, text := component.Busy(); busy || text != "" {
		t.Fatalf("outbox-only state Busy() = %t, %q", busy, text)
	}
}
