package board

import (
	"html/template"
	"strings"
	"testing"
	"time"
)

// The Inbox HTML must tell the owner when tool approvals cannot be read.
func TestInboxHTMLShowsToolApprovalsUnavailable(t *testing.T) {
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	m := Model{GeneratedAt: now, Inbox: Inbox{ToolApprovalsUnavailable: true, Items: []OwnerItem{{ID: "demo/q1", Kind: "question", Title: "Pick", Since: now.Add(-time.Hour)}}}}
	var page strings.Builder
	if err := WriteHTML(&page, m, ""); err != nil {
		t.Fatal(err)
	}
	want := template.HTMLEscapeString(toolApprovalsUnavailableNotice())
	if !strings.Contains(page.String(), want) {
		t.Fatalf("Inbox HTML lacks the unavailable notice %q", want)
	}
}
