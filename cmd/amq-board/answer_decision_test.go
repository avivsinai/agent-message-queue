package main

import (
	"context"
	"errors"
	"testing"
)

// agent-message-queue-vpkr: the page showed a refused second answer as an
// unconfirmed one.
func TestSecondDecisionAnswerIsReportedAsAnswered(t *testing.T) {
	delivery := ownerMessage{root: "/source", thread: "p2p/alpha__user", recipient: "alpha", opener: "question", argv: []string{"amq", "reply"}}
	for _, tc := range []struct {
		name, raw, outcome string
	}{
		{name: "typed refusal", outcome: "closed", raw: `{"id":"","in_reply_to":"question","refusal":{"code":"decision_already_answered"}}`},
		{name: "uncertain delivery", raw: `{"id":"answer","in_reply_to":"question","delivery":{"indeterminate":"alpha"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner := ownerSendFunc(func([]string) ([]byte, error) { return []byte(tc.raw), errors.New("exit status 2") })
			result := deliverOwnerMessages(context.Background(), ".", []ownerMessage{delivery}, []ownerMessageRunner{runner})
			if result.Outcome != tc.outcome || (result.CheckThread == "") != (tc.outcome == "closed") {
				t.Fatalf("result = %+v", result)
			}
		})
	}
}
