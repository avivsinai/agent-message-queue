package core

import (
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/remote/requests"
)

// agent-message-queue-ogfz: an admitted handler is live, whereas durable
// sweep/uncertain state is not even an input to the memory-only predicate.
func TestBusyReportsAdmittedHandlersNotDurableState(t *testing.T) {
	component := &Endpoint{}
	component.inFlight = 1
	if busy, text := component.Busy(); !busy || text != "a request in progress" {
		t.Fatalf("live handler Busy() = %t, %q", busy, text)
	}
	component.inFlight = 1
	component.drainObligations = map[requests.Key]int64{{RequestID: "request"}: 1}
	if busy, text := component.Busy(); !busy || text != "an outstanding publication obligation" {
		t.Fatalf("specific publication obligation Busy() = %t, %q", busy, text)
	}
	component.drainObligations = nil
	component.inFlight = 0
	if busy, text := component.Busy(); busy || text != "" {
		t.Fatalf("durable-only state Busy() = %t, %q", busy, text)
	}
	component.mu.Lock()
	contended := make(chan struct{})
	go func() {
		defer close(contended)
		busy, text := component.Busy()
		if !busy || text != "the endpoint is working" {
			t.Errorf("lock contention Busy() = %t, %q", busy, text)
		}
	}()
	select {
	case <-contended:
	case <-time.After(time.Second):
		t.Error("Busy blocked behind the endpoint's disk-work lock")
	}
	component.mu.Unlock()
	<-contended
}
