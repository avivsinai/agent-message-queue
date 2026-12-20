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

func inboxBetweenChange(request Request, edit func(*Request)) Request {
	edit(&request)
	return request
}

func inboxBetweenIDs(rows []InboxBetweenRow) []string {
	ids := make([]string, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	return ids
}

type inboxBetweenWant struct {
	open, replied, closed, unknown []string
}

func TestBuildInboxBetween(t *testing.T) {
	for _, test := range []struct {
		name     string
		requests []Request
		want     inboxBetweenWant
		check    func(*testing.T, []InboxBetweenRow, []InboxBetweenRow, []InboxBetweenRow, []InboxBetweenRow)
	}{
		{
			name: "partitions and row facts",
			requests: []Request{
				inboxBetweenChange(inboxBetweenRequest("unknown", inboxBetweenNow.Add(-3*time.Hour)), func(r *Request) { r.Message.Kind = "todo"; r.Recipients[0].Scoped = false }),
				inboxBetweenChange(inboxBetweenRequest("done", inboxBetweenNow.Add(-2*time.Hour)), func(r *Request) {
					r.Message.Kind = "review_request"
					r.Recipients[0].DirectReplies = []string{"answer"}
				}),
				inboxBetweenRequest("open", inboxBetweenNow.Add(-time.Hour)),
				inboxBetweenChange(inboxBetweenRequest("base", inboxBetweenNow.Add(-4*time.Hour)), func(r *Request) { r.Message.Session = "" }),
				inboxBetweenChange(inboxBetweenRequest("closed", inboxBetweenNow.Add(-5*time.Hour)), func(r *Request) {
					r.Open = false
					r.ObligationState = ObligationClosed
					r.ReplyBy = inboxBetweenNow.Add(-time.Hour)
				}),
				inboxBetweenChange(inboxBetweenRequest("answered-closed", inboxBetweenNow.Add(-6*time.Hour)), func(r *Request) {
					r.Open = false
					r.ObligationState = ObligationClosed
					r.Recipients[0].DirectReplies = []string{"answer"}
				}),
				inboxBetweenChange(inboxBetweenRequest("expired", inboxBetweenNow.Add(-7*time.Hour)), func(r *Request) { r.Open = false; r.ObligationState = ObligationExpired }),
			},
			want: inboxBetweenWant{open: []string{"open", "base"}, replied: []string{"done", "answered-closed"}, closed: []string{"closed"}, unknown: []string{"unknown", "expired"}},
			check: func(t *testing.T, open, replied, closed, unknown []InboxBetweenRow) {
				row := open[0]
				if row.Title != "subject open" || row.Summary != "short summary" || row.Kind != "Question" || row.From != "coder-1" || row.To != "lead" || row.Session != "checkout-api" || row.TeamLink != "#team/checkout-api" || row.Status != "no reply yet" {
					t.Fatalf("open row = %+v", row)
				}
				if open[1].TeamLink != "#team/base" {
					t.Fatalf("base team link = %q", open[1].TeamLink)
				}
				if replied[0].Kind != "Review" || replied[0].Status != "replied" || replied[0].Read != nil {
					t.Fatalf("replied row = %+v", replied[0])
				}
				// Review finding: a closed request without a direct reply is not open or overdue.
				if closed[0].Status != "closed" || closed[0].Overdue || closed[0].Read != nil {
					t.Fatalf("closed row = %+v", closed)
				}
				if unknown[0].Kind != "To-do" || unknown[0].Status != "reply state unknown" || unknown[0].Read != nil {
					t.Fatalf("unknown row = %+v", unknown[0])
				}
				// Review finding: expiry is not closure, and a direct reply stays Replied when closed.
				if unknown[1].Status != "expired" || replied[1].Status != "replied" {
					t.Fatalf("expired or answered-closed rows = %+v, %+v", unknown[1], replied[1])
				}
				if row.Read == nil || len(row.Read.Argv) < 2 || row.Read.Argv[0] != "amq" || row.Read.Argv[1] != "thread" || strings.Contains(row.Read.Command, "settle") {
					t.Fatalf("open read action = %+v", row.Read)
				}
			},
		},
		{
			name: "deadline and age",
			requests: []Request{
				inboxBetweenChange(inboxBetweenRequest("overdue", inboxBetweenNow.Add(-2*time.Hour)), func(r *Request) { r.ReplyBy = inboxBetweenNow.Add(-time.Hour) }),
				inboxBetweenChange(inboxBetweenRequest("later", inboxBetweenNow.Add(-3*time.Hour)), func(r *Request) { r.ReplyBy = inboxBetweenNow.Add(time.Hour) }),
				inboxBetweenRequest("none", inboxBetweenNow.Add(-4*time.Hour)),
				inboxBetweenChange(inboxBetweenRequest("done", inboxBetweenNow.Add(-5*time.Hour)), func(r *Request) {
					r.ReplyBy = inboxBetweenNow.Add(-time.Hour)
					r.Recipients[0].DirectReplies = []string{"answer"}
				}),
			},
			want: inboxBetweenWant{open: []string{"overdue", "later", "none"}, replied: []string{"done"}},
			check: func(t *testing.T, open, replied, _, _ []InboxBetweenRow) {
				row := open[0]
				if row.Age != "2 h ago" || row.AgeAt != "2026-12-19T10:00:00Z" || row.DeadlineAt != "2026-12-19T11:00:00Z" || row.DeadlineIn != "overdue 1 h" || !row.Overdue {
					t.Fatalf("overdue row = %+v", row)
				}
				if want := inboxBetweenNow.Add(-time.Hour).Local().Format("Jan 2, 15:04 MST"); row.Deadline != want {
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
			},
		},
		{
			name: "multiple recipients with a partial reply",
			requests: []Request{inboxBetweenChange(inboxBetweenRequest("multi", inboxBetweenNow), func(r *Request) {
				r.Recipients = append(r.Recipients, RequestRecipient{Handle: "reviewer", Session: "checkout-api", Scoped: true, LaterAssessed: true, DirectReplies: []string{"review"}})
			})},
			want: inboxBetweenWant{open: []string{"multi"}},
			check: func(t *testing.T, open, _, _, _ []InboxBetweenRow) {
				if open[0].To != "lead, reviewer" {
					t.Fatalf("partial reply = %+v", open)
				}
			},
		},
		{
			name: "multiple recipients all replied",
			requests: []Request{inboxBetweenChange(inboxBetweenRequest("multi", inboxBetweenNow), func(r *Request) {
				r.Recipients[0].DirectReplies = []string{"answer"}
				r.Recipients = append(r.Recipients, RequestRecipient{Handle: "reviewer", Session: "checkout-api", Scoped: true, LaterAssessed: true, DirectReplies: []string{"review"}})
			})},
			want: inboxBetweenWant{replied: []string{"multi"}},
		},
		{
			name: "multiple recipients with an unassessed recipient",
			requests: []Request{inboxBetweenChange(inboxBetweenRequest("multi", inboxBetweenNow), func(r *Request) {
				r.Recipients[0].DirectReplies = []string{"answer"}
				r.Recipients = append(r.Recipients, RequestRecipient{Handle: "reviewer", Session: "checkout-api", Scoped: false, LaterAssessed: true, DirectReplies: []string{"review"}})
			})},
			want: inboxBetweenWant{unknown: []string{"multi"}},
		},
		// Review finding: missing later history does not erase direct-reply evidence.
		{
			name: "missing later assessment retains reply evidence",
			requests: []Request{inboxBetweenChange(inboxBetweenRequest("no-thread", inboxBetweenNow), func(r *Request) {
				r.Message.Thread = ""
				r.Recipients[0].LaterAssessed = false
			})},
			want: inboxBetweenWant{open: []string{"no-thread"}},
		},
		{
			name: "owner rows are excluded",
			requests: []Request{
				inboxBetweenChange(inboxBetweenRequest("owner-owner", inboxBetweenNow), func(r *Request) { r.Message.From = reservedHuman; r.Recipients[0].Handle = reservedHuman }),
				inboxBetweenChange(inboxBetweenRequest("owner-agent", inboxBetweenNow), func(r *Request) { r.Message.From = reservedHuman }),
				inboxBetweenChange(inboxBetweenRequest("agent-owner", inboxBetweenNow), func(r *Request) { r.Recipients[0].Handle = reservedHuman }),
			},
			want: inboxBetweenWant{},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			open, replied, closed, unknown := BuildInboxBetween(test.requests, inboxBetweenNow)
			got := inboxBetweenWant{open: inboxBetweenIDs(open), replied: inboxBetweenIDs(replied), closed: inboxBetweenIDs(closed), unknown: inboxBetweenIDs(unknown)}
			if !slices.Equal(got.open, test.want.open) || !slices.Equal(got.replied, test.want.replied) || !slices.Equal(got.closed, test.want.closed) || !slices.Equal(got.unknown, test.want.unknown) {
				t.Fatalf("partitions = %+v, want %+v", got, test.want)
			}
			if test.check != nil {
				test.check(t, open, replied, closed, unknown)
			}
		})
	}
}
