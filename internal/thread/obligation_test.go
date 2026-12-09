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
