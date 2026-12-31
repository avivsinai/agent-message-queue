package thread

import (
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestRoutedOpenerAcceptsOnlyNamedOwnerSettlement(t *testing.T) {
	opened := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	ask := Entry{
		ID: "remote-work", Kind: "todo", From: "lead", To: []string{"host-b/builder"},
		Thread: "work/item", ReplyTo: "lead@demo", RawTime: opened,
		Occurrences: []Occurrence{{Agent: "lead", Session: "demo", Dir: fsq.MailboxOutboxSent}},
	}
	settle := func(id, settledFor string) Entry {
		return Entry{
			ID: id, Kind: "decision", Labels: []string{SettledThrough}, From: "user", To: []string{"host-b/builder"},
			Thread: "work/item", Refs: []string{"remote-work"}, ReplyTo: "user@demo", RawTime: opened.Add(time.Second),
			Context:     map[string]any{SettledForContextKey: settledFor},
			Occurrences: []Occurrence{{Agent: "user", Session: "demo", Dir: fsq.MailboxOutboxSent}},
		}
	}
	wrong := ReduceObligations(nil, []Entry{ask, settle("wrong", "another-requester")}, time.Time{}, nil)
	if len(wrong.OutboundOpeners) != 1 || wrong.OutboundOpeners[0].Closed || len(wrong.RoutedObligations) != 1 || wrong.RoutedObligations[0].Closed {
		t.Fatalf("owner settlement for another requester closed remote work: %+v", wrong.OutboundOpeners)
	}
	foreign := settle("foreign-owner", "lead")
	foreign.From = "host-c/user"
	foreign.Occurrences = []Occurrence{{Agent: "host-c/user", Session: "demo", Dir: fsq.MailboxOutboxSent}}
	foreignRed := ReduceObligations(nil, []Entry{ask, foreign}, time.Time{}, nil)
	if len(foreignRed.OutboundOpeners) != 1 || foreignRed.OutboundOpeners[0].Closed || len(foreignRed.RoutedObligations) != 1 || foreignRed.RoutedObligations[0].Closed {
		t.Fatalf("another host's owner closed bare lead's remote work: %+v", foreignRed.OutboundOpeners)
	}
	red := ReduceObligations(nil, []Entry{ask, settle("owner-finish", "lead")}, time.Time{}, nil)
	if len(red.Obligations) != 0 || len(red.OutboundOpeners) != 1 {
		t.Fatalf("owner settlement: obligations=%+v routed=%+v", red.Obligations, red.OutboundOpeners)
	}
	routed := red.OutboundOpeners[0]
	if !routed.Closed || routed.ClosedBy == nil || routed.ClosedBy.ID != "owner-finish" || len(red.RoutedObligations) != 1 || !red.RoutedObligations[0].Closed || red.RoutedObligations[0].ClosedBy == nil || red.RoutedObligations[0].ClosedBy.ID != "owner-finish" {
		t.Fatalf("owner settlement: obligations=%+v routed=%+v", red.Obligations, red.OutboundOpeners)
	}
}
