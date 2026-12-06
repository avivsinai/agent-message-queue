package core

import "testing"

// agent-message-queue-ogfz: an admitted handler is live, whereas durable
// sweep/uncertain state is not even an input to the memory-only predicate.
func TestBusyReportsAdmittedHandlersNotDurableState(t *testing.T) {
	component := &Endpoint{}
	component.inFlight = 1
	if busy, text := component.Busy(); !busy || text != "a turn in progress" {
		t.Fatalf("live handler Busy() = %t, %q", busy, text)
	}
	component.inFlight = 0
	if busy, text := component.Busy(); busy || text != "" {
		t.Fatalf("durable-only state Busy() = %t, %q", busy, text)
	}
}
