package linkio

import (
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/remote/core"
	"github.com/avivsinai/agent-message-queue/internal/remote/protocol"
	"github.com/coder/websocket"
)

// A claimed request is still live after its connection disconnects, and the
// retired dispatcher is removed only after the request returns.
func TestBusyIncludesRetiredSessionUntilHandlerEnds(t *testing.T) {
	fs := newFakeServer(t)
	entered, hold, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(hold) })
	defer release()
	c, _ := startCarrier(t, fs, newClock(), func(cfg *Config) {
		cfg.Handle = func(*protocol.Command, core.Source) (any, error) {
			close(entered)
			<-hold
			close(finished)
			return []protocol.Session{}, nil
		}
	})
	generation := fs.waitWelcome()
	waitOnline(t, c)
	fs.send(Frame{Schema: SchemaFrame, ID: "read", Gen: generation, Body: mustJSON(map[string]string{
		"schema": protocol.SchemaCommand, "op": "session.list",
	})})
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("session.list did not start")
	}
	fs.close(websocket.StatusGoingAway)
	if next := fs.waitWelcome(); next <= generation {
		t.Fatal("expected a replacement connection")
	}
	waitOnline(t, c)
	select {
	case <-finished:
		t.Fatal("job completed before the test released its handler")
	default:
	}
	if busy, why := c.Busy(); !busy {
		t.Fatalf("retired session.list still running: Busy() = %t %q", busy, why)
	}
	release()
	select {
	case <-finished:
	case <-time.After(3 * time.Second):
		t.Fatal("session.list did not return")
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if busy, _ := c.Busy(); !busy {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("completed retired request still holds refresh")
}
