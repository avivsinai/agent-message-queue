package board

import (
	"strings"
	"testing"
)

// P0: the page must execute with every new row kind present, including old
// mail rows (pageOldMailRow now carries Unread).
func TestZZRenderAllRowKinds(t *testing.T) {
	now := requestNow
	s, _ := atkSnap(now, true, StateNeedsHuman, "decision", Owner{Kind: OwnerNone})
	s.Input.Results[0].Result.AMQ.Gates = []Gate{
		{Session: "s1", OpenCount: 2, OldestAgeSeconds: 100},
		{Session: "s2", OpenCount: 3, OldestAgeSeconds: 127 * 24 * 3600},
		{Session: "s3", OpenCount: 1, OldestAgeSeconds: 130 * 24 * 3600},
	}
	m := s.Project(DefaultConfig(), now, "test")
	if m.Inbox.OldMail == nil {
		t.Fatal("fixture has no old mail")
	}
	var b strings.Builder
	if err := WriteHTML(&b, m, ""); err != nil {
		t.Fatalf("WriteHTML: %v", err)
	}
	if !strings.Contains(b.String(), "older unread") {
		t.Error("the old-mail disclosure is not on the page")
	}
}
