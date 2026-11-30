package agyidentity

import (
	"bufio"
	"context"
	"fmt"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"io"
)

type Stream struct {
	Initial <-chan readInit
	Done    <-chan struct{}
}
type readInit struct {
	Event Event
	Err   error
}

// Read scans using one decoder. continueAfterInit keeps every later event in
// the host's synchronous result pump, with the strict EOF ordering of the old
// host. One-shot acquirers pass false, avoiding any host-only event channel.
func Read(ctx context.Context, input io.Reader, continueAfterInit bool, observe func(Event)) Stream {
	initial := make(chan readInit, 1)
	done := make(chan struct{})
	go func() {
		initPublished := false
		defer close(done)
		scanner := bufio.NewScanner(input)
		scanner.Buffer(make([]byte, 0, 64*1024), format.MaxMessageSize+1024)
		for scanner.Scan() {
			event, err := Decode(scanner.Bytes())
			if err != nil {
				continue
			}
			if event.Event == "init" {
				if !initPublished {
					initial <- readInit{Event: event, Err: emptyID(event)}
					initPublished = true
				}
				if !continueAfterInit {
					return
				}
			}
			if observe != nil {
				observe(event)
			}
		}
		if initPublished {
			return
		}
		err := scanner.Err()
		if err == nil {
			err = fmt.Errorf("agy exited before its init event")
		}
		select {
		case initial <- readInit{Err: err}:
		case <-ctx.Done():
		}
	}()
	return Stream{Initial: initial, Done: done}
}
func emptyID(e Event) error {
	if e.ConversationID == "" {
		return fmt.Errorf("agy init named no conversation")
	}
	return nil
}
func (stream Stream) Wait(ctx context.Context) (Event, error) {
	select {
	case r := <-stream.Initial:
		return r.Event, r.Err
	case <-stream.Done:
		select {
		case r := <-stream.Initial:
			return r.Event, r.Err
		default:
			return Event{}, fmt.Errorf("agy exited before its init event")
		}
	case <-ctx.Done():
		return Event{}, ctx.Err()
	}
}

// ReadEvents returns the single decoder's event feed for continued parsing.
func ReadEvents(ctx context.Context, input io.Reader, observe func(Event)) <-chan struct{} {
	return Read(ctx, input, true, observe).Done
}
