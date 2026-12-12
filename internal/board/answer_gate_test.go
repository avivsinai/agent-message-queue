package board

import (
	"fmt"
	"reflect"
	"testing"
)

func TestGateDecisionDecodeUsesOnlyOwnerActionBinding(t *testing.T) {
	const actionID = "A-12345678-0123456789ab"
	requestID := "g-0123456789abcdef0123456789abcdef"
	envelope := func(action, extra string) string {
		return fmt.Sprintf(`{"action":%q,"item":%q,"action_id":%q%s}`, action, requestID, actionID, extra)
	}
	q, ok := decodeAnswer([]byte(envelope(ActionGateDeny, "")))
	if !ok {
		t.Fatal("decode gate denial: refused the owner action")
	}
	want := AnswerRequest{Action: ActionGateDeny, Item: requestID, ActionID: actionID}
	if !reflect.DeepEqual(q, want) {
		t.Errorf("decode gate denial = %#v, want %#v", q, want)
	}
	for name, body := range map[string]string{
		"claimed_tool_call":   envelope(ActionGateDeny, `,"tool_call_id":"a-different-call"`),
		"claimed_actor_scope": envelope(ActionGateDeny, `,"handle":"worker","session":"work"`),
		"dispatch_fields":     envelope(ActionGateDeny, `,"reason":"owner denied this","pr":"1","expect":"x","generation":"7","disposition":"y"`),
	} {
		t.Run(name, func(t *testing.T) {
			if _, ok := decodeAnswer([]byte(body)); ok {
				t.Fatal("untrusted fields turned a message into a gate decision")
			}
		})
	}
	for _, field := range []string{"option", "text", "session", "handle", "kind", "generation", "reason", "disposition", "pr", "expect"} {
		t.Run("extra_"+field, func(t *testing.T) {
			body := envelope(ActionGateDeny, fmt.Sprintf(",%q:%q", field, "unexpected"))
			if _, ok := decodeAnswer([]byte(body)); ok {
				t.Fatalf("gate envelope accepted a single extra %s field", field)
			}
		})
	}
}
