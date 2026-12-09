package board

import "testing"

// Review PR #2088: empty session was a wildcard, but must not cross sessions.
func TestSettledRequestsRequiresExactAuthority(t *testing.T) {
	request := Request{
		StaleResolved: true,
		SettleReason:  "Work done",
		Message:       Message{Thread: "work/item", Key: "key"},
		SettleBy:      []Participant{{Handle: "worker", Session: "s2"}},
		Settlement:    &Settlement{Root: "/base/s2", Session: "s2", RequestID: "opener", OwedBy: "worker"},
	}
	for _, test := range []struct {
		name    string
		session string
		root    string
		mine    bool
	}{
		{name: "empty session does not mean any session", session: "", root: "/base"},
		{name: "other session", session: "s1", root: "/base/s1"},
		{name: "other root", session: "s2", root: "/base/s1"},
		{name: "exact authority", session: "s2", root: "/base/s2", mine: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := SettledRequests(RequestView{Recent: []Request{request}}, "worker", test.session, test.root, nil)
			if len(got) != 1 || got[0].NotYours == test.mine || got[0].Reason != "Work done" {
				t.Fatalf("candidate = %+v, want mine = %v", got, test.mine)
			}
		})
	}
}

// Review PR #2088: resolved multi-recipient requests have no exact plan and
// retain both responsible owners even when multiple recipients are still responsible.
func TestSettledRequestsPreservesUnreadableAuthority(t *testing.T) {
	request := Request{StaleResolved: true, SettleReason: "Work done", Message: Message{Thread: "work/multiple"}, SettleBy: []Participant{{Handle: "worker"}, {Handle: "other-seat"}}}
	got := SettledRequests(RequestView{Recent: []Request{request}}, "worker", "", "/base", nil)
	if len(got) != 1 || got[0].NotYours || got[0].Settlement != nil || got[0].Reason != "Work done" || len(got[0].Request.SettleBy) != 2 {
		t.Fatalf("unreadable candidate = %+v", got)
	}
}
