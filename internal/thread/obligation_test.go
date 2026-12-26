package thread

import (
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// Review of the news rule: a later report from the owner that reached the
// requester's handle in another session counted as news for this requester.
func TestNewsRequiresDeliveryToOriginalRequester(t *testing.T) {
	now := time.Now()
	ask := Entry{ID: "ask", Kind: "todo", From: "lead", To: []string{"worker"}, Thread: "task", NewsBy: now.Format(time.RFC3339), RawTime: now,
		Occurrences: []Occurrence{{Agent: "lead", Session: "s1", Dir: fsq.MailboxOutboxSent}, {Agent: "worker", Session: "s1", Dir: fsq.MailboxInboxCur}}}
	report := Entry{ID: "report", Kind: "status", From: "worker", To: []string{"lead"}, Thread: "other", RawTime: now.Add(time.Second), ReplyTo: "worker@s1",
		Occurrences: []Occurrence{{Agent: "worker", Session: "s1", Dir: fsq.MailboxOutboxSent}, {Agent: "lead", Session: "s2", Dir: fsq.MailboxInboxCur}}}
	rows := ReduceObligations(nil, []Entry{ask, report}, time.Time{}, nil).Obligations
	if len(rows) != 1 || rows[0].OwnerReplied {
		t.Fatalf("delivery to lead@s2 counted as news to lead@s1: %+v", rows)
	}
	report.Occurrences[1].Session = "s1"
	report.ReplyTo = ""
	rows = ReduceObligations(nil, []Entry{ask, report}, time.Time{}, nil).Obligations
	if len(rows) != 1 || !rows[0].OwnerReplied {
		t.Fatalf("a later report to the requester itself is not news: %+v", rows)
	}
}

// Field: 28 of 31 quiet lead obligations reproduced by merged recuts; those
// with an explicit same-work ref need no manual end-of-day reconciliation.
func TestReviewRecutSupersedesSameParticipantsAndRef(t *testing.T) {
	t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	review := func(id, from string, to []string, bead string, at int) Entry {
		return Entry{Occurrences: []Occurrence{{Agent: from, Session: "s1", Dir: fsq.MailboxOutboxSent}}, ID: id, Kind: "review_request", From: from, To: to, Thread: "reviews", Context: map[string]any{"task_ref": bead}, RawTime: t0.Add(time.Duration(at) * time.Second)}
	}
	entries := []Entry{
		review("m1", "builder", []string{"reviewer"}, "bead-x", 0),
		review("other", "builder", []string{"reviewer"}, "bead-y", 1),
		review("m2", "builder", []string{"reviewer"}, "bead-x", 2),
	}
	rows := ReduceObligations(nil, entries, time.Time{}, nil).Obligations
	if len(rows) != 3 || !rows[0].Closed || rows[0].ClosedBy.ID != "m2" || rows[0].Requester.Handle != "builder" || rows[0].Owner.Handle != "reviewer" || rows[1].Closed || rows[2].Closed {
		t.Fatalf("rows = %+v; only bead-x m1 must be closed by m2 for the same pair", rows)
	}
}

// A sibling session that was removed leaves a request to two of its handles
// without inbox copies. Each receiver closes only its own part: an answer
// closes its sender, and a withdrawal closes the receivers it is addressed to.
// A progress status from the receivers closes nothing.
func TestRoutedOpenerClosesOneReceiverAtATime(t *testing.T) {
	t0 := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	ask := Entry{ID: "ask", Kind: "question", From: "alpha", To: []string{"bob", "carol"}, ReplyTo: "alpha@demo", RawTime: t0,
		Occurrences: []Occurrence{{Agent: "alpha", Session: "demo", Dir: fsq.MailboxOutboxSent}}}
	reply := func(kind, from string, at int) Entry {
		return Entry{ID: kind + "-" + from, Kind: kind, From: from, To: []string{"alpha"}, Refs: []string{"ask"}, ReplyTo: from + "@other", RawTime: t0.Add(time.Duration(at) * time.Second),
			Occurrences: []Occurrence{{Agent: "alpha", Session: "demo", Dir: fsq.MailboxInboxCur}}}
	}
	withdraw := func(to string, at int) Entry {
		return Entry{ID: "withdraw-" + to, Kind: "status", Labels: []string{"withdrawn"}, From: "alpha", To: []string{to}, Refs: []string{"ask"}, ReplyTo: "alpha@demo", RawTime: t0.Add(time.Duration(at) * time.Second),
			Occurrences: []Occurrence{{Agent: "alpha", Session: "demo", Dir: fsq.MailboxOutboxSent}}}
	}
	for _, closer := range []struct {
		name       string
		bob, carol Entry
		closes     bool
	}{
		{"answer", reply("answer", "bob", 1), reply("answer", "carol", 2), true},
		{"withdrawal", withdraw("bob", 1), withdraw("carol", 2), true},
		{"progress", reply("status", "bob", 1), reply("status", "carol", 2), false},
	} {
		for _, row := range []struct {
			entries []Entry
			closed  bool
		}{{[]Entry{ask, closer.bob}, false}, {[]Entry{ask, closer.bob, closer.carol}, closer.closes}} {
			routed := ReduceObligations(nil, row.entries, time.Time{}, nil).OutboundOpeners
			if len(routed) != 1 || routed[0].ID != "ask" || routed[0].Closed != row.closed {
				t.Fatalf("%s with %d closers: routed = %+v, want closed %v", closer.name, len(row.entries)-1, routed, row.closed)
			}
		}
	}
}
