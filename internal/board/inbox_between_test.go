package board

import (
	"slices"
	"strings"
	"testing"
	"time"
)

var inboxBetweenNow = time.Date(2026, time.December, 19, 12, 0, 0, 0, time.UTC)

func inboxBetweenRequest(id string, created time.Time) Request {
	message := Message{
		Namespace: "/base", Key: "/base#" + id, Root: "/base", Session: "checkout-api",
		ID: id, Thread: "p2p/coder-1__lead", From: "coder-1", To: []string{"lead"},
		Subject: "subject " + id, Kind: "question", Created: created.Format(time.RFC3339Nano),
	}
	return Request{Message: message, Open: true, Summary: "short summary", Recipients: []RequestRecipient{{
		Handle: "lead", Session: "checkout-api", Scoped: true, LaterAssessed: true, DirectReplies: []string{},
	}}, read: &Action{Argv: []string{"amq", "thread", "--id", id}, Command: "amq thread --id " + id}}
}

func inboxBetweenIDs(rows []InboxBetweenRow) []string {
	ids := make([]string, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	return ids
}

func buildInboxBetweenPartitions(t *testing.T) {
	open := inboxBetweenRequest("open", inboxBetweenNow.Add(-time.Hour))
	done := inboxBetweenRequest("done", inboxBetweenNow.Add(-2*time.Hour))
	done.Message.Kind = "review_request"
	done.Recipients[0].DirectReplies = []string{"answer"}
	unknown := inboxBetweenRequest("unknown", inboxBetweenNow.Add(-3*time.Hour))
	unknown.Message.Kind = "todo"
	unknown.Recipients[0].Scoped = false
	base := inboxBetweenRequest("base", inboxBetweenNow.Add(-4*time.Hour))
	base.Message.Session = ""
	closed := inboxBetweenRequest("closed", inboxBetweenNow.Add(-5*time.Hour))
	closed.Open = false
	closed.ObligationState = ObligationClosed
	closed.ReplyBy = inboxBetweenNow.Add(-time.Hour)
	answeredClosed := inboxBetweenRequest("answered-closed", inboxBetweenNow.Add(-6*time.Hour))
	answeredClosed.Open = false
	answeredClosed.ObligationState = ObligationClosed
	answeredClosed.Recipients[0].DirectReplies = []string{"answer"}
	expired := inboxBetweenRequest("expired", inboxBetweenNow.Add(-7*time.Hour))
	expired.Open = false
	expired.ObligationState = ObligationExpired

	gotOpen, gotReplied, gotClosed, gotUnknown := BuildInboxBetween([]Request{unknown, done, open, base, closed, answeredClosed, expired}, inboxBetweenNow)
	if !slices.Equal(inboxBetweenIDs(gotOpen), []string{"open", "base"}) || !slices.Equal(inboxBetweenIDs(gotReplied), []string{"done", "answered-closed"}) || !slices.Equal(inboxBetweenIDs(gotUnknown), []string{"unknown", "expired"}) {
		t.Fatalf("partitions = %v, %v, %v", inboxBetweenIDs(gotOpen), inboxBetweenIDs(gotReplied), inboxBetweenIDs(gotUnknown))
	}
	row := gotOpen[0]
	if row.Title != "subject open" || row.Summary != "short summary" || row.Kind != "Question" || row.From != "coder-1" || row.To != "lead" || row.Session != "checkout-api" || row.TeamLink != "#team/checkout-api" || row.Status != "no reply yet" {
		t.Fatalf("open row = %+v", row)
	}
	if gotOpen[1].TeamLink != "#team/base" {
		t.Fatalf("base team link = %q", gotOpen[1].TeamLink)
	}
	if gotReplied[0].Kind != "Review" || gotReplied[0].Status != "replied" || gotReplied[0].Read != nil {
		t.Fatalf("replied row = %+v", gotReplied[0])
	}
	// A closed request without a direct reply appeared open or overdue.
	if len(gotClosed) != 1 || gotClosed[0].Status != "closed" || gotClosed[0].Overdue || gotClosed[0].Read != nil {
		t.Fatalf("closed row = %+v", gotClosed)
	}
	if gotUnknown[0].Kind != "To-do" || gotUnknown[0].Status != "reply state unknown" || gotUnknown[0].Read != nil {
		t.Fatalf("unknown row = %+v", gotUnknown[0])
	}
	// Expiry appeared as closure, and a replied request left Replied when closed.
	if gotUnknown[1].Status != "expired" || gotReplied[1].Status != "replied" {
		t.Fatalf("expired or answered-closed rows = %+v, %+v", gotUnknown[1], gotReplied[1])
	}
	if row.Read == nil || len(row.Read.Argv) < 2 || row.Read.Argv[0] != "amq" || row.Read.Argv[1] != "thread" || strings.Contains(row.Read.Command, "settle") {
		t.Fatalf("open read action = %+v", row.Read)
	}
}

func TestBuildInboxBetween(t *testing.T) {
	for _, test := range []struct {
		name string
		run  func(*testing.T)
	}{
		{name: "deadline and age", run: buildInboxBetweenDeadlineAndAge},
		{name: "empty", run: buildInboxBetweenEmpty},
		{name: "multiple recipients", run: buildInboxBetweenMultipleRecipients},
		{name: "partitions", run: buildInboxBetweenPartitions},
		{name: "missing later assessment", run: buildInboxBetweenScopedWithoutLaterAssessmentIsOpen},
		{name: "owner rows", run: buildInboxBetweenSkipsOwnerRows},
		{name: "newest then key", run: buildInboxBetweenSortsNewestThenKey},
	} {
		t.Run(test.name, test.run)
	}
}

func buildInboxBetweenDeadlineAndAge(t *testing.T) {
	overdue := inboxBetweenRequest("overdue", inboxBetweenNow.Add(-2*time.Hour))
	overdue.ReplyBy = inboxBetweenNow.Add(-time.Hour)
	later := inboxBetweenRequest("later", inboxBetweenNow.Add(-3*time.Hour))
	later.ReplyBy = inboxBetweenNow.Add(time.Hour)
	none := inboxBetweenRequest("none", inboxBetweenNow.Add(-4*time.Hour))
	done := inboxBetweenRequest("done", inboxBetweenNow.Add(-5*time.Hour))
	done.ReplyBy = inboxBetweenNow.Add(-time.Hour)
	done.Recipients[0].DirectReplies = []string{"answer"}
	open, replied, _, _ := BuildInboxBetween([]Request{overdue, later, none, done}, inboxBetweenNow)

	row := open[0]
	if row.Age != "2 h ago" || row.AgeAt != "2026-12-19T10:00:00Z" || row.DeadlineAt != "2026-12-19T11:00:00Z" || row.DeadlineIn != "overdue 1 h" || !row.Overdue {
		t.Fatalf("overdue row = %+v", row)
	}
	if want := overdue.ReplyBy.Local().Format("Jan 2, 15:04 MST"); row.Deadline != want {
		t.Fatalf("deadline = %q, want %q", row.Deadline, want)
	}
	if open[1].DeadlineIn != "in 1 h" || open[1].Overdue {
		t.Fatalf("later row = %+v", open[1])
	}
	if open[2].Deadline != "" || open[2].DeadlineAt != "" || open[2].DeadlineIn != "" || open[2].Overdue {
		t.Fatalf("no-deadline row = %+v", open[2])
	}
	if replied[0].Overdue {
		t.Fatalf("replied row is overdue = %+v", replied[0])
	}
}

func buildInboxBetweenMultipleRecipients(t *testing.T) {
	request := inboxBetweenRequest("multi", inboxBetweenNow)
	request.Recipients = append(request.Recipients, RequestRecipient{Handle: "reviewer", Session: "checkout-api", Scoped: true, LaterAssessed: true, DirectReplies: []string{"review"}})
	open, _, _, _ := BuildInboxBetween([]Request{request}, inboxBetweenNow)
	if len(open) != 1 || open[0].To != "lead, reviewer" {
		t.Fatalf("partial reply = %+v", open)
	}
	request.Recipients[0].DirectReplies = []string{"answer"}
	_, replied, _, _ := BuildInboxBetween([]Request{request}, inboxBetweenNow)
	if len(replied) != 1 {
		t.Fatalf("all recipients replied = %+v", replied)
	}
	request.Recipients[1].Scoped = false
	_, _, _, unknown := BuildInboxBetween([]Request{request}, inboxBetweenNow)
	if len(unknown) != 1 {
		t.Fatalf("unassessed recipient = %+v", unknown)
	}
}

// Missing later history erased direct-reply evidence.
func buildInboxBetweenScopedWithoutLaterAssessmentIsOpen(t *testing.T) {
	request := inboxBetweenRequest("no-thread", inboxBetweenNow)
	request.Message.Thread = ""
	request.Recipients[0].LaterAssessed = false
	open, _, _, unknown := BuildInboxBetween([]Request{request}, inboxBetweenNow)
	if !slices.Equal(inboxBetweenIDs(open), []string{"no-thread"}) || len(unknown) != 0 {
		t.Fatalf("scoped request without later assessment = %v, unknown %v", open, unknown)
	}
}

func buildInboxBetweenSkipsOwnerRows(t *testing.T) {
	ownerToOwner := inboxBetweenRequest("owner-owner", inboxBetweenNow)
	ownerToOwner.Message.From = reservedHuman
	ownerToOwner.Recipients[0].Handle = reservedHuman
	ownerToAgent := inboxBetweenRequest("owner-agent", inboxBetweenNow)
	ownerToAgent.Message.From = reservedHuman
	agentToOwner := inboxBetweenRequest("agent-owner", inboxBetweenNow)
	agentToOwner.Recipients[0].Handle = reservedHuman
	open, replied, _, unknown := BuildInboxBetween([]Request{ownerToOwner, ownerToAgent, agentToOwner}, inboxBetweenNow)
	if len(open)+len(replied)+len(unknown) != 0 {
		t.Fatalf("owner rows appeared = %v, %v, %v", open, replied, unknown)
	}
}

func buildInboxBetweenSortsNewestThenKey(t *testing.T) {
	old := inboxBetweenRequest("old", inboxBetweenNow.Add(-time.Hour))
	tieB := inboxBetweenRequest("b", inboxBetweenNow)
	tieA := inboxBetweenRequest("a", inboxBetweenNow)
	open, _, _, _ := BuildInboxBetween([]Request{old, tieB, tieA}, inboxBetweenNow)
	if !slices.Equal(inboxBetweenIDs(open), []string{"a", "b", "old"}) {
		t.Fatalf("sort = %v", inboxBetweenIDs(open))
	}
}

func buildInboxBetweenEmpty(t *testing.T) {
	open, replied, _, unknown := BuildInboxBetween(nil, inboxBetweenNow)
	if open == nil || replied == nil || unknown == nil || len(open)+len(replied)+len(unknown) != 0 {
		t.Fatalf("empty = %#v, %#v, %#v", open, replied, unknown)
	}
}
