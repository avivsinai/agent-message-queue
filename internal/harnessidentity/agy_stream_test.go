package harnessidentity

import "testing"

func TestAgyRawInitRejectsNestedResultIdentity(t *testing.T) {
	_, err := AgyRawInit([]byte(`{"event":"result","result":{"conversation_id":"11111111-1111-4111-8111-111111111111"}}`))
	if err == nil {
		t.Fatal("AgyRawInit accepted a result event as identity")
	}
}
