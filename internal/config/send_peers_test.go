package config

import (
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func TestSendPeersCheck(t *testing.T) {
	peers := SendPeers{"consultant": {"lead"}}
	for _, test := range []struct {
		name, sender, recipient string
		restricted              bool
		allowed                 bool
	}{
		{name: "owner", sender: thread.HumanHandle, recipient: "consultant", allowed: true},
		{name: "Buzz carrier recipient", sender: "consultant", recipient: thread.BuzzCarrierHandle, allowed: true},
		{name: "Buzz carrier sender", sender: thread.BuzzCarrierHandle, recipient: "consultant", restricted: true},
		{name: "remote carrier", sender: "consultant", recipient: thread.RemoteCarrierHandle, allowed: true},
		{name: "self", sender: "consultant", recipient: "consultant", allowed: true},
		{name: "legacy", sender: "coder", recipient: "other", allowed: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			restricted, err := peers.Check(test.sender, test.recipient)
			if restricted != test.restricted || (err == nil) != test.allowed {
				t.Fatalf("Check = restricted %v, err %v", restricted, err)
			}
		})
	}
}

func TestSendPeersValidateRejectsEmptyAndDuplicatePeers(t *testing.T) {
	for _, peers := range []SendPeers{{"consultant": {}}, {"consultant": {"lead", "lead"}}, {thread.HumanHandle: {"lead"}}, {"consultant": {thread.HumanHandle}}} {
		if err := peers.Validate(); err == nil {
			t.Fatalf("invalid peers passed: %+v", peers)
		}
	}
}
