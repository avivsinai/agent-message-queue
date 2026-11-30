package agyidentity

import (
	"context"
	"strings"
	"testing"
)

func TestWaitInitAcceptsOnlyTopLevelIdentity(t *testing.T) {
	event, err := WaitInit(context.Background(), strings.NewReader(`{"event":"result","conversation_id":"wrong"}`+"\n"+`{"event":"init","conversation_id":"11111111-1111-4111-8111-111111111111","init":{"model":"gemini-3-pro-preview"}}`+"\n"))
	if err != nil || event.ConversationID != "11111111-1111-4111-8111-111111111111" || len(event.Raw) == 0 {
		t.Fatalf("WaitInit = %#v, %v", event, err)
	}
}

func TestRawInitRejectsNestedResultIdentity(t *testing.T) {
	_, err := RawInit([]byte(`{"event":"result","result":{"conversation_id":"11111111-1111-4111-8111-111111111111"}}`))
	if err == nil {
		t.Fatal("RawInit accepted a result event as identity")
	}
}
