package main

import (
	"context"
	"fmt"
	"testing"
)

func TestOwnerDeliveryDistinguishesClosedDecisionFromUncertainty(t *testing.T) {
	delivery := ownerMessage{root: "/source", thread: "p2p/alpha__user", recipient: "alpha", opener: "question", argv: []string{"amq", "reply"}}
	for _, tc := range []struct {
		name, deliveryJSON string
		closed             bool
	}{
		{name: "pre-delivery closed", deliveryJSON: `{"delivered":[],"pending":[]}`, closed: true},
		{name: "delivery remains uncertain", deliveryJSON: `{"delivered":["alpha"],"pending":[]}`},
		{name: "pending remains uncertain", deliveryJSON: `{"delivered":[],"pending":["alpha"],"indeterminate":"committed"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := fmt.Sprintf(`{"to":["alpha"],"thread":"p2p/alpha__user","in_reply_to":"question","source_root":"/source","refusal":{"code":"owner_decision_closed","stage":"before_delivery"},"outbox":{"written":false},"delivery":%s}`, tc.deliveryJSON)
			runner := ownerSendFunc(func([]string) ([]byte, error) { return []byte(raw), fmt.Errorf("exit status 2") })
			result := deliverOwnerMessages(context.Background(), ".", []ownerMessage{delivery}, []ownerMessageRunner{runner})
			if tc.closed {
				if result.Outcome != "closed" || result.CheckThread != "" {
					t.Fatalf("closed result = %+v", result)
				}
				return
			}
			if result.Outcome == "closed" || result.CheckThread == "" {
				t.Fatalf("uncertain result was not preserved: %+v", result)
			}
		})
	}
}
