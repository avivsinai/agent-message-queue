package machineagent

import "testing"

// agent-message-queue-ogfz: owner work includes both its queued turns and
// separately spawned decision callback; nothing durable contributes here.
func TestOwnerTurnsBusyReportsQueuedTurnAndDecisionWorker(t *testing.T) {
	component := &ownerTurns{queues: map[string][]ownerTurn{"one": {}}}
	if busy, text := component.Busy(); !busy || text != "owner turns waiting for a response" {
		t.Fatalf("queued turn Busy() = %t, %q", busy, text)
	}
	component.queues = nil
	if busy, text := component.Busy(); busy || text != "" {
		t.Fatalf("completed owner turn Busy() = %t, %q", busy, text)
	}

	component.start(make(chan struct{}))
	defer component.stop()
	hold := make(chan struct{})
	returned := make(chan struct{})
	if !component.spawn(func() { <-hold; close(returned) }) {
		t.Fatal("decision work did not start")
	}
	if busy, text := component.Busy(); !busy || text != "an owner decision in progress" {
		t.Fatalf("running decision Busy() = %t, %q", busy, text)
	}
	close(hold)
	<-returned
	component.workers.Wait()
	if busy, text := component.Busy(); busy || text != "" {
		t.Fatalf("completed decision Busy() = %t, %q", busy, text)
	}
}
