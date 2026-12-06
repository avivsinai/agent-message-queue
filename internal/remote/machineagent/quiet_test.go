package machineagent

import "testing"

// agent-message-queue-ogfz: live turns and completed durable outbox history
// have different quiet behavior.
func TestBusyReportsLiveTurnNotDurableOutbox(t *testing.T) {
	component := &Agent{}
	component.sessions = map[string]*sessionState{"one": {turn: &turnState{}}}
	if busy, text := component.Busy(); !busy || text != "a turn in progress" {
		t.Fatalf("live turn Busy() = %t, %q", busy, text)
	}
	component.sessions["one"].turn = nil
	if busy, text := component.Busy(); busy || text != "" {
		t.Fatalf("durable-only history Busy() = %t, %q", busy, text)
	}
}
