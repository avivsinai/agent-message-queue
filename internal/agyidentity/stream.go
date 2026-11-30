// Package agyidentity owns the conversation-identity framing of agy's
// headless stream. Callers retain process, scanning and turn-loop ownership.
package agyidentity

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

var streamArgs = []string{"--input-format", "stream-json", "--output-format", "stream-json", "-p="}

// StreamArgs returns a fresh slice of the fixed headless protocolArgv. Empty
// -p= avoids consuming a subsequent flag as a user prompt.
func StreamArgs() []string { return append([]string(nil), streamArgs...) }

// Event carries the observed raw line and only identity fields. A nested
// result.conversation_id is not allowed to satisfy this handshake.
type Event struct {
	Event          string          `json:"event"`
	ConversationID string          `json:"conversation_id"`
	Init           json.RawMessage `json:"init"`
	Result         json.RawMessage `json:"result"`
	Raw            []byte          `json:"-"`
}

// Decode parses one event without retaining its buffer.
func Decode(line []byte) (Event, error) {
	var event Event
	if err := json.Unmarshal(line, &event); err != nil {
		return Event{}, err
	}
	event.Raw = append([]byte(nil), line...)
	return event, nil
}

// RawInit validates exactly one complete provider conversation assignment.
func RawInit(raw []byte) (Event, error) {
	event, err := Decode(raw)
	if err != nil || event.Event != "init" || event.ConversationID == "" || !bytes.Equal(event.Raw, raw) {
		return Event{}, fmt.Errorf("agy init evidence must be one NDJSON init line with a conversation id")
	}
	return event, nil
}

// WaitInit consumes one stream until agy names its conversation. This is the
// sole launch-side wait deadline and parser entry point; callers own stop.
func WaitInit(ctx context.Context, input io.Reader) (Event, error) {
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 0, 64*1024), format.MaxMessageSize+1024)
	for scanner.Scan() {
		event, err := Decode(scanner.Bytes())
		if err != nil || event.Event != "init" {
			continue
		}
		if event.ConversationID == "" {
			return Event{}, fmt.Errorf("agy init named no conversation")
		}
		return event, nil
	}
	if err := scanner.Err(); err != nil && ctx.Err() == nil {
		return Event{}, err
	}
	if ctx.Err() != nil {
		return Event{}, ctx.Err()
	}
	return Event{}, fmt.Errorf("agy exited before its init event")
}
