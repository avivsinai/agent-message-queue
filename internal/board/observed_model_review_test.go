package board

import (
	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"testing"
	"time"
)

func TestAmbiguousCurrentDisplay(t *testing.T) {
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	a := usage.RosterKey{Session: "team", Handle: "one"}
	b := usage.RosterKey{Session: "team", Handle: "two"}
	ca := Conversation{Session: a.Session, Handle: a.Handle, Provider: usage.Pi, ID: "same", State: "ready"}
	cb := ca
	cb.Handle = b.Handle
	r := Result{Roster: []RosterEntry{{Session: a.Session, Handle: a.Handle, StartedAt: at.Add(-time.Hour)}, {Session: b.Session, Handle: b.Handle, StartedAt: at.Add(-time.Hour)}}, AMQ: &AMQContext{Conversations: []Conversation{ca, cb}}}
	s := Snapshot{Input: Input{Results: []NamedResult{{Result: r}}}, ModelObservations: []usage.ModelObservation{{Session: a.Session, Handle: a.Handle, Harness: usage.Pi, ConversationID: ca.ID, At: at.Add(-time.Minute), Model: "model-a"}}}
	if got, ok := s.ObservedModel(b, at); ok {
		t.Errorf("second seat displayed first seat observation: %+v", got)
	}
	cb = ca
	cb.ID = "second"
	r.AMQ.Conversations = []Conversation{ca, cb}
	if got, ok := s.ObservedModel(a, at); ok {
		t.Errorf("two distinct ready conversations still produce current model: %+v", got)
	}
}

func TestDuplicateIdenticalReadyBindingIsIdempotent(t *testing.T) {
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	seat := usage.RosterKey{Session: "team", Handle: "one"}
	conversation := Conversation{Session: seat.Session, Handle: seat.Handle, Provider: usage.Pi, ID: "same", State: "ready"}
	state := Snapshot{Input: Input{Results: []NamedResult{{Result: Result{
		Roster: []RosterEntry{{Session: seat.Session, Handle: seat.Handle, StartedAt: at.Add(-time.Hour)}},
		AMQ:    &AMQContext{Conversations: []Conversation{conversation, conversation}},
	}}}}, ModelObservations: []usage.ModelObservation{{Session: seat.Session, Handle: seat.Handle, Harness: usage.Pi, ConversationID: "same", At: at.Add(-time.Minute), Model: "model-a"}}}
	if got, ok := state.ObservedModel(seat, at); !ok || got.Model != "model-a" {
		t.Fatalf("duplicate identical binding = %+v, %t", got, ok)
	}
}
