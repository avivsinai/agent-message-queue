package agyidentity

import "testing"

func TestRawInitRejectsNestedResultIdentity(t *testing.T) {
	_, err := RawInit([]byte(`{"event":"result","result":{"conversation_id":"11111111-1111-4111-8111-111111111111"}}`))
	if err == nil {
		t.Fatal("RawInit accepted a result event as identity")
	}
}
