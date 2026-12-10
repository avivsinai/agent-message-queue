package machineagent

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Regression: #964, a replay whose publication budget expired said not delivered
// even when the previous attempt's prompt remained in the inbox. The timeout
// must preserve uncertainty and must never invite a second send.
//
// On the direct transport the first attempt ends when the machine workers
// stop, which records nothing; the replay is the owner event's turn run
// again under the claim Owner wrote.
// Regression: #2240 macOS CI, relay loss after the workers stop can suppress
// the advisory post. That does not deny the earlier delivery.
func TestMailboxExpiredReplayDoesNotDenyDelivery(t *testing.T) {
	f, b := mailboxRoute(t)
	var offline atomic.Bool
	f.postsOffline(&offline, nil)
	s, root := f.s, b.Root
	in := f.ownerSays(t, machineChanA, "hello")
	event := in.Event.ID.Hex()
	stop := f.machine(t)
	s.Owner(in)
	promptOf(t, b)
	stop()
	offline.Store(true)
	s.startup.Timeout = time.Nanosecond
	turn := newTurn()
	turn.event = in.Event
	got, err := s.runBound(routeSessionPrefix+machineChanA, in.Event.Content, event, turn)
	if err != nil {
		t.Fatal(err)
	}
	said := strings.Join(f.agentTexts(machineChanA), "|")
	if got.Meta.Remote.State != remoteUncertain || got.Meta.Remote.Code == "not_delivered" || strings.Contains(said, "Not delivered") {
		t.Fatalf("expired replay denied delivery: result=%+v said=%q", got, said)
	}
	if said != "" && !strings.Contains(said, "Do not resend") {
		t.Fatalf("expired replay invited a second send: result=%+v said=%q", got, said)
	}
	if prompts := inboxPrompts(t, root); len(prompts) != 1 {
		t.Fatalf("inbox prompts=%v; want the single earlier delivery", prompts)
	}
	if _, ok := s.mailboxAnswered(event); ok {
		t.Fatal("a publication timeout decided the event's final outcome")
	}
}
