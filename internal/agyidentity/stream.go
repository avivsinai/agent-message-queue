// Package agyidentity owns the conversation-identity framing of agy's
// headless stream. Callers retain process, scanning and turn-loop ownership.
package agyidentity

import (
	"bytes"
	"encoding/json"
	"fmt"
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
