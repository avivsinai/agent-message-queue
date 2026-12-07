package sender

import "testing"

// agent-message-queue-ogfz: a drain is live work; its pending spool files are
// durable and are not themselves work.
func TestDrainerBusyReportsOnlyLiveDrain(t *testing.T) {
	component := &Drainer{}
	component.draining.Add(1)
	if busy, text := component.Busy(); !busy || text != "a spool drain in progress" {
		t.Fatalf("live drain Busy() = %t, %q", busy, text)
	}
	component.draining.Add(-1)
	if busy, text := component.Busy(); busy || text != "" {
		t.Fatalf("durable spool-only state Busy() = %t, %q", busy, text)
	}
}
