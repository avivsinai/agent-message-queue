package harnessidentity

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

var agyStreamArgs = []string{"--input-format", "stream-json", "--output-format", "stream-json", "-p="}

// AgyStreamArgs returns a fresh slice of the fixed headless protocolArgv. Empty
// -p= avoids consuming a subsequent flag as a user prompt.
func AgyStreamArgs() []string { return append([]string(nil), agyStreamArgs...) }

// AgyEvent carries the observed raw line and only identity fields. A nested
// result.conversation_id is not allowed to satisfy this handshake.
type AgyEvent struct {
	Event          string          `json:"event"`
	ConversationID string          `json:"conversation_id"`
	Init           json.RawMessage `json:"init"`
	Result         json.RawMessage `json:"result"`
	Raw            []byte          `json:"-"`
}

// decodeAgyEvent parses one event without retaining its buffer.
func decodeAgyEvent(line []byte) (AgyEvent, error) {
	var event AgyEvent
	if err := json.Unmarshal(line, &event); err != nil {
		return AgyEvent{}, err
	}
	event.Raw = append([]byte(nil), line...)
	return event, nil
}

// AgyRawInit validates exactly one complete provider conversation assignment.
func AgyRawInit(raw []byte) (AgyEvent, error) {
	event, err := decodeAgyEvent(raw)
	if err != nil || event.Event != "init" || event.ConversationID == "" || !bytes.Equal(event.Raw, raw) {
		return AgyEvent{}, fmt.Errorf("agy init evidence must be one NDJSON init line with a conversation id")
	}
	return event, nil
}

type agyReadInit struct {
	Event AgyEvent
	Err   error
}

// AgyStream scans headless agy NDJSON output for its initial conversation
// assignment while optionally observing subsequent events.
type AgyStream struct {
	Initial <-chan agyReadInit
	Done    <-chan struct{}
}

// ReadAgyStream scans using one decoder. continueAfterInit keeps every later
// event in the host's synchronous result pump, with strict EOF ordering.
// One-shot acquirers pass false, avoiding any host-only event channel.
func ReadAgyStream(ctx context.Context, input io.Reader, continueAfterInit bool, observe func(AgyEvent)) AgyStream {
	initial := make(chan agyReadInit, 1)
	done := make(chan struct{})
	go func() {
		initPublished := false
		defer close(done)
		scanner := bufio.NewScanner(input)
		scanner.Buffer(make([]byte, 0, 64*1024), format.MaxMessageSize+1024)
		for scanner.Scan() {
			event, err := decodeAgyEvent(scanner.Bytes())
			if err != nil {
				continue
			}
			if event.Event == "init" {
				if !initPublished {
					initial <- agyReadInit{Event: event, Err: agyEmptyID(event)}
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
		case initial <- agyReadInit{Err: err}:
		case <-ctx.Done():
		}
	}()
	return AgyStream{Initial: initial, Done: done}
}

func agyEmptyID(e AgyEvent) error {
	if e.ConversationID == "" {
		return fmt.Errorf("agy init named no conversation")
	}
	return nil
}

// Wait blocks until the initial agy init event, stream EOF, or ctx cancellation.
func (stream AgyStream) Wait(ctx context.Context) (AgyEvent, error) {
	select {
	case r := <-stream.Initial:
		return r.Event, r.Err
	case <-stream.Done:
		select {
		case r := <-stream.Initial:
			return r.Event, r.Err
		default:
			return AgyEvent{}, fmt.Errorf("agy exited before its init event")
		}
	case <-ctx.Done():
		return AgyEvent{}, ctx.Err()
	}
}
