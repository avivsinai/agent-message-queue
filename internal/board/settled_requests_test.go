package board

import (
	"os"
	"path/filepath"
	"testing"
)

// Review PR #2088: empty session was a wildcard, but must not cross sessions.
func TestSettledRequestsRequiresExactAuthority(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"s1", "s2", "s2-suffix"} {
		if err := os.Mkdir(filepath.Join(base, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	root := filepath.Join(base, "s2")
	t.Chdir(root)
	request := Request{
		StaleResolved: true,
		SettleReason:  "Work done",
		Message:       Message{Thread: "work/item", Key: "key"},
		SettleBy:      []Participant{{Handle: "worker", Session: "s2"}},
		Settlement:    &Settlement{Root: root, Session: "s2", RequestID: "opener", OwedBy: "worker"},
	}
	tests := []struct {
		name    string
		session string
		root    string
		mine    bool
	}{
		{name: "empty session does not mean any session", session: "", root: base},
		{name: "other session", session: "s1", root: filepath.Join(base, "s1")},
		{name: "other root", session: "s2", root: filepath.Join(base, "s1")},
		{name: "prefix-only sibling", session: "s2", root: root + "-suffix"},
		{name: "unresolvable root", session: "s2", root: filepath.Join(base, "missing")},
		{name: "empty caller root from inside settlement root", session: "s2", root: ""},
		{name: "exact authority", session: "s2", root: root, mine: true},
	}
	alias := filepath.Join(base, "alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Logf("symlink row unavailable: %v", err)
	} else {
		tests = append(tests, struct {
			name    string
			session string
			root    string
			mine    bool
		}{name: "raw symlinked root", session: "s2", root: alias, mine: true})
	}
	for _, test := range tests {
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
